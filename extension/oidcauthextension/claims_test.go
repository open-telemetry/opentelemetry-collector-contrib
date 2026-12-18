// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oidcauthextension

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func mustCompile(tb testing.TB, rules ...ClaimRule) []claimMatcher {
	tb.Helper()
	m, err := compileClaimRules(rules)
	require.NoError(tb, err)
	return m
}

// decodeClaims mimics how go-oidc decodes the token payload.
func decodeClaims(tb testing.TB, raw string) map[string]any {
	tb.Helper()
	claims := map[string]any{}
	require.NoError(tb, json.Unmarshal([]byte(raw), &claims))
	return claims
}

const gitlabClaims = `{
	"namespace_id": "1234",
	"namespace_path": "acme/platform",
	"project_id": 42,
	"project_path": "acme/platform/api",
	"ref_protected": "true",
	"enabled": true,
	"roles": ["reader", "otel-writer"],
	"kubernetes.io": {"namespace": "team-payments", "serviceaccount": {"name": "api"}},
	"a/b": {"c~d": "escaped"},
	"list": [{"name": "first"}, {"name": "second"}],
	"nested_list": [["otel-writer"]],
	"obj": {"k": "v"}
}`

func TestCheckRequiredClaims(t *testing.T) {
	claims := decodeClaims(t, gitlabClaims)

	tests := []struct {
		name    string
		rules   []ClaimRule
		wantErr error
	}{
		{name: "no rules"},
		{
			name:  "exact match",
			rules: []ClaimRule{{Claim: "namespace_id", Values: []string{"9", "1234"}}},
		},
		{
			name:  "explicit exact match type",
			rules: []ClaimRule{{Claim: "namespace_id", Values: []string{"1234"}}},
		},
		{
			name:    "exact value not allowed",
			rules:   []ClaimRule{{Claim: "namespace_id", Values: []string{"9"}}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:    "exact is not a substring match",
			rules:   []ClaimRule{{Claim: "namespace_id", Values: []string{"123"}}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:    "missing claim",
			rules:   []ClaimRule{{Claim: "environment", Values: []string{"prod"}}},
			wantErr: errRequiredClaimMissing,
		},
		{
			name:  "number claim",
			rules: []ClaimRule{{Claim: "project_id", Values: []string{"42"}}},
		},
		{
			name:  "bool claim",
			rules: []ClaimRule{{Claim: "enabled", Values: []string{"true"}}},
		},
		{
			name:  "array claim, any element",
			rules: []ClaimRule{{Claim: "roles", Values: []string{"otel-writer"}}},
		},
		{
			name:    "array claim, no element",
			rules:   []ClaimRule{{Claim: "roles", Values: []string{"admin"}}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:    "nested arrays never match",
			rules:   []ClaimRule{{Claim: "nested_list", Values: []string{"otel-writer"}}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:    "object claim never matches",
			rules:   []ClaimRule{{Claim: "obj", Regex: ".*"}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:  "all rules must match",
			rules: []ClaimRule{{Claim: "namespace_id", Values: []string{"1234"}}, {Claim: "ref_protected", Values: []string{"true"}}},
		},
		{
			name:    "one failing rule rejects",
			rules:   []ClaimRule{{Claim: "namespace_id", Values: []string{"1234"}}, {Claim: "ref_protected", Values: []string{"false"}}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:  "top-level claim name containing a dot",
			rules: []ClaimRule{{Claim: "kubernetes.io", Regex: ".*"}},
			// object values never match, but the claim must be found
			wantErr: errClaimValueNotMatched,
		},
		{
			name:  "json pointer",
			rules: []ClaimRule{{Claim: "/kubernetes.io/namespace", Values: []string{"team-payments"}}},
		},
		{
			name:  "json pointer, deeper",
			rules: []ClaimRule{{Claim: "/kubernetes.io/serviceaccount/name", Values: []string{"api"}}},
		},
		{
			name:  "json pointer, escaped tokens",
			rules: []ClaimRule{{Claim: "/a~1b/c~0d", Values: []string{"escaped"}}},
		},
		{
			name:  "json pointer, array index",
			rules: []ClaimRule{{Claim: "/list/1/name", Values: []string{"second"}}},
		},
		{
			name:    "json pointer, array index out of range",
			rules:   []ClaimRule{{Claim: "/list/5/name", Values: []string{"second"}}},
			wantErr: errRequiredClaimMissing,
		},
		{
			name:    "json pointer, array index with leading zero",
			rules:   []ClaimRule{{Claim: "/list/01/name", Values: []string{"second"}}},
			wantErr: errRequiredClaimMissing,
		},
		{
			name:    "json pointer, negative index",
			rules:   []ClaimRule{{Claim: "/list/-1/name", Values: []string{"second"}}},
			wantErr: errRequiredClaimMissing,
		},
		{
			name:    "json pointer through a scalar",
			rules:   []ClaimRule{{Claim: "/namespace_id/x", Values: []string{"1234"}}},
			wantErr: errRequiredClaimMissing,
		},
		{
			name:    "json pointer, missing",
			rules:   []ClaimRule{{Claim: "/kubernetes.io/pod", Values: []string{"x"}}},
			wantErr: errRequiredClaimMissing,
		},
		{
			name:  "regex match",
			rules: []ClaimRule{{Claim: "project_path", Regex: `acme/(platform|payments)/.+`}},
		},
		{
			name:    "regex no match",
			rules:   []ClaimRule{{Claim: "project_path", Regex: `acme/payments/.+`}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:    "regex is anchored at the start",
			rules:   []ClaimRule{{Claim: "project_path", Regex: `platform/api`}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:    "regex is anchored at the end",
			rules:   []ClaimRule{{Claim: "project_path", Regex: `acme/platform`}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:    "alternation cannot escape the anchors",
			rules:   []ClaimRule{{Claim: "project_path", Regex: `nope|platform`}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:  "regex on json pointer",
			rules: []ClaimRule{{Claim: "/kubernetes.io/namespace", Regex: `team-[a-z]+`}},
		},
		{
			name:  "regex on array claim",
			rules: []ClaimRule{{Claim: "roles", Regex: `otel-.*`}},
		},
		{
			name:  "literal alternative inside the regex",
			rules: []ClaimRule{{Claim: "project_path", Regex: `acme/platform/api|other/.+`}},
		},
		{
			name:    "regex metacharacters in values are literal",
			rules:   []ClaimRule{{Claim: "project_path", Values: []string{`acme/.+`}}},
			wantErr: errClaimValueNotMatched,
		},
		{
			name:  "regex on number claim",
			rules: []ClaimRule{{Claim: "project_id", Regex: `4[0-9]`}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkRequiredClaims(claims, mustCompile(t, tt.rules...))
			if tt.wantErr == nil {
				assert.NoError(t, err)
				return
			}
			assert.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestRegexAnchoringPreventsPrefixBypass(t *testing.T) {
	m := mustCompile(t, ClaimRule{Claim: "namespace_path", Regex: `acme/.+`})
	for _, v := range []string{"evil-acme/x", "x/acme/y", "acme/", "acme"} {
		claims := map[string]any{"namespace_path": v}
		assert.ErrorIs(t, checkRequiredClaims(claims, m), errClaimValueNotMatched, v)
	}
	assert.NoError(t, checkRequiredClaims(map[string]any{"namespace_path": "acme/x"}, m))
}

func TestCheckRequiredClaimsErrorDoesNotLeakValue(t *testing.T) {
	const secret = "s3cr3t-value-must-not-leak"
	m := mustCompile(t, ClaimRule{Claim: "tenant", Values: []string{"acme"}})
	err := checkRequiredClaims(map[string]any{"tenant": secret}, m)
	require.Error(t, err)
	assert.NotContains(t, err.Error(), secret)
	assert.Contains(t, err.Error(), "tenant")
}

// RE2 runs in linear time: a pattern that backtracks catastrophically in
// other engines must still finish quickly on a hostile, oversized value.
func TestRegexIsLinearOnHostileInput(t *testing.T) {
	// Classic catastrophic-backtracking patterns: with a backtracking engine,
	// 30 characters are already enough to hang.
	m := mustCompile(t, ClaimRule{Claim: "c", Regex: `(a+)+|(a|aa)+|(a*)*b`})

	run := func(n int) time.Duration {
		hostile := strings.Repeat("a", n) + "!"
		start := time.Now()
		for range 5 {
			assert.ErrorIs(t, checkRequiredClaims(map[string]any{"c": hostile}, m), errClaimValueNotMatched)
		}
		return time.Since(start)
	}

	run(1 << 10) // warm up
	small := run(1 << 14)
	large := run(1 << 16)
	// 4x the input must cost far less than an exponential blow-up; allow a
	// generous margin for noisy CI machines and the race detector.
	assert.Less(t, large, 40*small+500*time.Millisecond, "small=%s large=%s", small, large)
	assert.Less(t, large, 10*time.Second)
}

func TestCompileClaimRulesErrors(t *testing.T) {
	tests := []struct {
		name    string
		rule    ClaimRule
		wantErr error
		errText string
	}{
		{name: "empty claim", rule: ClaimRule{Values: []string{"x"}}, wantErr: errEmptyRequiredClaim},
		{name: "neither values nor regex", rule: ClaimRule{Claim: "c"}, wantErr: errNoValuesOrRegex},
		{name: "empty values and no regex", rule: ClaimRule{Claim: "c", Values: []string{}}, wantErr: errNoValuesOrRegex},
		{name: "invalid regex", rule: ClaimRule{Claim: "c", Regex: "("}, errText: "invalid regex"},
		{name: "values and regex together", rule: ClaimRule{Claim: "c", Values: []string{"ok"}, Regex: "o.+"}, wantErr: errValuesAndRegex},
		{name: "regex cannot close the anchor group", rule: ClaimRule{Claim: "c", Regex: `x)|(.*`}, errText: "invalid regex"},
		{name: "bad pointer escape", rule: ClaimRule{Claim: "/a~2b", Values: []string{"x"}}, wantErr: errInvalidJSONPointer},
		{name: "dangling pointer escape", rule: ClaimRule{Claim: "/a~", Values: []string{"x"}}, wantErr: errInvalidJSONPointer},
		{name: "pointer too deep", rule: ClaimRule{Claim: strings.Repeat("/a", maxClaimDepth+1), Values: []string{"x"}}, wantErr: errJSONPointerTooDeep},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := compileClaimRules([]ClaimRule{tt.rule})
			require.Error(t, err)
			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
			}
			if tt.errText != "" {
				assert.ErrorContains(t, err, tt.errText)
			}
		})
	}
}

func TestRequiredClaimsConfigValidation(t *testing.T) {
	valid := ProviderCfg{
		IssuerURL: "https://gitlab.com",
		Audience:  "otel-gateway",
		RequiredClaims: []ClaimRule{
			{Claim: "namespace_id", Values: []string{"1234"}},
			{Claim: "project_path", Regex: `acme/.+`},
		},
	}
	require.NoError(t, (&Config{Providers: []ProviderCfg{valid}}).Validate())

	invalid := valid
	invalid.RequiredClaims = []ClaimRule{{Claim: "project_path", Regex: "["}}
	require.ErrorContains(t, (&Config{Providers: []ProviderCfg{invalid}}).Validate(), "invalid regex")

	invalid.RequiredClaims = []ClaimRule{{Claim: "project_path"}}
	require.ErrorIs(t, (&Config{Providers: []ProviderCfg{invalid}}).Validate(), errNoValuesOrRegex)
}

func TestRequiredClaimsUnmarshal(t *testing.T) {
	conf := confmap.NewFromStringMap(map[string]any{
		"providers": []any{
			map[string]any{
				"issuer_url": "https://gitlab.com",
				"audience":   "otel-gateway",
				"required_claims": []any{
					map[string]any{"claim": "namespace_id", "values": []any{"1234", "5678"}},
					map[string]any{"claim": "/kubernetes.io/namespace", "regex": "team-[a-z]+"},
				},
			},
		},
	})
	cfg := createDefaultConfig().(*Config)
	require.NoError(t, conf.Unmarshal(cfg))
	require.NoError(t, cfg.Validate())
	require.Len(t, cfg.Providers, 1)
	rules := cfg.Providers[0].RequiredClaims
	require.Len(t, rules, 2)
	assert.Equal(t, "namespace_id", rules[0].Claim)
	assert.Equal(t, []string{"1234", "5678"}, rules[0].Values)
	assert.Empty(t, rules[0].Regex)
	assert.Equal(t, "/kubernetes.io/namespace", rules[1].Claim)
	assert.Empty(t, rules[1].Values)
	assert.Equal(t, "team-[a-z]+", rules[1].Regex)

	both := confmap.NewFromStringMap(map[string]any{
		"providers": []any{
			map[string]any{
				"issuer_url":      "https://gitlab.com",
				"audience":        "otel-gateway",
				"required_claims": []any{map[string]any{"claim": "c", "values": []any{"x"}, "regex": "x.*"}},
			},
		},
	})
	bothCfg := createDefaultConfig().(*Config)
	require.NoError(t, both.Unmarshal(bothCfg))
	require.ErrorIs(t, bothCfg.Validate(), errValuesAndRegex)

	bad := confmap.NewFromStringMap(map[string]any{
		"providers": []any{
			map[string]any{
				"issuer_url":      "https://gitlab.com",
				"audience":        "otel-gateway",
				"required_claims": []any{map[string]any{"claim": "c", "value": "typo"}},
			},
		},
	})
	require.Error(t, bad.Unmarshal(createDefaultConfig().(*Config)), "unknown keys must be rejected")
}

func TestOIDCAuthenticationRequiredClaims(t *testing.T) {
	gitlab, err := newOIDCServer()
	require.NoError(t, err)
	gitlab.Start()
	defer gitlab.Close()

	other, err := newOIDCServer()
	require.NoError(t, err)
	other.Start()
	defer other.Close()

	core, logs := observer.New(zap.DebugLevel)
	cfg := &Config{
		Attribute: "authorization",
		Providers: []ProviderCfg{
			{
				IssuerURL: gitlab.URL,
				Audience:  "otel-gateway",
				RequiredClaims: []ClaimRule{
					{Claim: "namespace_id", Values: []string{"1234", "5678"}},
					{Claim: "project_path", Regex: `acme/(platform|payments)/.+`},
				},
			},
			{
				// no required claims: rules from another provider must not apply
				IssuerURL: other.URL,
				Audience:  "otel-gateway",
			},
		},
	}
	require.NoError(t, cfg.Validate())
	ext := newExtension(cfg, zap.New(core))
	require.NoError(t, ext.Start(t.Context(), componenttest.NewNopHost()))
	defer func() { require.NoError(t, ext.Shutdown(t.Context())) }()
	srvAuth := ext.(extensionauth.Server)

	sign := func(t *testing.T, srv *oidcServer, extra map[string]any) string {
		t.Helper()
		payload := map[string]any{
			"sub": "project_path:acme/platform/api:ref_type:branch:ref:main",
			"iss": srv.URL,
			"aud": "otel-gateway",
			"exp": time.Now().Add(time.Minute).Unix(),
		}
		maps.Copy(payload, extra)
		b, mErr := json.Marshal(payload)
		require.NoError(t, mErr)
		tok, sErr := srv.token(b)
		require.NoError(t, sErr)
		return tok
	}

	tests := []struct {
		name   string
		srv    *oidcServer
		claims map[string]any
		ok     bool
	}{
		{name: "allowed", srv: gitlab, claims: map[string]any{"namespace_id": "1234", "project_path": "acme/platform/api"}, ok: true},
		{name: "other allowed namespace", srv: gitlab, claims: map[string]any{"namespace_id": "5678", "project_path": "acme/payments/web"}, ok: true},
		{name: "foreign namespace", srv: gitlab, claims: map[string]any{"namespace_id": "999", "project_path": "acme/platform/api"}},
		{name: "path prefix bypass", srv: gitlab, claims: map[string]any{"namespace_id": "1234", "project_path": "evil-acme/platform/api"}},
		{name: "missing claim", srv: gitlab, claims: map[string]any{"project_path": "acme/platform/api"}},
		{name: "other provider unaffected", srv: other, claims: nil, ok: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tok := sign(t, tt.srv, tt.claims)
			_, authErr := srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + tok}})
			if tt.ok {
				assert.NoError(t, authErr)
				return
			}
			assert.ErrorIs(t, authErr, errClaimNotAllowed)
		})
	}

	// Rejections must be logged without the claim values or the raw token.
	rejected := logs.FilterMessage("Authentication failed: required claims not satisfied").All()
	require.NotEmpty(t, rejected)
	leakTok := sign(t, gitlab, map[string]any{"namespace_id": "leaky-namespace-value", "project_path": "acme/platform/api"})
	_, err = srvAuth.Authenticate(t.Context(), map[string][]string{"authorization": {"Bearer " + leakTok}})
	require.ErrorIs(t, err, errClaimNotAllowed)
	assert.NotContains(t, err.Error(), "leaky-namespace-value")
	for _, entry := range logs.All() {
		line := fmt.Sprintf("%s %v", entry.Message, entry.ContextMap())
		assert.NotContains(t, line, "leaky-namespace-value")
		assert.NotContains(t, line, leakTok)
		assert.NotContains(t, line, "evil-acme")
	}
}

func FuzzCheckRequiredClaims(f *testing.F) {
	f.Add(gitlabClaims, "/kubernetes.io/namespace", "team-[a-z]+", true)
	f.Add(`{"a":[1,2,{"b":"c"}]}`, "/a/2/b", "c", false)
	f.Add(`{"x":null}`, "x", ".*", true)
	f.Add(`{}`, "/~1/~0", "", false)
	f.Fuzz(func(t *testing.T, rawClaims, claim, value string, regex bool) {
		claims := map[string]any{}
		if json.Unmarshal([]byte(rawClaims), &claims) != nil {
			return
		}
		rule := ClaimRule{Claim: claim, Values: []string{value}}
		if regex {
			rule = ClaimRule{Claim: claim, Regex: value}
		}
		m, err := compileClaimRules([]ClaimRule{rule})
		if err != nil {
			return
		}
		// must never panic; errors must never echo arbitrary claim content
		if err := checkRequiredClaims(claims, m); err != nil {
			assert.True(t, strings.HasPrefix(err.Error(), errRequiredClaimMissing.Error()) ||
				strings.HasPrefix(err.Error(), errClaimValueNotMatched.Error()))
		}
	})
}

// The nested-claim examples documented in README.md must work as written.
func TestReadmeNestedClaimExamples(t *testing.T) {
	claims := decodeClaims(t, `{
		"realm_access": {"roles": ["reader", "otel-writer"]},
		"kubernetes.io": {"namespace": "team-payments", "serviceaccount": {"name": "api"}},
		"groups": ["first", "second"],
		"https://example.com/tenant": "acme"
	}`)
	tests := []ClaimRule{
		{Claim: "/realm_access/roles", Values: []string{"otel-writer"}},
		{Claim: "/kubernetes.io/namespace", Regex: `payments|team-[a-z]+`},
		{Claim: "/kubernetes.io/serviceaccount/name", Values: []string{"api"}},
		{Claim: "/groups/0", Values: []string{"first"}},
		{Claim: "/https:~1~1example.com~1tenant", Values: []string{"acme"}},
	}
	for _, rule := range tests {
		t.Run(rule.Claim, func(t *testing.T) {
			assert.NoError(t, checkRequiredClaims(claims, mustCompile(t, rule)))
		})
	}
	assert.ErrorIs(t, checkRequiredClaims(claims, mustCompile(t, ClaimRule{Claim: "/realm_access/groups", Values: []string{"x"}})), errRequiredClaimMissing)
}

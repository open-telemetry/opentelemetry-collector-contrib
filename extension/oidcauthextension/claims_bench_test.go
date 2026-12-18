// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oidcauthextension

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component/componenttest"
	"go.opentelemetry.io/collector/extension/extensionauth"
	"go.uber.org/zap"
)

func BenchmarkCheckRequiredClaims(b *testing.B) {
	claims := decodeClaims(b, gitlabClaims)

	many := make([]string, 1000)
	for i := range many {
		many[i] = strconv.Itoa(100000 + i)
	}
	many[len(many)-1] = "1234"

	patterns := make([]string, 50)
	for i := range patterns {
		patterns[i] = "other-" + strconv.Itoa(i) + "/.+"
	}

	roles := make([]any, 100)
	for i := range roles {
		roles[i] = "role-" + strconv.Itoa(i)
	}
	withRoles := decodeClaims(b, gitlabClaims)
	withRoles["roles"] = roles

	cases := []struct {
		name   string
		claims map[string]any
		rules  []ClaimRule
		reject bool
	}{
		{name: "no_rules", claims: claims},
		{name: "exact_match", claims: claims, rules: []ClaimRule{{Claim: "namespace_id", Values: []string{"1234"}}}},
		{name: "exact_miss", claims: claims, rules: []ClaimRule{{Claim: "namespace_id", Values: []string{"9"}}}, reject: true},
		{name: "exact_1000_values", claims: claims, rules: []ClaimRule{{Claim: "namespace_id", Values: many}}},
		{name: "regex_match", claims: claims, rules: []ClaimRule{{Claim: "project_path", Regex: `acme/(platform|payments)/.+`}}},
		{name: "regex_miss", claims: claims, rules: []ClaimRule{{Claim: "project_path", Regex: `acme/payments/.+`}}, reject: true},
		{name: "regex_50_alternatives_miss", claims: claims, rules: []ClaimRule{{Claim: "project_path", Regex: strings.Join(patterns, "|")}}, reject: true},
		{name: "json_pointer_depth3", claims: claims, rules: []ClaimRule{{Claim: "/kubernetes.io/serviceaccount/name", Values: []string{"api"}}}},
		{name: "array_100_last_match", claims: withRoles, rules: []ClaimRule{{Claim: "roles", Values: []string{"role-99"}}}},
		{name: "numeric_claim", claims: claims, rules: []ClaimRule{{Claim: "project_id", Values: []string{"42"}}}},
		{name: "gitlab_policy_5_rules", claims: claims, rules: []ClaimRule{
			{Claim: "namespace_id", Values: []string{"1234", "5678"}},
			{Claim: "project_path", Regex: `acme/(platform|payments)/.+`},
			{Claim: "ref_protected", Values: []string{"true"}},
			{Claim: "project_id", Values: []string{"42"}},
			{Claim: "/kubernetes.io/namespace", Regex: `team-[a-z]+`},
		}},
	}

	for _, tc := range cases {
		m := mustCompile(b, tc.rules...)
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				err := checkRequiredClaims(tc.claims, m)
				if (err != nil) != tc.reject {
					b.Fatalf("unexpected result: %v", err)
				}
			}
		})
	}
}

func BenchmarkCheckRequiredClaimsLongValue(b *testing.B) {
	m := mustCompile(b, ClaimRule{Claim: "c", Regex: `acme/[a-z/]+`})
	for _, size := range []int{64, 1 << 10, 16 << 10, 64 << 10} {
		claims := map[string]any{"c": "acme/" + strings.Repeat("a", size-5)}
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			b.ReportAllocs()
			b.SetBytes(int64(size))
			for b.Loop() {
				if err := checkRequiredClaims(claims, m); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkCompileClaimRules(b *testing.B) {
	rules := []ClaimRule{
		{Claim: "namespace_id", Values: []string{"1234", "5678"}},
		{Claim: "project_path", Regex: `acme/(platform|payments)/.+`},
		{Claim: "/kubernetes.io/namespace", Regex: `team-[a-z]+`},
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := compileClaimRules(rules); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkAuthenticate(b *testing.B) {
	srv, err := newOIDCServer()
	require.NoError(b, err)
	srv.Start()
	b.Cleanup(srv.Close)

	payload, err := json.Marshal(map[string]any{
		"sub":           "project_path:acme/platform/api:ref_type:branch:ref:main",
		"iss":           srv.URL,
		"aud":           "otel-gateway",
		"exp":           time.Now().Add(time.Hour).Unix(),
		"namespace_id":  "1234",
		"project_id":    "42",
		"project_path":  "acme/platform/api",
		"ref_protected": "true",
	})
	require.NoError(b, err)
	tok, err := srv.token(payload)
	require.NoError(b, err)
	headers := map[string][]string{"authorization": {"Bearer " + tok}}

	cases := []struct {
		name   string
		rules  []ClaimRule
		reject bool
	}{
		{name: "no_required_claims"},
		{name: "required_claims_exact", rules: []ClaimRule{
			{Claim: "namespace_id", Values: []string{"1234", "5678"}},
			{Claim: "ref_protected", Values: []string{"true"}},
		}},
		{name: "required_claims_regex", rules: []ClaimRule{
			{Claim: "namespace_id", Values: []string{"1234", "5678"}},
			{Claim: "project_path", Regex: `acme/(platform|payments)/.+`},
		}},
		{name: "required_claims_rejected", rules: []ClaimRule{{Claim: "namespace_id", Values: []string{"9"}}}, reject: true},
	}

	for _, tc := range cases {
		cfg := &Config{
			Attribute: "authorization",
			Providers: []ProviderCfg{{IssuerURL: srv.URL, Audience: "otel-gateway", RequiredClaims: tc.rules}},
		}
		ext := newExtension(cfg, zap.NewNop())
		require.NoError(b, ext.Start(b.Context(), componenttest.NewNopHost()))
		auth := ext.(extensionauth.Server)

		check := func(b *testing.B, err error) {
			if (err != nil) != tc.reject {
				b.Fatalf("unexpected result: %v", err)
			}
		}
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_, authErr := auth.Authenticate(b.Context(), headers)
				check(b, authErr)
			}
		})
		b.Run(tc.name+"/parallel", func(b *testing.B) {
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					_, authErr := auth.Authenticate(b.Context(), headers)
					if (authErr != nil) != tc.reject {
						b.Error(authErr)
						return
					}
				}
			})
		})
		require.NoError(b, ext.Shutdown(b.Context()))
	}
}

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package oidcauthextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/oidcauthextension"

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// maxClaimDepth bounds how deep a JSON Pointer may descend into the claims.
const maxClaimDepth = 32

var (
	errClaimNotAllowed      = errors.New("token claims do not satisfy the required_claims configured for the issuer")
	errEmptyRequiredClaim   = errors.New("required_claims: claim must not be empty")
	errNoValuesOrRegex      = errors.New("required_claims: one of values or regex must be set")
	errValuesAndRegex       = errors.New("required_claims: values and regex cannot be used together")
	errInvalidJSONPointer   = errors.New("required_claims: invalid JSON Pointer")
	errJSONPointerTooDeep   = errors.New("required_claims: JSON Pointer is too deep")
	errClaimValueNotMatched = errors.New("claim value is not allowed")
	errRequiredClaimMissing = errors.New("required claim is missing")
)

// ClaimRule restricts which tokens are accepted, based on the value of a claim.
// Exactly one of Values or Regex must be set.
type ClaimRule struct {
	// Claim is the name of a top-level claim, or a JSON Pointer (RFC 6901)
	// starting with "/" for a nested claim, e.g. "/kubernetes.io/namespace".
	// Required.
	Claim string `mapstructure:"claim"`

	// Values the claim is allowed to have, compared verbatim. The rule matches
	// when the claim equals any of them. For array claims, any element
	// matching is enough. Cannot be used with Regex.
	Values []string `mapstructure:"values"`

	// Regex is an RE2 regular expression the claim must match. It is always
	// anchored to the full claim value. For array claims, any element
	// matching is enough. Cannot be used with Values.
	Regex string `mapstructure:"regex"`

	// prevent unkeyed literal initialization
	_ struct{}
}

// claimMatcher is the compiled form of a ClaimRule.
type claimMatcher struct {
	claim string
	path  []string // nil for a top-level claim name
	exact map[string]struct{}
	regex *regexp.Regexp
}

func (r *ClaimRule) compile() (claimMatcher, error) {
	if r.Claim == "" {
		return claimMatcher{}, errEmptyRequiredClaim
	}
	if len(r.Values) > 0 && r.Regex != "" {
		return claimMatcher{}, fmt.Errorf("%w (claim %q)", errValuesAndRegex, r.Claim)
	}
	if len(r.Values) == 0 && r.Regex == "" {
		return claimMatcher{}, fmt.Errorf("%w (claim %q)", errNoValuesOrRegex, r.Claim)
	}

	m := claimMatcher{claim: r.Claim}
	if strings.HasPrefix(r.Claim, "/") {
		path, err := parseJSONPointer(r.Claim)
		if err != nil {
			return claimMatcher{}, err
		}
		m.path = path
	}

	if len(r.Values) > 0 {
		m.exact = make(map[string]struct{}, len(r.Values))
		for _, v := range r.Values {
			m.exact[v] = struct{}{}
		}
	}

	if r.Regex != "" {
		// Compile the pattern on its own first: a pattern with unbalanced
		// parentheses such as `x)|(.*` would otherwise escape the anchors
		// once wrapped.
		if _, err := regexp.Compile(r.Regex); err != nil {
			return claimMatcher{}, fmt.Errorf("required_claims: invalid regex for claim %q: %w", r.Claim, err)
		}
		re, err := regexp.Compile("^(?:" + r.Regex + ")$")
		if err != nil {
			return claimMatcher{}, fmt.Errorf("required_claims: invalid regex for claim %q: %w", r.Claim, err)
		}
		m.regex = re
	}
	return m, nil
}

func compileClaimRules(rules []ClaimRule) ([]claimMatcher, error) {
	matchers := make([]claimMatcher, 0, len(rules))
	for i := range rules {
		m, err := rules[i].compile()
		if err != nil {
			return nil, err
		}
		matchers = append(matchers, m)
	}
	return matchers, nil
}

// parseJSONPointer parses an RFC 6901 JSON Pointer into its reference tokens.
func parseJSONPointer(p string) ([]string, error) {
	if p == "" || p[0] != '/' {
		return nil, fmt.Errorf("%w %q: must start with \"/\"", errInvalidJSONPointer, p)
	}
	tokens := strings.Split(p[1:], "/")
	if len(tokens) > maxClaimDepth {
		return nil, fmt.Errorf("%w %q: more than %d levels", errJSONPointerTooDeep, p, maxClaimDepth)
	}
	for i, t := range tokens {
		// "~" must be followed by "0" or "1".
		for j := 0; j < len(t); j++ {
			if t[j] == '~' && (j+1 >= len(t) || (t[j+1] != '0' && t[j+1] != '1')) {
				return nil, fmt.Errorf("%w %q: invalid escape sequence", errInvalidJSONPointer, p)
			}
		}
		tokens[i] = strings.ReplaceAll(strings.ReplaceAll(t, "~1", "/"), "~0", "~")
	}
	return tokens, nil
}

func (m *claimMatcher) lookup(claims map[string]any) (any, bool) {
	if m.path == nil {
		v, ok := claims[m.claim]
		return v, ok
	}
	var cur any = claims
	for _, tok := range m.path {
		switch node := cur.(type) {
		case map[string]any:
			next, ok := node[tok]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			idx, err := strconv.Atoi(tok)
			if err != nil || idx < 0 || idx >= len(node) || strconv.Itoa(idx) != tok {
				return nil, false
			}
			cur = node[idx]
		default:
			return nil, false
		}
	}
	return cur, true
}

func (m *claimMatcher) matchString(s string) bool {
	if _, ok := m.exact[s]; ok {
		return true
	}
	return m.regex != nil && m.regex.MatchString(s)
}

// matchValue reports whether a claim value is allowed. Only scalars are
// compared; for arrays, any scalar element matching is enough. Objects and
// nested arrays never match.
func (m *claimMatcher) matchValue(v any) bool {
	if arr, ok := v.([]any); ok {
		for _, el := range arr {
			if s, ok := scalarToString(el); ok && m.matchString(s) {
				return true
			}
		}
		return false
	}
	s, ok := scalarToString(v)
	return ok && m.matchString(s)
}

func scalarToString(v any) (string, bool) {
	switch t := v.(type) {
	case string:
		return t, true
	case bool:
		return strconv.FormatBool(t), true
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case int:
		return strconv.Itoa(t), true
	case int64:
		return strconv.FormatInt(t, 10), true
	default:
		return "", false
	}
}

// checkRequiredClaims returns nil when every matcher accepts the claims. The
// returned error names the failing claim but never includes its value.
func checkRequiredClaims(claims map[string]any, matchers []claimMatcher) error {
	for i := range matchers {
		m := &matchers[i]
		v, ok := m.lookup(claims)
		if !ok {
			return fmt.Errorf("%w: %q", errRequiredClaimMissing, m.claim)
		}
		if !m.matchValue(v) {
			return fmt.Errorf("%w: %q", errClaimValueNotMatched, m.claim)
		}
	}
	return nil
}

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package redactionprocessor

import (
	"crypto/sha3"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/pmetric"
)

func redactionTestBytes(raw []byte) pcommon.Value {
	v := pcommon.NewValueBytes()
	v.Bytes().FromRaw(raw)
	return v
}

func assertRedactionValue(t *testing.T, want, got pcommon.Value) {
	t.Helper()
	assert.Equal(t, want.Type(), got.Type())
	assert.Equal(t, want.AsRaw(), got.AsRaw())
}

func TestRedactUTF8BytesAttributes(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("redact_all_types=%t", enabled), func(t *testing.T) {
			inputs := map[string]pcommon.Value{
				"matched":       redactionTestBytes([]byte("prefix secret suffix")),
				"unicode":       redactionTestBytes([]byte("caf\xc3\xa9 secret")),
				"unmatched":     redactionTestBytes([]byte("ordinary")),
				"empty":         redactionTestBytes(nil),
				"binary":        redactionTestBytes([]byte{0xff}),
				"mixed_binary":  redactionTestBytes([]byte("secret\xff")),
				"base64_only":   redactionTestBytes([]byte("test")),
				"force_allow":   redactionTestBytes([]byte("allow secret")),
				"force_valid":   redactionTestBytes([]byte("ordinary")),
				"force_binary":  redactionTestBytes([]byte{0xff}),
				"ignored":       redactionTestBytes([]byte("secret")),
				"ignored_other": redactionTestBytes([]byte("secret")),
				"removed":       redactionTestBytes([]byte("secret")),
				"string":        pcommon.NewValueStr("secret"),
				"integer":       pcommon.NewValueInt(12345),
			}
			cfg := testConfig{
				config: &Config{
					AllowedKeys:        []string{"matched", "unicode", "unmatched", "empty", "binary", "mixed_binary", "base64_only", "force_allow", "force_valid", "force_binary", "string", "integer"},
					IgnoredKeys:        []string{"ignored"},
					IgnoredKeyPatterns: []string{"^ignored_"},
					BlockedValues:      []string{"secret", "^dGVzdA==$", "^/w==$", "^12345$"},
					AllowedValues:      []string{"^allow secret$"},
					BlockedKeyPatterns: []string{"^force_"},
					RedactAllTypes:     enabled,
					Summary:            debug,
				},
				allowed: inputs,
			}
			traces := runTest(t, cfg).ResourceSpans().At(0)
			logs := runLogsTest(t, cfg).ResourceLogs().At(0)
			metrics := runMetricsTest(t, cfg, pmetric.MetricTypeGauge).ResourceMetrics().At(0)
			attrs := []pcommon.Map{
				traces.Resource().Attributes(),
				traces.ScopeSpans().At(0).Scope().Attributes(),
				traces.ScopeSpans().At(0).Spans().At(0).Attributes(),
				logs.Resource().Attributes(),
				logs.ScopeLogs().At(0).Scope().Attributes(),
				logs.ScopeLogs().At(0).LogRecords().At(0).Attributes(),
				metrics.Resource().Attributes(),
				metrics.ScopeMetrics().At(0).Scope().Attributes(),
				metrics.ScopeMetrics().At(0).Metrics().At(0).Gauge().DataPoints().At(0).Attributes(),
			}
			masked := map[string]string{"force_valid": "****", "force_binary": "****", "string": "****"}
			if enabled {
				masked["matched"] = "prefix **** suffix"
				masked["unicode"] = "caf\xc3\xa9 ****"
				masked["integer"] = "****"
			} else {
				masked["force_allow"] = "****"
			}
			for _, attr := range attrs {
				for k, input := range inputs {
					v, ok := attr.Get(k)
					if k == "removed" {
						assert.False(t, ok, k)
						continue
					}
					require.True(t, ok, k)
					if want, mask := masked[k]; mask {
						assertRedactionValue(t, pcommon.NewValueStr(want), v)
					} else {
						assertRedactionValue(t, input, v)
					}
				}
				count, ok := attr.Get(redactionMaskedCount)
				require.True(t, ok)
				assert.Equal(t, int64(len(masked)), count.Int())
				count, ok = attr.Get(redactionAllowedCount)
				assert.Equal(t, enabled, ok)
				if enabled {
					assert.Equal(t, int64(1), count.Int())
				}
			}
		})
	}
}

func TestRedactUTF8BytesBlockedKeyHash(t *testing.T) {
	for _, tc := range []struct {
		name   string
		raw    []byte
		base64 string
	}{
		{name: "valid", raw: []byte("secret"), base64: "c2VjcmV0"},
		{name: "invalid", raw: []byte{0xff}, base64: "/w=="},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig{
				config: &Config{
					AllowAllKeys:       true,
					RedactAllTypes:     true,
					HashFunction:       SHA3,
					AllowedValues:      []string{"^$"},
					BlockedKeyPatterns: []string{"^forced$"},
				},
				allowed: map[string]pcommon.Value{"forced": redactionTestBytes(tc.raw)},
			}
			out := runTest(t, cfg).ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
			value, found := out.Get("forced")
			require.True(t, found)
			// Whole-key hashing retains its original string representation, including for invalid bytes.
			assertRedactionValue(t, pcommon.NewValueStr(fmt.Sprintf("%x", sha3.Sum256([]byte(tc.base64)))), value)
		})
	}
}

func TestRedactUTF8BytesScalarLogBody(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("redact_all_types=%t", enabled), func(t *testing.T) {
			for _, tc := range []struct {
				name      string
				input     []byte
				maskedOn  bool
				maskOn    string
				maskedOff bool
				maskOff   string
				allowedOn bool
			}{
				{name: "matched", input: []byte("caf\xc3\xa9 secret"), maskedOn: true, maskOn: "caf\xc3\xa9 ****"},
				{name: "unmatched", input: []byte("ordinary")},
				{name: "empty", input: nil},
				{name: "invalid", input: []byte{0xff}, maskedOff: true, maskOff: "****"},
				{name: "mixed_invalid", input: []byte("secret\xff")},
				{name: "base64_only", input: []byte("test"), maskedOff: true, maskOff: "****"},
				{name: "allowed", input: []byte("allow secret"), allowedOn: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					body := redactionTestBytes(tc.input)
					cfg := testConfig{
						config: &Config{
							AllowAllKeys:   true,
							RedactAllTypes: enabled,
							BlockedValues:  []string{"secret", "^dGVzdA==$", "^/w==$"},
							AllowedValues:  []string{"^allow secret$"},
							Summary:        debug,
						},
						logBody: &body,
					}
					log := runLogsTest(t, cfg).ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
					masked := enabled && tc.maskedOn || !enabled && tc.maskedOff
					want := body
					if masked {
						if enabled {
							want = pcommon.NewValueStr(tc.maskOn)
						} else {
							want = pcommon.NewValueStr(tc.maskOff)
						}
					}
					assertRedactionValue(t, want, log.Body())
					count, ok := log.Attributes().Get(redactionBodyMaskedCount)
					assert.Equal(t, masked, ok)
					if masked {
						assert.Equal(t, int64(1), count.Int())
					}
					count, ok = log.Attributes().Get(redactionBodyAllowedCount)
					assert.Equal(t, enabled && tc.allowedOn, ok)
					if ok {
						assert.Equal(t, int64(1), count.Int())
					}
				})
			}
		})
	}
}

func TestRedactUTF8BytesNestedLogBody(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("redact_all_types=%t", enabled), func(t *testing.T) {
			body := pcommon.NewValueMap()
			nested := body.Map().PutEmptyMap("nested")
			redactionTestBytes([]byte("secret")).CopyTo(nested.PutEmpty("matched"))
			redactionTestBytes([]byte{0xff}).CopyTo(nested.PutEmpty("invalid"))
			redactionTestBytes([]byte{0xff}).CopyTo(nested.PutEmpty("force_binary"))
			redactionTestBytes([]byte("secret")).CopyTo(nested.PutEmpty("ignored"))
			redactionTestBytes([]byte("secret")).CopyTo(nested.PutEmpty("removed"))
			slice := nested.PutEmptySlice("slice")
			redactionTestBytes([]byte("secret")).CopyTo(slice.AppendEmpty())
			redactionTestBytes([]byte("ordinary")).CopyTo(slice.AppendEmpty())
			redactionTestBytes([]byte{0xff}).CopyTo(slice.AppendEmpty())
			cfg := testConfig{
				config: &Config{
					AllowedKeys:        []string{"nested", "matched", "invalid", "force_binary", "ignored", "slice"},
					IgnoredKeys:        []string{"ignored"},
					BlockedKeyPatterns: []string{"^force_"},
					RedactAllTypes:     enabled,
					BlockedValues:      []string{"secret", "^/w==$"},
					Summary:            debug,
				},
				logBody: &body,
			}
			log := runLogsTest(t, cfg).ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
			out, found := log.Body().Map().Get("nested")
			require.True(t, found)
			m := out.Map()
			matched, found := m.Get("matched")
			require.True(t, found)
			invalid, found := m.Get("invalid")
			require.True(t, found)
			outSlice, found := m.Get("slice")
			require.True(t, found)
			if enabled {
				assertRedactionValue(t, pcommon.NewValueStr("****"), matched)
				assertRedactionValue(t, pcommon.NewValueStr("****"), outSlice.Slice().At(0))
				assertRedactionValue(t, redactionTestBytes([]byte{0xff}), invalid)
				assertRedactionValue(t, redactionTestBytes([]byte{0xff}), outSlice.Slice().At(2))
			} else {
				assertRedactionValue(t, redactionTestBytes([]byte("secret")), matched)
				assertRedactionValue(t, redactionTestBytes([]byte("secret")), outSlice.Slice().At(0))
				assertRedactionValue(t, pcommon.NewValueStr("****"), invalid)
				assertRedactionValue(t, pcommon.NewValueStr("****"), outSlice.Slice().At(2))
			}
			assertRedactionValue(t, redactionTestBytes([]byte("ordinary")), outSlice.Slice().At(1))
			forced, found := m.Get("force_binary")
			require.True(t, found)
			assertRedactionValue(t, pcommon.NewValueStr("****"), forced)
			ignored, found := m.Get("ignored")
			require.True(t, found)
			assertRedactionValue(t, redactionTestBytes([]byte("secret")), ignored)
			_, found = m.Get("removed")
			assert.False(t, found)
			count, found := log.Attributes().Get(redactionBodyMaskedCount)
			require.True(t, found)
			assert.Equal(t, int64(3), count.Int())
		})
	}
}

func TestRedactUTF8BytesEmptyPattern(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("redact_all_types=%t", enabled), func(t *testing.T) {
			cfg := testConfig{
				config: &Config{
					AllowAllKeys:   true,
					RedactAllTypes: enabled,
					BlockedValues:  []string{"^$"},
				},
				allowed: map[string]pcommon.Value{
					"empty":   redactionTestBytes(nil),
					"invalid": redactionTestBytes([]byte{0xff}),
				},
			}
			attrs := runTest(t, cfg).ResourceSpans().At(0).ScopeSpans().At(0).Spans().At(0).Attributes()
			empty, found := attrs.Get("empty")
			require.True(t, found)
			assertRedactionValue(t, pcommon.NewValueStr("****"), empty)
			invalid, found := attrs.Get("invalid")
			require.True(t, found)
			if enabled {
				assertRedactionValue(t, redactionTestBytes([]byte{0xff}), invalid)
			} else {
				// With the option off, non-string attributes still use their original Str() representation.
				assertRedactionValue(t, pcommon.NewValueStr("****"), invalid)
			}
		})
	}
}

func TestRedactUTF8BytesInvalidBodyClearsAllowedSummary(t *testing.T) {
	body := redactionTestBytes([]byte{0xff})
	cfg := testConfig{
		config: &Config{
			AllowAllKeys:   true,
			RedactAllTypes: true,
			AllowedValues:  []string{"^$", "^/w==$"},
			Summary:        debug,
		},
		allowed: map[string]pcommon.Value{
			redactionBodyAllowedKeys:  pcommon.NewValueStr("body"),
			redactionBodyAllowedCount: pcommon.NewValueInt(1),
		},
		logBody: &body,
	}
	log := runLogsTest(t, cfg).ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0)
	assertRedactionValue(t, body, log.Body())
	_, found := log.Attributes().Get(redactionBodyAllowedKeys)
	assert.False(t, found)
	_, found = log.Attributes().Get(redactionBodyAllowedCount)
	assert.False(t, found)
}

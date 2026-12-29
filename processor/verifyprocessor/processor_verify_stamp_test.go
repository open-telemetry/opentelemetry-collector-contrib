// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package verifyprocessor

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
)

// requireStampedStatus asserts the stamped level carries exactly one
// audit.verification.status entry and that the last-wins form exporters
// marshal (pcommon.Map.AsRaw) agrees with the first-entry reader (Get).
func requireStampedStatus(t *testing.T, attrs pcommon.Map, status string) {
	t.Helper()
	requireStatus(t, attrs, status)
	count := 0
	attrs.Range(func(k string, _ pcommon.Value) bool {
		if k == attrVerificationStatus {
			count++
		}
		return true
	})
	assert.Equal(t, 1, count, "expected exactly one %s entry", attrVerificationStatus)
	raw, ok := attrs.AsRaw()[attrVerificationStatus]
	require.True(t, ok, "expected %s in AsRaw form", attrVerificationStatus)
	assert.Equal(t, status, raw, "AsRaw (last-wins) form must agree with the stamped verdict")
}

func dupStatusJSON(values ...string) string {
	out := ""
	for i, v := range values {
		if i > 0 {
			out += ","
		}
		out += `{"key":"` + attrVerificationStatus + `","value":{"stringValue":"` + v + `"}}`
	}
	return out
}

func unmarshalLogsJSON(t *testing.T, json string) plog.Logs {
	t.Helper()
	ld, err := (&plog.JSONUnmarshaler{}).UnmarshalLogs([]byte(json))
	require.NoError(t, err)
	return ld
}

// A sender can pre-seed the level the verdict is stamped on with duplicate
// audit.verification.status entries. Resource and scope attributes are never
// serialized, so the duplicate-key rejection that protects log records never
// sees them; unless stamping clears the level first, PutStr updates only the
// first entry and the stale duplicate wins in last-wins exporters.
func TestStampOverwritesPreseededDuplicateVerificationAttrs(t *testing.T) {
	hmacKey := []byte("dup-stamp-key")
	newProc := func(t *testing.T) *verifyProcessor {
		t.Helper()
		return newVerifyProc(t, &Config{FailureMode: failureModeMark, VerificationProfile: "default"}, &staticProvider{hmacKey: hmacKey})
	}
	signOK := func(t *testing.T, p *verifyProcessor, lr plog.LogRecord) {
		t.Helper()
		payload, err := p.serializeLogRecord(lr)
		require.NoError(t, err)
		lr.Attributes().PutStr(attrIntegrityValue, hmacSign(t, hmacKey, payload))
	}
	algoAttr := `{"key":"` + attrIntegrityAlgorithm + `","value":{"stringValue":"` + algorithmHMACSHA256 + `"}}`
	badRecord := `{"body":{"stringValue":"bad"},"attributes":[{"key":"` + attrIntegrityValue + `","value":{"stringValue":"YmFk"}}]}`

	t.Run("resource level, all records fail", func(t *testing.T) {
		p := newProc(t)
		ld := unmarshalLogsJSON(t, `{"resourceLogs":[{"resource":{"attributes":[`+algoAttr+`,`+dupStatusJSON(statusVerified, statusVerified)+`]},"scopeLogs":[{"logRecords":[`+badRecord+`]}]}]}`)
		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		requireStampedStatus(t, ld.ResourceLogs().At(0).Resource().Attributes(), statusFailed)
	})

	t.Run("resource level, all records verify", func(t *testing.T) {
		p := newProc(t)
		ld := unmarshalLogsJSON(t, `{"resourceLogs":[{"resource":{"attributes":[`+algoAttr+`,`+dupStatusJSON(statusFailed, statusFailed)+`]},"scopeLogs":[{"logRecords":[{"body":{"stringValue":"ok"}}]}]}]}`)
		signOK(t, p, ld.ResourceLogs().At(0).ScopeLogs().At(0).LogRecords().At(0))
		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		requireStampedStatus(t, ld.ResourceLogs().At(0).Resource().Attributes(), statusVerified)
	})

	t.Run("scope level, resource mixed", func(t *testing.T) {
		p := newProc(t)
		ld := unmarshalLogsJSON(t, `{"resourceLogs":[{"resource":{"attributes":[`+algoAttr+`]},"scopeLogs":[`+
			`{"scope":{"attributes":[`+dupStatusJSON(statusFailed, statusFailed)+`]},"logRecords":[{"body":{"stringValue":"ok"}}]},`+
			`{"scope":{"attributes":[`+dupStatusJSON(statusVerified, statusVerified)+`]},"logRecords":[`+badRecord+`]}]}]}`)
		rl := ld.ResourceLogs().At(0)
		signOK(t, p, rl.ScopeLogs().At(0).LogRecords().At(0))
		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		requireNoStatus(t, rl.Resource().Attributes())
		requireStampedStatus(t, rl.ScopeLogs().At(0).Scope().Attributes(), statusVerified)
		requireStampedStatus(t, rl.ScopeLogs().At(1).Scope().Attributes(), statusFailed)
	})

	t.Run("record level, scope mixed", func(t *testing.T) {
		p := newProc(t)
		badDup := `{"body":{"stringValue":"bad"},"attributes":[` + dupStatusJSON(statusVerified, statusVerified) + `,{"key":"` + attrIntegrityValue + `","value":{"stringValue":"YmFk"}}]}`
		ld := unmarshalLogsJSON(t, `{"resourceLogs":[{"resource":{"attributes":[`+algoAttr+`]},"scopeLogs":[{"logRecords":[{"body":{"stringValue":"ok"}},`+badDup+`]}]}]}`)
		rl := ld.ResourceLogs().At(0)
		records := rl.ScopeLogs().At(0).LogRecords()
		signOK(t, p, records.At(0))
		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		requireNoStatus(t, rl.Resource().Attributes())
		requireNoStatus(t, rl.ScopeLogs().At(0).Scope().Attributes())
		requireStampedStatus(t, records.At(0).Attributes(), statusVerified)
		requireStampedStatus(t, records.At(1).Attributes(), statusFailed)
	})

	t.Run("record level, verified record preseeded", func(t *testing.T) {
		p := newProc(t)
		okDup := `{"body":{"stringValue":"ok"},"attributes":[` + dupStatusJSON(statusFailed, statusFailed) + `]}`
		ld := unmarshalLogsJSON(t, `{"resourceLogs":[{"resource":{"attributes":[`+algoAttr+`]},"scopeLogs":[{"logRecords":[`+okDup+`,`+badRecord+`]}]}]}`)
		rl := ld.ResourceLogs().At(0)
		records := rl.ScopeLogs().At(0).LogRecords()
		signOK(t, p, records.At(0))
		require.NoError(t, p.ConsumeLogs(t.Context(), ld))
		requireStampedStatus(t, records.At(0).Attributes(), statusVerified)
		requireStampedStatus(t, records.At(1).Attributes(), statusFailed)
	})
}

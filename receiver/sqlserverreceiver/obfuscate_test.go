// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package sqlserverreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/sqlserverreceiver"

import (
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestObfuscateSQL(t *testing.T) {
	expected, err := os.ReadFile(filepath.Join("testdata", "expectedSQL.sql"))
	assert.NoError(t, err)
	expectedSQL := strings.TrimSpace(string(expected))

	input, err := os.ReadFile(filepath.Join("testdata", "inputSQL.sql"))
	assert.NoError(t, err)

	result, err := newObfuscator(zap.NewNop()).obfuscateSQLString(string(input))
	assert.NoError(t, err)
	assert.Equal(t, expectedSQL, result)
}

func TestObfuscateInvalidSQL(t *testing.T) {
	obf := newObfuscator(zap.NewNop())

	// The go-sqllexer engine (ObfuscateAndNormalize) is tolerant of malformed
	// SQL: instead of failing, it obfuscates what it can. An unclosed bracket
	// identifier no longer produces an error (it did with the legacy tokenizer),
	// so the statement is passed through rather than dropped.
	sql := "SELECT cpu_time AS [CPU Usage (time)"
	result, err := obf.obfuscateSQLString(sql)
	assert.NoError(t, err)
	assert.Equal(t, "SELECT cpu_time AS [CPU Usage (time)", result)

	// Aliases are stripped during normalization.
	sql = "SELECT cpu_time AS [CPU Usage Time]"
	expected := "SELECT cpu_time"
	result, err = obf.obfuscateSQLString(sql)
	assert.NoError(t, err)
	assert.Equal(t, expected, result)
}

func TestObfuscateCommentOnlyStatement(t *testing.T) {
	obf := newObfuscator(zap.NewNop())

	// Comment-only statements (e.g. Blue Prism banners captured in
	// sys.dm_exec_sql_text) have no obfuscatable content. The legacy tokenizer
	// returned a "result is empty" error for these, which the scraper logged at
	// error level every scrape interval. The ObfuscateAndNormalize engine
	// returns an empty string with no error, which is the correct benign outcome.
	for _, sql := range []string{
		"--*INSERT-----------",
		"--*SELECT-----------",
		"--*UPDATE-----------",
		"/* banner only */",
		"-- a line comment",
	} {
		result, err := obf.obfuscateSQLString(sql)
		assert.NoError(t, err, "comment-only statement should not error: %q", sql)
		assert.Empty(t, result, "comment-only statement should obfuscate to empty: %q", sql)
	}
}

func TestObfuscateQueryPlan(t *testing.T) {
	expected, err := os.ReadFile(filepath.Join("testdata", "expectedQueryPlan.xml"))
	assert.NoError(t, err)
	expectedQueryPlan := strings.TrimSpace(string(expected))

	input, err := os.ReadFile(filepath.Join("testdata", "inputQueryPlan.xml"))
	assert.NoError(t, err)

	result, err := newObfuscator(zap.NewNop()).obfuscateXMLPlan(string(input))
	assert.NoError(t, err)
	assert.Equal(t, expectedQueryPlan, result)
}

func TestInvalidQueryPlans(t *testing.T) {
	obf := newObfuscator(zap.NewNop())

	plan := `<ShowPlanXml</ShowPlanXML>`
	result, err := obf.obfuscateXMLPlan(plan)
	assert.Empty(t, result)
	assert.Error(t, err)

	plan = `<ShowPlanXML></ShowPlanXML`
	result, err = obf.obfuscateXMLPlan(plan)
	assert.Empty(t, result)
	assert.Error(t, err)

	plan = `<ShowPlanXML></ShowPlan>`
	result, err = obf.obfuscateXMLPlan(plan)
	assert.Empty(t, result)
	assert.Error(t, err)

	// A StatementText that the legacy tokenizer could not obfuscate (and would be
	// redacted to "?" by the #50070 fallback) is now obfuscated successfully by
	// the go-sqllexer engine, so the plan retains the useful normalized statement
	// with its literals redacted rather than losing the attribute entirely.
	plan = `<ShowPlanXML StatementText="[msdb].[dbo].[sysjobhistory].[run_duration] as [sjh].[run_duration]/(10000)*(3600)+[msdb].[dbo].[sysjobhistory].[run_duration] as [sjh].[run_duration]%(10000)/(100)*(60)+[msdb].[dbo].[sysjobhistory].[run_duration] as [sjh].[run_duration]%(100)"></ShowPlanXML>`
	result, err = obf.obfuscateXMLPlan(plan)
	assert.NoError(t, err)
	assert.Equal(t, `<ShowPlanXML StatementText="msdb.dbo.sysjobhistory.run_duration / ( ? ) * ( ? ) + msdb.dbo.sysjobhistory.run_duration % ( ? ) / ( ? ) * ( ? ) + msdb.dbo.sysjobhistory.run_duration % ( ? )"></ShowPlanXML>`, result)
}

func TestValidQueryPlans(t *testing.T) {
	obf := newObfuscator(zap.NewNop())

	plan := `<ShowPlanXML value="abc"></ShowPlanXML>`
	_, err := obf.obfuscateXMLPlan(plan)
	assert.NoError(t, err)

	plan = `<ShowPlanXML StatementText=""></ShowPlanXML>`
	_, err = obf.obfuscateXMLPlan(plan)
	assert.NoError(t, err)

	plan = `<ShowPlanXML StatementText="SELECT * FROM table"><!-- comment --></ShowPlanXML>`
	_, err = obf.obfuscateXMLPlan(plan)
	assert.NoError(t, err)
}

func TestSanitizeSQL(t *testing.T) {
	obf := newObfuscator(zap.NewNop())

	tests := []struct {
		name     string
		sql      string
		expected string
	}{
		{
			name:     "no zero width characters",
			sql:      "SELECT * FROM table",
			expected: "SELECT * FROM table",
		},
		{
			name:     "zero width space",
			sql:      "SELECT \u200b* FROM table",
			expected: "SELECT * FROM table",
		},
		{
			name:     "zero width non-joiner",
			sql:      "SELECT \u200c* FROM table",
			expected: "SELECT * FROM table",
		},
		{
			name:     "zero width joiner",
			sql:      "SELECT \u200d* FROM table",
			expected: "SELECT * FROM table",
		},
		{
			name:     "byte order mark",
			sql:      "\ufeffSELECT * FROM table",
			expected: "SELECT * FROM table",
		},
		{
			name:     "word joiner",
			sql:      "SELECT \u2060* FROM table",
			expected: "SELECT * FROM table",
		},
		{
			name:     "right to left override",
			sql:      "SELECT \u202e* FROM table",
			expected: "SELECT * FROM table",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, sanitizeSQL(tt.sql))
		})
	}

	// A statement containing a zero-width space (as seen in Blue Prism work-queue
	// statements from sys.dm_exec_sql_text) should obfuscate successfully after
	// sanitization instead of failing.
	statement := "SELECT \u200b[WQ_Definition] FROM [BluePrism].[WorkQueue]"
	result, err := obf.obfuscateSQLString(statement)
	assert.NoError(t, err)
	assert.NotEmpty(t, result)
}

func TestObfuscateQueryPlanWithZeroWidthSpace(t *testing.T) {
	obf := newObfuscator(zap.NewNop())

	plan := "<ShowPlanXML StatementText=\"SELECT \u200b* FROM table\"></ShowPlanXML>"
	result, err := obf.obfuscateXMLPlan(plan)
	assert.NoError(t, err)
	assert.Equal(t, `<ShowPlanXML StatementText="SELECT * FROM table"></ShowPlanXML>`, result)
}

func TestObfuscateSQLServerBackslashLiteral(t *testing.T) {
	obf := newObfuscator(zap.NewNop())

	result, err := obf.obfuscateSQLString(
		`SELECT REPLACE(@@SERVERNAME, '\', ':'), HOST_NAME(), 42`,
	)

	require.NoError(t, err)
	assert.Equal(
		t,
		"SELECT REPLACE ( @@SERVERNAME, ?, ? ), HOST_NAME ( ), ?",
		result,
	)
}

func TestObfuscateQueryPlanKeepsNamespaceDeclarations(t *testing.T) {
	const showplan = "http://schemas.microsoft.com/sqlserver/2004/07/showplan"

	tests := []struct {
		name     string
		plan     string
		expected string
	}{
		{
			name:     "default namespace is declared once on the root and inherited below it",
			plan:     `<ShowPlanXML xmlns="` + showplan + `" Version="1.564"><BatchSequence><Batch></Batch></BatchSequence></ShowPlanXML>`,
			expected: `<ShowPlanXML xmlns="` + showplan + `" Version="1.564"><BatchSequence><Batch></Batch></BatchSequence></ShowPlanXML>`,
		},
		{
			name:     "a namespace declared below the root stays on the element that declares it",
			plan:     `<ShowPlanXML xmlns="` + showplan + `"><InternalInfo xmlns="` + showplan + `/internalinfo"><Field FieldName="wszWarning"></Field></InternalInfo><Batch></Batch></ShowPlanXML>`,
			expected: `<ShowPlanXML xmlns="` + showplan + `"><InternalInfo xmlns="` + showplan + `/internalinfo"><Field FieldName="wszWarning"></Field></InternalInfo><Batch></Batch></ShowPlanXML>`,
		},
		{
			name:     "an element that resets the default namespace stays outside of it",
			plan:     `<ShowPlanXML xmlns="` + showplan + `"><NoNamespaceChild xmlns=""><Inner Attr="v"></Inner></NoNamespaceChild><Batch></Batch></ShowPlanXML>`,
			expected: `<ShowPlanXML xmlns="` + showplan + `"><NoNamespaceChild xmlns=""><Inner Attr="v"></Inner></NoNamespaceChild><Batch></Batch></ShowPlanXML>`,
		},
		{
			name:     "a plan without a namespace gets none",
			plan:     `<ShowPlanXML><Batch></Batch></ShowPlanXML>`,
			expected: `<ShowPlanXML><Batch></Batch></ShowPlanXML>`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := newObfuscator(zap.NewNop()).obfuscateXMLPlan(tt.plan)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
			assert.Equal(t, elementNames(t, tt.plan), elementNames(t, result), "elements must stay in their namespaces")
			assertNoRepeatedDefaultNamespace(t, result)
		})
	}
}

func TestObfuscateQueryPlanKeepsPrefixedElementsInTheirNamespace(t *testing.T) {
	plan := `<ShowPlanXML xmlns="urn:default" xmlns:ext="urn:ext"><ext:Hint><Inner></Inner></ext:Hint></ShowPlanXML>`

	result, err := newObfuscator(zap.NewNop()).obfuscateXMLPlan(plan)

	require.NoError(t, err)
	assert.Equal(t, elementNames(t, plan), elementNames(t, result))
	assertNoRepeatedDefaultNamespace(t, result)
}

func TestObfuscateQueryPlanWithPrefixedElementDeclaringDefaultNamespace(t *testing.T) {
	plan := `<ShowPlanXML xmlns="urn:default" xmlns:ext="urn:ext"><ext:Hint xmlns="urn:inner"><Inner></Inner></ext:Hint><Batch></Batch></ShowPlanXML>`

	result, err := newObfuscator(zap.NewNop()).obfuscateXMLPlan(plan)

	require.NoError(t, err)
	assert.Equal(t, elementNames(t, plan), elementNames(t, result))
	assertNoRepeatedDefaultNamespace(t, result)
}

func TestObfuscateQueryPlanKeepsElementsWithoutNamespaceBelowPrefixedElement(t *testing.T) {
	plan := `<ShowPlanXML xmlns:ext="urn:ext"><ext:Hint><Inner></Inner></ext:Hint><Batch></Batch></ShowPlanXML>`

	result, err := newObfuscator(zap.NewNop()).obfuscateXMLPlan(plan)

	require.NoError(t, err)
	assert.Equal(t, elementNames(t, plan), elementNames(t, result))
	assertNoRepeatedDefaultNamespace(t, result)
}

// assertNoRepeatedDefaultNamespace fails when a tag declares the default namespace more than once,
// which is not well-formed XML but is accepted by encoding/xml.
func assertNoRepeatedDefaultNamespace(t *testing.T, document string) {
	t.Helper()
	for tag := range strings.SplitSeq(document, "<") {
		assert.LessOrEqual(t, strings.Count(tag, ` xmlns="`), 1, "tag <%s", tag)
	}
}

// elementNames returns the namespace-resolved name of every element, in document order.
func elementNames(t *testing.T, document string) []xml.Name {
	t.Helper()
	var names []xml.Name
	decoder := xml.NewDecoder(strings.NewReader(document))
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return names
		}
		require.NoError(t, err)
		if start, ok := token.(xml.StartElement); ok {
			names = append(names, start.Name)
		}
	}
}

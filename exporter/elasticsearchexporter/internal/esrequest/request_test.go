// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package esrequest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/elastic/go-docappender/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
)

// testDoc is a document to add to a request under test.
type testDoc struct {
	mode uint8
	item docappender.BulkIndexerItem
	body string
}

// newDoc returns a document with the given body, in an index that requires a
// data stream.
func newDoc(mode uint8, body string) testDoc {
	return testDoc{
		mode: mode,
		item: docappender.BulkIndexerItem{Index: "logs-generic-default", RequireDataStream: true},
		body: body,
	}
}

func newRequest(tb testing.TB, docs ...testDoc) *Request {
	tb.Helper()

	var b Builder
	for i := range docs {
		item := docs[i].item
		item.Body = strings.NewReader(docs[i].body)
		require.NoError(tb, b.Add(docs[i].mode, item))
	}
	return b.Build()
}

// numberedDocs returns n documents with bodies of the given sizes, repeated
// as needed. The body of document i is `{"n":i,"pad":"..."}`.
func numberedDocs(n int, bodySizes ...int) []testDoc {
	docs := make([]testDoc, 0, n)
	for i := range n {
		prefix := `{"n":` + strconv.Itoa(i) + `,"pad":"`
		pad := max(0, bodySizes[i%len(bodySizes)]-len(prefix)-len(`"}`))
		docs = append(docs, newDoc(0, prefix+strings.Repeat("x", pad)+`"}`))
	}
	return docs
}

// docNumbers returns the numbers of the documents created by numberedDocs
// that are held in the request, in order.
func docNumbers(t *testing.T, req xexporterhelper.Request) []int {
	t.Helper()

	lines := strings.Split(strings.TrimSuffix(string(req.(*Request).ndjson), "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	require.Zero(t, len(lines)%2, "a bulk request body must have an even number of lines")

	numbers := make([]int, 0, len(lines)/2)
	for i := 0; i < len(lines); i += 2 {
		require.True(t, strings.HasPrefix(lines[i], `{"create":`), "not an action line: %s", lines[i])
		number, _, found := strings.Cut(strings.TrimPrefix(lines[i+1], `{"n":`), ",")
		require.True(t, found, "not a numbered document: %s", lines[i+1])
		n, err := strconv.Atoi(number)
		require.NoError(t, err)
		numbers = append(numbers, n)
	}
	return numbers
}

// assertConsistent asserts that the size and the number of items reported by
// the request match its content.
func assertConsistent(t *testing.T, req xexporterhelper.Request) {
	t.Helper()

	r := req.(*Request)
	var size int
	for _, e := range r.entries {
		size += e.size
	}
	assert.Equal(t, len(r.ndjson), size, "entries do not cover the request body")
	assert.Equal(t, len(r.ndjson), r.BytesSize())
	assert.Len(t, docNumbers(t, r), r.ItemsCount())
}

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) Perform(req *http.Request) (*http.Response, error) {
	return f(req)
}

// flushedBody creates a docappender.BulkIndexer, lets add fill it, and
// returns the body of the bulk request that it sends when flushed.
func flushedBody(t *testing.T, add func(*docappender.BulkIndexer)) string {
	t.Helper()

	var body []byte
	bi, err := docappender.NewBulkIndexer(docappender.BulkIndexerConfig{
		Client: transportFunc(func(req *http.Request) (*http.Response, error) {
			var err error
			body, err = io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			// Respond with a successful result for every document.
			items := strings.Repeat(`{"create":{"status":201}},`, bytes.Count(body, []byte("\n"))/2)
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"errors":false,"items":[` + strings.TrimSuffix(items, ",") + `]}`)),
			}, nil
		}),
	})
	require.NoError(t, err)
	add(bi)
	_, err = bi.Flush(t.Context())
	require.NoError(t, err)
	return string(body)
}

func TestBuilder(t *testing.T) {
	docs := []testDoc{
		{item: docappender.BulkIndexerItem{Index: "logs-generic-default"}, body: `{"message":"a"}`},
		{item: docappender.BulkIndexerItem{Index: "logs-generic.otel-default", RequireDataStream: true}, body: `{"body":{"text":"b"}}`},
		{item: docappender.BulkIndexerItem{Index: "my-index", DocumentID: "id-1"}, body: `{"message":"c"}`},
		{item: docappender.BulkIndexerItem{Index: "my-index", Pipeline: "my-pipeline"}, body: `{"message":"d"}`},
		{item: docappender.BulkIndexerItem{Index: "my-index", DocumentID: "id-2", Pipeline: "my-pipeline", Action: docappender.ActionUpdate}, body: `{"doc":{}}`},
		{item: docappender.BulkIndexerItem{Index: `needs "escaping"`, DocumentID: "ünïcödé"}, body: `{"message":"e"}`},
	}
	req := newRequest(t, docs...)

	assert.Equal(t, len(docs), req.ItemsCount())
	assert.Equal(t, len(req.ndjson), req.BytesSize())

	// The request must hold exactly what a docappender.BulkIndexer would send
	// if the same documents were added to it one by one.
	expected := flushedBody(t, func(bi *docappender.BulkIndexer) {
		for _, doc := range docs {
			item := doc.item
			item.Body = strings.NewReader(doc.body)
			require.NoError(t, bi.Add(item))
		}
	})
	assert.Equal(t, expected, string(req.ndjson))

	// Adding the request to a docappender.BulkIndexer must send the same.
	actual := flushedBody(t, func(bi *docappender.BulkIndexer) {
		for _, buf := range req.Runs() {
			require.NoError(t, bi.AddBuffer(buf))
		}
		assert.Equal(t, len(docs), bi.Items())
		assert.Equal(t, req.BytesSize(), bi.UncompressedLen())
	})
	assert.Equal(t, expected, actual)
}

// TestBuilderActionReuse covers the action lines that are copied from the
// last encoded one instead of being encoded again.
func TestBuilderActionReuse(t *testing.T) {
	plain := docappender.BulkIndexerItem{Index: "logs-generic-default"}
	otherIndex := docappender.BulkIndexerItem{Index: "logs-other-default"}
	requireDataStream := docappender.BulkIndexerItem{Index: "logs-generic-default", RequireDataStream: true}
	withID := docappender.BulkIndexerItem{Index: "logs-generic-default", DocumentID: "id"}
	withPipeline := docappender.BulkIndexerItem{Index: "logs-generic-default", Pipeline: "my-pipeline"}
	update := docappender.BulkIndexerItem{Index: "logs-generic-default", DocumentID: "id", Action: docappender.ActionUpdate}
	explicitCreate := docappender.BulkIndexerItem{Index: "logs-generic-default", Action: docappender.ActionCreate}
	dynamicTemplates := docappender.BulkIndexerItem{
		Index:            "logs-generic-default",
		DynamicTemplates: map[string]string{"field": "template"},
	}
	dynamicTemplateParams := docappender.BulkIndexerItem{
		Index:                 "logs-generic-default",
		DynamicTemplateParams: map[string]map[string]string{"field": {"unit": "ms"}},
	}

	for _, tc := range []struct {
		name  string
		items []docappender.BulkIndexerItem
	}{
		{name: "identical", items: []docappender.BulkIndexerItem{plain, plain, plain}},
		{name: "alternating", items: []docappender.BulkIndexerItem{plain, otherIndex, plain, otherIndex, otherIndex}},
		{name: "require_data_stream", items: []docappender.BulkIndexerItem{plain, requireDataStream, requireDataStream, plain}},
		{name: "document_id", items: []docappender.BulkIndexerItem{plain, withID, withID, plain, plain}},
		{name: "pipeline", items: []docappender.BulkIndexerItem{withPipeline, withPipeline, plain, withPipeline}},
		{name: "action", items: []docappender.BulkIndexerItem{withID, update, update, withID, explicitCreate, plain}},
		{
			// An action line with dynamic templates is never reused, and
			// does not replace the action line that is.
			name: "dynamic_templates",
			items: []docappender.BulkIndexerItem{
				plain, dynamicTemplates, plain, dynamicTemplates, dynamicTemplates,
				dynamicTemplateParams, plain, dynamicTemplateParams, dynamicTemplateParams,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b Builder
			for i, item := range tc.items {
				item.Body = strings.NewReader(fmt.Sprintf(`{"n":%d}`, i))
				require.NoError(t, b.Add(0, item))
			}

			expected := flushedBody(t, func(bi *docappender.BulkIndexer) {
				for i, item := range tc.items {
					item.Body = strings.NewReader(fmt.Sprintf(`{"n":%d}`, i))
					require.NoError(t, bi.Add(item))
				}
			})
			assert.Equal(t, expected, string(b.Build().ndjson))
		})
	}

	t.Run("after_failed_document", func(t *testing.T) {
		const entry = `{"create":{"_index":"logs-generic-default"}}` + "\n" + `{}` + "\n"
		failing := plain
		failing.Body = failingBody{partial: `{"message":`}
		add := func(b *Builder) {
			item := plain
			item.Body = strings.NewReader(`{}`)
			require.NoError(t, b.Add(0, item))
		}

		// The action line of the failed document is the first one, so there
		// is none to reuse once the document is removed.
		var b Builder
		require.Error(t, b.Add(0, failing))
		add(&b)
		add(&b)
		assert.Equal(t, entry+entry, string(b.Build().ndjson))

		// The action line of the failed document was reused, so the one that
		// it was copied from is still there.
		b = Builder{}
		add(&b)
		require.Error(t, b.Add(0, failing))
		add(&b)
		assert.Equal(t, entry+entry, string(b.Build().ndjson))

		// The failed document replaced the action line to reuse, and took it
		// with it when it was removed.
		b = Builder{}
		other := otherIndex
		other.Body = strings.NewReader(`{}`)
		require.NoError(t, b.Add(0, other))
		require.Error(t, b.Add(0, failing))
		add(&b)
		add(&b)
		assert.Equal(t, `{"create":{"_index":"logs-other-default"}}`+"\n"+`{}`+"\n"+entry+entry, string(b.Build().ndjson))
	})
}

// TestBuilderActionReuseEveryItemField asserts that an action line is not
// reused for an item that differs in any of the fields that the action line
// is encoded from.
//
// The fields of docappender.BulkIndexerItem are visited through reflection,
// so that the test also covers the fields that later versions of docappender
// add. If such a field is part of the action line, this test fails until
// Builder.writeAction takes it into account.
func TestBuilderActionReuseEveryItemField(t *testing.T) {
	// nonZero returns a value of the given type that is not its zero value.
	var nonZero func(t *testing.T, typ reflect.Type) reflect.Value
	nonZero = func(t *testing.T, typ reflect.Type) reflect.Value {
		value := reflect.New(typ).Elem()
		switch typ.Kind() {
		case reflect.String:
			value.SetString("changed")
		case reflect.Bool:
			value.SetBool(true)
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			value.SetInt(1)
		case reflect.Map:
			value.Set(reflect.MakeMap(typ))
			value.SetMapIndex(nonZero(t, typ.Key()), nonZero(t, typ.Elem()))
		default:
			require.FailNowf(t, "unsupported field type",
				"this test cannot set a field of type %s: extend it, and check whether Builder.writeAction must take the field into account", typ)
		}
		return value
	}

	base := docappender.BulkIndexerItem{Index: "logs-generic-default", Action: docappender.ActionCreate}
	itemType := reflect.TypeFor[docappender.BulkIndexerItem]()
	for i := range itemType.NumField() {
		field := itemType.Field(i)
		if field.Name == "Body" {
			continue // the document, which is not part of the action line
		}
		t.Run(field.Name, func(t *testing.T) {
			changed := base
			if field.Name == "Action" {
				changed.Action = docappender.ActionIndex // must be a valid action
			} else {
				reflect.ValueOf(&changed).Elem().Field(i).Set(nonZero(t, field.Type))
			}

			var b Builder
			var expected bytes.Buffer
			for n, item := range []docappender.BulkIndexerItem{base, changed, base, changed, changed, base} {
				body := fmt.Sprintf(`{"n":%d}`, n)
				item.Body = strings.NewReader(body)
				require.NoError(t, b.Add(0, item))

				_, err := docappender.WriteItemMeta(&expected, item)
				require.NoError(t, err)
				expected.WriteString(body + "\n")
			}
			assert.Equal(t, expected.String(), string(b.Build().ndjson),
				"an action line was reused for an item that differs in the field %s", field.Name)
		})
	}
}

// TestBuilderGrow asserts that a request holds its documents in the buffer
// that Grow allocated if that fits them well, and that it never holds much
// more memory than it needs.
func TestBuilderGrow(t *testing.T) {
	// The request is large enough for the Go allocator not to round the
	// size of its buffer up by much.
	docs := numberedDocs(200, 500, 1500)
	size := newRequest(t, docs...).BytesSize()

	for _, tc := range []struct {
		name string
		grow int
		// reallocated is whether the buffer that Grow allocated is too
		// small or too large for the request to keep.
		reallocated bool
	}{
		{name: "not_called", grow: 0, reallocated: true},
		{name: "exact", grow: size},
		{name: "slightly_too_large", grow: size + size/8},
		{name: "far_too_large", grow: 4 * size, reallocated: true},
		{name: "too_small", grow: size / 4, reallocated: true},
		{name: "negative", grow: -1, reallocated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b Builder
			b.Grow(tc.grow)
			var grown []byte
			if tc.grow > 0 {
				grown = b.ndjson.AvailableBuffer()[:1]
			}
			for _, doc := range docs {
				item := doc.item
				item.Body = strings.NewReader(doc.body)
				require.NoError(t, b.Add(doc.mode, item))
			}
			req := b.Build()

			assertConsistent(t, req)
			assert.Equal(t, size, req.BytesSize())
			assert.LessOrEqual(t, cap(req.ndjson)-len(req.ndjson), size/maxSpareCapacityRatio,
				"the request holds too much memory that it does not use")
			if tc.grow > 0 {
				assert.Equal(t, tc.reallocated, &grown[0] != &req.ndjson[0],
					"whether the request uses another buffer than the one that Grow allocated")
			}
		})
	}
}

func TestCountLargerThan(t *testing.T) {
	// The size in bytes of a document created by numberedDocs with a body of
	// the given size: the action line, the body, and two newlines.
	entrySize := func(bodySize int) int {
		return len(`{"create":{"_index":"logs-generic-default","require_data_stream":true}}`) + bodySize + 2
	}
	req := newRequest(t, numberedDocs(5, 100, 300, 100, 500, 100)...)

	for _, tc := range []struct {
		name            string
		maxBytes        int
		expectedCount   int
		expectedLargest int
	}{
		{name: "none", maxBytes: entrySize(500), expectedCount: 0, expectedLargest: 0},
		{name: "largest_only", maxBytes: entrySize(500) - 1, expectedCount: 1, expectedLargest: entrySize(500)},
		{name: "two", maxBytes: entrySize(100), expectedCount: 2, expectedLargest: entrySize(500)},
		{name: "all", maxBytes: entrySize(100) - 1, expectedCount: 5, expectedLargest: entrySize(500)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			count, largest := req.CountLargerThan(tc.maxBytes)
			assert.Equal(t, tc.expectedCount, count)
			assert.Equal(t, tc.expectedLargest, largest)
		})
	}

	count, largest := (&Request{}).CountLargerThan(1)
	assert.Zero(t, count)
	assert.Zero(t, largest)
}

func TestBuilderEmpty(t *testing.T) {
	var b Builder
	req := b.Build()
	assert.Zero(t, req.ItemsCount())
	assert.Zero(t, req.BytesSize())
	for range req.Runs() {
		t.Fatal("an empty request must not have any runs")
	}
}

type failingBody struct {
	partial string
}

func (b failingBody) WriteTo(w io.Writer) (int64, error) {
	n, _ := io.WriteString(w, b.partial)
	return int64(n), errors.New("write failed")
}

func TestBuilderAddError(t *testing.T) {
	for _, tc := range []struct {
		name string
		item docappender.BulkIndexerItem
		err  string
	}{
		{
			name: "invalid_action",
			item: docappender.BulkIndexerItem{Index: "my-index", Action: "upsert", Body: strings.NewReader(`{}`)},
			err:  "failed to encode bulk action: upsert is not a valid action",
		},
		{
			name: "body_error",
			item: docappender.BulkIndexerItem{Index: "my-index", Body: failingBody{partial: `{"message":`}},
			err:  "failed to write document: write failed",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b Builder
			require.NoError(t, b.Add(1, docappender.BulkIndexerItem{Index: "my-index", Body: strings.NewReader(`{"message":"before"}`)}))
			before := b.ndjson.String()

			require.EqualError(t, b.Add(1, tc.item), tc.err)
			assert.Equal(t, before, b.ndjson.String(), "a failed document must not leave anything behind")

			require.NoError(t, b.Add(1, docappender.BulkIndexerItem{Index: "my-index", Body: strings.NewReader(`{"message":"after"}`)}))
			req := b.Build()
			assert.Equal(t, 2, req.ItemsCount())
			assert.Equal(t,
				`{"create":{"_index":"my-index"}}`+"\n"+`{"message":"before"}`+"\n"+
					`{"create":{"_index":"my-index"}}`+"\n"+`{"message":"after"}`+"\n",
				string(req.ndjson),
			)
		})
	}
}

func TestRuns(t *testing.T) {
	type expectedRun struct {
		mode    uint8
		numbers []int
	}
	for _, tc := range []struct {
		name     string
		modes    []uint8
		expected []expectedRun
	}{
		{
			name:     "single_document",
			modes:    []uint8{3},
			expected: []expectedRun{{mode: 3, numbers: []int{0}}},
		},
		{
			name:     "single_mode",
			modes:    []uint8{1, 1, 1},
			expected: []expectedRun{{mode: 1, numbers: []int{0, 1, 2}}},
		},
		{
			name:  "mixed_modes",
			modes: []uint8{1, 1, 2, 1, 3, 3},
			expected: []expectedRun{
				{mode: 1, numbers: []int{0, 1}},
				{mode: 2, numbers: []int{2}},
				{mode: 1, numbers: []int{3}},
				{mode: 3, numbers: []int{4, 5}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			docs := numberedDocs(len(tc.modes), 20, 40)
			for i, mode := range tc.modes {
				docs[i].mode = mode
			}
			req := newRequest(t, docs...)

			var actual []expectedRun
			var all bytes.Buffer
			for mode, buf := range req.Runs() {
				var ndjson bytes.Buffer
				n, err := buf.WriteTo(&ndjson)
				require.NoError(t, err)
				assert.Equal(t, int64(ndjson.Len()), n)

				numbers := docNumbers(t, &Request{ndjson: ndjson.Bytes()})
				assert.Equal(t, len(numbers), buf.ItemCount())
				actual = append(actual, expectedRun{mode: mode, numbers: numbers})
				all.Write(ndjson.Bytes())
			}
			assert.Equal(t, tc.expected, actual)
			assert.Equal(t, string(req.ndjson), all.String(), "runs must cover the whole request")
		})
	}

	t.Run("stop_early", func(t *testing.T) {
		docs := numberedDocs(3, 20)
		docs[1].mode = 1
		req := newRequest(t, docs...)

		var runs int
		for range req.Runs() {
			runs++
			break
		}
		assert.Equal(t, 1, runs)
	})
}

// fakeRequest is a request of a type that cannot be merged with a Request.
type fakeRequest struct{}

func (fakeRequest) ItemsCount() int { return 1 }

func (fakeRequest) BytesSize() int { return 1 }

func (fakeRequest) MergeSplit(context.Context, int, exporterhelper.RequestSizerType, xexporterhelper.Request) ([]xexporterhelper.Request, error) {
	return nil, errors.New("not implemented")
}

func TestMergeSplit(t *testing.T) {
	// The size in bytes of a document created by numberedDocs with a body of
	// 100 bytes: the action line, the body, and two newlines.
	const entrySize = len(`{"create":{"_index":"logs-generic-default","require_data_stream":true}}`) + 100 + 2

	for _, tc := range []struct {
		name      string
		docs      []testDoc
		otherDocs []testDoc // merged into the request if not nil
		maxSize   int
		sizer     exporterhelper.RequestSizerType
		// expected holds the numbers of the documents of every returned request.
		expected [][]int
	}{
		{
			name:     "no_limit",
			docs:     numberedDocs(5, 100),
			maxSize:  0,
			sizer:    exporterhelper.RequestSizerTypeBytes,
			expected: [][]int{{0, 1, 2, 3, 4}},
		},
		{
			name:      "merge_no_limit",
			docs:      numberedDocs(3, 100),
			otherDocs: numberedDocs(5, 100)[3:],
			maxSize:   0,
			sizer:     exporterhelper.RequestSizerTypeItems,
			expected:  [][]int{{0, 1, 2, 3, 4}},
		},
		{
			name:      "merge_empty_requests",
			docs:      []testDoc{},
			otherDocs: []testDoc{},
			maxSize:   10,
			sizer:     exporterhelper.RequestSizerTypeItems,
			expected:  [][]int{nil},
		},
		{
			name:      "merge_into_empty_request",
			docs:      []testDoc{},
			otherDocs: numberedDocs(2, 100),
			maxSize:   10,
			sizer:     exporterhelper.RequestSizerTypeItems,
			expected:  [][]int{{0, 1}},
		},
		{
			name:     "items_below_limit",
			docs:     numberedDocs(5, 100),
			maxSize:  10,
			sizer:    exporterhelper.RequestSizerTypeItems,
			expected: [][]int{{0, 1, 2, 3, 4}},
		},
		{
			name:     "items_at_limit",
			docs:     numberedDocs(5, 100),
			maxSize:  5,
			sizer:    exporterhelper.RequestSizerTypeItems,
			expected: [][]int{{0, 1, 2, 3, 4}},
		},
		{
			name:     "items_split",
			docs:     numberedDocs(5, 100),
			maxSize:  2,
			sizer:    exporterhelper.RequestSizerTypeItems,
			expected: [][]int{{0, 1}, {2, 3}, {4}},
		},
		{
			name:      "items_merge_and_split",
			docs:      numberedDocs(3, 100),
			otherDocs: numberedDocs(7, 100)[3:],
			maxSize:   3,
			sizer:     exporterhelper.RequestSizerTypeItems,
			expected:  [][]int{{0, 1, 2}, {3, 4, 5}, {6}},
		},
		{
			name:     "bytes_below_limit",
			docs:     numberedDocs(5, 100),
			maxSize:  5*entrySize + 1,
			sizer:    exporterhelper.RequestSizerTypeBytes,
			expected: [][]int{{0, 1, 2, 3, 4}},
		},
		{
			name:     "bytes_at_limit",
			docs:     numberedDocs(5, 100),
			maxSize:  5 * entrySize,
			sizer:    exporterhelper.RequestSizerTypeBytes,
			expected: [][]int{{0, 1, 2, 3, 4}},
		},
		{
			name:     "bytes_split",
			docs:     numberedDocs(5, 100),
			maxSize:  2*entrySize + entrySize/2,
			sizer:    exporterhelper.RequestSizerTypeBytes,
			expected: [][]int{{0, 1}, {2, 3}, {4}},
		},
		{
			name:      "bytes_merge_and_split",
			docs:      numberedDocs(3, 100),
			otherDocs: numberedDocs(7, 100)[3:],
			maxSize:   3 * entrySize,
			sizer:     exporterhelper.RequestSizerTypeBytes,
			expected:  [][]int{{0, 1, 2}, {3, 4, 5}, {6}},
		},
		{
			// Document 1 is larger than the limit, so it is in a request of
			// its own.
			name:     "bytes_oversized_document",
			docs:     numberedDocs(4, 100, 1000, 100, 100),
			maxSize:  2 * entrySize,
			sizer:    exporterhelper.RequestSizerTypeBytes,
			expected: [][]int{{0}, {1}, {2, 3}},
		},
		{
			name:     "bytes_every_document_oversized",
			docs:     numberedDocs(3, 100),
			maxSize:  1,
			sizer:    exporterhelper.RequestSizerTypeBytes,
			expected: [][]int{{0}, {1}, {2}},
		},
		{
			// The last request must not be larger than the others, so the
			// smallest one is moved to the end.
			name:     "bytes_smallest_request_last",
			docs:     numberedDocs(4, 300, 100, 300, 300),
			maxSize:  entrySize + 300,
			sizer:    exporterhelper.RequestSizerTypeBytes,
			expected: [][]int{{0}, {3}, {2}, {1}},
		},
		{
			// The first request is the smallest one, and it is not moved to
			// the end.
			name:     "bytes_first_request_stays_first",
			docs:     numberedDocs(4, 100, 300, 300, 300),
			maxSize:  entrySize + 300,
			sizer:    exporterhelper.RequestSizerTypeBytes,
			expected: [][]int{{0}, {1}, {2}, {3}},
		},
		{
			// The document of the request that is merged does not fit into
			// the request that it is merged into. The documents of the
			// latter stay in the first request, although it is the smallest.
			name:      "bytes_merge_keeps_own_documents_first",
			docs:      numberedDocs(1, 100),
			otherDocs: numberedDocs(2, 100, 300)[1:],
			maxSize:   entrySize + 300,
			sizer:     exporterhelper.RequestSizerTypeBytes,
			expected:  [][]int{{0}, {1}},
		},
		{
			name:     "requests_sizer_does_not_split",
			docs:     numberedDocs(5, 100),
			maxSize:  1,
			sizer:    exporterhelper.RequestSizerTypeRequests,
			expected: [][]int{{0, 1, 2, 3, 4}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := newRequest(t, tc.docs...)
			var other xexporterhelper.Request
			if tc.otherDocs != nil {
				other = newRequest(t, tc.otherDocs...)
			}

			out, err := req.MergeSplit(t.Context(), tc.maxSize, tc.sizer, other)
			require.NoError(t, err)

			actual := make([][]int, 0, len(out))
			for _, r := range out {
				assertConsistent(t, r)
				actual = append(actual, docNumbers(t, r))
			}
			assert.Equal(t, tc.expected, actual)
		})
	}
}

// TestMergeSplitLargeLimit asserts that limits close to the largest integer
// do not overflow.
func TestMergeSplitLargeLimit(t *testing.T) {
	for _, sizer := range []exporterhelper.RequestSizerType{
		exporterhelper.RequestSizerTypeBytes,
		exporterhelper.RequestSizerTypeItems,
	} {
		for _, maxSize := range []int{math.MaxInt, math.MaxInt - 1, math.MaxInt - 2, math.MaxInt/2 + 1} {
			for _, numDocs := range []int{1, 2, 3, 10} {
				t.Run(fmt.Sprintf("%s/max_size=%d/docs=%d", sizer.String(), maxSize, numDocs), func(t *testing.T) {
					docs := numberedDocs(2*numDocs, 100)
					req := newRequest(t, docs[:numDocs]...)
					other := newRequest(t, docs[numDocs:]...)

					out, err := req.MergeSplit(t.Context(), maxSize, sizer, other)
					require.NoError(t, err)
					require.Len(t, out, 1)
					assertConsistent(t, out[0])
					assert.Equal(t, 2*numDocs, out[0].ItemsCount())
				})
			}
		}
	}
}

func TestMergeSplitErrors(t *testing.T) {
	t.Run("incompatible_request", func(t *testing.T) {
		req := newRequest(t, numberedDocs(2, 100)...)
		before := string(req.ndjson)

		_, err := req.MergeSplit(t.Context(), 0, exporterhelper.RequestSizerTypeItems, fakeRequest{})
		require.EqualError(t, err, "cannot merge request of type esrequest.fakeRequest with request of type *esrequest.Request")
		assert.Equal(t, before, string(req.ndjson))
		assert.Equal(t, 2, req.ItemsCount())
	})

	t.Run("unsupported_sizer", func(t *testing.T) {
		req := newRequest(t, numberedDocs(2, 100)...)
		other := newRequest(t, numberedDocs(2, 100)...)
		before := string(req.ndjson)

		_, err := req.MergeSplit(t.Context(), 1, exporterhelper.RequestSizerType{}, other)
		require.EqualError(t, err, `unsupported sizer type ""`)
		assert.Equal(t, before, string(req.ndjson))
		assert.Equal(t, 2, req.ItemsCount())
	})
}

// TestMergeSplitProperties verifies the contract of MergeSplit on random
// requests and limits.
func TestMergeSplitProperties(t *testing.T) {
	rnd := rand.New(rand.NewPCG(1, 2))
	sizers := []exporterhelper.RequestSizerType{
		exporterhelper.RequestSizerTypeBytes,
		exporterhelper.RequestSizerTypeItems,
	}

	for i := range 500 {
		numDocs := rnd.IntN(60)
		bodySizes := make([]int, 1+rnd.IntN(8))
		for j := range bodySizes {
			bodySizes[j] = 20 + rnd.IntN(2000)
		}
		docs := numberedDocs(numDocs, bodySizes...)
		splitAt := rnd.IntN(numDocs + 1)
		sizer := sizers[rnd.IntN(len(sizers))]
		maxSize := 1 + rnd.IntN(20)
		if sizer == exporterhelper.RequestSizerTypeBytes {
			maxSize = 1 + rnd.IntN(8000)
		}
		name := fmt.Sprintf("%d/docs=%d/split_at=%d/sizer=%s/max_size=%d", i, numDocs, splitAt, sizer.String(), maxSize)

		t.Run(name, func(t *testing.T) {
			sizeOf := func(r xexporterhelper.Request) int {
				if sizer == exporterhelper.RequestSizerTypeItems {
					return r.ItemsCount()
				}
				return r.BytesSize()
			}

			req := newRequest(t, docs[:splitAt]...)
			var other xexporterhelper.Request
			if rnd.IntN(4) > 0 {
				other = newRequest(t, docs[splitAt:]...)
			} else {
				// No request to merge: only split.
				req = newRequest(t, docs...)
			}
			ownDocs, ownSize := req.ItemsCount(), sizeOf(req)

			out, err := req.MergeSplit(t.Context(), maxSize, sizer, other)
			require.NoError(t, err)
			require.NotEmpty(t, out)

			// exporterhelper completes the requests that were merged into
			// req before when the first returned request is sent, so that
			// one must hold the documents that req had, and start with them.
			if ownSize <= maxSize {
				first := docNumbers(t, out[0])
				require.GreaterOrEqual(t, len(first), ownDocs, "the first request must hold the documents of the receiver")
				for n := range ownDocs {
					assert.Equal(t, n, first[n], "the first request must start with the documents of the receiver")
				}
			}

			seen := make(map[int]bool, numDocs)
			last := out[len(out)-1]
			for i, r := range out {
				assertConsistent(t, r)
				if numDocs > 0 {
					assert.Positive(t, r.ItemsCount(), "a request must not be empty")
				}
				// Only a single document that is too large by itself may
				// exceed the limit.
				if sizeOf(r) > maxSize {
					assert.Equal(t, 1, r.ItemsCount(), "request of size %d exceeds the limit", sizeOf(r))
				}
				// The first request is never moved, so it may be smaller
				// than the last one.
				if i > 0 {
					assert.LessOrEqual(t, sizeOf(last), sizeOf(r), "the last request must not be larger than the others")
				}

				// Documents must keep their order within a request, and
				// every document must be in exactly one request.
				numbers := docNumbers(t, r)
				for j, n := range numbers {
					if j > 0 {
						assert.Equal(t, numbers[j-1]+1, n, "documents are not in order")
					}
					assert.False(t, seen[n], "document %d is in more than one request", n)
					seen[n] = true
				}
			}
			assert.Len(t, seen, numDocs, "documents are missing")
		})
	}
}

// TestMergeSplitNoAliasing verifies that requests returned by a split, which
// share their underlying arrays, are not corrupted when more documents are
// merged into some of them.
func TestMergeSplitNoAliasing(t *testing.T) {
	for _, sizer := range []exporterhelper.RequestSizerType{
		exporterhelper.RequestSizerTypeBytes,
		exporterhelper.RequestSizerTypeItems,
	} {
		t.Run(sizer.String(), func(t *testing.T) {
			maxSize := 2
			if sizer == exporterhelper.RequestSizerTypeBytes {
				maxSize = 400
			}
			req := newRequest(t, numberedDocs(9, 100)...)
			parts, err := req.MergeSplit(t.Context(), maxSize, sizer, nil)
			require.NoError(t, err)
			require.Greater(t, len(parts), 2)

			before := make([]string, len(parts))
			for i, part := range parts {
				before[i] = string(part.(*Request).ndjson)
			}

			// Merge a different request into every part, without a limit.
			merged := make([]xexporterhelper.Request, len(parts))
			for i, part := range parts {
				extra := newRequest(t, newDoc(0, fmt.Sprintf(`{"n":%d,"extra":true}`, 100+i)))
				out, err := part.MergeSplit(t.Context(), 0, sizer, extra)
				require.NoError(t, err)
				require.Len(t, out, 1)
				merged[i] = out[0]
			}

			for i, r := range merged {
				assertConsistent(t, r)
				ndjson := string(r.(*Request).ndjson)
				require.True(t, strings.HasPrefix(ndjson, before[i]), "request %d was overwritten", i)
				numbers := docNumbers(t, r)
				assert.Equal(t, 100+i, numbers[len(numbers)-1])
			}
		})
	}
}

// BenchmarkMergeSplit measures what the batcher of exporterhelper does with
// requests: merging small requests, and splitting large ones.
func BenchmarkMergeSplit(b *testing.B) {
	// The capacity of the requests is limited to their length, like that of
	// the requests returned by a split, so that merging never writes to
	// the memory of a request that is used by another iteration.
	clip := func(req *Request) *Request {
		return &Request{
			ndjson:  slices.Clip(req.ndjson),
			entries: slices.Clip(req.entries),
		}
	}
	small := clip(newRequest(b, numberedDocs(500, 800)...))
	large := clip(newRequest(b, numberedDocs(5000, 800)...))

	for _, bc := range []struct {
		name      string
		req, with *Request
		maxSize   int
		sizer     exporterhelper.RequestSizerType
		expected  int
	}{
		{name: "merge", req: small, with: small, sizer: exporterhelper.RequestSizerTypeBytes, expected: 1},
		{name: "split_by_bytes", req: large, maxSize: large.BytesSize() / 10, sizer: exporterhelper.RequestSizerTypeBytes, expected: 10},
		{name: "split_by_items", req: large, maxSize: large.ItemsCount() / 10, sizer: exporterhelper.RequestSizerTypeItems, expected: 10},
		{
			name: "merge_and_split_by_bytes", req: small, with: large,
			maxSize: large.BytesSize() / 10, sizer: exporterhelper.RequestSizerTypeBytes, expected: 11,
		},
	} {
		b.Run(bc.name, func(b *testing.B) {
			var with xexporterhelper.Request
			if bc.with != nil {
				with = bc.with
			}
			b.ReportAllocs()
			for b.Loop() {
				out, err := bc.req.MergeSplit(b.Context(), bc.maxSize, bc.sizer, with)
				if err != nil {
					b.Fatal(err)
				}
				if len(out) != bc.expected {
					b.Fatalf("expected %d requests, got %d", bc.expected, len(out))
				}
			}
		})
	}
}

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

// Package esrequest provides an exporterhelper Request that holds documents
// already encoded as the body of an Elasticsearch bulk request.
//
// Holding the encoded documents rather than pdata makes the size of a request
// the exact size of the bulk request body, so that the sending queue and the
// batcher of exporterhelper measure what is actually sent to Elasticsearch.
package esrequest // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/esrequest"

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"iter"

	"github.com/elastic/go-docappender/v2"
	"go.opentelemetry.io/collector/exporter/exporterhelper"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
)

var _ xexporterhelper.Request = (*Request)(nil)

// Request holds documents encoded as Elasticsearch bulk request entries.
//
// An entry is what the bulk API expects for a single document: the action
// line followed by the document, each terminated by a newline. All entries of
// a request are stored one after another in a single byte slice, which is
// therefore a valid bulk request body.
//
// Every entry has a mode. The mode is opaque to this package: the creator of
// the request chooses its meaning, and Runs groups entries by it.
type Request struct {
	// ndjson holds all the entries, in order.
	ndjson []byte
	// entries describes the entries held in ndjson, in order. Entries are
	// contiguous, so the offset of an entry is the total size of the entries
	// before it.
	entries []entry
}

type entry struct {
	// size is the number of bytes of the entry in Request.ndjson.
	size int
	mode uint8
}

// ItemsCount returns the number of documents in the request.
func (r *Request) ItemsCount() int {
	return len(r.entries)
}

// BytesSize returns the size of the request in bytes, which is the exact
// size of the uncompressed bulk request body.
func (r *Request) BytesSize() int {
	return len(r.ndjson)
}

// CountLargerThan returns the number of documents of the request that are
// larger than maxBytes, and the size of the largest of them.
//
// Such documents cannot be split, so MergeSplit returns each of them in a
// request of its own, which is larger than maxBytes.
func (r *Request) CountLargerThan(maxBytes int) (count, largest int) {
	for _, e := range r.entries {
		if e.size > maxBytes {
			count++
			largest = max(largest, e.size)
		}
	}
	return count, largest
}

// MergeSplit merges r with req if req is not nil, and splits the result into
// requests that do not exceed maxSize, measured as defined by sizerType. The
// result is not split if maxSize is zero.
//
// A document that is larger than maxSize bytes on its own cannot be split,
// and is returned in a request of its own.
//
// The documents of r come first, in the first returned request, followed by
// the documents of req. exporterhelper depends on it: when it merges req into
// the batch r that is waiting to be sent, it completes the requests that were
// merged into r before as soon as the first returned request is sent.
//
// The last returned request is not larger than any other, except that the
// first one may be smaller, because it is never moved. Documents keep their
// order within a request, but not across requests.
//
// Neither r nor req can be used after MergeSplit returns successfully.
func (r *Request) MergeSplit(
	_ context.Context,
	maxSize int,
	sizerType exporterhelper.RequestSizerType,
	req xexporterhelper.Request,
) ([]xexporterhelper.Request, error) {
	merged := Request{ndjson: r.ndjson, entries: r.entries}
	if req != nil {
		other, ok := req.(*Request)
		if !ok {
			return nil, fmt.Errorf("cannot merge request of type %T with request of type %T", req, r)
		}
		// Requests returned by a previous split share the underlying arrays
		// with their siblings. Their capacity is limited to their length, so
		// appending never overwrites the entries of a sibling.
		merged.ndjson = append(merged.ndjson, other.ndjson...)
		merged.entries = append(merged.entries, other.entries...)
	}

	if maxSize <= 0 || len(merged.entries) == 0 {
		return []xexporterhelper.Request{&merged}, nil
	}

	switch sizerType {
	case exporterhelper.RequestSizerTypeBytes:
		return merged.splitByBytes(maxSize), nil
	case exporterhelper.RequestSizerTypeItems:
		return merged.splitByItems(maxSize), nil
	case exporterhelper.RequestSizerTypeRequests:
		return []xexporterhelper.Request{&merged}, nil
	default:
		return nil, fmt.Errorf("unsupported sizer type %q", sizerType.String())
	}
}

// splitByItems splits the request into requests of at most maxItems documents.
//
// The request must have at least one document, and maxItems must be positive.
func (r *Request) splitByItems(maxItems int) []xexporterhelper.Request {
	// The number of requests is len(r.entries)/maxItems rounded up. It is
	// computed without adding maxItems, which can be as large as math.MaxInt.
	out := make([]xexporterhelper.Request, 0, (len(r.entries)-1)/maxItems+1)
	rest := *r
	for len(rest.entries) > maxItems {
		var size int
		for _, e := range rest.entries[:maxItems] {
			size += e.size
		}
		var head *Request
		head, rest = cut(rest, maxItems, size)
		out = append(out, head)
	}
	// The last request holds the remaining documents, so it is never larger
	// than any of the others.
	return append(out, &rest)
}

// splitByBytes splits the request into requests of at most maxBytes bytes.
// A document that is larger than maxBytes is put in a request of its own.
func (r *Request) splitByBytes(maxBytes int) []xexporterhelper.Request {
	var out []xexporterhelper.Request
	rest := *r
	var items, size int
	for _, e := range r.entries {
		if items > 0 && size+e.size > maxBytes {
			var head *Request
			head, rest = cut(rest, items, size)
			out = append(out, head)
			items, size = 0, 0
		}
		items++
		size += e.size
	}
	out = append(out, &rest)

	// The last request should not be larger than the others, because
	// exporterhelper may hold it back to merge more requests into it. The
	// smallest request is therefore moved to the end.
	//
	// The first request is never moved. See MergeSplit.
	if len(out) > 2 {
		others := out[1:]
		smallest := len(others) - 1
		for i, req := range others {
			if req.BytesSize() < others[smallest].BytesSize() {
				smallest = i
			}
		}
		others[smallest], others[len(others)-1] = others[len(others)-1], others[smallest]
	}
	return out
}

// cut splits r in two: head holds the first items entries, which take size
// bytes, and rest holds the remaining ones. No data is copied: both share the
// underlying arrays of r. The capacity of head is limited to its length, so
// that appending to it allocates rather than overwrites rest.
func cut(r Request, items, size int) (head *Request, rest Request) {
	head = &Request{
		ndjson:  r.ndjson[:size:size],
		entries: r.entries[:items:items],
	}
	rest = Request{
		ndjson:  r.ndjson[size:],
		entries: r.entries[items:],
	}
	return head, rest
}

// Runs returns the entries of the request grouped into runs of consecutive
// entries that have the same mode. The entries of every run are returned as a
// buffer that can be added to a docappender.BulkIndexer.
//
// A request in which all entries have the same mode has a single run.
func (r *Request) Runs() iter.Seq2[uint8, docappender.BulkIndexerBuffer] {
	return func(yield func(uint8, docappender.BulkIndexerBuffer) bool) {
		var start, offset, items int
		for i, e := range r.entries {
			offset += e.size
			items++
			if i+1 < len(r.entries) && r.entries[i+1].mode == e.mode {
				continue
			}
			if !yield(e.mode, run{ndjson: r.ndjson[start:offset], items: items}) {
				return
			}
			start, items = offset, 0
		}
	}
}

// run is a sequence of entries of a Request.
type run struct {
	ndjson []byte
	items  int
}

var _ docappender.BulkIndexerBuffer = run{}

// WriteTo writes the entries to w.
func (r run) WriteTo(w io.Writer) (int64, error) {
	n, err := w.Write(r.ndjson)
	return int64(n), err
}

// ItemCount returns the number of entries.
func (r run) ItemCount() int {
	return r.items
}

// Builder builds a Request by encoding one document at a time.
//
// The zero value is ready to use. A Builder must not be used after Build is
// called.
type Builder struct {
	ndjson  bytes.Buffer
	entries []entry

	// lastAction is what the last encoded action line was encoded from, and
	// lastActionStart and lastActionSize locate that action line in ndjson.
	lastAction      action
	lastActionStart int
	lastActionSize  int
}

// Grow makes room for documents that take the given number of bytes in
// total, action lines included.
//
// The size of a request is only known when all its documents are encoded.
// Without an estimate of it, the buffer that the documents are encoded into
// is reallocated and copied every time that it fills up.
func (b *Builder) Grow(size int) {
	if size > 0 {
		b.ndjson.Grow(size)
	}
}

// action holds the fields of a docappender.BulkIndexerItem that the bulk
// action line is encoded from, except for the dynamic templates.
type action struct {
	index, documentID, pipeline, action string
	requireDataStream                   bool
}

// Add adds a document to the request, with the given mode.
//
// The bulk action line is encoded from item by docappender, the same way as
// when the item is added to a docappender.BulkIndexer. The body of the item
// is always consumed, unless encoding the action line fails.
//
// If an error is returned, the request is left unchanged.
func (b *Builder) Add(mode uint8, item docappender.BulkIndexerItem) error {
	start := b.ndjson.Len()
	reused, err := b.writeAction(item)
	if err != nil {
		b.ndjson.Truncate(start)
		return fmt.Errorf("failed to encode bulk action: %w", err)
	}
	if _, err := item.Body.WriteTo(&b.ndjson); err != nil {
		b.ndjson.Truncate(start)
		if !reused {
			// The action line that was just encoded is gone.
			b.lastActionSize = 0
		}
		return fmt.Errorf("failed to write document: %w", err)
	}
	b.ndjson.WriteByte('\n')
	b.entries = append(b.entries, entry{size: b.ndjson.Len() - start, mode: mode})
	return nil
}

// writeAction writes the bulk action line of item, and reports whether it
// reused the last action line that was encoded.
//
// Most documents of a request go to the same index and have no ID, which
// makes their action lines identical. An action line is therefore encoded
// only if it differs from the last one that was encoded, and is copied
// otherwise.
func (b *Builder) writeAction(item docappender.BulkIndexerItem) (reused bool, err error) {
	current := action{
		index:             item.Index,
		documentID:        item.DocumentID,
		pipeline:          item.Pipeline,
		action:            item.Action,
		requireDataStream: item.RequireDataStream,
	}
	reusable := len(item.DynamicTemplates) == 0 && len(item.DynamicTemplateParams) == 0
	if reusable && b.lastActionSize > 0 && current == b.lastAction {
		b.ndjson.Write(b.ndjson.Bytes()[b.lastActionStart : b.lastActionStart+b.lastActionSize])
		return true, nil
	}

	start := b.ndjson.Len()
	if _, err := docappender.WriteItemMeta(&b.ndjson, item); err != nil {
		return false, err
	}
	if reusable {
		b.lastAction = current
		b.lastActionStart = start
		b.lastActionSize = b.ndjson.Len() - start
	}
	return false, nil
}

// Build returns the request that holds the documents added so far.
func (b *Builder) Build() *Request {
	ndjson := b.ndjson.Bytes()
	// A request can stay in the sending queue for a long time, so it must
	// not hold much more memory than it needs. The buffer is kept as it is
	// if it was sized well, and copied to a slice of the exact size if not.
	if cap(ndjson)-len(ndjson) > len(ndjson)/maxSpareCapacityRatio {
		ndjson = append(make([]byte, 0, len(ndjson)), ndjson...)
	}
	return &Request{ndjson: ndjson, entries: b.entries}
}

// maxSpareCapacityRatio limits the unused capacity of the buffer of a
// request that Build returns to 1/maxSpareCapacityRatio of its size.
const maxSpareCapacityRatio = 4

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package lookupsource

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func parseLines(content []byte) (map[string]any, error) {
	data := map[string]any{}
	for line := range bytes.SplitSeq(content, []byte("\n")) {
		if k, v, ok := bytes.Cut(line, []byte(",")); ok {
			data[string(k)] = string(v)
		}
	}
	return data, nil
}

// BenchmarkFileLookupReloadUnchanged measures one reload tick on an unchanged 100k-entry file.
func BenchmarkFileLookupReloadUnchanged(b *testing.B) {
	var content bytes.Buffer
	for i := range 100_000 {
		fmt.Fprintf(&content, "host-%07d.internal.example.com,dc-%d\n", i, i%5)
	}
	path := filepath.Join(b.TempDir(), "hosts.csv")
	if err := os.WriteFile(path, content.Bytes(), 0o600); err != nil {
		b.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		b.Fatal(err)
	}
	f := NewFileLookup(FileLookupSettings{Path: path, Parse: parseLines})
	if _, err := f.load(); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := f.load(); err != nil {
			b.Fatal(err)
		}
	}
}

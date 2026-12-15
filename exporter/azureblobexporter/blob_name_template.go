// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package azureblobexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/azureblobexporter"

import (
	"bytes"
	"text/template"
	"text/template/parse"
)

type nameRange struct{ start, end int }

type blobNameLayout struct {
	text   string
	values []nameRange
}

func (b *blobNameTemplate) parse(name, format string) (*template.Template, error) {
	tmpl, err := template.New(name).Funcs(tempFuncs).Parse(format)
	if err != nil || b.marker == nil {
		return tmpl, err
	}
	for _, def := range tmpl.Templates() {
		b.markLiterals(def.Tree.Root)
	}
	return tmpl, nil
}

// Mark configured text before execution so branches and repeated templates
// retain the distinction between time layouts and action output.
func (b *blobNameTemplate) markLiterals(list *parse.ListNode) {
	if list == nil {
		return
	}
	for _, node := range list.Nodes {
		var branch *parse.BranchNode
		switch n := node.(type) {
		case *parse.TextNode:
			n.Text = bytes.Join([][]byte{b.marker, n.Text, b.marker}, nil)
		case *parse.IfNode:
			branch = &n.BranchNode
		case *parse.RangeNode:
			branch = &n.BranchNode
		case *parse.WithNode:
			branch = &n.BranchNode
		}
		if branch != nil {
			b.markLiterals(branch.List)
			b.markLiterals(branch.ElseList)
		}
	}
}

// Remove delimiters in the execution buffer. The write position never
// overtakes the unread parts of the rendered name.
func (b *blobNameTemplate) layout(rendered []byte) blobNameLayout {
	if b.marker == nil {
		return blobNameLayout{text: string(rendered)}
	}
	text := rendered[:0]
	var values []nameRange
	literal := false
	for part := range bytes.SplitSeq(rendered, b.marker) {
		if !literal && len(part) > 0 {
			values = append(values, nameRange{len(text), len(text) + len(part)})
		}
		text = append(text, part...)
		literal = !literal
	}
	return blobNameLayout{text: string(text), values: values}
}

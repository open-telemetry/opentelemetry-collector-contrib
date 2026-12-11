// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package apmstats // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/apmstats"

import (
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// sanitizeUTF8 replaces invalid UTF-8 sequences in every string field of the given
// protobuf message (recursively) with the Unicode replacement character.
//
// Protobuf refuses to marshal string fields that are not valid UTF-8, so a single
// span carrying an invalid UTF-8 value would otherwise cause the whole stats payload
// (covering all services in the flush interval) to be dropped.
func sanitizeUTF8(m protoreflect.Message) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case fd.IsList():
			l := v.List()
			for i := 0; i < l.Len(); i++ {
				switch fd.Kind() {
				case protoreflect.StringKind:
					if s := l.Get(i).String(); !utf8.ValidString(s) {
						l.Set(i, protoreflect.ValueOfString(strings.ToValidUTF8(s, string(utf8.RuneError))))
					}
				case protoreflect.MessageKind, protoreflect.GroupKind:
					sanitizeUTF8(l.Get(i).Message())
				}
			}
		case fd.IsMap():
			mp := v.Map()
			valFd := fd.MapValue()
			mp.Range(func(k protoreflect.MapKey, mv protoreflect.Value) bool {
				switch valFd.Kind() {
				case protoreflect.StringKind:
					if s := mv.String(); !utf8.ValidString(s) {
						mp.Set(k, protoreflect.ValueOfString(strings.ToValidUTF8(s, string(utf8.RuneError))))
					}
				case protoreflect.MessageKind, protoreflect.GroupKind:
					sanitizeUTF8(mv.Message())
				}
				return true
			})
		case fd.Kind() == protoreflect.StringKind:
			if s := v.String(); !utf8.ValidString(s) {
				m.Set(fd, protoreflect.ValueOfString(strings.ToValidUTF8(s, string(utf8.RuneError))))
			}
		case fd.Kind() == protoreflect.MessageKind || fd.Kind() == protoreflect.GroupKind:
			sanitizeUTF8(v.Message())
		}
		return true
	})
}

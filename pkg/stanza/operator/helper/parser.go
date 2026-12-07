// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package helper // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/operator/helper"

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"go.opentelemetry.io/collector/component"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/entry"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza/stanzaerrors"
)

// ErrEntryHandled signals that ParseWith already handled the entry
// (logged and optionally written downstream) and the caller must not
// write it again or propagate an error.
var ErrEntryHandled = errors.New("entry handled by parser in quiet mode")

// NewParserConfig creates a new parser config with default values
func NewParserConfig(operatorID, operatorType string) ParserConfig {
	return ParserConfig{
		TransformerConfig: NewTransformerConfig(operatorID, operatorType),
		ParseFrom:         entry.NewBodyField(),
		ParseTo:           entry.RootableField{Field: entry.NewAttributeField()},
	}
}

// ParserConfig provides the basic implementation of a parser config.
type ParserConfig struct {
	TransformerConfig `mapstructure:",squash"`
	DropFieldConfig   `mapstructure:",squash"`
	ParseFrom         entry.Field         `mapstructure:"parse_from"`
	ParseTo           entry.RootableField `mapstructure:"parse_to"`
	BodyField         *entry.Field        `mapstructure:"body"`
	TimeParser        *TimeParser         `mapstructure:"timestamp,omitempty"`
	SeverityConfig    *SeverityConfig     `mapstructure:"severity,omitempty"`
	TraceParser       *TraceParser        `mapstructure:"trace,omitempty"`
	ScopeNameParser   *ScopeNameParser    `mapstructure:"scope_name,omitempty"`
}

// Build will build a parser operator.
func (c ParserConfig) Build(set component.TelemetrySettings) (ParserOperator, error) {
	transformerOperator, err := c.TransformerConfig.Build(set)
	if err != nil {
		return ParserOperator{}, err
	}

	if c.BodyField != nil && c.ParseTo.String() == entry.NewBodyField().String() {
		return ParserOperator{}, errors.New("`parse_to: body` not allowed when `body` is configured")
	}

	if err := c.ValidateDropFieldWithTarget(c.ParseFrom, c.ParseTo.Field); err != nil {
		return ParserOperator{}, err
	}

	parserOperator := ParserOperator{
		TransformerOperator: transformerOperator,
		DropFieldConfig:     c.DropFieldConfig,
		ParseFrom:           c.ParseFrom,
		ParseTo:             c.ParseTo.Field,
		BodyField:           c.BodyField,
	}

	if c.TimeParser != nil {
		if err := c.TimeParser.Validate(); err != nil {
			return ParserOperator{}, err
		}
		parserOperator.TimeParser = c.TimeParser
	}

	if c.SeverityConfig != nil {
		severityParser, err := c.SeverityConfig.Build(set)
		if err != nil {
			return ParserOperator{}, err
		}
		parserOperator.SeverityParser = &severityParser
	}

	if c.TraceParser != nil {
		if err := c.TraceParser.Validate(); err != nil {
			return ParserOperator{}, err
		}
		parserOperator.TraceParser = c.TraceParser
	}

	if c.ScopeNameParser != nil {
		parserOperator.ScopeNameParser = c.ScopeNameParser
	}

	return parserOperator, nil
}

// ParserOperator provides a basic implementation of a parser operator.
type ParserOperator struct {
	TransformerOperator
	DropFieldConfig
	ParseFrom       entry.Field
	ParseTo         entry.Field
	BodyField       *entry.Field
	TimeParser      *TimeParser
	SeverityParser  *SeverityParser
	TraceParser     *TraceParser
	ScopeNameParser *ScopeNameParser
}

func (p *ParserOperator) ProcessBatchWith(ctx context.Context, entries []*entry.Entry, parse ParseFunction) error {
	return p.ProcessBatchWithCallback(ctx, entries, parse, nil)
}

func (p *ParserOperator) ProcessBatchWithCallback(ctx context.Context, entries []*entry.Entry, parse ParseFunction, cb func(*entry.Entry) error) error {
	processedEntries := make([]*entry.Entry, 0, len(entries))
	write := func(_ context.Context, ent *entry.Entry) error {
		processedEntries = append(processedEntries, ent)
		return nil
	}
	var errs []error
	for _, ent := range entries {
		skip, err := p.Skip(ctx, ent)
		if err != nil {
			errs = append(errs, p.HandleEntryErrorWithWrite(ctx, ent, err, write))
			continue
		}
		if skip {
			_ = write(ctx, ent)
			continue
		}

		if err = p.ParseWith(ctx, ent, parse, write); err != nil {
			if !errors.Is(err, ErrEntryHandled) {
				errs = append(errs, err)
			}
			continue
		}

		if cb != nil {
			if err = cb(ent); err != nil {
				errs = append(errs, p.HandleEntryErrorWithWrite(ctx, ent, err, write))
				continue
			}
		}

		_ = write(ctx, ent)
	}

	errs = append(errs, p.WriteBatch(ctx, processedEntries))
	return errors.Join(errs...)
}

// ProcessWith will run ParseWith on the entry, then forward the entry on to the next operators.
func (p *ParserOperator) ProcessWith(ctx context.Context, entry *entry.Entry, parse ParseFunction) error {
	return p.ProcessWithCallback(ctx, entry, parse, nil)
}

func (p *ParserOperator) ProcessWithCallback(ctx context.Context, entry *entry.Entry, parse ParseFunction, cb func(*entry.Entry) error) error {
	// Short circuit if the "if" condition does not match
	skip, err := p.Skip(ctx, entry)
	if err != nil {
		return p.HandleEntryError(ctx, entry, err)
	}
	if skip {
		return p.Write(ctx, entry)
	}

	if err = p.ParseWith(ctx, entry, parse, p.Write); err != nil {
		if errors.Is(err, ErrEntryHandled) {
			return nil
		}
		return err
	}
	if cb != nil {
		if err = cb(entry); err != nil {
			return p.HandleEntryError(ctx, entry, err)
		}
	}

	return p.Write(ctx, entry)
}

// ParseWith will process an entry's field with a parser function.
// In quiet on_error modes any entry-level error is handled internally and
// ErrEntryHandled is returned so callers do not write or propagate again.
func (p *ParserOperator) ParseWith(ctx context.Context, entry *entry.Entry, parse ParseFunction, write WriteFunction) error {
	// handle translates a nil-in-quiet-mode return from HandleEntryErrorWithWrite
	// into ErrEntryHandled.
	handle := func(err error) error {
		handled := p.HandleEntryErrorWithWrite(ctx, entry, err, write)
		if handled == nil && p.isQuietMode() {
			return ErrEntryHandled
		}
		return handled
	}

	value, ok := entry.Get(p.ParseFrom)
	if !ok {
		return handle(stanzaerrors.NewError(
			"Entry is missing the expected parse_from field.",
			"Ensure that all incoming entries contain the parse_from field.",
			"parse_from", p.ParseFrom.String(),
		))
	}

	newValue, err := parse(value)
	if err != nil {
		return handle(err)
	}

	if err := entry.Set(p.ParseTo, newValue); err != nil {
		return handle(fmt.Errorf("set parse_to: %w", err))
	}

	if p.BodyField != nil {
		if body, ok := p.BodyField.Get(entry); ok {
			entry.Body = body
		}
	}

	var timeParseErr error
	if p.TimeParser != nil {
		timeParseErr = p.TimeParser.Parse(entry)
	}

	var severityParseErr error
	if p.SeverityParser != nil {
		severityParseErr = p.SeverityParser.Parse(entry)
	}

	var traceParseErr error
	if p.TraceParser != nil {
		traceParseErr = p.TraceParser.Parse(entry)
	}

	var scopeNameParserErr error
	if p.ScopeNameParser != nil {
		scopeNameParserErr = p.ScopeNameParser.Parse(entry)
	}

	// Handle parsing errors after attempting to parse all
	if timeParseErr != nil {
		return handle(fmt.Errorf("time parser: %w", timeParseErr))
	}
	if severityParseErr != nil {
		return handle(fmt.Errorf("severity parser: %w", severityParseErr))
	}
	if traceParseErr != nil {
		return handle(fmt.Errorf("trace parser: %w", traceParseErr))
	}
	if scopeNameParserErr != nil {
		return handle(fmt.Errorf("scope_name parser: %w", scopeNameParserErr))
	}
	if !p.parsedAtParseFrom(newValue) {
		p.Drop(entry, p.ParseFrom)
	}
	return nil
}

// parsedAtParseFrom reports whether setting parse_to wrote a parsed value at the parse_from path,
// which happens when parse_from is inside parse_to and the parsed map has the same key.
func (p *ParserOperator) parsedAtParseFrom(newValue any) bool {
	fromPrefix, fromKeys, fromOK := fieldPrefixAndKeys(p.ParseFrom)
	toPrefix, toKeys, toOK := fieldPrefixAndKeys(p.ParseTo)
	if !fromOK || !toOK || fromPrefix != toPrefix || len(fromKeys) <= len(toKeys) || !slices.Equal(toKeys, fromKeys[:len(toKeys)]) {
		return false
	}
	value := newValue
	for _, key := range fromKeys[len(toKeys):] {
		m, ok := value.(map[string]any)
		if !ok {
			return false
		}
		if value, ok = m[key]; !ok {
			return false
		}
	}
	return true
}

// ParseFunction is function that parses a raw value.
type ParseFunction = func(any) (any, error)

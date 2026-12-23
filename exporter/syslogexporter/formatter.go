// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package syslogexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/syslogexporter"

import (
	"strings"

	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/pdata/plog"
)

func createFormatter(protocol, network string, octetCounting bool) formatter {
	// A datagram holds exactly one syslog message, so line breaks in the message cannot start a new one.
	datagram := network == string(confignet.TransportTypeUDP) || network == string(confignet.TransportTypeUnixgram)
	if protocol == protocolRFC5424Str {
		f := newRFC5424Formatter(octetCounting)
		f.rawMessage = f.rawMessage || datagram
		return f
	}
	f := newRFC3164Formatter()
	f.rawMessage = datagram
	return f
}

type formatter interface {
	format(plog.LogRecord) string
}

// Without octet counting, receivers of syslog over a stream socket end a message at LF or NUL
// (RFC 6587, section 3.4.2), so these characters in a field would end the current message and
// start a new one. CR is replaced too, so that CR LF becomes a single character and no bare CR
// is left in a header field.
var (
	// fieldReplacer replaces them with "_" in header fields and structured data names, which are
	// separated by spaces, so that a replacement cannot split one field into two.
	fieldReplacer = strings.NewReplacer("\r\n", "_", "\r", "_", "\n", "_", "\x00", "_")
	// messageReplacer replaces them with a space in the message.
	messageReplacer = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ", "\x00", " ")
)

// replaceDelimiters returns s with LF, CR and NUL replaced by r.
func replaceDelimiters(s string, r *strings.Replacer) string {
	if !strings.ContainsAny(s, "\r\n\x00") {
		return s
	}
	return r.Replace(s)
}

// getAttributeValueOrDefault returns the value of the requested log record's attribute as a string,
// with LF, CR and NUL replaced by "_".
// If the attribute was not found, it returns the provided default value.
func getAttributeValueOrDefault(logRecord plog.LogRecord, attributeName, defaultValue string) string {
	return replaceDelimiters(getRawAttributeValueOrDefault(logRecord, attributeName, defaultValue), fieldReplacer)
}

// getMessageOrDefault returns the message attribute. If raw is false, LF, CR and NUL are replaced by a space.
func getMessageOrDefault(logRecord plog.LogRecord, raw bool) string {
	value := getRawAttributeValueOrDefault(logRecord, message, emptyMessage)
	if raw {
		return value
	}
	return replaceDelimiters(value, messageReplacer)
}

// getRawAttributeValueOrDefault is like getAttributeValueOrDefault, but returns the value unchanged.
func getRawAttributeValueOrDefault(logRecord plog.LogRecord, attributeName, defaultValue string) string {
	value := defaultValue
	if attributeValue, found := logRecord.Attributes().Get(attributeName); found {
		value = attributeValue.AsString()
	}
	return value
}

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbatlasreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbatlasreceiver"

import (
	"bufio"
	"encoding/json"
	"io"
	"regexp"

	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbatlasreceiver/internal/model"
)

func decodeGzip[T any](leaser xcompression.ReadLeaser, source io.Reader, decode func(io.Reader) ([]T, error)) ([]T, error) {
	var entries []T
	err := leaser.LeaseReader(func(reader xcompression.ResettableReader) error {
		if resetErr := reader.Reset(source); resetErr != nil {
			return resetErr
		}
		defer reader.Close()
		var decodeErr error
		entries, decodeErr = decode(reader)
		return decodeErr
	})
	return entries, err
}

func decodeLogs(leaser xcompression.ReadLeaser, logger *zap.Logger, clusterMajorVersion string, r io.Reader) ([]model.LogEntry, error) {
	return decodeGzip(leaser, r, func(reader io.Reader) ([]model.LogEntry, error) {
		if clusterMajorVersion == mongoDBMajorVersion4_2 {
			return decode4_2(logger.Named("console_decoder"), reader)
		}
		return decodeJSON(logger.Named("json_decoder"), reader)
	})
}

func decodeJSON(logger *zap.Logger, r io.Reader) ([]model.LogEntry, error) {
	scanner := bufio.NewScanner(r)
	var entries []model.LogEntry
	for {
		if !scanner.Scan() {
			// Scan failed; This might just be EOF, in which case Err will be nil, or it could be some other IO error.
			return entries, scanner.Err()
		}

		var entry model.LogEntry
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			logger.Error("Failed to parse log entry as JSON", zap.String("entry", scanner.Text()))
			continue
		}

		entry.Raw = scanner.Text()

		entries = append(entries, entry)
	}
}

var mongo4_2LogRegex = regexp.MustCompile(`^(?P<timestamp>\S+)\s+(?P<severity>\w+)\s+(?P<component>[\w-]+)\s+\[(?P<context>\S+)\]\s+(?P<message>.*)$`)

func decode4_2(logger *zap.Logger, r io.Reader) ([]model.LogEntry, error) {
	scanner := bufio.NewScanner(r)
	var entries []model.LogEntry
	for {
		if !scanner.Scan() {
			// Scan failed; This might just be EOF, in which case Err will be nil, or it could be some other IO error.
			return entries, scanner.Err()
		}

		submatches := mongo4_2LogRegex.FindStringSubmatch(scanner.Text())
		if len(submatches) != 6 {
			// Match failed for line; We will skip this line and continue processing others.
			logger.Error("Entry did not match regex", zap.String("entry", scanner.Text()))
			continue
		}

		entry := model.LogEntry{
			Timestamp: model.LogTimestamp{
				Date: submatches[1],
			},
			Severity:  submatches[2],
			Component: submatches[3],
			Context:   submatches[4],
			Message:   submatches[5],
			Raw:       submatches[0],
		}

		entries = append(entries, entry)
	}
}

func decodeAuditLogs(leaser xcompression.ReadLeaser, logger *zap.Logger, r io.Reader) ([]model.AuditLog, error) {
	return decodeGzip(leaser, r, func(reader io.Reader) ([]model.AuditLog, error) {
		return decodeAuditJSON(logger, reader)
	})
}

func decodeAuditJSON(logger *zap.Logger, r io.Reader) ([]model.AuditLog, error) {
	scanner := bufio.NewScanner(r)
	var entries []model.AuditLog
	for {
		if !scanner.Scan() {
			// Scan failed; This might just be EOF, in which case Err will be nil, or it could be some other IO error.
			return entries, scanner.Err()
		}

		var entry model.AuditLog
		if err := json.Unmarshal(scanner.Bytes(), &entry); err != nil {
			logger.Error("Failed to parse audit log entry as JSON", zap.String("entry", scanner.Text()))
			continue
		}

		entry.Raw = scanner.Text()

		entries = append(entries, entry)
	}
}

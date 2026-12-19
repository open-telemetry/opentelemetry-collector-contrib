// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package mongodbatlasreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbatlasreceiver"

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"regexp"

	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/common/boundedio"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/mongodbatlasreceiver/internal/model"
)

func decodeLogs(logger *zap.Logger, clusterMajorVersion string, r io.Reader) ([]model.LogEntry, error) {
	switch clusterMajorVersion {
	case mongoDBMajorVersion4_2:
		// 4.2 clusters use a console log format
		return decode4_2(logger.Named("console_decoder"), r)
	default:
		// All other versions use JSON logging
		return decodeJSON(logger.Named("json_decoder"), r)
	}
}

func decodeJSON(logger *zap.Logger, r io.Reader) ([]model.LogEntry, error) {
	var entries []model.LogEntry
	err := forEachLine(logger, r, func(line []byte) {
		var entry model.LogEntry
		if err := json.Unmarshal(line, &entry); err != nil {
			logger.Error("Failed to parse log entry as JSON", zap.ByteString("entry", line))
			return
		}

		entry.Raw = string(line)

		entries = append(entries, entry)
	})
	return entries, err
}

var mongo4_2LogRegex = regexp.MustCompile(`^(?P<timestamp>\S+)\s+(?P<severity>\w+)\s+(?P<component>[\w-]+)\s+\[(?P<context>\S+)\]\s+(?P<message>.*)$`)

func decode4_2(logger *zap.Logger, r io.Reader) ([]model.LogEntry, error) {
	var entries []model.LogEntry
	err := forEachLine(logger, r, func(line []byte) {
		submatches := mongo4_2LogRegex.FindStringSubmatch(string(line))
		if len(submatches) != 6 {
			// Match failed for line; We will skip this line and continue processing others.
			logger.Error("Entry did not match regex", zap.ByteString("entry", line))
			return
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
	})
	return entries, err
}

func decodeAuditJSON(logger *zap.Logger, r io.Reader) ([]model.AuditLog, error) {
	var entries []model.AuditLog
	err := forEachLine(logger, r, func(line []byte) {
		var entry model.AuditLog
		if err := json.Unmarshal(line, &entry); err != nil {
			logger.Error("Failed to parse audit log entry as JSON", zap.ByteString("entry", line))
			return
		}

		entry.Raw = string(line)

		entries = append(entries, entry)
	})
	return entries, err
}

// maxLogLineSize matches the filelog receiver's default max_log_size.
const maxLogLineSize = 1024 * 1024

var (
	// maxDecompressedLogSize bounds one decompressed log download.
	maxDecompressedLogSize int64 = 256 * 1024 * 1024

	errLogDownloadTooLarge = errors.New("decompressed log download exceeds size limit")
)

// forEachLine decompresses r and calls fn with each line without its line ending.
func forEachLine(logger *zap.Logger, r io.Reader, fn func(line []byte)) error {
	gzipReader, err := gzip.NewReader(r) //nolint:forbidigo // wrapped with boundedio.LimitReader below
	if err != nil {
		return err
	}

	br := bufio.NewReader(downloadLimitReader{boundedio.LimitReader(gzipReader, maxDecompressedLogSize)})
	for {
		line, err := boundedio.ReadLine(br, maxLogLineSize)
		switch {
		case errors.Is(err, errLogDownloadTooLarge):
			logger.Warn("Log download exceeds the size limit, skipping the rest of it", zap.Int64("limit_bytes", maxDecompressedLogSize))
			return nil
		case errors.Is(err, boundedio.ErrTooLarge):
			logger.Warn("Skipping log entry over the size limit", zap.Int("limit_bytes", maxLogLineSize))
			if errors.Is(err, io.EOF) {
				return nil
			}
			if err != boundedio.ErrTooLarge { //nolint:errorlint // a joined error carries a read error
				return err
			}
			continue
		case err != nil && !errors.Is(err, io.EOF):
			return err
		}

		if len(line) > 0 {
			line = bytes.TrimSuffix(line, []byte("\n"))
			fn(bytes.TrimSuffix(line, []byte("\r")))
		}
		if err != nil {
			return nil
		}
	}
}

// downloadLimitReader tells a too large download apart from a too long line.
type downloadLimitReader struct{ r io.Reader }

func (d downloadLimitReader) Read(p []byte) (int, error) {
	n, err := d.r.Read(p)
	if errors.Is(err, boundedio.ErrTooLarge) {
		err = errLogDownloadTooLarge
	}
	return n, err
}

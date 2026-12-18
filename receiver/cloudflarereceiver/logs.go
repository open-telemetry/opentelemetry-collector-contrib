// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cloudflarereceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cloudflarereceiver"

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/config/configcompression"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configoptional"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	rcvr "go.opentelemetry.io/collector/receiver"
	"go.opentelemetry.io/collector/receiver/receiverhelper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal/errorutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cloudflarereceiver/internal/metadata"
)

type logsReceiver struct {
	gzipLeaser        xcompression.ReadLeaser
	logger            *zap.Logger
	cfg               *LogsConfig
	serverConfig      *confighttp.ServerConfig
	server            *http.Server
	consumer          consumer.Logs
	wg                *sync.WaitGroup
	telemetrySettings component.TelemetrySettings
	id                component.ID // ID of the receiver component
	obsrecv           *receiverhelper.ObsReport
}

const secretHeaderName = "X-CF-Secret"

func newLogsReceiver(params rcvr.Settings, cfg *Config, consumer consumer.Logs) (*logsReceiver, error) {
	obsrecv, err := receiverhelper.NewObsReport(receiverhelper.ObsReportSettings{
		ReceiverID:             params.ID,
		Transport:              "http",
		ReceiverCreateSettings: params,
	})
	if err != nil {
		return nil, err
	}

	gzipLeaser, err := xcompression.NewReaderFactory().NewReadLeaser(configcompression.TypeGzip, configcompression.CompressionParams{})
	if err != nil {
		return nil, err
	}

	recv := &logsReceiver{
		gzipLeaser:        gzipLeaser,
		cfg:               &cfg.Logs,
		consumer:          consumer,
		logger:            params.Logger,
		wg:                &sync.WaitGroup{},
		obsrecv:           obsrecv,
		telemetrySettings: params.TelemetrySettings,
		id:                params.ID,
	}

	serverConfig := confighttp.NewDefaultServerConfig()
	serverConfig.NetAddr = confignet.AddrConfig{
		Endpoint:  recv.cfg.Endpoint,
		Transport: "tcp",
	}
	serverConfig.ReadHeaderTimeout = 20 * time.Second
	// confighttp decompresses the body and applies its own limit before
	// handleRequest runs. Without this value, it uses its 20MiB default.
	serverConfig.MaxRequestBodySize = recv.cfg.MaxRequestBodySize

	if tlsConfig := recv.cfg.TLS; tlsConfig != nil {
		serverConfig.TLS = configoptional.Some(*tlsConfig)
	}

	recv.serverConfig = &serverConfig

	return recv, nil
}

func (l *logsReceiver) Start(ctx context.Context, host component.Host) error {
	return l.startListening(ctx, host)
}

func (l *logsReceiver) Shutdown(ctx context.Context) error {
	l.logger.Debug("Shutting down server")
	if l.server != nil {
		err := l.server.Shutdown(ctx)
		if err != nil {
			return err
		}
	}

	l.logger.Debug("Waiting for shutdown to complete.")
	l.wg.Wait()
	return nil
}

func (l *logsReceiver) startListening(ctx context.Context, host component.Host) error {
	l.logger.Debug("starting receiver HTTP server")
	server, err := l.serverConfig.ToServer(
		ctx,
		host.GetExtensions(),
		l.telemetrySettings,
		http.HandlerFunc(l.handleRequest),
		confighttp.WithDecoder("gzip", l.decodeGzipBody),
	)
	if err != nil {
		return err
	}
	l.server = server

	listener, err := l.serverConfig.ToListener(ctx)
	if err != nil {
		return err
	}

	l.wg.Go(func() {
		if l.serverConfig.TLS.HasValue() {
			tlsConfig := l.serverConfig.TLS.Get()
			l.logger.Debug(
				"Starting ServeTLS",
				zap.String("address", l.serverConfig.NetAddr.Endpoint),
				zap.String("certfile", tlsConfig.CertFile),
				zap.String("keyfile", tlsConfig.KeyFile),
			)
		} else {
			l.logger.Debug(
				"Starting Serve",
				zap.String("address", l.serverConfig.NetAddr.Endpoint),
			)
		}

		err := server.Serve(listener)

		l.logger.Debug("Serve done")

		if !errors.Is(err, http.ErrServerClosed) {
			l.logger.Error("Serve failed", zap.Error(err))
			componentstatus.ReportStatus(host, componentstatus.NewFatalErrorEvent(err))
		}
	})
	return nil
}

func (l *logsReceiver) decodeGzipBody(body io.ReadCloser) (io.ReadCloser, error) {
	ready := make(chan xcompression.ResettableReader, 1)
	done := make(chan error, 1)
	release := make(chan struct{})
	// Keep the lease active until confighttp closes the decoded request body.
	// Reads happen on demand in the HTTP handler.
	go func() {
		done <- l.gzipLeaser.LeaseReader(func(reader xcompression.ResettableReader) error {
			if err := reader.Reset(body); err != nil {
				return err
			}
			ready <- reader
			<-release
			return reader.Close()
		})
	}()

	select {
	case reader := <-ready:
		return &decodedGzipBody{body: body, reader: reader, release: release, done: done}, nil
	case err := <-done:
		return nil, err
	}
}

type decodedGzipBody struct {
	body      io.ReadCloser
	mu        sync.Mutex
	reader    io.Reader
	release   chan struct{}
	done      <-chan error
	closeOnce sync.Once
	closeErr  error
}

func (b *decodedGzipBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reader == nil {
		return 0, io.ErrClosedPipe
	}
	return b.reader.Read(p)
}

func (b *decodedGzipBody) Close() error {
	b.closeOnce.Do(func() {
		var err error
		if !b.mu.TryLock() {
			// Interrupt a concurrent Read before waiting for the reader.
			err = b.body.Close()
			b.mu.Lock()
		}
		// Normal middleware cleanup runs after Read returns. Let the HTTP
		// server manage the wire body, whose Close can drain unread bytes.
		b.reader = nil
		b.mu.Unlock()
		close(b.release)
		b.closeErr = errors.Join(err, <-b.done)
	})
	return b.closeErr
}

func (l *logsReceiver) handleRequest(rw http.ResponseWriter, req *http.Request) {
	if l.cfg.Secret != "" {
		secretHeader := req.Header.Get(secretHeaderName)
		if secretHeader == "" {
			rw.WriteHeader(http.StatusUnauthorized)
			l.logger.Debug("Got payload with no Secret when it was specified in config, dropping...")
			return
		} else if !l.cfg.Secret.Equal(secretHeader) {
			rw.WriteHeader(http.StatusUnauthorized)
			l.logger.Debug("Got payload with invalid Secret, dropping...")
			return
		}
	}

	// Limit request body size
	req.Body = http.MaxBytesReader(rw, req.Body, l.cfg.MaxRequestBodySize)

	var payload []byte
	if req.Header.Get("Content-Encoding") == "gzip" {
		err := l.gzipLeaser.LeaseReader(func(reader xcompression.ResettableReader) error {
			if resetErr := reader.Reset(req.Body); resetErr != nil {
				return resetErr
			}
			defer reader.Close()
			// Read the decompressed response body. MaxBytesReader above bounds the
			// compressed bytes only, so the decompressed stream needs its own limit:
			// a small gzip payload can otherwise expand without bound. Read one byte
			// past the limit so exceeding it can be distinguished from meeting it.
			var decompressed io.Reader = reader
			if l.cfg.MaxRequestBodySize > 0 {
				decompressed = io.LimitReader(reader, l.cfg.MaxRequestBodySize+1)
			}
			var readErr error
			payload, readErr = io.ReadAll(decompressed)
			return readErr
		})
		if err != nil {
			rw.WriteHeader(http.StatusUnprocessableEntity)
			l.logger.Debug("Got payload with gzip, but failed to read", zap.Error(err))
			return
		}
		if l.cfg.MaxRequestBodySize > 0 && int64(len(payload)) > l.cfg.MaxRequestBodySize {
			rw.WriteHeader(http.StatusUnprocessableEntity)
			l.logger.Debug("Got gzip payload whose decompressed size exceeds max_request_body_size, dropping...",
				zap.Int64("max_request_body_size", l.cfg.MaxRequestBodySize),
				zap.String("remote", req.RemoteAddr))
			return
		}
	} else {
		var err error
		payload, err = io.ReadAll(req.Body)
		if err != nil {
			var sizeErr *http.MaxBytesError
			if req.ProtoMajor == 1 && errors.As(err, &sizeErr) {
				// Flush the rejection without draining the rest of the upload.
				rw.Header().Set("Connection", "close")
			}
			rw.WriteHeader(http.StatusUnprocessableEntity)
			l.logger.Debug("Failed to read alerts payload", zap.Error(err), zap.String("remote", req.RemoteAddr))
			return
		}
	}

	if string(payload) == "test" {
		l.logger.Info("Received test request from Cloudflare")
		rw.WriteHeader(http.StatusOK)
		return
	}

	logs, err := parsePayload(payload)
	if err != nil {
		rw.WriteHeader(http.StatusUnprocessableEntity)
		l.logger.Error("Failed to convert cloudflare request payload to maps", zap.Error(err))
		return
	}

	pLogs := l.processLogs(pcommon.NewTimestampFromTime(time.Now()), logs)
	obsCtx := l.obsrecv.StartLogsOp(req.Context())
	if err := l.consumer.ConsumeLogs(obsCtx, pLogs); err != nil {
		l.obsrecv.EndLogsOp(obsCtx, metadata.Type.String(), pLogs.LogRecordCount(), err)
		errorutil.HTTPError(rw, err)
		l.logger.Error("Failed to consumer alert as log", zap.Error(err))
		return
	}

	l.obsrecv.EndLogsOp(obsCtx, metadata.Type.String(), pLogs.LogRecordCount(), nil)
	rw.WriteHeader(http.StatusOK)
}

func parsePayload(payload []byte) ([]map[string]any, error) {
	lines := bytes.Split(payload, []byte("\n"))
	logs := make([]map[string]any, 0, len(lines))
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		var log map[string]any
		err := json.Unmarshal(line, &log)
		if err != nil {
			return logs, err
		}
		logs = append(logs, log)
	}
	return logs, nil
}

func (l *logsReceiver) processLogs(now pcommon.Timestamp, logs []map[string]any) plog.Logs {
	pLogs := plog.NewLogs()

	// Group logs by ZoneName field if it was configured so it can be used as a resource attribute
	groupedLogs := make(map[string][]map[string]any)
	for _, log := range logs {
		zone := ""
		if v, ok := log["ZoneName"]; ok {
			if stringV, ok := v.(string); ok {
				zone = stringV
			}
		}
		groupedLogs[zone] = append(groupedLogs[zone], log)
	}

	for zone, logGroup := range groupedLogs {
		resourceLogs := pLogs.ResourceLogs().AppendEmpty()
		if zone != "" {
			resource := resourceLogs.Resource()
			resource.Attributes().PutStr("cloudflare.zone", zone)
		}
		scopeLogs := resourceLogs.ScopeLogs().AppendEmpty()
		scopeLogs.Scope().SetName(metadata.ScopeName)

		for _, log := range logGroup {
			logRecord := scopeLogs.LogRecords().AppendEmpty()
			logRecord.SetObservedTimestamp(now)

			if v, ok := log[l.cfg.TimestampField]; ok {
				switch l.cfg.TimestampFormat {
				case "unix":
					var sec int64
					switch val := v.(type) {
					case int:
						sec = int64(val)
					case int64:
						sec = val
					case float64:
						sec = int64(val)
					case string:
						i, err := strconv.ParseInt(val, 10, 64)
						if err != nil {
							l.logger.Warn("unable to parse "+l.cfg.TimestampField+" as unix seconds", zap.Error(err), zap.String("value", val))
							continue
						}
						sec = i
					default:
						l.logger.Warn("unable to parse "+l.cfg.TimestampField, zap.String("unsupported type", fmt.Sprintf("%T", v)))
						continue
					}
					logRecord.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(sec, 0)))
				case "unixnano":
					var nano int64
					switch val := v.(type) {
					case int:
						nano = int64(val)
					case int64:
						nano = val
					case float64:
						nano = int64(val)
					case string:
						i, err := strconv.ParseInt(val, 10, 64)
						if err != nil {
							l.logger.Warn("unable to parse "+l.cfg.TimestampField+" as unixnano", zap.Error(err), zap.String("value", val))
							continue
						}
						nano = i
					default:
						l.logger.Warn("unable to parse "+l.cfg.TimestampField, zap.String("unsupported type", fmt.Sprintf("%T", v)))
						continue
					}
					logRecord.SetTimestamp(pcommon.NewTimestampFromTime(time.Unix(0, nano)))
				case "rfc3339":
					strVal, ok := v.(string)
					if !ok {
						l.logger.Warn("unable to parse "+l.cfg.TimestampField+" as rfc3339, not a string", zap.Any("value", v), zap.String("type", fmt.Sprintf("%T", v)))
						continue
					}
					ts, err := time.Parse(time.RFC3339, strVal)
					if err != nil {
						l.logger.Warn("unable to parse "+l.cfg.TimestampField+" as rfc3339", zap.Error(err), zap.String("value", strVal))
						continue
					}
					logRecord.SetTimestamp(pcommon.NewTimestampFromTime(ts))
				default:
					l.logger.Warn("unknown timestamp_format configuration", zap.String("timestamp_format", l.cfg.TimestampFormat))
				}
			} else {
				l.logger.Warn("unable to parse "+l.cfg.TimestampField, zap.Any("value", v))
			}

			if v, ok := log["EdgeResponseStatus"]; ok {
				sev := plog.SeverityNumberUnspecified
				switch v := v.(type) {
				case string:
					intV, err := strconv.ParseInt(v, 10, 64)
					if err != nil {
						l.logger.Warn("unable to parse EdgeResponseStatus", zap.Error(err), zap.String("value", v))
					} else {
						sev = severityFromStatusCode(intV)
					}
				case int64:
					sev = severityFromStatusCode(v)
				case float64:
					sev = severityFromStatusCode(int64(v))
				}
				if sev != plog.SeverityNumberUnspecified {
					logRecord.SetSeverityNumber(sev)
					logRecord.SetSeverityText(sev.String())
				}
			}

			attrs := logRecord.Attributes()
			for field, v := range log {
				attrName := field
				if len(l.cfg.Attributes) != 0 {
					// Only process fields that are in the config mapping
					mappedAttr, ok := l.cfg.Attributes[field]
					if !ok {
						// Skip fields not in mapping when we have a config
						continue
					}
					attrName = mappedAttr
				}
				// else if l.cfg.Attributes is empty, default to processing all fields with no renaming

				switch v := v.(type) {
				case string:
					attrs.PutStr(attrName, v)
				case int:
					attrs.PutInt(attrName, int64(v))
				case int64:
					attrs.PutInt(attrName, v)
				case float64:
					attrs.PutDouble(attrName, v)
				case bool:
					attrs.PutBool(attrName, v)
				case []any:
					if err := attrs.PutEmptySlice(attrName).FromRaw(v); err != nil {
						l.logger.Warn("unable to translate field to attribute, unsupported array value",
							zap.String("field", field),
							zap.Any("value", v),
							zap.Error(err))
					}
				case map[string]any:
					// Flatten the map and add each field with a prefixed key
					flattened := make(map[string]any)
					flattenMap(v, attrName+l.cfg.Separator, l.cfg.Separator, flattened)
					for k, val := range flattened {
						switch v := val.(type) {
						case string:
							attrs.PutStr(k, v)
						case int:
							attrs.PutInt(k, int64(v))
						case int64:
							attrs.PutInt(k, v)
						case float64:
							attrs.PutDouble(k, v)
						case bool:
							attrs.PutBool(k, v)
						case []any:
							if err := attrs.PutEmptySlice(k).FromRaw(v); err != nil {
								l.logger.Warn("unable to translate flattened field to attribute, unsupported array value",
									zap.String("field", k),
									zap.Any("value", v),
									zap.Error(err))
							}
						default:
							l.logger.Warn("unable to translate flattened field to attribute, unsupported type",
								zap.String("field", k),
								zap.Any("value", v),
								zap.String("type", fmt.Sprintf("%T", v)))
						}
					}
				default:
					l.logger.Warn("unable to translate field to attribute, unsupported type",
						zap.String("field", field),
						zap.Any("value", v),
						zap.String("type", fmt.Sprintf("%T", v)))
				}
			}

			err := logRecord.Body().SetEmptyMap().FromRaw(log)
			if err != nil {
				l.logger.Warn("unable to set body", zap.Error(err))
			}
		}
	}

	return pLogs
}

// severityFromStatusCode translates HTTP status code to OpenTelemetry severity number.
func severityFromStatusCode(statusCode int64) plog.SeverityNumber {
	switch {
	case statusCode < 300:
		return plog.SeverityNumberInfo
	case statusCode < 400:
		return plog.SeverityNumberInfo2
	case statusCode < 500:
		return plog.SeverityNumberWarn
	case statusCode < 600:
		return plog.SeverityNumberError
	default:
		return plog.SeverityNumberUnspecified
	}
}

// flattenMap recursively flattens a map[string]any into a single level map
// with keys joined by the specified separator
func flattenMap(input map[string]any, prefix, separator string, result map[string]any) {
	for k, v := range input {
		// Replace hyphens with underscores in the key. Content-Type becomes Content_Type
		k = strings.ReplaceAll(k, "-", "_")
		newKey := prefix + k
		switch val := v.(type) {
		case map[string]any:
			// Recursively flatten nested maps
			flattenMap(val, newKey+separator, separator, result)
		default:
			result[newKey] = v
		}
	}
}

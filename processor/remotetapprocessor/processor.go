// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package remotetapprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/remotetapprocessor"

import (
	"context"
	"crypto/fips140"
	"errors"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/component/componentstatus"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
	"go.opentelemetry.io/collector/processor"
	"go.uber.org/zap"
	"golang.org/x/net/websocket"
	"golang.org/x/time/rate"
)

type wsprocessor struct {
	config            *Config
	telemetrySettings component.TelemetrySettings
	server            *http.Server
	shutdownWG        sync.WaitGroup
	cs                *channelSet
	limiter           *rate.Limiter
}

var (
	logMarshaler    = &plog.JSONMarshaler{}
	metricMarshaler = &pmetric.JSONMarshaler{}
	traceMarshaler  = &ptrace.JSONMarshaler{}
)

func newProcessor(settings processor.Settings, config *Config) *wsprocessor {
	return &wsprocessor{
		config:            config,
		telemetrySettings: settings.TelemetrySettings,
		cs:                newChannelSet(),
		limiter:           rate.NewLimiter(config.Limit, int(config.Limit)),
	}
}

func (w *wsprocessor) Start(ctx context.Context, host component.Host) error {
	var err error
	var ln net.Listener
	ln, err = w.config.ServerConfig.ToListener(ctx)
	if err != nil {
		return fmt.Errorf("failed to bind to address %s: %w", w.config.ServerConfig.NetAddr.Endpoint, err)
	}
	w.server, err = w.config.ServerConfig.ToServer(ctx, host.GetExtensions(), w.telemetrySettings, http.HandlerFunc(w.serveWebSocket))
	if err != nil {
		return err
	}
	w.shutdownWG.Go(func() {
		if errHTTP := w.server.Serve(ln); !errors.Is(errHTTP, http.ErrServerClosed) && errHTTP != nil {
			componentstatus.ReportStatus(host, componentstatus.NewFatalErrorEvent(errHTTP))
		}
	})
	return nil
}

func (w *wsprocessor) serveWebSocket(rw http.ResponseWriter, req *http.Request) {
	fips140.WithoutEnforcement(func() {
		websocket.Server{Handler: w.handleConn}.ServeHTTP(rw, req)
	})
}

func (w *wsprocessor) handleConn(conn *websocket.Conn) {
	err := conn.SetDeadline(time.Time{})
	if err != nil {
		w.telemetrySettings.Logger.Debug("Error setting deadline", zap.Error(err))
		return
	}
	ch := make(chan []byte)
	idx := w.cs.add(ch)
	for bytes := range ch {
		_, err := conn.Write(bytes)
		if err != nil {
			w.telemetrySettings.Logger.Debug("websocket write error: %w", zap.Error(err))
			// writeBytes may be blocked sending on ch while holding the read lock,
			// so keep receiving until closeAndRemove can take the lock and close ch.
			go func() {
				for range ch {
				}
			}()
			w.cs.closeAndRemove(idx)
			break
		}
	}
}

func (w *wsprocessor) Shutdown(ctx context.Context) error {
	var err error

	if w.server != nil {
		err = w.server.Shutdown(ctx)
		w.shutdownWG.Wait()
	}

	// The processor's channelset is only modified by its server, so once
	// it's completely shutdown it's safe to shutdown the channelset itself.
	if w.cs != nil {
		w.cs.shutdown()
	}

	return err
}

func (w *wsprocessor) ConsumeMetrics(_ context.Context, md pmetric.Metrics) (pmetric.Metrics, error) {
	if w.limiter.Allow() {
		b, err := metricMarshaler.MarshalMetrics(md)
		if err != nil {
			w.telemetrySettings.Logger.Debug("Error serializing to JSON", zap.Error(err))
		} else {
			w.cs.writeBytes(b)
		}
	}

	return md, nil
}

func (w *wsprocessor) ConsumeLogs(_ context.Context, ld plog.Logs) (plog.Logs, error) {
	if w.limiter.Allow() {
		b, err := logMarshaler.MarshalLogs(ld)
		if err != nil {
			w.telemetrySettings.Logger.Debug("Error serializing to JSON", zap.Error(err))
		} else {
			w.cs.writeBytes(b)
		}
	}

	return ld, nil
}

func (w *wsprocessor) ConsumeTraces(_ context.Context, td ptrace.Traces) (ptrace.Traces, error) {
	if w.limiter.Allow() {
		b, err := traceMarshaler.MarshalTraces(td)
		if err != nil {
			w.telemetrySettings.Logger.Debug("Error serializing to JSON", zap.Error(err))
		} else {
			w.cs.writeBytes(b)
		}
	}

	return td, nil
}

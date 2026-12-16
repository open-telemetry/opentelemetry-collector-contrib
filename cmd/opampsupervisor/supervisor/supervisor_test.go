// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"text/template"
	"time"

	"github.com/google/uuid"
	"github.com/open-telemetry/opamp-go/client"
	"github.com/open-telemetry/opamp-go/client/types"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/open-telemetry/opamp-go/server"
	serverTypes "github.com/open-telemetry/opamp-go/server/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confighttp"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configtelemetry"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/collector/confmap/provider/envprovider"
	"go.opentelemetry.io/collector/confmap/provider/fileprovider"
	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/service/telemetry/otelconftelemetry"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace/noop"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
	"google.golang.org/protobuf/proto"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/internal/testutil"
	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/commander"
	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/telemetry"
)

const configTemplate = `
server:
  endpoint: ws://localhost/v1/opamp
  tls:
    insecure: true

capabilities:
  reports_effective_config: true
  reports_own_metrics: true
  reports_own_logs: true
  reports_own_traces: true
  reports_health: true
  accepts_remote_config: true
  accepts_restart_command: true

storage:
  directory: %s

agent:
  executable: %s
`

const configTemplateWithTelemetrySettings = `
server:
  endpoint: ws://localhost/v1/opamp
  tls:
    insecure: true

capabilities:
  reports_effective_config: true
  reports_own_metrics: true
  reports_health: true
  accepts_remote_config: true
  accepts_restart_command: true

storage:
  directory: %s

agent:
  executable: %s

telemetry:
  traces:
    processors:
      - batch:
          exporter:
            otlp:
              protocol: http/protobuf
              endpoint: https://backend:4317
  metrics:
    readers:
      - periodic:
          exporter:
            otlp:
              protocol: http/protobuf
              endpoint: http://localhost:14317
  logs:
    level: info
    processors:
      - batch:
          exporter:
            otlp:
              protocol: http/protobuf
              endpoint: https://backend:4317
`

func setupSupervisorConfig(t *testing.T, configuration string) config.Supervisor {
	t.Helper()

	tmpDir := t.TempDir()

	executablePath := filepath.Join(tmpDir, "binary")
	err := os.WriteFile(executablePath, []byte{}, 0o600)
	require.NoError(t, err)
	configuration = fmt.Sprintf(configuration, filepath.Join(tmpDir, "storage"), executablePath)

	cfgPath := filepath.Join(tmpDir, "config.yaml")
	err = os.WriteFile(cfgPath, []byte(configuration), 0o600)
	require.NoError(t, err)

	cfg, err := config.Load(cfgPath)
	require.NoError(t, err)

	err = confmap.Validate(cfg)
	require.NoError(t, err)

	t.Cleanup(func() {
		require.NoError(t, os.Chmod(tmpDir, 0o700))
		require.NoError(t, os.RemoveAll(tmpDir))
	})

	return cfg
}

func newNopTelemetrySettings() telemetrySettings {
	return telemetrySettings{
		TelemetrySettings: component.TelemetrySettings{
			Logger:         zap.NewNop(),
			TracerProvider: noop.NewTracerProvider(),
			Resource:       pcommon.NewResource(),
		},
	}
}

func Test_NewSupervisor(t *testing.T) {
	cfg := setupSupervisorConfig(t, configTemplate)
	supervisor, err := NewSupervisor(t.Context(), zap.L(), cfg)
	require.NoError(t, err)
	require.NotNil(t, supervisor)
}

func Test_NewSupervisorWithTelemetrySettings(t *testing.T) {
	cfg := setupSupervisorConfig(t, configTemplateWithTelemetrySettings)
	supervisor, err := NewSupervisor(t.Context(), zap.L(), cfg)
	require.NoError(t, err)
	require.NotNil(t, supervisor)
	require.NotEmpty(t, supervisor.telemetrySettings)
	require.NotNil(t, supervisor.telemetrySettings.MeterProvider)
	require.NotNil(t, supervisor.telemetrySettings.TracerProvider)
	require.NotNil(t, supervisor.telemetrySettings.Logger)
	require.NotNil(t, supervisor.telemetrySettings.loggerProvider)

	supervisor.runCtx, supervisor.runCtxCancel = context.WithCancel(t.Context())

	supervisor.Shutdown()
}

func Test_NewSupervisorFailedStorageCreation(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping test on Windows because chmod doesn't affect permissions on Windows, so this test won't work.")
	}
	cfg := setupSupervisorConfig(t, configTemplate)

	dir := filepath.Dir(cfg.Storage.Directory)
	require.NoError(t, os.Chmod(dir, 0o500))

	supervisor, err := NewSupervisor(t.Context(), zap.L(), cfg)
	require.Error(t, err)
	require.ErrorContains(t, err, "error creating storage dir")
	require.Nil(t, supervisor)
}

func TestSupervisorStartCompletesInterruptedConfigBeforeCollectorFailure(t *testing.T) {
	cfg := newTestSupervisorConfig(t)
	cfg.Capabilities.AcceptsRemoteConfig = true
	statePath := filepath.Join(cfg.Storage.Directory, persistentStateFileName)
	state, err := createNewPersistentState(statePath, "", zap.NewNop())
	require.NoError(t, err)
	require.NoError(t, state.SetLastRemoteConfigStatus(&protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: []byte("H1"),
		Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING,
	}))

	s, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
	require.NoError(t, err)
	t.Cleanup(s.Shutdown)
	// The configured executable cannot start, and no effective.yaml exists.
	require.Error(t, s.Start(t.Context()))

	state, err = loadPersistentState(statePath, zap.NewNop())
	require.NoError(t, err)
	status := state.GetLastRemoteConfigStatus()
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, status.Status)
	require.Equal(t, []byte("H1"), status.LastRemoteConfigHash)
	require.Contains(t, status.ErrorMessage, "interrupted")
}

func TestSupervisorStartRestoresRemoteConfigStatus(t *testing.T) {
	applying := &protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: []byte("H1"),
		Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING,
	}
	for _, tt := range []struct {
		name        string
		status      *protobufs.RemoteConfigStatus
		rollback    bool
		lastWorking bool
		empty       bool
		noRemote    bool
	}{
		{name: "rollback disabled", status: applying},
		{name: "rollback disabled with last working", status: applying, lastWorking: true},
		{name: "rollback enabled without last working", status: applying, rollback: true},
		{name: "rollback enabled with last working", status: applying, rollback: true, lastWorking: true},
		{name: "empty config", status: applying, empty: true},
		{name: "no remote or effective config", status: applying, noRemote: true},
		{name: "applied", status: &protobufs.RemoteConfigStatus{
			LastRemoteConfigHash: []byte("H1"),
			Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED,
		}},
		{name: "failed", status: &protobufs.RemoteConfigStatus{
			LastRemoteConfigHash: []byte("H1"),
			Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED,
			ErrorMessage:         "previous failure",
		}},
		{name: "no saved status"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := newTestSupervisorConfig(t)
			cfg.Capabilities.AcceptsRemoteConfig = true
			cfg.Agent.Executable = os.Args[0]
			cfg.Agent.Env = map[string]string{supervisorRestartHelperEnv: "opamp"}
			cfg.Agent.BootstrapTimeout = 5 * time.Second
			cfg.Agent.StopGracePeriod = 50 * time.Millisecond
			cfg.Agent.AutomaticConfigRollback = tt.rollback
			statePath := filepath.Join(cfg.Storage.Directory, persistentStateFileName)
			state, err := createNewPersistentState(statePath, "", zap.NewNop())
			require.NoError(t, err)
			if tt.status != nil {
				require.NoError(t, state.SetLastRemoteConfigStatus(tt.status))
			}
			remote := &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("H1"),
				Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("receivers:\n  nop/H1: {}\n")},
				}},
			}
			if tt.empty {
				remote.Config = nil
			}
			configs := map[string]*protobufs.AgentRemoteConfig{}
			if !tt.noRemote {
				configs[lastRecvRemoteConfigFile] = remote
				require.NoError(t, os.WriteFile(filepath.Join(cfg.Storage.Directory, agentConfigFileName), []byte("receivers:\n  nop/H1: {}\n"), 0o600))
			}
			if tt.lastWorking {
				configs[lastWorkingRemoteConfigFile] = &protobufs.AgentRemoteConfig{
					ConfigHash: []byte("working"),
					Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
						"": {Body: []byte("receivers:\n  nop/working: {}\n")},
					}},
				}
			}
			for file, remoteConfig := range configs {
				data, marshalErr := proto.Marshal(remoteConfig)
				require.NoError(t, marshalErr)
				require.NoError(t, os.WriteFile(filepath.Join(cfg.Storage.Directory, file), data, 0o600))
			}

			want := tt.status
			if tt.status.GetStatus() == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING {
				want = &protobufs.RemoteConfigStatus{
					LastRemoteConfigHash: []byte("H1"),
					Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED,
				}
			}
			for restart := range 2 {
				endpoint, messages := newConfigStatusTestServer(t)
				cfg.Server.Endpoint = endpoint
				s, newErr := NewSupervisor(t.Context(), zap.NewNop(), cfg)
				require.NoError(t, newErr)
				var reported *protobufs.RemoteConfigStatus
				func() {
					defer s.Shutdown()
					startErr := s.Start(t.Context())
					if startErr != nil {
						logBytes, _ := os.ReadFile(filepath.Join(cfg.Storage.Directory, agentLogFileName))
						t.Logf("agent log: %s", logBytes)
					}
					require.NoError(t, startErr)
					select {
					case message := <-messages:
						status := message.RemoteConfigStatus
						reported = status
						if want == nil {
							require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_UNSET, status.GetStatus())
							require.Empty(t, status.GetLastRemoteConfigHash())
							require.Empty(t, status.GetErrorMessage())
						} else {
							require.NotNil(t, status)
							require.Equal(t, want.Status, status.Status)
							require.Equal(t, want.LastRemoteConfigHash, status.LastRemoteConfigHash)
							if tt.status == applying {
								require.Contains(t, status.ErrorMessage, "interrupted")
							} else {
								require.Equal(t, want.ErrorMessage, status.ErrorMessage)
							}
						}
					case <-time.After(5 * time.Second):
						t.Fatalf("restart %d: no OpAMP status received", restart)
					}

					if !tt.noRemote && !tt.empty {
						data, readErr := os.ReadFile(s.agentConfigFilePath())
						require.NoError(t, readErr)
						if tt.rollback && tt.lastWorking {
							require.Contains(t, string(data), "nop/working")
							require.NotContains(t, string(data), "nop/H1")
						} else {
							require.Contains(t, string(data), "nop/H1")
						}
					}
				}()
				state, err = loadPersistentState(statePath, zap.NewNop())
				require.NoError(t, err)
				saved := state.GetLastRemoteConfigStatus()
				if want == nil {
					require.Nil(t, saved)
				} else {
					require.True(t, proto.Equal(reported, saved), "restart %d: persisted status got %v, want %v", restart, saved, reported)
				}
			}
		})
	}
}

func TestSupervisorStartPreservesNewRemoteConfigStatus(t *testing.T) {
	for _, interrupted := range []bool{true, false} {
		t.Run(fmt.Sprintf("interrupted=%t", interrupted), func(t *testing.T) {
			endpoint, messages := newConfigStatusTestServer(t)
			cfg := newTestSupervisorConfig(t)
			cfg.Capabilities.AcceptsRemoteConfig = true
			cfg.Server.Endpoint = endpoint
			cfg.Agent.Executable = os.Args[0]
			cfg.Agent.Env = map[string]string{supervisorRestartHelperEnv: "opamp"}
			cfg.Agent.BootstrapTimeout = 5 * time.Second
			cfg.Agent.StopGracePeriod = 50 * time.Millisecond
			cfg.Agent.ConfigApplyTimeout = time.Minute
			statePath := filepath.Join(cfg.Storage.Directory, persistentStateFileName)
			state, err := createNewPersistentState(statePath, "", zap.NewNop())
			require.NoError(t, err)
			if interrupted {
				require.NoError(t, state.SetLastRemoteConfigStatus(&protobufs.RemoteConfigStatus{
					LastRemoteConfigHash: []byte("H1"),
					Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING,
				}))
			}
			core, logs := observer.New(zap.DebugLevel)
			s, err := NewSupervisor(t.Context(), zap.New(core), cfg)
			require.NoError(t, err)
			// Hold startup after the client connects, before the initial config is loaded.
			s.configWriteMu.Lock()
			unlock := sync.OnceFunc(s.configWriteMu.Unlock)
			started := make(chan struct{})
			var startErr error
			go func() {
				startErr = s.Start(t.Context())
				close(started)
			}()
			t.Cleanup(func() {
				unlock()
				<-started
				s.Shutdown()
			})
			select {
			case message := <-messages:
				if interrupted {
					require.Equal(t, []byte("H1"), message.GetRemoteConfigStatus().GetLastRemoteConfigHash())
					require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, message.GetRemoteConfigStatus().GetStatus())
				} else {
					require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_UNSET, message.GetRemoteConfigStatus().GetStatus())
					require.Empty(t, message.GetRemoteConfigStatus().GetLastRemoteConfigHash())
					require.Empty(t, message.GetRemoteConfigStatus().GetErrorMessage())
				}
			case <-time.After(10 * time.Second):
				t.Fatal("Supervisor did not connect during startup")
			}
			// Wait for the internal server to finish initializing the port used in config composition.
			require.Eventually(t, func() bool {
				return logs.FilterMessage("OpAMP server started.").Len() > 0
			}, 5*time.Second, 10*time.Millisecond)
			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("H2"),
				Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("receivers:\n  nop/H2: {}\n")},
				}},
			}})
			unlock()
			select {
			case <-started:
				require.NoError(t, startErr)
			case <-time.After(10 * time.Second):
				t.Fatal("Supervisor startup did not complete")
			}
			state, err = loadPersistentState(statePath, zap.NewNop())
			require.NoError(t, err)
			status := state.GetLastRemoteConfigStatus()
			require.Equal(t, []byte("H2"), status.LastRemoteConfigHash)
			require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING, status.Status)
			require.Empty(t, status.ErrorMessage)
			require.Eventually(t, func() bool {
				select {
				case message := <-messages:
					return proto.Equal(status, message.RemoteConfigStatus)
				default:
					return false
				}
			}, 5*time.Second, 10*time.Millisecond, "server did not receive APPLYING for H2")
		})
	}
}

func TestSupervisorAppliesRemoteConfigAfterFailedWrite(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Relies on SIGHUP and on file permissions to make writing the config fail")
	}
	if os.Geteuid() == 0 {
		t.Skip("File permissions do not stop root from writing the config")
	}

	newRemoteConfig := func(hash, receiver string) *protobufs.AgentRemoteConfig {
		return &protobufs.AgentRemoteConfig{
			ConfigHash: []byte(hash),
			Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
				"": {Body: []byte("receivers:\n  " + receiver + ": {}\n")},
			}},
		}
	}

	for _, hupReload := range []bool{true, false} {
		for _, retry := range []struct {
			name     string
			hash     string
			receiver string
		}{
			{name: "same config", hash: "H2", receiver: "nop/b"},
			{name: "previous config", hash: "H3", receiver: "nop/a"},
		} {
			t.Run(fmt.Sprintf("hup_reload=%t/%s", hupReload, retry.name), func(t *testing.T) {
				endpoint, messages := newConfigStatusTestServer(t)
				cfg := newTestSupervisorConfig(t)
				cfg.Capabilities.AcceptsRemoteConfig = true
				cfg.Server.Endpoint = endpoint
				cfg.Agent.Executable = os.Args[0]
				cfg.Agent.Env = map[string]string{
					supervisorRestartHelperEnv: "opamp-healthy",
					// The race detector delays the exit of the agent process by a second by
					// default, which outlasts the stop grace period when it is restarted.
					"GORACE": "atexit_sleep_ms=0",
				}
				cfg.Agent.BootstrapTimeout = 5 * time.Second
				cfg.Agent.UseHUPConfigReload = hupReload
				reported := recordRemoteConfigStatuses(t, messages)

				s, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
				require.NoError(t, err)
				require.NoError(t, s.Start(t.Context()))
				t.Cleanup(s.Shutdown)
				agentConfigContains := func(receiver string) bool {
					data, readErr := os.ReadFile(s.agentConfigFilePath())
					require.NoError(t, readErr)
					return strings.Contains(string(data), receiver)
				}

				s.onMessage(t.Context(), &types.MessageData{RemoteConfig: newRemoteConfig("HA", "nop/a")})
				require.Eventually(t, reported("HA", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED), 10*time.Second, 20*time.Millisecond)

				// Writing config B fails, so the agent keeps running config A.
				require.NoError(t, os.Chmod(s.agentConfigFilePath(), 0o400))
				s.onMessage(t.Context(), &types.MessageData{RemoteConfig: newRemoteConfig("H1", "nop/b")})
				require.Eventually(t, reported("H1", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED), 10*time.Second, 20*time.Millisecond)

				// Health from the agent running config A must not report config B as applied.
				require.Never(t, reported("H1", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED), 2*cfg.Agent.ConfigApplyTimeout, 50*time.Millisecond)
				require.True(t, agentConfigContains("nop/a"))

				require.NoError(t, os.Chmod(s.agentConfigFilePath(), 0o600))
				s.onMessage(t.Context(), &types.MessageData{RemoteConfig: newRemoteConfig(retry.hash, retry.receiver)})
				require.Eventually(t, reported(retry.hash, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED), 10*time.Second, 20*time.Millisecond)
				require.True(t, agentConfigContains(retry.receiver))
			})
		}
	}
}

func TestSupervisorKeepsStatusOfRemoteConfigReceivedWhileStopping(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Relies on SIGHUP and on interrupting the agent")
	}

	emptyConfig := &protobufs.AgentConfigMap{}
	nopConfig := &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
		"": {Body: []byte("receivers:\n  nop/b: {}\n")},
	}}
	for _, tt := range []struct {
		name      string
		hupReload bool
		// stopping is a config that stops the agent, which takes a second to exit once
		// interrupted. HUP reload stops the agent only for an empty config.
		stopping *protobufs.AgentConfigMap
		// queued, when set, is received while the agent is stopping, so it is applied
		// once the agent has stopped.
		queued *protobufs.AgentConfigMap
	}{
		{name: "hup_reload=true", hupReload: true, stopping: emptyConfig},
		{name: "hup_reload=false", stopping: emptyConfig},
		{name: "hup_reload=true/config queued", hupReload: true, stopping: emptyConfig, queued: nopConfig},
		{name: "hup_reload=false/config queued", stopping: emptyConfig, queued: nopConfig},
		{name: "hup_reload=false/empty config queued", stopping: nopConfig, queued: emptyConfig},
	} {
		t.Run(tt.name, func(t *testing.T) {
			endpoint, messages := newConfigStatusTestServer(t)
			stopMarker := filepath.Join(t.TempDir(), "stopping")
			cfg := newTestSupervisorConfig(t)
			cfg.Capabilities.AcceptsRemoteConfig = true
			cfg.Server.Endpoint = endpoint
			cfg.Agent.Executable = os.Args[0]
			cfg.Agent.Env = map[string]string{
				supervisorRestartHelperEnv: "opamp-healthy",
				supervisorStopMarkerEnv:    stopMarker,
				// The race detector delays the exit of the agent process by a second by
				// default, which outlasts the stop grace period when it is restarted.
				"GORACE": "atexit_sleep_ms=0",
			}
			cfg.Agent.BootstrapTimeout = 5 * time.Second
			cfg.Agent.StopGracePeriod = 5 * time.Second
			cfg.Agent.UseHUPConfigReload = tt.hupReload
			reported := recordRemoteConfigStatuses(t, messages)

			s, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
			require.NoError(t, err)
			require.NoError(t, s.Start(t.Context()))
			t.Cleanup(s.Shutdown)

			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HA"),
				Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("receivers:\n  nop: {}\n")},
				}},
			}})
			require.Eventually(t, reported("HA", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED), 10*time.Second, 20*time.Millisecond)

			require.NoError(t, os.RemoveAll(stopMarker))
			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HS"),
				Config:     tt.stopping,
			}})
			require.Eventually(t, func() bool {
				_, statErr := os.Stat(stopMarker)
				return statErr == nil
			}, 10*time.Second, 10*time.Millisecond)

			lastValid, lastValidHash := tt.stopping, "HS"
			if tt.queued != nil {
				s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
					ConfigHash: []byte("HQ"),
					Config:     tt.queued,
				}})
				lastValid, lastValidHash = tt.queued, "HQ"
			}

			// An invalid config arrives while the agent is still stopping.
			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HB"),
				Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("receivers: [\n")},
				}},
			}})
			require.Eventually(t, reported("HB", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED), 10*time.Second, 20*time.Millisecond)

			// Once the agent runs the last valid config, its result must not have been
			// reported with the invalid config's hash.
			require.Eventually(t, func() bool {
				s.remoteConfigMu.Lock()
				defer s.remoteConfigMu.Unlock()
				return s.appliedConfig.status == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED &&
					s.appliedConfig.config != nil && string(s.appliedConfig.config.remoteConfig.GetConfigHash()) == lastValidHash
			}, 10*time.Second, 20*time.Millisecond)
			require.Never(t, reported("HB", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED), time.Second, 50*time.Millisecond)
			lastStatus := s.persistentState.GetLastRemoteConfigStatus()
			require.Equal(t, "HB", string(lastStatus.GetLastRemoteConfigHash()))
			require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, lastStatus.GetStatus())

			// The agent runs the last valid config, so receiving it again is reported as
			// applied.
			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HL"),
				Config:     lastValid,
			}})
			require.Eventually(t, reported("HL", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED), 5*time.Second, 20*time.Millisecond)
		})
	}
}

func TestSupervisorKeepsStatusOfRemoteConfigReceivedBeforeRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Relies on removing the executable of a running agent")
	}

	endpoint, messages := newConfigStatusTestServer(t)
	// The agent runs from a copy of the test binary, so that removing the copy makes the
	// restart after a crash fail.
	executable := filepath.Join(t.TempDir(), "agent")
	binary, err := os.ReadFile(os.Args[0])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(executable, binary, 0o600))
	require.NoError(t, os.Chmod(executable, 0o700))
	pidFile := filepath.Join(t.TempDir(), "agent.pid")
	cfg := newTestSupervisorConfig(t)
	cfg.Capabilities.AcceptsRemoteConfig = true
	cfg.Server.Endpoint = endpoint
	cfg.Agent.Executable = executable
	cfg.Agent.Env = map[string]string{
		supervisorRestartHelperEnv: "opamp-healthy",
		supervisorPIDFileEnv:       pidFile,
		// The race detector delays the exit of the agent process by a second by
		// default, which outlasts the stop grace period when it is restarted.
		"GORACE": "atexit_sleep_ms=0",
	}
	cfg.Agent.BootstrapTimeout = 5 * time.Second
	received := recordAgentToServer(t, messages)

	s, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
	require.NoError(t, err)
	require.NoError(t, s.Start(t.Context()))
	t.Cleanup(s.Shutdown)

	s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
		ConfigHash: []byte("HA"),
		Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
			"": {Body: []byte("receivers:\n  nop: {}\n")},
		}},
	}})
	require.Eventually(t, received(hasRemoteConfigStatus("HA", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED)), 10*time.Second, 20*time.Millisecond)

	// An invalid config is rejected, and the agent keeps running the previous one.
	s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
		ConfigHash: []byte("HB"),
		Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
			"": {Body: []byte("receivers: [\n")},
		}},
	}})
	require.Eventually(t, received(hasRemoteConfigStatus("HB", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED)), 10*time.Second, 20*time.Millisecond)

	// The agent crashes, and the restart after the backoff cannot start it again.
	require.NoError(t, os.Remove(executable))
	killTestAgent(t, pidFile)
	require.Eventually(t, received(func(message *protobufs.AgentToServer) bool {
		return strings.HasPrefix(message.GetHealth().GetLastError(), "cannot start the agent")
	}), 15*time.Second, 50*time.Millisecond)

	// The failed restart is a result for the replaced config, so the invalid config keeps
	// its own status.
	require.Never(t, received(func(message *protobufs.AgentToServer) bool {
		return strings.HasPrefix(message.GetRemoteConfigStatus().GetErrorMessage(), "cannot start the agent")
	}), 2*time.Second, 50*time.Millisecond)
	lastStatus := s.persistentState.GetLastRemoteConfigStatus()
	require.Equal(t, "HB", string(lastStatus.GetLastRemoteConfigHash()))
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, lastStatus.GetStatus())
}

func TestSupervisorDoesNotReapplyRemoteConfigReceivedAgainWhileApplying(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Relies on SIGHUP")
	}

	for _, hupReload := range []bool{true, false} {
		t.Run(fmt.Sprintf("hup_reload=%t", hupReload), func(t *testing.T) {
			endpoint, messages := newConfigStatusTestServer(t)
			pidFile := filepath.Join(t.TempDir(), "agent.pid")
			cfg := newTestSupervisorConfig(t)
			cfg.Capabilities.AcceptsRemoteConfig = true
			cfg.Server.Endpoint = endpoint
			cfg.Agent.Executable = os.Args[0]
			cfg.Agent.Env = map[string]string{
				supervisorRestartHelperEnv: "opamp-healthy",
				supervisorPIDFileEnv:       pidFile,
				// The race detector delays the exit of the agent process by a second by
				// default, which outlasts the stop grace period when it is restarted.
				"GORACE": "atexit_sleep_ms=0",
			}
			cfg.Agent.BootstrapTimeout = 5 * time.Second
			// Leaves time to receive the config again before it is confirmed.
			cfg.Agent.ConfigApplyTimeout = 2 * time.Second
			cfg.Agent.UseHUPConfigReload = hupReload
			reported := recordRemoteConfigStatuses(t, messages)

			s, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
			require.NoError(t, err)
			require.NoError(t, s.Start(t.Context()))
			t.Cleanup(s.Shutdown)
			configB := &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
				"": {Body: []byte("receivers:\n  nop/b: {}\n")},
			}}

			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HA"),
				Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("receivers:\n  nop/a: {}\n")},
				}},
			}})
			require.Eventually(t, reported("HA", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED), 10*time.Second, 20*time.Millisecond)

			// The agent is given config B: written, then reloaded or restarted.
			pidA := testAgentPID(pidFile)
			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HB"),
				Config:     configB,
			}})
			require.Eventually(t, func() bool {
				data, readErr := os.ReadFile(s.agentConfigFilePath())
				pid := testAgentPID(pidFile)
				return readErr == nil && strings.Contains(string(data), "nop/b") && (hupReload || (pid != "" && pid != pidA))
			}, 10*time.Second, 20*time.Millisecond)
			pidB := testAgentPID(pidFile)
			written, err := os.Stat(s.agentConfigFilePath())
			require.NoError(t, err)

			// The server sends config B again before it is confirmed, with the same hash and
			// with a new one.
			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HB"),
				Config:     configB,
			}})
			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HB2"),
				Config:     configB,
			}})
			require.Eventually(t, reported("HB2", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED), 10*time.Second, 20*time.Millisecond)

			// The agent was given config B only once.
			require.Equal(t, pidB, testAgentPID(pidFile))
			rewritten, err := os.Stat(s.agentConfigFilePath())
			require.NoError(t, err)
			require.True(t, written.ModTime().Equal(rewritten.ModTime()), "the agent config was written again")
		})
	}
}

func TestSupervisorRestartsAgentWhenApplyFailsDuringRestartBackoff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Relies on SIGHUP and on file permissions to make writing the config fail")
	}
	if os.Geteuid() == 0 {
		t.Skip("File permissions do not stop root from writing the config")
	}

	for _, hupReload := range []bool{true, false} {
		t.Run(fmt.Sprintf("hup_reload=%t", hupReload), func(t *testing.T) {
			endpoint, messages := newConfigStatusTestServer(t)
			pidFile := filepath.Join(t.TempDir(), "agent.pid")
			cfg := newTestSupervisorConfig(t)
			cfg.Capabilities.AcceptsRemoteConfig = true
			cfg.Server.Endpoint = endpoint
			cfg.Agent.Executable = os.Args[0]
			cfg.Agent.Env = map[string]string{
				supervisorRestartHelperEnv: "opamp-healthy",
				supervisorPIDFileEnv:       pidFile,
				// The race detector delays the exit of the agent process by a second by
				// default, which outlasts the stop grace period when it is restarted.
				"GORACE": "atexit_sleep_ms=0",
			}
			cfg.Agent.BootstrapTimeout = 5 * time.Second
			cfg.Agent.UseHUPConfigReload = hupReload
			received := recordAgentToServer(t, messages)

			s, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
			require.NoError(t, err)
			require.NoError(t, s.Start(t.Context()))
			t.Cleanup(s.Shutdown)

			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HA"),
				Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("receivers:\n  nop/a: {}\n")},
				}},
			}})
			require.Eventually(t, received(hasRemoteConfigStatus("HA", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED)), 10*time.Second, 20*time.Millisecond)

			// The agent crashes, and waits for the restart backoff.
			pidA := testAgentPID(pidFile)
			killTestAgent(t, pidFile)
			require.Eventually(t, received(func(message *protobufs.AgentToServer) bool {
				return strings.Contains(message.GetHealth().GetLastError(), "exited unexpectedly")
			}), 10*time.Second, 20*time.Millisecond)

			// Writing config B fails during the backoff, then the config file becomes
			// writable again.
			require.NoError(t, os.Chmod(s.agentConfigFilePath(), 0o400))
			s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
				ConfigHash: []byte("HB"),
				Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("receivers:\n  nop/b: {}\n")},
				}},
			}})
			require.Eventually(t, received(hasRemoteConfigStatus("HB", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED)), 10*time.Second, 20*time.Millisecond)
			require.NoError(t, os.Chmod(s.agentConfigFilePath(), 0o600))

			// The agent is still restarted after the backoff, with config A.
			require.Eventually(t, func() bool {
				pid := testAgentPID(pidFile)
				return pid != "" && pid != pidA
			}, 15*time.Second, 50*time.Millisecond)
			data, err := os.ReadFile(s.agentConfigFilePath())
			require.NoError(t, err)
			require.Contains(t, string(data), "nop/a")
			require.False(t, received(hasRemoteConfigStatus("HB", protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED))())
		})
	}
}

func TestSupervisorReportsStartupConfigReceivedAgainAsApplied(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Relies on interrupting the agent")
	}

	endpoint, messages := newConfigStatusTestServer(t)
	pidFile := filepath.Join(t.TempDir(), "agent.pid")
	cfg := newTestSupervisorConfig(t)
	cfg.Capabilities.AcceptsRemoteConfig = true
	cfg.Server.Endpoint = endpoint
	cfg.Agent.Executable = os.Args[0]
	cfg.Agent.Env = map[string]string{
		supervisorRestartHelperEnv: "opamp-healthy",
		supervisorPIDFileEnv:       pidFile,
		// The race detector delays the exit of the agent process by a second by
		// default, which outlasts the stop grace period when it is restarted.
		"GORACE": "atexit_sleep_ms=0",
	}
	cfg.Agent.BootstrapTimeout = 5 * time.Second
	received := recordAgentToServer(t, messages)

	// The Supervisor starts with a remote config it received and applied before.
	startupConfig := &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{
		"": {Body: []byte("receivers:\n  nop/a: {}\n")},
	}}
	data, err := proto.Marshal(&protobufs.AgentRemoteConfig{ConfigHash: []byte("HA"), Config: startupConfig})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(cfg.Storage.Directory, lastRecvRemoteConfigFile), data, 0o600))
	state, err := createNewPersistentState(filepath.Join(cfg.Storage.Directory, persistentStateFileName), "", zap.NewNop())
	require.NoError(t, err)
	require.NoError(t, state.SetLastRemoteConfigStatus(&protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: []byte("HA"),
		Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED,
	}))

	s, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
	require.NoError(t, err)
	require.NoError(t, s.Start(t.Context()))
	t.Cleanup(s.Shutdown)
	// The agent reports healthy after it writes its process ID. The agent run for the
	// bootstrap info writes one too, but it has exited before the Supervisor connects.
	require.Eventually(t, received(func(message *protobufs.AgentToServer) bool {
		return message.GetHealth().GetHealthy()
	}), 10*time.Second, 20*time.Millisecond)
	pid := testAgentPID(pidFile)

	// The server sends the same config with a new hash. The agent runs it already, so it
	// is reported as applied at once, without restarting the agent.
	s.onMessage(t.Context(), &types.MessageData{RemoteConfig: &protobufs.AgentRemoteConfig{
		ConfigHash: []byte("HA2"),
		Config:     startupConfig,
	}})
	lastStatus := s.persistentState.GetLastRemoteConfigStatus()
	require.Equal(t, "HA2", string(lastStatus.GetLastRemoteConfigHash()))
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, lastStatus.GetStatus())
	require.Never(t, func() bool { return testAgentPID(pidFile) != pid }, time.Second, 50*time.Millisecond)
}

func TestSupervisor_recordStartupConfig(t *testing.T) {
	startupConfig := &configState{mergedConfig: "receivers:\n  nop: {}\n"}
	for _, tt := range []struct {
		name string
		// fileContent is the content of the agent config file, which is missing when nil.
		fileContent []byte
		running     bool
	}{
		{name: "config file holds the startup config", fileContent: []byte(startupConfig.mergedConfig), running: true},
		{name: "config file holds an older config", fileContent: []byte("receivers:\n  nop/old: {}\n")},
		{name: "no config file"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := &Supervisor{
				config:   config.Supervisor{Storage: config.Storage{Directory: t.TempDir()}},
				cfgState: &atomic.Value{},
			}
			s.cfgState.Store(startupConfig)
			if tt.fileContent != nil {
				require.NoError(t, os.WriteFile(s.agentConfigFilePath(), tt.fileContent, 0o600))
			}

			s.recordStartupConfig()

			require.Equal(t, tt.running, s.appliedConfig.isRunning(startupConfig))
		})
	}
}

// testAgentPID returns the process ID the test agent last wrote to pidFile, or an empty
// string before it wrote one.
func testAgentPID(pidFile string) string {
	pid, err := os.ReadFile(pidFile)
	if err != nil {
		return ""
	}
	return string(pid)
}

// killTestAgent kills the test agent that wrote its process ID to pidFile.
func killTestAgent(t *testing.T, pidFile string) {
	t.Helper()
	pid, err := strconv.Atoi(testAgentPID(pidFile))
	require.NoError(t, err)
	agent, err := os.FindProcess(pid)
	require.NoError(t, err)
	require.NoError(t, agent.Kill())
}

// recordAgentToServer collects the messages the test server receives. It returns a
// condition reporting whether a received message matches.
func recordAgentToServer(t *testing.T, messages <-chan *protobufs.AgentToServer) func(match func(*protobufs.AgentToServer) bool) func() bool {
	t.Helper()
	var mu sync.Mutex
	var received []*protobufs.AgentToServer
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case message := <-messages:
				mu.Lock()
				received = append(received, message)
				mu.Unlock()
			case <-done:
				return
			}
		}
	})
	t.Cleanup(func() {
		close(done)
		wg.Wait()
	})
	return func(match func(*protobufs.AgentToServer) bool) func() bool {
		return func() bool {
			mu.Lock()
			defer mu.Unlock()
			return slices.ContainsFunc(received, match)
		}
	}
}

// recordRemoteConfigStatuses collects the remote config statuses the test server
// receives. It returns a condition reporting whether a status was received for a
// config hash.
func recordRemoteConfigStatuses(t *testing.T, messages <-chan *protobufs.AgentToServer) func(hash string, status protobufs.RemoteConfigStatuses) func() bool {
	t.Helper()
	received := recordAgentToServer(t, messages)
	return func(hash string, status protobufs.RemoteConfigStatuses) func() bool {
		return received(hasRemoteConfigStatus(hash, status))
	}
}

// hasRemoteConfigStatus matches a message that reports status for the config with hash.
func hasRemoteConfigStatus(hash string, status protobufs.RemoteConfigStatuses) func(*protobufs.AgentToServer) bool {
	return func(message *protobufs.AgentToServer) bool {
		rcs := message.GetRemoteConfigStatus()
		return rcs != nil && string(rcs.GetLastRemoteConfigHash()) == hash && rcs.GetStatus() == status
	}
}

func newConfigStatusTestServer(t *testing.T) (string, <-chan *protobufs.AgentToServer) {
	t.Helper()
	messages := make(chan *protobufs.AgentToServer, 32)
	srv := server.New(newLoggerFromZap(zap.NewNop(), "test-server"))
	require.NoError(t, srv.Start(flattenedSettings{
		endpoint: "127.0.0.1:0",
		onMessage: func(_ serverTypes.Connection, message *protobufs.AgentToServer) *protobufs.ServerToAgent {
			select {
			case messages <- message:
			default:
			}
			return &protobufs.ServerToAgent{}
		},
	}.toServerSettings()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
		defer cancel()
		require.NoError(t, srv.Stop(ctx))
	})
	return "ws://" + srv.Addr().String() + "/v1/opamp", messages
}

func Test_composeEffectiveConfig(t *testing.T) {
	fileLogConfig := `
receivers:
  file_log:
    include: ['/test/logs/input.log']
    start_at: "beginning"

exporters:
  file:
    path: '/test/logs/output.log'

service:
  pipelines:
    logs:
      receivers: [file_log]
      exporters: [file]`

	// load expected effective config bytes once
	effectiveConfig, err := os.ReadFile("../testdata/collector/effective_config.yaml")
	require.NoError(t, err)

	mergedLocalConfig, err := os.ReadFile("./testdata/merged_local_config.yaml")
	require.NoError(t, err)

	tests := []struct {
		name                string
		configFiles         []string
		acceptsRemoteConfig bool
		remoteConfig        *protobufs.AgentRemoteConfig
		wantErr             bool
		wantChanged         bool
		wantConfig          []byte
	}{
		{
			name:                "can accept remote config, receives one",
			configFiles:         []string{"testdata/local_config1.yaml", "testdata/local_config2.yaml"},
			acceptsRemoteConfig: true,
			remoteConfig: &protobufs.AgentRemoteConfig{
				Config: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"": {Body: []byte(fileLogConfig)},
					},
				},
			},
			wantErr:     false,
			wantChanged: true,
			wantConfig:  effectiveConfig,
		},
		{
			name:                "can accept remote config, receives none",
			configFiles:         []string{"testdata/local_config1.yaml", "testdata/local_config2.yaml"},
			acceptsRemoteConfig: true,
			remoteConfig:        nil,
			wantErr:             false,
			wantChanged:         false,
			wantConfig:          mergedLocalConfig,
		},
		{
			name:                "cannot accept remote config, receives one",
			configFiles:         []string{"../testdata/collector/effective_config_without_extensions.yaml"},
			acceptsRemoteConfig: false,
			remoteConfig: &protobufs.AgentRemoteConfig{
				Config: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"": {Body: []byte(fileLogConfig)},
					},
				},
			},
			wantErr:     false,
			wantChanged: false,
			wantConfig:  effectiveConfig,
		},
		{
			name:                "cannot accept remote config, receives none",
			configFiles:         []string{"../testdata/collector/effective_config_without_extensions.yaml"},
			acceptsRemoteConfig: false,
			remoteConfig:        nil,
			wantErr:             false,
			wantChanged:         false,
			wantConfig:          effectiveConfig,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := Supervisor{
				telemetrySettings: newNopTelemetrySettings(),
				persistentState:   &persistentState{},
				config: config.Supervisor{
					Capabilities: config.Capabilities{AcceptsRemoteConfig: tt.acceptsRemoteConfig},
					Agent:        config.Agent{ConfigFiles: tt.configFiles},
					Storage:      config.Storage{Directory: t.TempDir()},
				},
				pidProvider:                    staticPIDProvider(1234),
				hasNewConfig:                   make(chan struct{}, 1),
				agentConfigOwnTelemetrySection: &atomic.Value{},
				cfgState:                       &atomic.Value{},
			}
			agentDesc := &atomic.Value{}
			agentDesc.Store(&protobufs.AgentDescription{
				IdentifyingAttributes: []*protobufs.KeyValue{
					{
						Key: "service.name",
						Value: &protobufs.AnyValue{
							Value: &protobufs.AnyValue_StringValue{StringValue: "otelcol"},
						},
					},
				},
			})
			s.agentDescription = agentDesc

			require.NoError(t, s.createTemplates())
			require.NoError(t, s.loadAndWriteInitialMergedConfig())

			changed, err := s.composeMergedConfig(tt.remoteConfig)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantChanged, changed)
			got := s.cfgState.Load().(*configState).mergedConfig

			wantConf, err := config.NewConfFromYAML(tt.wantConfig)
			require.NoError(t, err)

			gotParsed, err := config.MarshalConfToYAML(wantConf)

			require.NoError(t, err)
			require.Equal(t, string(gotParsed), got)
		})
	}
}

func newCollectorCrashLogTestSupervisor(t *testing.T, passthroughLogs bool) *Supervisor {
	cfg := config.DefaultSupervisor()
	cfg.Storage.Directory = t.TempDir()
	cfg.Agent.PassthroughLogs = passthroughLogs
	cfg.Agent.CollectorCrashLogSnippetKiB = 4
	return &Supervisor{
		config:            cfg,
		telemetrySettings: newNopTelemetrySettings(),
	}
}

func TestCollectorCrashLogSnippet(t *testing.T) {
	s := newCollectorCrashLogTestSupervisor(t, false)

	require.Empty(t, s.collectorCrashLogSnippet())

	logPath := filepath.Join(s.config.Storage.Directory, agentLogFileName)
	logContent := "collector failed to start"
	require.NoError(t, os.WriteFile(logPath, []byte(logContent+"\n"), 0o600))

	require.Equal(t, logContent, s.collectorCrashLogSnippet())
}

func TestCollectorCrashLogSnippetDisabled(t *testing.T) {
	s := newCollectorCrashLogTestSupervisor(t, false)
	s.config.Agent.CollectorCrashLogSnippetKiB = 0

	logPath := filepath.Join(s.config.Storage.Directory, agentLogFileName)
	require.NoError(t, os.WriteFile(logPath, []byte("collector failed to start\n"), 0o600))

	require.Empty(t, s.collectorCrashLogSnippet())
}

func TestCollectorCrashLogSnippetReturnsRawTail(t *testing.T) {
	s := newCollectorCrashLogTestSupervisor(t, false)

	logPath := filepath.Join(s.config.Storage.Directory, agentLogFileName)
	logContent := "INFO collector starting\nlevel=error msg=\"boom\" component=receiver\nDEBUG tear down"
	require.NoError(t, os.WriteFile(logPath, []byte(logContent), 0o600))

	require.Equal(t, logContent, s.collectorCrashLogSnippet())
}

func TestCollectorCrashLogSnippetDropsInvalidUTF8(t *testing.T) {
	s := newCollectorCrashLogTestSupervisor(t, false)

	logPath := filepath.Join(s.config.Storage.Directory, agentLogFileName)
	require.NoError(t, os.WriteFile(logPath, []byte{'o', 'k', 0xff, '\n'}, 0o600))

	require.Equal(t, "ok", s.collectorCrashLogSnippet())
}

func TestAppendCollectorCrashDetails(t *testing.T) {
	t.Run("no snippet", func(t *testing.T) {
		s := newCollectorCrashLogTestSupervisor(t, false)
		const base = "collector crashed"
		require.Equal(t, base, s.appendCollectorCrashDetails(base))
	})

	t.Run("with snippet", func(t *testing.T) {
		s := newCollectorCrashLogTestSupervisor(t, false)
		logPath := filepath.Join(s.config.Storage.Directory, agentLogFileName)
		require.NoError(t, os.WriteFile(logPath, []byte("oops\nstacktrace"), 0o600))

		msg := s.appendCollectorCrashDetails("collector crashed")
		require.Contains(t, msg, "Collector log tail:")
		require.Contains(t, msg, "oops\nstacktrace")
	})
}

func TestReadFileTailDropsPartialLine(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "agent.log")
	require.NoError(t, os.WriteFile(logPath, []byte("first\nsecond\n"), 0o600))

	data, err := readFileTail(logPath, 8)
	require.NoError(t, err)
	require.Equal(t, "second\n", string(data))
}

func TestCollectorCrashLogSnippetPassthroughLogs(t *testing.T) {
	s := newCollectorCrashLogTestSupervisor(t, true)

	s.appendPassthroughLogLine(`{"level":"error","msg":"boom"}`)
	s.appendPassthroughLogLine("panic: boom")

	require.Equal(t, "{\"level\":\"error\",\"msg\":\"boom\"}\npanic: boom", s.collectorCrashLogSnippet())
}

func TestCollectorCrashLogSnippetPassthroughLogsWithLiveCommander(t *testing.T) {
	s := newCollectorCrashLogTestSupervisor(t, true)

	cmdr, err := commander.NewCommander(
		zap.NewNop(),
		filepath.Join(s.config.Storage.Directory, agentLogFileName),
		s.config.Agent,
	)
	require.NoError(t, err)
	s.commander = cmdr
	cmdr.SetPassthroughLogHook(s.appendPassthroughLogLine)

	s.appendPassthroughLogLine(`{"level":"error","msg":"boom"}`)
	s.appendPassthroughLogLine("panic: boom")

	require.Equal(t, "{\"level\":\"error\",\"msg\":\"boom\"}\npanic: boom", s.collectorCrashLogSnippet())
}

func TestCollectorCrashLogSnippetPassthroughLogsClearedBetweenStarts(t *testing.T) {
	s := newCollectorCrashLogTestSupervisor(t, true)

	s.appendPassthroughLogLine(`{"level":"error","msg":"previous run"}`)
	require.Contains(t, s.appendCollectorCrashDetails("collector crashed"), "previous run")

	s.resetPassthroughLogBuffer()
	require.Equal(t, "collector crashed", s.appendCollectorCrashDetails("collector crashed"))
}

func TestHandleRestartCommandClearsPassthroughLogs(t *testing.T) {
	cmdr, err := commander.NewCommander(
		zap.NewNop(),
		filepath.Join(t.TempDir(), agentLogFileName),
		config.Agent{
			Executable:      os.Args[0],
			PassthroughLogs: true,
			Env: map[string]string{
				supervisorRestartHelperEnv: "sleep",
			},
			StopGracePeriod: 10 * time.Second,
		},
	)
	require.NoError(t, err)

	s := &Supervisor{
		runCtx:            t.Context(),
		commander:         cmdr,
		config:            config.Supervisor{Agent: config.Agent{PassthroughLogs: true, CollectorCrashLogSnippetKiB: 4}},
		telemetrySettings: newNopTelemetrySettings(),
		agentReadyChan:    make(chan struct{}, 1),
	}
	cmdr.SetPassthroughLogHook(s.appendPassthroughLogLine)

	s.appendPassthroughLogLine(`{"level":"error","msg":"previous run"}`)
	require.NoError(t, cmdr.Start(t.Context()))
	t.Cleanup(func() {
		require.NoError(t, cmdr.Stop(t.Context()))
	})

	require.NoError(t, s.handleRestartCommand())
	require.Equal(t, "collector crashed", s.appendCollectorCrashDetails("collector crashed"))
}

func TestHandleRestartCommandClearsPassthroughShutdownLogsBeforeRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Skipping test on Windows because the helper uses os.Interrupt")
	}

	cmdr, err := commander.NewCommander(
		zap.NewNop(),
		filepath.Join(t.TempDir(), agentLogFileName),
		config.Agent{
			Executable:      os.Args[0],
			PassthroughLogs: true,
			Env: map[string]string{
				supervisorRestartHelperEnv: "emit-on-interrupt",
			},
			StopGracePeriod: 10 * time.Second,
		},
	)
	require.NoError(t, err)

	s := &Supervisor{
		runCtx:            t.Context(),
		commander:         cmdr,
		config:            config.Supervisor{Agent: config.Agent{PassthroughLogs: true, CollectorCrashLogSnippetKiB: 4}},
		telemetrySettings: newNopTelemetrySettings(),
		agentReadyChan:    make(chan struct{}, 1),
	}
	cmdr.SetPassthroughLogHook(s.appendPassthroughLogLine)

	require.NoError(t, cmdr.Start(t.Context()))
	t.Cleanup(func() {
		require.NoError(t, cmdr.Stop(t.Context()))
	})

	require.NoError(t, s.handleRestartCommand())
	require.Equal(t, "collector crashed", s.appendCollectorCrashDetails("collector crashed"))
}

func TestComposeAgentConfigFilesBranches(t *testing.T) {
	t.Run("ignores unreadable and invalid local configs", func(t *testing.T) {
		validCfg := filepath.Join(t.TempDir(), "valid.yaml")
		require.NoError(t, os.WriteFile(validCfg, []byte(`
service:
  telemetry:
    resource:
      attributes:
        - name: service.name
          value: svc
`), 0o600))

		invalidCfg := filepath.Join(t.TempDir(), "invalid.yaml")
		require.NoError(t, os.WriteFile(invalidCfg, []byte("service: ["), 0o600))

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{})

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Agent: config.Agent{
					ConfigFiles: []string{
						filepath.Join(t.TempDir(), "missing.yaml"),
						invalidCfg,
						validCfg,
					},
				},
			},
			agentDescription: agentDesc,
			persistentState:  &persistentState{},
			cfgState:         &atomic.Value{},
			pidProvider:      staticPIDProvider(1234),
		}

		got, err := s.composeAgentConfigFiles(nil, s.config.Agent.ConfigFiles)
		require.NoError(t, err)
		assert.Contains(t, string(got), "service.name")
		assert.Contains(t, string(got), "svc")
	})

	t.Run("invalid special config returns error", func(t *testing.T) {
		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Agent:        config.Agent{ConfigFiles: []string{string(config.SpecialConfigFileRemoteConfig)}},
			},
		}

		_, err := s.composeAgentConfigFiles(&protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("service: [")},
				},
			},
		}, s.config.Agent.ConfigFiles)
		require.Error(t, err)
	})

	t.Run("special configs keep declarative telemetry resource format", func(t *testing.T) {
		localCfg := filepath.Join(t.TempDir(), "local.yaml")
		require.NoError(t, os.WriteFile(localCfg, []byte(`
service:
  telemetry:
    resource:
      attributes:
        - name: service.name
          value: svc
`), 0o600))

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.version",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "1.2.3"},
					},
				},
			},
		})

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Agent: config.Agent{ConfigFiles: []string{
					localCfg,
					string(config.SpecialConfigFileOwnTelemetry),
					string(config.SpecialConfigFileOpAMPExtension),
				}},
			},
			agentDescription:               agentDesc,
			agentConfigOwnTelemetrySection: &atomic.Value{},
			persistentState:                &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			cfgState:                       &atomic.Value{},
			pidProvider:                    staticPIDProvider(1234),
		}
		require.NoError(t, s.createTemplates())

		got, err := s.composeAgentConfigFiles(nil, s.config.Agent.ConfigFiles)
		require.NoError(t, err)

		conf, err := config.NewConfFromYAML(got)
		require.NoError(t, err)
		assert.False(t, conf.IsSet("service::telemetry::resource::service.instance.id"))
		assert.False(t, conf.IsSet("service::telemetry::resource::service.version"))

		attrs, ok := conf.Get("service::telemetry::resource::attributes").([]any)
		require.True(t, ok)
		assert.Contains(t, attrs, map[string]any{"name": "service.name", "value": "svc"})
		assert.Contains(t, attrs, map[string]any{"name": "service.instance.id", "value": "018fee23-4a51-7303-a441-73faed7d9deb"})
		assert.Contains(t, attrs, map[string]any{"name": "service.version", "value": "1.2.3"})
	})

	t.Run("legacy local resource config stays compatible with supervisor special configs", func(t *testing.T) {
		localCfg := filepath.Join(t.TempDir(), "legacy.yaml")
		require.NoError(t, os.WriteFile(localCfg, []byte(`
service:
  telemetry:
    resource:
      deployment.environment: prod
`), 0o600))

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.version",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "1.2.3"},
					},
				},
			},
		})

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Agent: config.Agent{ConfigFiles: []string{
					localCfg,
					string(config.SpecialConfigFileOwnTelemetry),
					string(config.SpecialConfigFileOpAMPExtension),
				}},
			},
			agentDescription:               agentDesc,
			agentConfigOwnTelemetrySection: &atomic.Value{},
			persistentState:                &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			cfgState:                       &atomic.Value{},
			pidProvider:                    staticPIDProvider(1234),
		}
		require.NoError(t, s.createTemplates())

		got, err := s.composeAgentConfigFiles(nil, s.config.Agent.ConfigFiles)
		require.NoError(t, err)

		conf, err := config.NewConfFromYAML(got)
		require.NoError(t, err)

		resource, ok := conf.Get("service::telemetry::resource").(map[string]any)
		require.True(t, ok)
		assert.False(t, conf.IsSet("service::telemetry::resource::deployment.environment"))
		assert.False(t, conf.IsSet("service::telemetry::resource::service.instance.id"))
		assert.False(t, conf.IsSet("service::telemetry::resource::service.version"))

		var resourceCfg config.ResourceConfig
		require.NoError(t, confmap.NewFromStringMap(resource).Unmarshal(&resourceCfg))
		require.Empty(t, resourceCfg.LegacyAttributes)

		attrValues := make(map[string]any, len(resourceCfg.Attributes))
		for _, attr := range resourceCfg.Attributes {
			attrValues[attr.Name] = attr.Value
		}
		assert.Equal(t, "prod", attrValues["deployment.environment"])
		assert.Equal(t, "018fee23-4a51-7303-a441-73faed7d9deb", attrValues["service.instance.id"])
		assert.Equal(t, "1.2.3", attrValues["service.version"])
	})

	t.Run("remote declarative attributes can clear lower priority declarative attributes", func(t *testing.T) {
		localCfg := filepath.Join(t.TempDir(), "local.yaml")
		require.NoError(t, os.WriteFile(localCfg, []byte(`
service:
  telemetry:
    resource:
      attributes:
        - name: service.name
          value: svc
        - name: deployment.environment
          value: prod
`), 0o600))

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.version",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "1.2.3"},
					},
				},
			},
		})

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Agent: config.Agent{ConfigFiles: []string{
					localCfg,
					string(config.SpecialConfigFileRemoteConfig),
				}},
			},
			agentDescription:               agentDesc,
			agentConfigOwnTelemetrySection: &atomic.Value{},
			persistentState:                &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			cfgState:                       &atomic.Value{},
			pidProvider:                    staticPIDProvider(1234),
		}

		got, err := s.composeAgentConfigFiles(&protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte(`
service:
  telemetry:
    resource:
      attributes: []
`)},
				},
			},
		}, s.config.Agent.ConfigFiles)
		require.NoError(t, err)

		conf, err := config.NewConfFromYAML(got)
		require.NoError(t, err)

		resource, ok := conf.Get("service::telemetry::resource").(map[string]any)
		require.True(t, ok)

		var resourceCfg config.ResourceConfig
		require.NoError(t, confmap.NewFromStringMap(resource).Unmarshal(&resourceCfg))
		require.Empty(t, resourceCfg.LegacyAttributes)

		attrValues := make(map[string]any, len(resourceCfg.Attributes))
		for _, attr := range resourceCfg.Attributes {
			attrValues[attr.Name] = attr.Value
		}

		_, hasServiceName := attrValues["service.name"]
		_, hasDeployment := attrValues["deployment.environment"]
		assert.False(t, hasServiceName)
		assert.False(t, hasDeployment)
		assert.Equal(t, "018fee23-4a51-7303-a441-73faed7d9deb", attrValues["service.instance.id"])
		assert.NotContains(t, attrValues, "service.version")
	})

	t.Run("remote legacy resource attributes preserve lower priority declarative attributes", func(t *testing.T) {
		localCfg := filepath.Join(t.TempDir(), "local.yaml")
		require.NoError(t, os.WriteFile(localCfg, []byte(`
service:
  telemetry:
    resource:
      attributes:
        - name: service.name
          value: svc
        - name: deployment.environment
          value: prod
`), 0o600))

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Agent: config.Agent{ConfigFiles: []string{
					localCfg,
					string(config.SpecialConfigFileRemoteConfig),
				}},
			},
			persistentState: &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			cfgState:        &atomic.Value{},
			pidProvider:     staticPIDProvider(1234),
		}

		got, err := s.composeAgentConfigFiles(&protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte(`
service:
  telemetry:
    resource:
      service.name: remote-service
      service.version: remote-version
`)},
				},
			},
		}, s.config.Agent.ConfigFiles)
		require.NoError(t, err)

		conf, err := config.NewConfFromYAML(got)
		require.NoError(t, err)

		resource, ok := conf.Get("service::telemetry::resource").(map[string]any)
		require.True(t, ok)

		var resourceCfg config.ResourceConfig
		require.NoError(t, confmap.NewFromStringMap(resource).Unmarshal(&resourceCfg))
		require.Empty(t, resourceCfg.LegacyAttributes)

		attrValues := make(map[string]any, len(resourceCfg.Attributes))
		for _, attr := range resourceCfg.Attributes {
			attrValues[attr.Name] = attr.Value
		}

		assert.Equal(t, "remote-service", attrValues["service.name"])
		assert.Equal(t, "prod", attrValues["deployment.environment"])
		assert.Equal(t, "remote-version", attrValues["service.version"])
		assert.Equal(t, "018fee23-4a51-7303-a441-73faed7d9deb", attrValues["service.instance.id"])
	})

	t.Run("remote declarative attributes override stale agent description attributes", func(t *testing.T) {
		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "stale-service"},
					},
				},
				{
					Key: "service.version",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "stale-version"},
					},
				},
			},
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "deployment.environment",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "stale-env"},
					},
				},
			},
		})

		supervisorTelemetrySettings := newNopTelemetrySettings()
		supervisorTelemetrySettings.Resource.Attributes().PutStr("service.instance.id", "supervisor-instance")
		s := Supervisor{
			telemetrySettings: supervisorTelemetrySettings,
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Agent: config.Agent{
					ConfigFiles: []string{
						string(config.SpecialConfigFileRemoteConfig),
					},
					Description: config.AgentDescription{IncludeSupervisorInstanceID: true},
				},
			},
			agentDescription: agentDesc,
			persistentState:  &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			cfgState:         &atomic.Value{},
			pidProvider:      staticPIDProvider(1234),
		}

		got, err := s.composeAgentConfigFiles(&protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte(`
service:
  telemetry:
    resource:
      attributes:
        - name: service.name
          value: remote-service
        - name: service.version
          value: remote-version
        - name: deployment.environment
          value: remote-env
`)},
				},
			},
		}, s.config.Agent.ConfigFiles)
		require.NoError(t, err)

		conf, err := config.NewConfFromYAML(got)
		require.NoError(t, err)

		resource, ok := conf.Get("service::telemetry::resource").(map[string]any)
		require.True(t, ok)

		var resourceCfg config.ResourceConfig
		require.NoError(t, confmap.NewFromStringMap(resource).Unmarshal(&resourceCfg))
		require.Empty(t, resourceCfg.LegacyAttributes)

		attrValues := make(map[string]any, len(resourceCfg.Attributes))
		for _, attr := range resourceCfg.Attributes {
			attrValues[attr.Name] = attr.Value
		}

		assert.Equal(t, "remote-service", attrValues["service.name"])
		assert.Equal(t, "remote-version", attrValues["service.version"])
		assert.Equal(t, "remote-env", attrValues["deployment.environment"])
		assert.Equal(t, "018fee23-4a51-7303-a441-73faed7d9deb", attrValues["service.instance.id"])
		assert.Equal(t, "supervisor-instance", attrValues["supervisor.service.instance.id"])
	})

	t.Run("remote legacy attributes override stale agent description attributes", func(t *testing.T) {
		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "stale-service"},
					},
				},
				{
					Key: "service.version",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "stale-version"},
					},
				},
			},
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "deployment.environment",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "stale-env"},
					},
				},
			},
		})

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Agent: config.Agent{ConfigFiles: []string{
					string(config.SpecialConfigFileRemoteConfig),
				}},
			},
			agentDescription: agentDesc,
			persistentState:  &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			cfgState:         &atomic.Value{},
			pidProvider:      staticPIDProvider(1234),
		}

		got, err := s.composeAgentConfigFiles(&protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte(`
service:
  telemetry:
    resource:
      deployment.environment: remote-env
      service.name: remote-service
      service.version: remote-version
`)},
				},
			},
		}, s.config.Agent.ConfigFiles)
		require.NoError(t, err)

		conf, err := config.NewConfFromYAML(got)
		require.NoError(t, err)

		resource, ok := conf.Get("service::telemetry::resource").(map[string]any)
		require.True(t, ok)

		var resourceCfg config.ResourceConfig
		require.NoError(t, confmap.NewFromStringMap(resource).Unmarshal(&resourceCfg))
		require.Empty(t, resourceCfg.LegacyAttributes)

		attrValues := make(map[string]any, len(resourceCfg.Attributes))
		for _, attr := range resourceCfg.Attributes {
			attrValues[attr.Name] = attr.Value
		}

		assert.Equal(t, "remote-service", attrValues["service.name"])
		assert.Equal(t, "remote-version", attrValues["service.version"])
		assert.Equal(t, "remote-env", attrValues["deployment.environment"])
		assert.Equal(t, "018fee23-4a51-7303-a441-73faed7d9deb", attrValues["service.instance.id"])
	})
}

func TestComposeExtraTelemetryConfigUsesDeclarativeResourceAttributes(t *testing.T) {
	agentDesc := &atomic.Value{}
	agentDesc.Store(&protobufs.AgentDescription{
		IdentifyingAttributes: []*protobufs.KeyValue{
			{
				Key: "service.name",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{StringValue: "otelcol"},
				},
			},
		},
		NonIdentifyingAttributes: []*protobufs.KeyValue{
			{
				Key: "service.version",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{StringValue: "0.152.0"},
				},
			},
		},
	})

	for _, tc := range []struct {
		name                        string
		includeSupervisorInstanceID bool
		expected                    []any
	}{
		{
			name: "disabled",
			expected: []any{
				map[string]any{"name": "service.name", "value": "otelcol"},
				map[string]any{"name": "service.version", "value": "0.152.0"},
			},
		},
		{
			name:                        "enabled",
			includeSupervisorInstanceID: true,
			expected: []any{
				map[string]any{"name": "service.name", "value": "otelcol"},
				map[string]any{"name": "service.version", "value": "0.152.0"},
				map[string]any{"name": "supervisor.service.instance.id", "value": "supervisor-instance"},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			supervisorTelemetrySettings := newNopTelemetrySettings()
			supervisorTelemetrySettings.Resource.Attributes().PutStr("service.instance.id", "supervisor-instance")
			s := Supervisor{
				telemetrySettings: supervisorTelemetrySettings,
				config: config.Supervisor{Agent: config.Agent{
					Description: config.AgentDescription{IncludeSupervisorInstanceID: tc.includeSupervisorInstanceID},
				}},
				agentDescription: agentDesc,
			}
			require.NoError(t, s.createTemplates())

			conf, err := config.NewConfFromYAML(s.composeExtraTelemetryConfig())
			require.NoError(t, err)

			assert.False(t, conf.IsSet("service::telemetry::resource::service.name"))
			assert.False(t, conf.IsSet("service::telemetry::resource::service.version"))

			attrs, ok := conf.Get("service::telemetry::resource::attributes").([]any)
			require.True(t, ok)
			assert.Equal(t, tc.expected, attrs)
		})
	}
}

func TestComposeExtraTelemetryConfigTemplateError(t *testing.T) {
	agentDesc := &atomic.Value{}
	agentDesc.Store(&protobufs.AgentDescription{})

	s := Supervisor{
		telemetrySettings: newNopTelemetrySettings(),
		agentDescription:  agentDesc,
		extraTelemetryConfigTemplate: template.Must(template.New("bad").Funcs(template.FuncMap{
			"boom": func() (string, error) {
				return "", errors.New("boom")
			},
		}).Parse(`{{boom}}`)),
	}

	assert.Nil(t, s.composeExtraTelemetryConfig())
}

func TestMergeConfMergesResourceAttributes(t *testing.T) {
	incoming := confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"telemetry": map[string]any{
				"resource": map[string]any{
					"attributes": []any{
						map[string]any{"name": "service.name", "value": "src"},
						map[string]any{"name": "service.instance.id", "value": "src-id"},
					},
				},
			},
		},
	})
	base := confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"telemetry": map[string]any{
				"resource": map[string]any{
					"attributes": []any{
						map[string]any{"name": "service.name", "value": "dest"},
						map[string]any{"name": "service.version", "value": "1.2.3"},
					},
				},
			},
		},
	})

	require.NoError(t, config.MergeConf(base, incoming))

	attrs, ok := base.Get("service::telemetry::resource::attributes").([]any)
	require.True(t, ok)
	assert.Equal(t, []any{
		map[string]any{"name": "service.name", "value": "src"},
		map[string]any{"name": "service.version", "value": "1.2.3"},
		map[string]any{"name": "service.instance.id", "value": "src-id"},
	}, attrs)
}

func Test_onMessage(t *testing.T) {
	t.Run("AgentIdentification - New instance ID is valid", func(t *testing.T) {
		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{})
		initialID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		newID := uuid.MustParse("018fef3f-14a8-73ef-b63e-3b96b146ea38")
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: initialID},
			agentDescription:               agentDesc,
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			opampClient:                    client.NewHTTP(newLoggerFromZap(zap.NewNop(), "opamp-client")),
		}
		require.NoError(t, s.createTemplates())

		s.onMessage(t.Context(), &types.MessageData{
			AgentIdentification: &protobufs.AgentIdentification{
				NewInstanceUid: newID[:],
			},
		})

		require.Equal(t, newID, s.persistentState.InstanceID)
	})

	t.Run("AgentIdentification - New instance ID is invalid", func(t *testing.T) {
		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{})

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentDescription:               agentDesc,
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
		}
		require.NoError(t, s.createTemplates())

		s.onMessage(t.Context(), &types.MessageData{
			AgentIdentification: &protobufs.AgentIdentification{
				NewInstanceUid: []byte("invalid-value"),
			},
		})

		require.Equal(t, testUUID, s.persistentState.InstanceID)
	})

	t.Run("CustomMessage - Custom message from server is forwarded to agent", func(t *testing.T) {
		customMessage := &protobufs.CustomMessage{
			Capability: "teapot",
			Type:       "brew",
			Data:       []byte("chamomile"),
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		gotMessage := false
		var agentConn serverTypes.Connection = &mockConn{
			sendFunc: func(_ context.Context, message *protobufs.ServerToAgent) error {
				require.Equal(t, &protobufs.ServerToAgent{
					InstanceUid:   testUUID[:],
					CustomMessage: customMessage,
				}, message)
				gotMessage = true

				return nil
			},
		}

		agentConnAtomic := &atomic.Value{}
		agentConnAtomic.Store(agentConn)

		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      agentConnAtomic,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
		}

		s.onMessage(t.Context(), &types.MessageData{
			CustomMessage: customMessage,
		})

		require.True(t, gotMessage, "Message was not sent to agent")
	})

	t.Run("CustomCapabilities - Custom capabilities from server are forwarded to agent", func(t *testing.T) {
		customCapabilities := &protobufs.CustomCapabilities{
			Capabilities: []string{"coffeemaker", "teapot"},
		}
		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		gotMessage := false
		var agentConn serverTypes.Connection = &mockConn{
			sendFunc: func(_ context.Context, message *protobufs.ServerToAgent) error {
				require.Equal(t, &protobufs.ServerToAgent{
					InstanceUid:        testUUID[:],
					CustomCapabilities: customCapabilities,
				}, message)
				gotMessage = true

				return nil
			},
		}

		agentConnAtomic := &atomic.Value{}
		agentConnAtomic.Store(agentConn)

		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      agentConnAtomic,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
		}

		s.onMessage(t.Context(), &types.MessageData{
			CustomCapabilities: customCapabilities,
		})

		require.True(t, gotMessage, "Message was not sent to agent")
	})

	t.Run("Processes all ServerToAgent fields", func(t *testing.T) {
		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "runtime.type",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "test",
						},
					},
				},
			},
		})
		initialID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		newID := uuid.MustParse("018fef3f-14a8-73ef-b63e-3b96b146ea38")
		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			pidProvider:       defaultPIDProvider{},
			config: config.Supervisor{
				Storage: config.Storage{
					Directory: t.TempDir(),
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: initialID},
			agentDescription:               agentDesc,
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			opampClient:                    client.NewHTTP(newLoggerFromZap(zap.NewNop(), "opamp-client")),
		}
		require.NoError(t, s.createTemplates())

		s.onMessage(t.Context(), &types.MessageData{
			AgentIdentification: &protobufs.AgentIdentification{
				NewInstanceUid: newID[:],
			},
			RemoteConfig: &protobufs.AgentRemoteConfig{
				Config: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"": {
							Body: []byte(""),
						},
					},
				},
			},
			OwnMetricsConnSettings: &protobufs.TelemetryConnectionSettings{
				DestinationEndpoint: "http://127.0.0.1:4318",
				Headers: &protobufs.Headers{
					Headers: []*protobufs.Header{
						{Key: "testkey", Value: "testval"},
						{Key: "testkey2", Value: "testval2"},
					},
				},
			},
		})

		require.Equal(t, newID, s.persistentState.InstanceID)
		t.Log(s.cfgState.Load())
		mergedCfg := s.cfgState.Load().(*configState).mergedConfig
		require.Contains(t, mergedCfg, newID.String())
		require.Contains(t, mergedCfg, "- name: runtime.type")
		require.Contains(t, mergedCfg, "value: test")
	})
	t.Run("RemoteConfig - Remote Config message is processed and merged into local config", func(t *testing.T) {
		const testConfigMessage = `receivers:
  debug:`

		const expectedMergedConfig = `extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 88888
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    debug: null
service:
    extensions:
        - opamp
    telemetry:
        logs:
            encoding: json
            error_output_paths:
                - stderr
            output_paths:
                - stdout
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
`

		remoteConfig := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte(testConfigMessage),
					},
				},
			},
			ConfigHash: []byte("hash"),
		}
		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")

		remoteConfigStatusUpdated := false
		mc := &mockOpAMPClient{
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				remoteConfigStatusUpdated = true
				assert.Equal(
					t,
					&protobufs.RemoteConfigStatus{
						LastRemoteConfigHash: remoteConfig.ConfigHash,
						Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING,
					},
					rcs,
				)
				return nil
			},
			updateEffectiveConfigFunc: func(context.Context) error {
				return nil
			},
		}

		configStorageDir := t.TempDir()

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			pidProvider:       staticPIDProvider(88888),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Storage: config.Storage{
					Directory: configStorageDir,
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			opampClient:                    mc,
			agentDescription:               &atomic.Value{},
			cfgState:                       &atomic.Value{},
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
		}

		require.NoError(t, s.createTemplates())

		s.agentDescription.Store(&protobufs.AgentDescription{
			IdentifyingAttributes:    []*protobufs.KeyValue{},
			NonIdentifyingAttributes: []*protobufs.KeyValue{},
		})

		s.onMessage(t.Context(), &types.MessageData{
			RemoteConfig: remoteConfig,
		})

		fileContent, err := os.ReadFile(filepath.Join(configStorageDir, lastRecvRemoteConfigFile))
		require.NoError(t, err)
		assert.Contains(t, string(fileContent), testConfigMessage)
		assert.Equal(t, expectedMergedConfig, s.cfgState.Load().(*configState).mergedConfig)
		assert.True(t, remoteConfigStatusUpdated)
	})
	t.Run("RemoteConfig - Remote Config message is processed but OpAmp Client fails", func(t *testing.T) {
		const testConfigMessage = `receivers:
  debug:`

		const expectedMergedConfig = `extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 88888
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    debug: null
service:
    extensions:
        - opamp
    telemetry:
        logs:
            encoding: json
            error_output_paths:
                - stderr
            output_paths:
                - stdout
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
`

		remoteConfig := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte(testConfigMessage),
					},
				},
			},
			ConfigHash: []byte("hash"),
		}
		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")

		remoteConfigStatusUpdated := false
		mc := &mockOpAMPClient{
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				remoteConfigStatusUpdated = true
				assert.Equal(
					t,
					&protobufs.RemoteConfigStatus{
						LastRemoteConfigHash: remoteConfig.ConfigHash,
						Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING,
					},
					rcs,
				)
				return errors.New("unexpected error")
			},
			updateEffectiveConfigFunc: func(context.Context) error {
				return nil
			},
		}

		configStorageDir := t.TempDir()

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			pidProvider:       staticPIDProvider(88888),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Storage: config.Storage{
					Directory: configStorageDir,
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			opampClient:                    mc,
			agentDescription:               &atomic.Value{},
			cfgState:                       &atomic.Value{},
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
		}

		require.NoError(t, s.createTemplates())

		s.agentDescription.Store(&protobufs.AgentDescription{
			IdentifyingAttributes:    []*protobufs.KeyValue{},
			NonIdentifyingAttributes: []*protobufs.KeyValue{},
		})

		s.onMessage(t.Context(), &types.MessageData{
			RemoteConfig: remoteConfig,
		})

		fileContent, err := os.ReadFile(filepath.Join(configStorageDir, lastRecvRemoteConfigFile))
		require.NoError(t, err)
		assert.Contains(t, string(fileContent), testConfigMessage)
		assert.Equal(t, expectedMergedConfig, s.cfgState.Load().(*configState).mergedConfig)
		assert.True(t, remoteConfigStatusUpdated)
	})
	t.Run("RemoteConfig - Invalid Remote Config message is detected and status is set appropriately", func(t *testing.T) {
		const testConfigMessage = `invalid`

		remoteConfig := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte(testConfigMessage),
					},
				},
			},
			ConfigHash: []byte("hash"),
		}
		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")

		remoteConfigStatusUpdated := false
		mc := &mockOpAMPClient{
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				remoteConfigStatusUpdated = true
				assert.Equal(t, remoteConfig.ConfigHash, rcs.LastRemoteConfigHash)
				assert.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, rcs.Status)
				assert.NotEmpty(t, rcs.ErrorMessage)
				return nil
			},
			updateEffectiveConfigFunc: func(context.Context) error {
				return nil
			},
		}

		configStorageDir := t.TempDir()

		mp := metric.NewMeterProvider()
		metrics, err := telemetry.NewMetrics(mp)
		require.NoError(t, err)
		defer func() {
			_ = mp.Shutdown(t.Context())
		}()

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			pidProvider:       defaultPIDProvider{},
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Storage: config.Storage{
					Directory: configStorageDir,
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			opampClient:                    mc,
			agentDescription:               &atomic.Value{},
			cfgState:                       &atomic.Value{},
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			metrics:                        metrics,
		}

		require.NoError(t, s.createTemplates())

		s.agentDescription.Store(&protobufs.AgentDescription{
			IdentifyingAttributes:    []*protobufs.KeyValue{},
			NonIdentifyingAttributes: []*protobufs.KeyValue{},
		})

		s.onMessage(t.Context(), &types.MessageData{
			RemoteConfig: remoteConfig,
		})

		fileContent, err := os.ReadFile(filepath.Join(configStorageDir, lastRecvRemoteConfigFile))
		require.NoError(t, err)
		assert.Contains(t, string(fileContent), testConfigMessage)
		assert.Nil(t, s.cfgState.Load())
		assert.True(t, remoteConfigStatusUpdated)
	})
	t.Run("RemoteConfig - Report applied status if config is not changed", func(t *testing.T) {
		const initialConfigMessage = `receivers:
  debug:
  exporters:
    nop:`
		const remoteConfigMessage = `exporters:
  nop:
receivers:
  debug:
`
		// mergedConfig should be the result of creating the config for both the initial and remote config messages
		const mergedConfig = `exporters:
    nop: null
extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 88888
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    debug: null
service:
    extensions:
        - opamp
    telemetry:
        logs:
            encoding: json
            error_output_paths:
                - stderr
            output_paths:
                - stdout
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
`

		// store the initial remote config message so the supervisor is initialized with it
		configStorageDir := t.TempDir()
		err := os.WriteFile(filepath.Join(configStorageDir, lastRecvRemoteConfigFile), []byte(initialConfigMessage), 0o600)
		require.NoError(t, err)

		// the remote config message we will send that will get merged and compared with the initial config
		remoteConfigHash := sha256.Sum256([]byte(remoteConfigMessage))
		remoteConfig := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte(remoteConfigMessage),
					},
				},
			},
			ConfigHash: remoteConfigHash[:],
		}

		remoteConfigStatusUpdated := false
		mc := &mockOpAMPClient{
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				remoteConfigStatusUpdated = true
				// assert the Supervisor reports the new hash as applied
				assert.Equal(t, remoteConfig.ConfigHash, rcs.LastRemoteConfigHash)
				assert.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, rcs.Status)
				assert.Empty(t, rcs.ErrorMessage)
				return nil
			},
			updateEffectiveConfigFunc: func(context.Context) error {
				return nil
			},
		}

		// initial persistent state should be the result of the initial config message
		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		initialRemoteConfigHash := sha256.Sum256([]byte(initialConfigMessage))
		startingPersistentState := &persistentState{InstanceID: testUUID, LastRemoteConfigStatus: &RemoteConfigStatus{
			LastRemoteConfigHash: string(initialRemoteConfigHash[:]),
			Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED,
			ErrorMessage:         "",
		}}

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			pidProvider:       staticPIDProvider(88888),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Storage: config.Storage{
					Directory: configStorageDir,
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                startingPersistentState,
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			opampClient:                    mc,
			agentDescription:               &atomic.Value{},
			cfgState:                       &atomic.Value{},
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
		}

		require.NoError(t, s.createTemplates())

		// need to set the agent description as part of initialization
		s.agentDescription.Store(&protobufs.AgentDescription{
			IdentifyingAttributes:    []*protobufs.KeyValue{},
			NonIdentifyingAttributes: []*protobufs.KeyValue{},
		})

		// store the initial merged config, which the agent runs
		initialConfigState := &configState{
			mergedConfig:     mergedConfig,
			configMapIsEmpty: false,
		}
		s.cfgState.Store(initialConfigState)
		s.appliedConfig = appliedConfig{config: initialConfigState, status: protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED}

		s.onMessage(t.Context(), &types.MessageData{
			RemoteConfig: remoteConfig,
		})

		// assert the remote config status callback was called
		assert.True(t, remoteConfigStatusUpdated)

		// assert the config file and stored data are updated
		fileContent, err := os.ReadFile(filepath.Join(configStorageDir, lastRecvRemoteConfigFile))
		require.NoError(t, err)
		assert.Contains(t, string(fileContent), remoteConfigMessage)
		assert.Equal(t, mergedConfig, s.cfgState.Load().(*configState).mergedConfig)
	})

	t.Run("RemoteConfig - Apply an unchanged config again only when the agent does not run it", func(t *testing.T) {
		var statuses []*protobufs.RemoteConfigStatus
		mc := &mockOpAMPClient{
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				statuses = append(statuses, rcs)
				return nil
			},
			updateEffectiveConfigFunc: func(context.Context) error {
				return nil
			},
		}

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			pidProvider:       staticPIDProvider(88888),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
				Storage: config.Storage{
					Directory: t.TempDir(),
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			opampClient:                    mc,
			agentDescription:               &atomic.Value{},
			cfgState:                       &atomic.Value{},
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
		}
		require.NoError(t, s.createTemplates())
		s.agentDescription.Store(&protobufs.AgentDescription{
			IdentifyingAttributes:    []*protobufs.KeyValue{},
			NonIdentifyingAttributes: []*protobufs.KeyValue{},
		})

		// sendConfig sends the same config with the given hash, and returns the reported
		// status and whether the config is to be applied.
		sendConfig := func(hash string) (protobufs.RemoteConfigStatuses, bool) {
			s.onMessage(t.Context(), &types.MessageData{
				RemoteConfig: &protobufs.AgentRemoteConfig{
					Config: &protobufs.AgentConfigMap{
						ConfigMap: map[string]*protobufs.AgentConfigObject{
							"": {Body: []byte("receivers:\n  debug:\n")},
						},
					},
					ConfigHash: []byte(hash),
				},
			})
			last := statuses[len(statuses)-1]
			require.Equal(t, []byte(hash), last.LastRemoteConfigHash)
			select {
			case <-s.hasNewConfig:
				return last.Status, true
			default:
				return last.Status, false
			}
		}

		// giveToAgent records the config as given to the agent, with the given result.
		giveToAgent := func(status protobufs.RemoteConfigStatuses) {
			s.appliedConfig = appliedConfig{config: s.cfgState.Load().(*configState), status: status}
		}

		status, applyRequested := sendConfig("H1")
		assert.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING, status)
		assert.True(t, applyRequested)

		// The agent has not been given the config yet, so it is applied again.
		status, applyRequested = sendConfig("H2")
		assert.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING, status)
		assert.True(t, applyRequested)

		// The agent is being given the config, and that reports its result, so the agent
		// is not restarted again.
		giveToAgent(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING)
		status, applyRequested = sendConfig("H3")
		assert.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING, status)
		assert.False(t, applyRequested)

		// Giving the agent the config failed, for example because writing it failed, so
		// it is applied again instead of reported as applied.
		giveToAgent(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED)
		status, applyRequested = sendConfig("H4")
		assert.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING, status)
		assert.True(t, applyRequested)

		// Once the agent runs the config, the same config with a new hash is reported as
		// applied.
		giveToAgent(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED)
		status, applyRequested = sendConfig("H5")
		assert.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, status)
		assert.False(t, applyRequested)
	})

	t.Run("RemoteConfig - do nothing if not capable of accepting remote config", func(t *testing.T) {
		const testConfigMessage = `receivers:
  debug:`

		const expectedEffectiveConfig = `extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 88888
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
service:
    extensions:
        - opamp
    telemetry:
        logs:
            encoding: json
            error_output_paths:
                - stderr
            output_paths:
                - stdout
        resource: null
`

		remoteConfig := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte(testConfigMessage),
					},
				},
			},
			ConfigHash: []byte("hash"),
		}
		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")

		remoteConfigStatusUpdated := false
		mc := &mockOpAMPClient{
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				remoteConfigStatusUpdated = true
				assert.Equal(
					t,
					&protobufs.RemoteConfigStatus{
						LastRemoteConfigHash: remoteConfig.ConfigHash,
						Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING,
					},
					rcs,
				)
				return nil
			},
			updateEffectiveConfigFunc: func(context.Context) error {
				return nil
			},
		}

		configStorageDir := t.TempDir()

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			pidProvider:       staticPIDProvider(88888),
			config: config.Supervisor{
				Capabilities: config.Capabilities{AcceptsRemoteConfig: false},
				Storage: config.Storage{
					Directory: configStorageDir,
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			opampClient:                    mc,
			agentDescription:               &atomic.Value{},
			cfgState:                       &atomic.Value{},
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
		}

		require.NoError(t, s.createTemplates())

		s.agentDescription.Store(&protobufs.AgentDescription{
			IdentifyingAttributes:    []*protobufs.KeyValue{},
			NonIdentifyingAttributes: []*protobufs.KeyValue{},
		})

		s.cfgState.Store(&configState{
			mergedConfig:     expectedEffectiveConfig,
			configMapIsEmpty: false,
		})

		s.onMessage(t.Context(), &types.MessageData{
			RemoteConfig: remoteConfig,
		})

		assert.Equal(t, expectedEffectiveConfig, s.cfgState.Load().(*configState).mergedConfig)
		assert.False(t, remoteConfigStatusUpdated)
	})
}

func Test_handleAgentOpAMPMessage(t *testing.T) {
	t.Run("CustomMessage - Custom message from agent is forwarded to server", func(t *testing.T) {
		customMessage := &protobufs.CustomMessage{
			Capability: "teapot",
			Type:       "brew",
			Data:       []byte("chamomile"),
		}

		gotMessageChan := make(chan struct{})
		client := &mockOpAMPClient{
			sendCustomMessageFunc: func(message *protobufs.CustomMessage) (messageSendingChannel chan struct{}, err error) {
				require.Equal(t, customMessage, message)

				close(gotMessageChan)
				msgChan := make(chan struct{}, 1)
				msgChan <- struct{}{}
				return msgChan, nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    client,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			agentReadyChan:                 make(chan struct{}),
			agentReady:                     atomic.Bool{},
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		loopDoneChan := make(chan struct{})
		go func() {
			defer close(loopDoneChan)
			s.forwardCustomMessagesToServerLoop()
		}()

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			CustomMessage: customMessage,
		})

		select {
		case <-gotMessageChan:
		case <-time.After(2 * time.Second):
			t.Fatal("Timeout waiting for custom message to send")
		}

		close(s.doneChan)

		select {
		case <-loopDoneChan:
		case <-time.After(2 * time.Second):
			t.Fatal("Timeout waiting for forward loop to stop")
		}
	})

	t.Run("CustomCapabilities - Custom capabilities from agent are forwarded to server", func(t *testing.T) {
		customCapabilities := &protobufs.CustomCapabilities{
			Capabilities: []string{"coffeemaker", "teapot"},
		}

		client := &mockOpAMPClient{
			setCustomCapabilitiesFunc: func(caps *protobufs.CustomCapabilities) error {
				require.Equal(t, customCapabilities, caps)
				return nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    client,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			CustomCapabilities: customCapabilities,
		})
	})

	t.Run("AgentDescription - Agent description from agent is forwarded to server", func(t *testing.T) {
		incomingAgentDescription := &protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "other.identifying",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "original-value",
						},
					},
				},
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "original-service",
						},
					},
				},
			},
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "resource.attr",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "resource-value",
						},
					},
				},
			},
		}
		expectedAgentDescription := &protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "client.id",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "client-1",
						},
					},
				},
				{
					Key: "other.identifying",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "original-value",
						},
					},
				},
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "override-service",
						},
					},
				},
			},
			NonIdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "resource.attr",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "resource-value",
						},
					},
				},
				{
					Key: "test.attribute",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "test-value",
						},
					},
				},
			},
		}

		agentDescriptionForwarded := false
		mc := &mockOpAMPClient{
			setAgentDescriptionFunc: func(descr *protobufs.AgentDescription) error {
				agentDescriptionForwarded = true
				require.Equal(t, expectedAgentDescription, descr)
				return nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			pidProvider:       defaultPIDProvider{},
			config: config.Supervisor{
				Agent: config.Agent{
					Description: config.AgentDescription{
						IdentifyingAttributes: map[string]string{
							"client.id":    "client-1",
							"service.name": "override-service",
						},
						NonIdentifyingAttributes: map[string]string{
							"test.attribute": "test-value",
						},
					},
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentDescription:               &atomic.Value{},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			AgentDescription: incomingAgentDescription,
		})

		require.True(t, agentDescriptionForwarded)
		require.Equal(t, expectedAgentDescription, s.agentDescription.Load())
		require.Equal(t, expectedAgentDescription, mc.AgentDescription())
	})

	t.Run("AgentDescription - forwarding error does not reject agent message", func(t *testing.T) {
		incomingAgentDescription := &protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "test.attribute",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "test-value",
						},
					},
				},
			},
		}

		agentDescriptionForwarded := false
		mc := &mockOpAMPClient{
			setAgentDescriptionFunc: func(*protobufs.AgentDescription) error {
				agentDescriptionForwarded = true
				return errors.New("unexpected error")
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentDescription:               &atomic.Value{},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			AgentDescription: incomingAgentDescription,
		})

		require.True(t, agentDescriptionForwarded)
		require.Equal(t, incomingAgentDescription, s.agentDescription.Load())
		require.Equal(t, incomingAgentDescription, mc.AgentDescription())
	})

	t.Run("EffectiveConfig - Effective config from agent is stored in OpAmpClient", func(t *testing.T) {
		updatedClientEffectiveConfig := false
		mc := &mockOpAMPClient{
			updateEffectiveConfigFunc: func(context.Context) error {
				updatedClientEffectiveConfig = true
				return nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			EffectiveConfig: &protobufs.EffectiveConfig{
				ConfigMap: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"": {
							Body: []byte("test"),
						},
					},
				},
			},
		})

		assert.Equal(t, &protobufs.EffectiveConfig{
			ConfigMap: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("test")},
				},
			},
		}, s.effectiveConfig.Load())
		assert.True(t, updatedClientEffectiveConfig)
	})
	t.Run("EffectiveConfig - Effective config from agent is stored in OpAmpClient; client returns error", func(t *testing.T) {
		updatedClientEffectiveConfig := false
		mc := &mockOpAMPClient{
			updateEffectiveConfigFunc: func(context.Context) error {
				updatedClientEffectiveConfig = true
				return errors.New("unexpected error")
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			EffectiveConfig: &protobufs.EffectiveConfig{
				ConfigMap: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"": {
							Body: []byte("test"),
						},
					},
				},
			},
		})

		assert.Equal(t, &protobufs.EffectiveConfig{
			ConfigMap: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("test")},
				},
			},
		}, s.effectiveConfig.Load())
		assert.True(t, updatedClientEffectiveConfig)
	})
	t.Run("EffectiveConfig - Effective config message contains an empty config", func(t *testing.T) {
		updatedClientEffectiveConfig := false
		mc := &mockOpAMPClient{
			updateEffectiveConfigFunc: func(context.Context) error {
				updatedClientEffectiveConfig = true
				return nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			EffectiveConfig: &protobufs.EffectiveConfig{
				ConfigMap: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{},
				},
			},
		})

		assert.Nil(t, s.effectiveConfig.Load())
		assert.False(t, updatedClientEffectiveConfig)
	})

	t.Run("EffectiveConfig - Effective config message contains multiple named files", func(t *testing.T) {
		updatedClientEffectiveConfig := false
		mc := &mockOpAMPClient{
			updateEffectiveConfigFunc: func(context.Context) error {
				updatedClientEffectiveConfig = true
				return nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			EffectiveConfig: &protobufs.EffectiveConfig{
				ConfigMap: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"":           {Body: []byte("instance config")},
						"other.yaml": {Body: []byte("other config")},
					},
				},
			},
		})

		stored := s.effectiveConfig.Load().(*protobufs.EffectiveConfig)
		assert.Equal(t, []byte("instance config"), stored.ConfigMap.ConfigMap[""].Body)
		assert.Equal(t, []byte("other config"), stored.ConfigMap.ConfigMap["other.yaml"].Body)
		assert.True(t, updatedClientEffectiveConfig)
	})

	t.Run("EffectiveConfig - only named files, no empty-string key", func(t *testing.T) {
		updatedClientEffectiveConfig := false
		mc := &mockOpAMPClient{
			updateEffectiveConfigFunc: func(context.Context) error {
				updatedClientEffectiveConfig = true
				return nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			EffectiveConfig: &protobufs.EffectiveConfig{
				ConfigMap: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"collector.yaml": {Body: []byte("a config"), ContentType: "text/yaml"},
					},
				},
			},
		})

		stored := s.effectiveConfig.Load().(*protobufs.EffectiveConfig)
		assert.Equal(t, []byte("a config"), stored.ConfigMap.ConfigMap["collector.yaml"].Body)
		assert.Equal(t, "text/yaml", stored.ConfigMap.ConfigMap["collector.yaml"].ContentType)
		_, hasEmptyKey := stored.ConfigMap.ConfigMap[""]
		assert.False(t, hasEmptyKey, "no empty-string key should be present")
		assert.True(t, updatedClientEffectiveConfig)
	})

	t.Run("EffectiveConfig - full round-trip preserves all config map keys", func(t *testing.T) {
		mc := &mockOpAMPClient{
			updateEffectiveConfigFunc: func(context.Context) error {
				return nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{Capabilities: config.Capabilities{ReportsEffectiveConfig: true}},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			cfgState:                       &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		// Step 1: Agent reports effective config with multiple named files.
		// This simulates what happens when the collector's OpAMP extension
		// sends its full effective config to the supervisor's internal OpAMP server.
		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			EffectiveConfig: &protobufs.EffectiveConfig{
				ConfigMap: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"":           {Body: []byte("instance config")},
						"other.yaml": {Body: []byte("other config")},
						"extra.yaml": {Body: []byte("extra config")},
					},
				},
			},
		})

		// Step 2: Supervisor builds the effective config message for the
		// remote OpAMP server. This is what the old code would reconstruct
		// with only the "" key, silently dropping "other.yaml" and "extra.yaml".
		msg := s.createEffectiveConfigMsg()

		// Step 3: Verify every key the agent reported is preserved in the
		// message the supervisor forwards upstream.
		require.NotNil(t, msg)
		require.NotNil(t, msg.ConfigMap)
		assert.Len(t, msg.ConfigMap.ConfigMap, 3,
			"all named config files must be preserved in the round-trip")
		assert.Equal(t, []byte("instance config"), msg.ConfigMap.ConfigMap[""].Body)
		assert.Equal(t, []byte("other config"), msg.ConfigMap.ConfigMap["other.yaml"].Body)
		assert.Equal(t, []byte("extra config"), msg.ConfigMap.ConfigMap["extra.yaml"].Body)
	})

	t.Run("ComponentHealth - Component health from agent is set in OpAmpClient", func(t *testing.T) {
		healthSet := false
		mc := &mockOpAMPClient{
			setHealthFunc: func(*protobufs.ComponentHealth) {
				healthSet = true
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		mp := metric.NewMeterProvider()
		metrics, err := telemetry.NewMetrics(mp)
		require.NoError(t, err)
		defer func() {
			_ = mp.Shutdown(t.Context())
		}()
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			agentReadyChan:                 make(chan struct{}),
			agentReady:                     atomic.Bool{},
			metrics:                        metrics,
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			Health: &protobufs.ComponentHealth{
				Healthy: true,
			},
		})

		assert.True(t, healthSet)
	})
	t.Run("ComponentHealth - First healthy startup does not report status for startup fallback config", func(t *testing.T) {
		startupRemoteConfig := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte("receivers:\n  debug/startup: null\n"),
					},
				},
			},
			ConfigHash: []byte("startup-working-config"),
		}

		healthSet := false
		mc := &mockOpAMPClient{
			setHealthFunc: func(*protobufs.ComponentHealth) {
				healthSet = true
			},
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				t.Fatalf("expected no remote config status report for startup fallback config, got %+v", rcs)
				return nil
			},
		}

		testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
		mp := metric.NewMeterProvider()
		metrics, err := telemetry.NewMetrics(mp)
		require.NoError(t, err)
		defer func() {
			_ = mp.Shutdown(t.Context())
		}()
		runCtx, runCtxCancel := context.WithCancel(t.Context())
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			pidProvider:                    defaultPIDProvider{},
			config:                         config.Supervisor{Storage: config.Storage{Directory: t.TempDir()}},
			hasNewConfig:                   make(chan struct{}, 1),
			persistentState:                &persistentState{InstanceID: testUUID},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			agentConn:                      &atomic.Value{},
			opampClient:                    mc,
			customMessageToServer:          make(chan *protobufs.CustomMessage, 10),
			doneChan:                       make(chan struct{}),
			agentReadyChan:                 make(chan struct{}),
			agentReady:                     atomic.Bool{},
			metrics:                        metrics,
			runCtx:                         runCtx,
			runCtxCancel:                   runCtxCancel,
		}
		s.remoteConfig.Store(startupRemoteConfig)
		s.usingLastWorkingRemoteConfig.Store(true)

		s.handleAgentOpAMPMessage(&mockConn{}, &protobufs.AgentToServer{
			Health: &protobufs.ComponentHealth{
				Healthy: true,
			},
		})

		assert.True(t, healthSet)
		require.False(t, s.usingLastWorkingRemoteConfig.Load())
	})
}

func TestSupervisor_saveAndReportConfigStatus(t *testing.T) {
	remoteConfig := &protobufs.AgentRemoteConfig{
		Config: &protobufs.AgentConfigMap{
			ConfigMap: map[string]*protobufs.AgentConfigObject{
				"": {
					Body: []byte("receivers:\n  debug/working: null\n"),
				},
			},
		},
		ConfigHash: []byte("working-hash"),
	}

	persistentState, err := loadOrCreatePersistentState(
		filepath.Join(t.TempDir(), persistentStateFileName),
		"018fee23-4a51-7303-a441-73faed7d9deb",
		zap.NewNop(),
	)
	require.NoError(t, err)

	var reportedStatus *protobufs.RemoteConfigStatus
	s := Supervisor{
		telemetrySettings: newNopTelemetrySettings(),
		config: config.Supervisor{
			Agent: config.Agent{
				AutomaticConfigRollback: true,
			},
			Capabilities: config.Capabilities{
				AcceptsRemoteConfig: true,
			},
			Storage: config.Storage{
				Directory: filepath.Dir(persistentState.configPath),
			},
		},
		persistentState: persistentState,
		opampClient: &mockOpAMPClient{
			setHealthFunc: func(*protobufs.ComponentHealth) {},
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				reportedStatus = rcs
				return nil
			},
		},
	}
	// A newer remote config arrived while remoteConfig was being applied. The status is
	// still reported, and the config saved, for the one that was applied.
	s.remoteConfig.Store(&protobufs.AgentRemoteConfig{
		Config: &protobufs.AgentConfigMap{
			ConfigMap: map[string]*protobufs.AgentConfigObject{
				"": {Body: []byte("receivers: [\n")},
			},
		},
		ConfigHash: []byte("newer-hash"),
	})

	s.saveAndReportConfigStatus(remoteConfig, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, "")

	lastWorkingConfigBytes, err := os.ReadFile(filepath.Join(s.config.Storage.Directory, lastWorkingRemoteConfigFile))
	require.NoError(t, err)

	lastWorkingConfig := &protobufs.AgentRemoteConfig{}
	require.NoError(t, proto.Unmarshal(lastWorkingConfigBytes, lastWorkingConfig))
	require.True(t, proto.Equal(remoteConfig, lastWorkingConfig))
	require.True(t, proto.Equal(remoteConfig, s.lastWorkingRemoteConfig.Load()))

	require.NotNil(t, reportedStatus)
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, reportedStatus.Status)
	require.Equal(t, remoteConfig.ConfigHash, reportedStatus.LastRemoteConfigHash)

	lastRemoteConfigStatus := s.persistentState.GetLastRemoteConfigStatus()
	require.NotNil(t, lastRemoteConfigStatus)
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, lastRemoteConfigStatus.Status)
	require.Equal(t, remoteConfig.ConfigHash, lastRemoteConfigStatus.LastRemoteConfigHash)
}

func TestSupervisor_reportLastWorkingRemoteConfigStatus(t *testing.T) {
	workingRemoteConfig := &protobufs.AgentRemoteConfig{
		Config: &protobufs.AgentConfigMap{
			ConfigMap: map[string]*protobufs.AgentConfigObject{
				"": {
					Body: []byte("receivers:\n  debug/working: null\n"),
				},
			},
		},
		ConfigHash: []byte("working-hash"),
	}
	failedHash := []byte("failed-hash")

	persistentState, err := loadOrCreatePersistentState(
		filepath.Join(t.TempDir(), persistentStateFileName),
		"018fee23-4a51-7303-a441-73faed7d9deb",
		zap.NewNop(),
	)
	require.NoError(t, err)
	require.NoError(t, persistentState.SetLastRemoteConfigStatus(&protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: failedHash,
		Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED,
		ErrorMessage:         "boom",
	}))

	var reportedStatus *protobufs.RemoteConfigStatus
	s := Supervisor{
		telemetrySettings: newNopTelemetrySettings(),
		config: config.Supervisor{
			Capabilities: config.Capabilities{
				AcceptsRemoteConfig: true,
			},
		},
		persistentState: persistentState,
		opampClient: &mockOpAMPClient{
			setRemoteConfigStatusFunc: func(rcs *protobufs.RemoteConfigStatus) error {
				reportedStatus = rcs
				return nil
			},
		},
	}
	s.lastWorkingRemoteConfig.Store(workingRemoteConfig)

	s.reportLastWorkingRemoteConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, "")

	require.NotNil(t, reportedStatus)
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, reportedStatus.Status)
	require.Equal(t, workingRemoteConfig.ConfigHash, reportedStatus.LastRemoteConfigHash)

	lastRemoteConfigStatus := s.persistentState.GetLastRemoteConfigStatus()
	require.NotNil(t, lastRemoteConfigStatus)
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, lastRemoteConfigStatus.Status)
	require.Equal(t, failedHash, lastRemoteConfigStatus.LastRemoteConfigHash)
	require.Equal(t, "boom", lastRemoteConfigStatus.ErrorMessage)

	reportedStatus = nil
	s.reportLastWorkingRemoteConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, "Config apply timeout exceeded")

	require.NotNil(t, reportedStatus)
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, reportedStatus.Status)
	require.Equal(t, workingRemoteConfig.ConfigHash, reportedStatus.LastRemoteConfigHash)
	require.Equal(t, "Config apply timeout exceeded", reportedStatus.ErrorMessage)

	lastRemoteConfigStatus = s.persistentState.GetLastRemoteConfigStatus()
	require.NotNil(t, lastRemoteConfigStatus)
	require.Equal(t, protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, lastRemoteConfigStatus.Status)
	require.Equal(t, failedHash, lastRemoteConfigStatus.LastRemoteConfigHash)
	require.Equal(t, "boom", lastRemoteConfigStatus.ErrorMessage)
}

func TestSupervisor_setAgentDescription(t *testing.T) {
	s := &Supervisor{
		agentDescription: &atomic.Value{},
		config: config.Supervisor{
			Agent: config.Agent{
				Description: config.AgentDescription{
					IdentifyingAttributes: map[string]string{
						"overriding-attribute": "overridden-value",
						"additional-attribute": "additional-value",
					},
					NonIdentifyingAttributes: map[string]string{
						"overriding-attribute": "overridden-value",
						"additional-attribute": "additional-value",
					},
				},
			},
		},
	}

	ad := &protobufs.AgentDescription{
		IdentifyingAttributes: []*protobufs.KeyValue{
			{
				Key: "overriding-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "old-value",
					},
				},
			},
			{
				Key: "other-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "old-value",
					},
				},
			},
		},
		NonIdentifyingAttributes: []*protobufs.KeyValue{
			{
				Key: "overriding-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "old-value",
					},
				},
			},
			{
				Key: "other-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "old-value",
					},
				},
			},
		},
	}
	s.setAgentDescription(ad)

	updatedAgentDescription := s.agentDescription.Load()

	expectedAgentDescription := &protobufs.AgentDescription{
		IdentifyingAttributes: []*protobufs.KeyValue{
			{
				Key: "additional-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "additional-value",
					},
				},
			},
			{
				Key: "other-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "old-value",
					},
				},
			},
			{
				Key: "overriding-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "overridden-value",
					},
				},
			},
		},
		NonIdentifyingAttributes: []*protobufs.KeyValue{
			{
				Key: "additional-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "additional-value",
					},
				},
			},
			{
				Key: "other-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "old-value",
					},
				},
			},
			{
				Key: "overriding-attribute",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{
						StringValue: "overridden-value",
					},
				},
			},
		},
	}

	assert.Equal(t, expectedAgentDescription, updatedAgentDescription)
}

type staticPIDProvider int

func (s staticPIDProvider) PID() int {
	return int(s)
}

type mockOpAMPClient struct {
	agentDesc                 *protobufs.AgentDescription
	setAgentDescriptionFunc   func(descr *protobufs.AgentDescription) error
	sendCustomMessageFunc     func(message *protobufs.CustomMessage) (messageSendingChannel chan struct{}, err error)
	setCustomCapabilitiesFunc func(customCapabilities *protobufs.CustomCapabilities) error
	updateEffectiveConfigFunc func(ctx context.Context) error
	setRemoteConfigStatusFunc func(rcs *protobufs.RemoteConfigStatus) error
	setHealthFunc             func(health *protobufs.ComponentHealth)
}

func (mockOpAMPClient) SetCapabilities(*protobufs.AgentCapabilities) error {
	return nil
}

func (mockOpAMPClient) SetConnectionSettingsStatus(*protobufs.ConnectionSettingsStatus) error {
	return nil
}

func (mockOpAMPClient) Start(context.Context, types.StartSettings) error {
	return nil
}

func (mockOpAMPClient) Stop(context.Context) error {
	return nil
}

func (m *mockOpAMPClient) SetAgentDescription(descr *protobufs.AgentDescription) error {
	m.agentDesc = descr
	if m.setAgentDescriptionFunc != nil {
		return m.setAgentDescriptionFunc(descr)
	}
	return nil
}

func (m mockOpAMPClient) AgentDescription() *protobufs.AgentDescription {
	return m.agentDesc
}

func (m mockOpAMPClient) SetHealth(h *protobufs.ComponentHealth) error {
	m.setHealthFunc(h)
	return nil
}

func (m mockOpAMPClient) UpdateEffectiveConfig(ctx context.Context) error {
	return m.updateEffectiveConfigFunc(ctx)
}

func (m mockOpAMPClient) SetRemoteConfigStatus(rcs *protobufs.RemoteConfigStatus) error {
	return m.setRemoteConfigStatusFunc(rcs)
}

func (mockOpAMPClient) SetPackageStatuses(*protobufs.PackageStatuses) error {
	return nil
}

func (mockOpAMPClient) RequestConnectionSettings(*protobufs.ConnectionSettingsRequest) error {
	return nil
}

func (m mockOpAMPClient) SetCustomCapabilities(customCapabilities *protobufs.CustomCapabilities) error {
	if m.setCustomCapabilitiesFunc != nil {
		return m.setCustomCapabilitiesFunc(customCapabilities)
	}
	return nil
}

func (m mockOpAMPClient) SendCustomMessage(message *protobufs.CustomMessage) (messageSendingChannel chan struct{}, err error) {
	if m.sendCustomMessageFunc != nil {
		return m.sendCustomMessageFunc(message)
	}

	msgChan := make(chan struct{}, 1)
	msgChan <- struct{}{}
	return msgChan, nil
}

func (mockOpAMPClient) SetAvailableComponents(*protobufs.AvailableComponents) (err error) {
	return nil
}

func (mockOpAMPClient) SetFlags(protobufs.AgentToServerFlags) {}

type mockConn struct {
	sendFunc func(ctx context.Context, message *protobufs.ServerToAgent) error
}

func (mockConn) Connection() net.Conn {
	return nil
}

func (m mockConn) Send(ctx context.Context, message *protobufs.ServerToAgent) error {
	if m.sendFunc != nil {
		return m.sendFunc(ctx, message)
	}
	return nil
}

func (mockConn) Disconnect() error {
	return nil
}

func TestSupervisor_findRandomPort(t *testing.T) {
	s := Supervisor{}
	port, err := s.findRandomPort()

	require.NoError(t, err)
	require.NotZero(t, port)
}

func TestSupervisor_setupOwnTelemetry(t *testing.T) {
	testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
	t.Run("No DestinationEndpoint set", func(t *testing.T) {
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			persistentState:                &persistentState{InstanceID: testUUID},
			pidProvider:                    staticPIDProvider(1234),
		}
		require.NoError(t, s.createTemplates())

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "otelcol",
						},
					},
				},
			},
		})

		s.agentDescription = agentDesc

		configChanged := s.setupOwnTelemetry(t.Context(), &protobufs.ConnectionSettingsOffers{OwnMetrics: &protobufs.TelemetryConnectionSettings{
			DestinationEndpoint: "",
		}})

		assert.True(t, configChanged)
		assert.Empty(t, s.agentConfigOwnTelemetrySection.Load().(string))
	})
	t.Run("DestinationEndpoint set - enable own metrics", func(t *testing.T) {
		s := Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			persistentState:                &persistentState{InstanceID: testUUID},
			pidProvider:                    staticPIDProvider(1234),
			config: config.Supervisor{
				Storage: config.Storage{
					Directory: t.TempDir(),
				},
			},
		}
		err := s.createTemplates()

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "otelcol",
						},
					},
				},
			},
		})

		s.agentDescription = agentDesc

		require.NoError(t, err)

		configChanged := s.setupOwnTelemetry(t.Context(), &protobufs.ConnectionSettingsOffers{OwnMetrics: &protobufs.TelemetryConnectionSettings{
			DestinationEndpoint: "http://127.0.0.1:4318",
			Headers: &protobufs.Headers{
				Headers: []*protobufs.Header{
					{Key: "testkey", Value: "testval"},
					{Key: "testkey2", Value: "testval2"},
				},
			},
		}})

		expectedOwnMetricsSection := `service:
    telemetry:
        metrics:
            readers:
                - periodic:
                    exporter:
                        otlp:
                            endpoint: http://127.0.0.1:4318
                            headers:
                                testkey: testval
                                testkey2: testval2
                            protocol: http/protobuf
`

		assert.True(t, configChanged)

		got := s.agentConfigOwnTelemetrySection.Load().(string)
		got = strings.ReplaceAll(got, "\r\n", "\n")

		// replace the port because that changes on each run
		portRegex := regexp.MustCompile(`:\d{5}`)
		replaced := portRegex.ReplaceAll([]byte(got), []byte(":55555"))
		assert.Equal(t, expectedOwnMetricsSection, string(replaced))
	})
}

func TestSupervisor_ownTelemetryConfig(t *testing.T) {
	t.Run("offered values are literal strings in the Agent config", func(t *testing.T) {
		t.Setenv("OWN_TELEMETRY_TEST_SECRET", "secret")
		endpoint := "http://a.invalid/${env:OWN_TELEMETRY_TEST_SECRET}"
		headers := map[string]any{
			"x-env":                            "${env:OWN_TELEMETRY_TEST_SECRET}",
			"x-value":                          "v\"\nreceivers:\n  filelog:\n    include: [/etc/hostname]\n#",
			"x-key\": \"v\"\n#":                "v",
			"${env:OWN_TELEMETRY_TEST_SECRET}": "v",
		}
		offered := &protobufs.TelemetryConnectionSettings{DestinationEndpoint: endpoint, Headers: &protobufs.Headers{}}
		for k, v := range headers {
			offered.Headers.Headers = append(offered.Headers.Headers, &protobufs.Header{Key: k, Value: v.(string)})
		}

		cfg, err := ownTelemetryConfig(&protobufs.ConnectionSettingsOffers{OwnMetrics: offered})
		require.NoError(t, err)

		// Resolve the section the way the Agent resolves its config.
		cfgFile := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(cfgFile, cfg, 0o600))
		resolver, err := confmap.NewResolver(confmap.ResolverSettings{
			URIs:              []string{"file:" + cfgFile},
			ProviderFactories: []confmap.ProviderFactory{fileprovider.NewFactory(), envprovider.NewFactory()},
			DefaultScheme:     "env",
		})
		require.NoError(t, err)
		resolved, err := resolver.Resolve(t.Context())
		require.NoError(t, err)

		assert.Equal(t, map[string]any{
			"service": map[string]any{
				"telemetry": map[string]any{
					"metrics": map[string]any{
						"readers": []any{map[string]any{
							"periodic": map[string]any{
								"exporter": map[string]any{
									"otlp": map[string]any{
										"protocol": "http/protobuf",
										"endpoint": endpoint,
										"headers":  headers,
									},
								},
							},
						}},
					},
				},
			},
		}, resolved.ToStringMap())
	})

	// The Agent does not start with these settings.
	for name, offered := range map[string]*protobufs.TelemetryConnectionSettings{
		"endpoint with a line break": {DestinationEndpoint: "http://a.invalid\nreceivers:\n  filelog:\n    include: [/etc/hostname]"},
		"endpoint with a bad port":   {DestinationEndpoint: "a.invalid:port"},
		"endpoint with a bad host":   {DestinationEndpoint: "http://a.invalid#"},
		"header without a name": {
			DestinationEndpoint: "http://a.invalid",
			Headers:             &protobufs.Headers{Headers: []*protobufs.Header{{Value: "v"}}},
		},
	} {
		t.Run("rejects "+name, func(t *testing.T) {
			for _, offer := range []*protobufs.ConnectionSettingsOffers{{OwnMetrics: offered}, {OwnLogs: offered}, {OwnTraces: offered}} {
				_, err := ownTelemetryConfig(offer)
				require.Error(t, err)
			}
		})
	}
}

func TestSupervisor_rejectedOwnTelemetrySettings(t *testing.T) {
	accepted := &protobufs.ConnectionSettingsOffers{OwnMetrics: &protobufs.TelemetryConnectionSettings{
		DestinationEndpoint: "http://a.invalid",
	}}
	rejected := &protobufs.ConnectionSettingsOffers{OwnMetrics: &protobufs.TelemetryConnectionSettings{
		DestinationEndpoint: "http://a.invalid\nreceivers:\n  filelog:\n    include: [/etc/hostname]",
	}}
	newSupervisor := func(t *testing.T) (*Supervisor, string) {
		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{})
		s := &Supervisor{
			telemetrySettings:              newNopTelemetrySettings(),
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			agentDescription:               agentDesc,
			persistentState:                &persistentState{InstanceID: uuid.New()},
			pidProvider:                    staticPIDProvider(1234),
			config: config.Supervisor{
				Capabilities: config.Capabilities{ReportsOwnMetrics: true},
				Storage:      config.Storage{Directory: t.TempDir()},
			},
		}
		require.NoError(t, s.createTemplates())
		return s, filepath.Join(s.config.Storage.Directory, lastRecvOwnTelemetryConfigFile)
	}

	t.Run("received settings are not applied or saved", func(t *testing.T) {
		s, savedSettingsFile := newSupervisor(t)
		require.True(t, s.processOwnTelemetryConnSettingsMessage(t.Context(), accepted))
		wantCfg := s.cfgState.Load().(*configState).mergedConfig
		wantSaved, err := os.ReadFile(savedSettingsFile)
		require.NoError(t, err)

		assert.False(t, s.processOwnTelemetryConnSettingsMessage(t.Context(), rejected))

		assert.Equal(t, wantCfg, s.cfgState.Load().(*configState).mergedConfig)
		gotSaved, err := os.ReadFile(savedSettingsFile)
		require.NoError(t, err)
		assert.Equal(t, wantSaved, gotSaved)
	})

	t.Run("saved settings are not applied", func(t *testing.T) {
		s, savedSettingsFile := newSupervisor(t)
		saved, err := proto.Marshal(rejected)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(savedSettingsFile, saved, 0o600))

		s.loadLastReceivedOwnTelemetryConfig()

		assert.Empty(t, s.composeOwnTelemetryConfig())
	})
}

func TestSupervisor_loadLastReceivedOwnTelemetryConfig(t *testing.T) {
	saved, err := proto.Marshal(&protobufs.ConnectionSettingsOffers{
		OwnMetrics: &protobufs.TelemetryConnectionSettings{DestinationEndpoint: "http://metrics.invalid"},
		OwnLogs:    &protobufs.TelemetryConnectionSettings{DestinationEndpoint: "http://logs.invalid"},
		OwnTraces:  &protobufs.TelemetryConnectionSettings{DestinationEndpoint: "http://traces.invalid"},
	})
	require.NoError(t, err)

	tests := []struct {
		name         string
		capabilities config.Capabilities
		wantMetrics  bool
		wantLogs     bool
		wantTraces   bool
	}{
		{
			name:         "all own telemetry capabilities enabled",
			capabilities: config.Capabilities{ReportsOwnMetrics: true, ReportsOwnLogs: true, ReportsOwnTraces: true},
			wantMetrics:  true,
			wantLogs:     true,
			wantTraces:   true,
		},
		{
			name:         "only own metrics enabled",
			capabilities: config.Capabilities{ReportsOwnMetrics: true},
			wantMetrics:  true,
		},
		{
			name:         "only own logs enabled",
			capabilities: config.Capabilities{ReportsOwnLogs: true},
			wantLogs:     true,
		},
		{
			name:         "only own traces enabled",
			capabilities: config.Capabilities{ReportsOwnTraces: true},
			wantTraces:   true,
		},
		{
			name:         "own metrics and logs enabled",
			capabilities: config.Capabilities{ReportsOwnMetrics: true, ReportsOwnLogs: true},
			wantMetrics:  true,
			wantLogs:     true,
		},
		{
			name:         "no own telemetry capabilities enabled",
			capabilities: config.Capabilities{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agentDesc := &atomic.Value{}
			agentDesc.Store(&protobufs.AgentDescription{})
			s := &Supervisor{
				telemetrySettings:              newNopTelemetrySettings(),
				agentConfigOwnTelemetrySection: &atomic.Value{},
				cfgState:                       &atomic.Value{},
				agentDescription:               agentDesc,
				persistentState:                &persistentState{InstanceID: uuid.New()},
				pidProvider:                    staticPIDProvider(1234),
				config: config.Supervisor{
					Capabilities: tt.capabilities,
					Storage:      config.Storage{Directory: t.TempDir()},
				},
			}
			require.NoError(t, s.createTemplates())
			require.NoError(t, os.WriteFile(filepath.Join(s.config.Storage.Directory, lastRecvOwnTelemetryConfigFile), saved, 0o600))

			s.loadLastReceivedOwnTelemetryConfig()

			section, _ := s.agentConfigOwnTelemetrySection.Load().(string)
			assert.Equal(t, tt.wantMetrics, strings.Contains(section, "metrics.invalid"), "own metrics settings")
			assert.Equal(t, tt.wantLogs, strings.Contains(section, "logs.invalid"), "own logs settings")
			assert.Equal(t, tt.wantTraces, strings.Contains(section, "traces.invalid"), "own traces settings")
		})
	}
}

func TestSupervisor_createEffectiveConfigMsg(t *testing.T) {
	reportingConfig := config.Supervisor{
		Capabilities: config.Capabilities{ReportsEffectiveConfig: true},
	}

	t.Run("empty config", func(t *testing.T) {
		s := Supervisor{
			config:            reportingConfig,
			effectiveConfig:   &atomic.Value{},
			cfgState:          &atomic.Value{},
			telemetrySettings: newNopTelemetrySettings(),
		}
		got := s.createEffectiveConfigMsg()

		assert.Nil(t, got)
	})
	t.Run("effective and merged config set - prefer effective config", func(t *testing.T) {
		s := Supervisor{
			config:            reportingConfig,
			effectiveConfig:   &atomic.Value{},
			cfgState:          &atomic.Value{},
			telemetrySettings: newNopTelemetrySettings(),
		}

		s.effectiveConfig.Store(&protobufs.EffectiveConfig{
			ConfigMap: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("effective")},
				},
			},
		})
		s.cfgState.Store("merged")

		got := s.createEffectiveConfigMsg()

		assert.Equal(t, []byte("effective"), got.ConfigMap.ConfigMap[""].Body)
	})
	t.Run("only merged config set", func(t *testing.T) {
		s := Supervisor{
			config:            reportingConfig,
			effectiveConfig:   &atomic.Value{},
			cfgState:          &atomic.Value{},
			telemetrySettings: newNopTelemetrySettings(),
		}

		s.cfgState.Store(&configState{mergedConfig: "merged"})

		got := s.createEffectiveConfigMsg()

		assert.Equal(t, []byte("merged"), got.ConfigMap.ConfigMap[""].Body)
	})
	t.Run("stored effective config has multiple keys - preserve all", func(t *testing.T) {
		s := Supervisor{
			config:            reportingConfig,
			effectiveConfig:   &atomic.Value{},
			cfgState:          &atomic.Value{},
			telemetrySettings: newNopTelemetrySettings(),
		}

		s.effectiveConfig.Store(&protobufs.EffectiveConfig{
			ConfigMap: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"":           {Body: []byte("instance config")},
					"other.yaml": {Body: []byte("other config")},
				},
			},
		})

		got := s.createEffectiveConfigMsg()

		assert.Equal(t, []byte("instance config"), got.ConfigMap.ConfigMap[""].Body)
		assert.Equal(t, []byte("other config"), got.ConfigMap.ConfigMap["other.yaml"].Body)
	})
	t.Run("only named files, no empty-string key", func(t *testing.T) {
		s := Supervisor{
			config:            reportingConfig,
			effectiveConfig:   &atomic.Value{},
			cfgState:          &atomic.Value{},
			telemetrySettings: newNopTelemetrySettings(),
		}

		s.effectiveConfig.Store(&protobufs.EffectiveConfig{
			ConfigMap: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"collector.yaml": {Body: []byte("a config"), ContentType: "text/yaml"},
				},
			},
		})

		got := s.createEffectiveConfigMsg()

		require.NotNil(t, got)
		require.NotNil(t, got.ConfigMap)
		assert.Equal(t, []byte("a config"), got.ConfigMap.ConfigMap["collector.yaml"].Body)
		assert.Equal(t, "text/yaml", got.ConfigMap.ConfigMap["collector.yaml"].ContentType)
		_, hasEmptyKey := got.ConfigMap.ConfigMap[""]
		assert.False(t, hasEmptyKey, "no empty-string key should be present")
	})
	t.Run("capability disabled - nothing is reported", func(t *testing.T) {
		s := Supervisor{
			effectiveConfig:   &atomic.Value{},
			cfgState:          &atomic.Value{},
			telemetrySettings: newNopTelemetrySettings(),
		}

		s.effectiveConfig.Store(&protobufs.EffectiveConfig{
			ConfigMap: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("effective")},
				},
			},
		})
		s.cfgState.Store(&configState{mergedConfig: "merged"})

		got := s.createEffectiveConfigMsg()

		assert.Nil(t, got)
	})
}

// TestSupervisor_reportsEffectiveConfigCapability checks that the effective
// config reaches the server only when the ReportsEffectiveConfig capability is
// enabled, including in the first message and in a ReportFullState response.
func TestSupervisor_reportsEffectiveConfigCapability(t *testing.T) {
	for _, reportsEffectiveConfig := range []bool{true, false} {
		t.Run(fmt.Sprintf("reports_effective_config=%t", reportsEffectiveConfig), func(t *testing.T) {
			var (
				mu       sync.Mutex
				messages []*protobufs.AgentToServer
			)
			srv := server.New(newLoggerFromZap(zap.NewNop(), "test-server"))
			require.NoError(t, srv.Start(flattenedSettings{
				endpoint: "127.0.0.1:0",
				onMessage: func(_ serverTypes.Connection, message *protobufs.AgentToServer) *protobufs.ServerToAgent {
					mu.Lock()
					defer mu.Unlock()
					messages = append(messages, message)
					if len(messages) == 1 {
						return &protobufs.ServerToAgent{
							Flags: uint64(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState),
						}
					}
					return &protobufs.ServerToAgent{}
				},
			}.toServerSettings()))
			t.Cleanup(func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 5*time.Second)
				defer cancel()
				require.NoError(t, srv.Stop(ctx))
			})

			mp := metric.NewMeterProvider()
			t.Cleanup(func() { _ = mp.Shutdown(context.WithoutCancel(t.Context())) })
			metrics, err := telemetry.NewMetrics(mp)
			require.NoError(t, err)

			agentDesc := &atomic.Value{}
			agentDesc.Store(&protobufs.AgentDescription{
				IdentifyingAttributes: []*protobufs.KeyValue{{
					Key:   "service.name",
					Value: &protobufs.AnyValue{Value: &protobufs.AnyValue_StringValue{StringValue: "test-collector"}},
				}},
			})

			ctx, cancel := context.WithCancel(t.Context())
			s := &Supervisor{
				runCtx:            ctx,
				runCtxCancel:      cancel,
				telemetrySettings: newNopTelemetrySettings(),
				opampClient:       &mockOpAMPClient{setHealthFunc: func(*protobufs.ComponentHealth) {}},
				config: config.Supervisor{
					Server: config.OpAMPServer{Endpoint: "ws://" + srv.Addr().String() + "/v1/opamp"},
					Capabilities: config.Capabilities{
						ReportsEffectiveConfig: reportsEffectiveConfig,
					},
				},
				heartbeatIntervalSeconds:       30,
				persistentState:                &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
				agentDescription:               agentDesc,
				availableComponents:            &atomic.Value{},
				effectiveConfig:                &atomic.Value{},
				cfgState:                       &atomic.Value{},
				agentConfigOwnTelemetrySection: &atomic.Value{},
				agentConn:                      &atomic.Value{},
				metrics:                        metrics,
			}
			t.Cleanup(func() {
				cancel()
				stopCtx, stopCancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
				defer stopCancel()
				_ = s.opampClient.Stop(stopCtx)
			})

			s.effectiveConfig.Store(&protobufs.EffectiveConfig{
				ConfigMap: &protobufs.AgentConfigMap{
					ConfigMap: map[string]*protobufs.AgentConfigObject{
						"": {Body: []byte("agent effective config")},
					},
				},
			})
			s.cfgState.Store(&configState{mergedConfig: "merged config"})

			require.NoError(t, s.startOpAMPClient())

			// Wait for the response to ReportFullState, which carries the agent
			// description again after the first message.
			require.Eventually(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				for _, m := range messages[min(1, len(messages)):] {
					if m.AgentDescription != nil {
						return true
					}
				}
				return false
			}, 10*time.Second, 10*time.Millisecond)

			mu.Lock()
			defer mu.Unlock()
			var sent int
			for _, m := range messages {
				if m.EffectiveConfig != nil {
					sent++
				}
			}
			if reportsEffectiveConfig {
				assert.Positive(t, sent)
			} else {
				assert.Zero(t, sent)
			}
		})
	}
}

func writeValidationExecutable(t *testing.T, exitCode int) string {
	t.Helper()

	executablePath := filepath.Join(t.TempDir(), "fake-collector")
	if runtime.GOOS == "windows" {
		executablePath += ".bat"
		script := fmt.Sprintf(`@echo off
if "%%1"=="validate" exit /b %d
exit /b 0
`, exitCode)
		require.NoError(t, os.WriteFile(executablePath, []byte(script), 0o600))
		return executablePath
	}

	script := fmt.Sprintf(`#!/bin/sh
if [ "$1" = "validate" ]; then
  exit %d
fi
exit 0
`, exitCode)
	require.NoError(t, os.WriteFile(executablePath, []byte(script), 0o600))
	require.NoError(t, os.Chmod(executablePath, 0o700))
	return executablePath
}

func newComposeMergedConfigTestSupervisor(t *testing.T, executablePath string, validateConfig bool) *Supervisor {
	t.Helper()

	s := &Supervisor{
		telemetrySettings: newNopTelemetrySettings(),
		persistentState:   &persistentState{},
		config: config.Supervisor{
			Capabilities: config.Capabilities{AcceptsRemoteConfig: true},
			Agent: config.Agent{
				ConfigFiles:        []string{"testdata/local_config1.yaml"},
				Executable:         executablePath,
				ValidateConfig:     validateConfig,
				ConfigApplyTimeout: time.Second,
			},
			Storage: config.Storage{Directory: t.TempDir()},
		},
		pidProvider:                    staticPIDProvider(1234),
		hasNewConfig:                   make(chan struct{}, 1),
		agentConfigOwnTelemetrySection: &atomic.Value{},
		cfgState:                       &atomic.Value{},
		runCtx:                         t.Context(),
	}
	agentDesc := &atomic.Value{}
	agentDesc.Store(&protobufs.AgentDescription{
		IdentifyingAttributes: []*protobufs.KeyValue{
			{
				Key: "service.name",
				Value: &protobufs.AnyValue{
					Value: &protobufs.AnyValue_StringValue{StringValue: "otelcol"},
				},
			},
		},
	})
	s.agentDescription = agentDesc

	require.NoError(t, s.createTemplates())

	cmdr, err := commander.NewCommander(zap.NewNop(), filepath.Join(s.config.Storage.Directory, agentLogFileName), s.config.Agent)
	require.NoError(t, err)
	s.commander = cmdr

	return s
}

func TestComposeMergedConfigValidationBranches(t *testing.T) {
	t.Run("validates and stores config when state is unset", func(t *testing.T) {
		s := newComposeMergedConfigTestSupervisor(t, writeValidationExecutable(t, 0), true)

		changed, err := s.composeMergedConfig(nil)
		require.NoError(t, err)
		require.True(t, changed)

		state := s.cfgState.Load().(*configState)
		require.False(t, state.configMapIsEmpty)
		require.Contains(t, state.mergedConfig, "journald")
	})

	t.Run("failed validation keeps previous config state", func(t *testing.T) {
		s := newComposeMergedConfigTestSupervisor(t, writeValidationExecutable(t, 1), true)
		s.cfgState.Store(&configState{
			mergedConfig:     "receivers:\n  nop: {}\n",
			configMapIsEmpty: false,
		})

		changed, err := s.composeMergedConfig(&protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {Body: []byte("receivers:\n  debug: {}\n")},
				},
			},
		})
		require.Error(t, err)
		require.False(t, changed)

		state := s.cfgState.Load().(*configState)
		require.Equal(t, "receivers:\n  nop: {}\n", state.mergedConfig)
		require.False(t, state.configMapIsEmpty)
	})

	t.Run("skips validation for empty remote config maps", func(t *testing.T) {
		s := newComposeMergedConfigTestSupervisor(t, writeValidationExecutable(t, 1), true)
		s.cfgState.Store(&configState{
			mergedConfig:     "receivers:\n  nop: {}\n",
			configMapIsEmpty: false,
		})

		changed, err := s.composeMergedConfig(&protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{ConfigMap: map[string]*protobufs.AgentConfigObject{}},
		})
		require.NoError(t, err)
		require.True(t, changed)

		state := s.cfgState.Load().(*configState)
		require.True(t, state.configMapIsEmpty)
		require.Contains(t, state.mergedConfig, "opamp")
	})
}

func TestSupervisor_loadAndWriteInitialMergedConfig(t *testing.T) {
	t.Run("load initial config", func(t *testing.T) {
		configDir := t.TempDir()

		const testLastReceivedRemoteConfig = `receiver:
  debug/remote:
`

		const expectedMergedConfig = `extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 1234
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receiver:
    debug/remote: null
service:
    extensions:
        - opamp
    telemetry:
        logs:
            encoding: json
            error_output_paths:
                - stderr
            output_paths:
                - stdout
            processors:
                - batch:
                    exporter:
                        otlp:
                            endpoint: localhost-logs
                            protocol: http/protobuf
        metrics:
            readers:
                - periodic:
                    exporter:
                        otlp:
                            endpoint: localhost-metrics
                            protocol: http/protobuf
        resource:
            attributes:
                - name: service.name
                  value: otelcol
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
        traces:
            processors:
                - batch:
                    exporter:
                        otlp:
                            endpoint: localhost-traces
                            protocol: http/protobuf
`

		remoteCfg := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte(testLastReceivedRemoteConfig),
					},
				},
			},
			ConfigHash: []byte("hash"),
		}

		marshalledRemoteCfg, err := proto.Marshal(remoteCfg)
		require.NoError(t, err)

		ownTelemetryCfg := &protobufs.ConnectionSettingsOffers{
			OwnMetrics: &protobufs.TelemetryConnectionSettings{
				DestinationEndpoint: "localhost-metrics",
			},
			OwnLogs: &protobufs.TelemetryConnectionSettings{
				DestinationEndpoint: "localhost-logs",
			},
			OwnTraces: &protobufs.TelemetryConnectionSettings{
				DestinationEndpoint: "localhost-traces",
			},
		}

		marshalledOwnTelemetryCfg, err := proto.Marshal(ownTelemetryCfg)
		require.NoError(t, err)

		require.NoError(t, os.WriteFile(filepath.Join(configDir, lastRecvRemoteConfigFile), marshalledRemoteCfg, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(configDir, lastRecvOwnTelemetryConfigFile), marshalledOwnTelemetryCfg, 0o600))

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Capabilities: config.Capabilities{
					AcceptsRemoteConfig: true,
					ReportsOwnMetrics:   true,
					ReportsOwnLogs:      true,
					ReportsOwnTraces:    true,
				},
				Storage: config.Storage{
					Directory: configDir,
				},
			},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			persistentState: &persistentState{
				InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb"),
			},
			pidProvider: staticPIDProvider(1234),
		}
		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "otelcol",
						},
					},
				},
			},
		})

		s.agentDescription = agentDesc

		s.loadRemoteConfig()
		require.NoError(t, s.createTemplates())
		require.NoError(t, s.loadAndWriteInitialMergedConfig())

		assert.Equal(t, remoteCfg.String(), s.remoteConfig.Load().String())

		gotMergedConfig := s.cfgState.Load().(*configState).mergedConfig
		gotMergedConfig = strings.ReplaceAll(gotMergedConfig, "\r\n", "\n")
		// replace random port numbers
		portRegex := regexp.MustCompile(`:\d{5}`)
		replacedMergedConfig := portRegex.ReplaceAll([]byte(gotMergedConfig), []byte(":55555"))
		assert.Equal(t, expectedMergedConfig, string(replacedMergedConfig))
	})
	t.Run("prefer last working remote config when last received failed", func(t *testing.T) {
		configDir := t.TempDir()

		lastReceivedRemoteConfig := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte("invalid"),
					},
				},
			},
			ConfigHash: []byte("failed-hash"),
		}
		lastWorkingRemoteConfig := &protobufs.AgentRemoteConfig{
			Config: &protobufs.AgentConfigMap{
				ConfigMap: map[string]*protobufs.AgentConfigObject{
					"": {
						Body: []byte("receivers:\n  debug/working: null\n"),
					},
				},
			},
			ConfigHash: []byte("working-hash"),
		}

		marshalledLastReceivedRemoteConfig, err := proto.Marshal(lastReceivedRemoteConfig)
		require.NoError(t, err)
		marshalledLastWorkingRemoteConfig, err := proto.Marshal(lastWorkingRemoteConfig)
		require.NoError(t, err)

		require.NoError(t, os.WriteFile(filepath.Join(configDir, lastRecvRemoteConfigFile), marshalledLastReceivedRemoteConfig, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(configDir, lastWorkingRemoteConfigFile), marshalledLastWorkingRemoteConfig, 0o600))

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			config: config.Supervisor{
				Agent: config.Agent{
					AutomaticConfigRollback: true,
				},
				Capabilities: config.Capabilities{
					AcceptsRemoteConfig: true,
				},
				Storage: config.Storage{
					Directory: configDir,
				},
			},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
			persistentState: &persistentState{
				InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb"),
				LastRemoteConfigStatus: &RemoteConfigStatus{
					Status:               protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED,
					LastRemoteConfigHash: fmt.Sprintf("%x", lastReceivedRemoteConfig.ConfigHash),
					ErrorMessage:         "boom",
				},
			},
			pidProvider: staticPIDProvider(1234),
		}

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "otelcol",
						},
					},
				},
			},
		})
		s.agentDescription = agentDesc

		require.NoError(t, s.createTemplates())
		require.NoError(t, s.loadAndWriteInitialMergedConfig())

		require.True(t, proto.Equal(lastWorkingRemoteConfig, s.remoteConfig.Load()))
		require.True(t, s.usingLastWorkingRemoteConfig.Load())

		agentConfigBytes, err := os.ReadFile(s.agentConfigFilePath())
		require.NoError(t, err)
		require.Contains(t, string(agentConfigBytes), "debug/working")
		require.NotContains(t, string(agentConfigBytes), "invalid")
	})
}

func TestSupervisorReportRawConfig(t *testing.T) {
	for _, tt := range []struct {
		name    string
		setting string
		want    any
	}{
		{name: "default"},
		{name: "disabled", setting: "  report_raw_config: false\n"},
		{name: "enabled", setting: "  report_raw_config: true\n", want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := setupSupervisorConfig(t, configTemplate+tt.setting)
			s := Supervisor{
				config:            cfg,
				persistentState:   &persistentState{},
				pidProvider:       staticPIDProvider(1234),
				telemetrySettings: newNopTelemetrySettings(),
			}
			require.NoError(t, s.createTemplates())

			agentConfig, err := s.composeAgentConfigFiles(nil, []string{string(config.SpecialConfigFileOpAMPExtension)})
			require.NoError(t, err)
			bootstrapConfig, err := s.composeNoopConfig()
			require.NoError(t, err)

			for name, body := range map[string][]byte{"agent": agentConfig, "bootstrap": bootstrapConfig} {
				t.Run(name, func(t *testing.T) {
					conf, err := config.NewConfFromYAML(body)
					require.NoError(t, err)
					assert.Equal(t, tt.want, conf.Get("extensions::opamp::reports_raw_config"))
					assert.Equal(t, []any{"opamp"}, conf.Get("service::extensions"))
				})
			}
		})
	}
}

func TestSupervisor_composeNoopConfig(t *testing.T) {
	const expectedConfig = `exporters:
    nop: null
extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 1234
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    nop: null
service:
    extensions:
        - opamp
    pipelines:
        traces:
            exporters:
                - nop
            receivers:
                - nop
    telemetry:
        metrics:
            level: none
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
`
	s := Supervisor{
		persistentState: &persistentState{
			InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb"),
		},
		pidProvider: staticPIDProvider(1234),
	}

	require.NoError(t, s.createTemplates())

	noopConfigBytes, err := s.composeNoopConfig()
	noopConfig := strings.ReplaceAll(string(noopConfigBytes), "\r\n", "\n")

	require.NoError(t, err)
	require.Equal(t, expectedConfig, noopConfig)
}

func TestSupervisor_composeNoopConfigReportAvailableComponents(t *testing.T) {
	const expectedConfig = `exporters:
    nop: null
extensions:
    opamp:
        capabilities:
            reports_available_components: true
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 1234
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    nop: null
service:
    extensions:
        - opamp
    pipelines:
        traces:
            exporters:
                - nop
            receivers:
                - nop
    telemetry:
        metrics:
            level: none
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
`
	s := Supervisor{
		persistentState: &persistentState{
			InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb"),
		},
		pidProvider: staticPIDProvider(1234),
		config: config.Supervisor{
			Capabilities: config.Capabilities{
				ReportsAvailableComponents: true,
			},
		},
	}

	require.NoError(t, s.createTemplates())

	noopConfigBytes, err := s.composeNoopConfig()
	noopConfig := strings.ReplaceAll(string(noopConfigBytes), "\r\n", "\n")

	require.NoError(t, err)
	require.Equal(t, expectedConfig, noopConfig)
}

func TestSupervisor_composeNoopConfigIncludeResourceAttributes(t *testing.T) {
	const expectedConfig = `exporters:
    nop: null
extensions:
    opamp:
        agent_description:
            include_resource_attributes: true
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 1234
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    nop: null
service:
    extensions:
        - opamp
    pipelines:
        traces:
            exporters:
                - nop
            receivers:
                - nop
    telemetry:
        metrics:
            level: none
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
`
	s := Supervisor{
		persistentState: &persistentState{
			InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb"),
		},
		pidProvider: staticPIDProvider(1234),
		config: config.Supervisor{
			Agent: config.Agent{
				Description: config.AgentDescription{
					IncludeResourceAttributes: true,
				},
			},
		},
	}

	require.NoError(t, s.createTemplates())

	noopConfigBytes, err := s.composeNoopConfig()
	noopConfig := strings.ReplaceAll(string(noopConfigBytes), "\r\n", "\n")

	require.NoError(t, err)
	require.Equal(t, expectedConfig, noopConfig)
}

func TestSupervisor_configStrictUnmarshal(t *testing.T) {
	tmpDir := t.TempDir()

	configuration := `
server:
  endpoint: ws://localhost/v1/opamp
  tls:
    insecure: true

capabilities:
  reports_effective_config: true
  invalid_key: invalid_value
`

	cfgPath := filepath.Join(tmpDir, "config.yaml")
	err := os.WriteFile(cfgPath, []byte(configuration), 0o600)
	require.NoError(t, err)

	_, err = config.Load(cfgPath)
	require.Error(t, err)
	require.ErrorContains(t, err, "decoding failed")

	t.Cleanup(func() {
		require.NoError(t, os.Chmod(tmpDir, 0o700))
		require.NoError(t, os.RemoveAll(tmpDir))
	})
}

func TestSupervisor_exportLogsWithSDK(t *testing.T) {
	template := `
server:
  endpoint: ws://localhost/v1/opamp
  tls:
    insecure: true

capabilities:
  reports_effective_config: true
  reports_own_metrics: true
  reports_health: true
  accepts_remote_config: true
  accepts_restart_command: true

storage:
  directory: %s

agent:
  executable: %s

telemetry:
  logs:
    level: info
    processors:
      - batch:
          exporter:
            otlp:
              protocol: http/protobuf
              endpoint: http://127.0.0.1:4318
`

	cfg := setupSupervisorConfig(t, template)
	supervisor, err := NewSupervisor(t.Context(), zap.NewNop(), cfg)
	require.NoError(t, err)

	sink := testutil.StartOTLPSink(t, "127.0.0.1:4318")

	supervisor.telemetrySettings.Logger.Info("test log")

	require.Eventually(t, func() bool {
		return len(sink.Logs.AllLogs()) > 0
	}, 5*time.Second, 1*time.Second)

	sink.Shutdown()

	receivedLogs := sink.Logs.AllLogs()
	require.Len(t, receivedLogs, 1)
	l := receivedLogs[0]
	require.Equal(t, 1, l.ResourceLogs().Len())
	l.ResourceLogs().RemoveIf(func(rl plog.ResourceLogs) bool {
		require.Equal(t, 1, rl.ScopeLogs().Len())
		rl.ScopeLogs().RemoveIf(func(sl plog.ScopeLogs) bool {
			require.Equal(t, 1, sl.LogRecords().Len())
			sl.LogRecords().RemoveIf(func(lr plog.LogRecord) bool {
				assert.Equal(t, "test log", lr.Body().Str())
				return false
			})
			return false
		})
		return false
	})

	supervisor.Shutdown()
}

func TestSupervisor_composeNoopConfigDisablesInternalMetrics(t *testing.T) {
	// The bootstrap Collector's internal metrics must stay disabled, otherwise its
	// default reader binds localhost:8888 and the bootstrap fails when that port
	// is already in use.
	s := Supervisor{
		persistentState: &persistentState{
			InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb"),
		},
		pidProvider: staticPIDProvider(1234),
	}

	require.NoError(t, s.createTemplates())

	noopConfigBytes, err := s.composeNoopConfig()
	require.NoError(t, err)

	conf, err := config.NewConfFromYAML(noopConfigBytes)
	require.NoError(t, err)

	telemetryConf, err := conf.Sub("service::telemetry")
	require.NoError(t, err)

	telemetryCfg, ok := otelconftelemetry.NewFactory().CreateDefaultConfig().(*otelconftelemetry.Config)
	require.True(t, ok)
	require.NoError(t, telemetryConf.Unmarshal(telemetryCfg))

	// Metrics must be disabled with `level: none` rather than an empty readers
	// list: validation rejects an empty list while the level is not none.
	require.NoError(t, telemetryCfg.Validate())
	require.Equal(t, configtelemetry.LevelNone, telemetryCfg.Metrics.Level)
}

func TestSupervisor_addSpecialConfigFiles(t *testing.T) {
	cfg := setupSupervisorConfig(t, configTemplate)

	testCases := []struct {
		name                string
		configFiles         []string
		expectedConfigFiles []string
	}{
		{
			name: "User config files and all special files are provided in the right order",
			configFiles: []string{
				"$OWN_TELEMETRY_CONFIG",
				"some_file.yaml",
				"$OPAMP_EXTENSION_CONFIG",
				"$REMOTE_CONFIG",
			},
			expectedConfigFiles: []string{
				"$OWN_TELEMETRY_CONFIG",
				"some_file.yaml",
				"$OPAMP_EXTENSION_CONFIG",
				"$REMOTE_CONFIG",
			},
		},
		{
			name: "User config files and all special files are provided in a custom order",
			configFiles: []string{
				"$REMOTE_CONFIG",
				"$OPAMP_EXTENSION_CONFIG",
				"$OWN_TELEMETRY_CONFIG",
				"some_file.yaml",
			},
			expectedConfigFiles: []string{
				"$REMOTE_CONFIG",
				"$OPAMP_EXTENSION_CONFIG",
				"$OWN_TELEMETRY_CONFIG",
				"some_file.yaml",
			},
		},
		{
			name:        "No config files provided, default config files are added",
			configFiles: []string{},
			expectedConfigFiles: []string{
				"$OWN_TELEMETRY_CONFIG",
				"$OPAMP_EXTENSION_CONFIG",
				"$REMOTE_CONFIG",
			},
		},
		{
			name:        "Special config files partially provided, missing defaults are added",
			configFiles: []string{"$REMOTE_CONFIG"},
			// The order here is not exactly the same as the default order
			// because some special config files were manually provided.
			// Only the missing ones are added where the default order would
			// have them.
			expectedConfigFiles: []string{
				"$OWN_TELEMETRY_CONFIG",
				"$REMOTE_CONFIG",
				"$OPAMP_EXTENSION_CONFIG",
			},
		},
		{
			name:        "Only normal config files provided, special config files are added",
			configFiles: []string{"some_file.yaml"},
			expectedConfigFiles: []string{
				"$OWN_TELEMETRY_CONFIG",
				"some_file.yaml",
				"$OPAMP_EXTENSION_CONFIG",
				"$REMOTE_CONFIG",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg.Agent.ConfigFiles = tc.configFiles
			supervisor := Supervisor{config: cfg}
			originalConfigFiles := slices.Clone(tc.configFiles)
			configFiles := supervisor.addSpecialConfigFiles()
			require.Equal(t, tc.expectedConfigFiles, configFiles)
			require.Equal(t, originalConfigFiles, supervisor.config.Agent.ConfigFiles)
		})
	}
}

func TestSupervisor_HealthCheckServer(t *testing.T) {
	testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
	runCtx, runCtxCancel := context.WithCancel(t.Context())
	s := &Supervisor{
		telemetrySettings: newNopTelemetrySettings(),
		persistentState:   &persistentState{InstanceID: testUUID},
		cfgState:          &atomic.Value{},
		doneChan:          make(chan struct{}),
		runCtx:            runCtx,
		runCtxCancel:      runCtxCancel,
	}

	healthyConfig := &configState{
		mergedConfig:     "test-config",
		configMapIsEmpty: false,
	}
	s.cfgState.Store(healthyConfig)

	t.Run("Health check isn't started when port isn't configured", func(t *testing.T) {
		err := s.startHealthCheckServer()
		require.NoError(t, err)
		require.Nil(t, s.healthCheckServer)
	})

	t.Run("Health check server is started when port is configured", func(t *testing.T) {
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: "tcp",
			Endpoint:  "localhost:23233",
		}
		s.config = config.Supervisor{
			HealthCheck: config.HealthCheck{
				ServerConfig: serverConfig,
			},
		}
		err := s.startHealthCheckServer()
		require.NoError(t, err)
		require.NotNil(t, s.healthCheckServer)
	})

	addr := fmt.Sprintf("localhost:%d", s.config.HealthCheck.Port())
	require.NotEmpty(t, addr)

	sendHealthCheckRequest := func() (*http.Response, error) {
		return http.Get(fmt.Sprintf("http://%s/health", addr))
	}

	t.Run("Health check server startup", func(t *testing.T) {
		resp, respErr := sendHealthCheckRequest()
		require.NoError(t, respErr)
		defer resp.Body.Close()
		body, bodyErr := io.ReadAll(resp.Body)
		require.NoError(t, bodyErr)
		assert.Equalf(t, http.StatusOK, resp.StatusCode, "expected %d, got %d, response body: %s", http.StatusOK, resp.StatusCode, string(body))
	})

	t.Run("/health endpoint returns OK when healthy", func(t *testing.T) {
		s.cfgState.Store(healthyConfig)
		s.persistentState = &persistentState{InstanceID: testUUID}

		resp, respErr := sendHealthCheckRequest()
		require.NoError(t, respErr)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)
	})

	t.Run("/health endpoint returns 503 when persistent state is nil", func(t *testing.T) {
		originalState := s.persistentState
		t.Cleanup(func() {
			s.persistentState = originalState
		})
		s.persistentState = nil

		resp, respErr := sendHealthCheckRequest()
		require.NoError(t, respErr)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	})

	t.Run("/health endpoint returns 503 when config state is not loaded", func(t *testing.T) {
		originalCfgState := s.cfgState.Load()
		t.Cleanup(func() {
			s.cfgState.Store(originalCfgState)
		})
		s.cfgState = &atomic.Value{}

		resp, respErr := sendHealthCheckRequest()
		require.NoError(t, respErr)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	})

	t.Run("/health endpoint returns 503 when config state is nil", func(t *testing.T) {
		originalCfgState := s.cfgState.Load()
		t.Cleanup(func() {
			s.cfgState.Store(originalCfgState)
		})
		s.cfgState = &atomic.Value{}

		resp, respErr := sendHealthCheckRequest()
		require.NoError(t, respErr)
		defer resp.Body.Close()
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode)
	})

	t.Run("Health check server errors out if port is in-use", func(t *testing.T) {
		serverConfig := confighttp.NewDefaultServerConfig()
		serverConfig.NetAddr = confignet.AddrConfig{
			Transport: "tcp",
			Endpoint:  "localhost:23233",
		}
		newSupervisor := &Supervisor{
			runCtx:            t.Context(),
			telemetrySettings: newNopTelemetrySettings(),
			persistentState:   &persistentState{InstanceID: testUUID},
			cfgState:          &atomic.Value{},
			doneChan:          make(chan struct{}),
			config: config.Supervisor{
				HealthCheck: config.HealthCheck{
					ServerConfig: serverConfig,
				},
			},
		}
		err := newSupervisor.startHealthCheckServer()
		require.Error(t, err)
		require.ErrorContains(t, err, "failed to listen on port 23233")
	})

	t.Run("Health check server shutdown is handled gracefully in Supervisor.Shutdown", func(t *testing.T) {
		resp, err := sendHealthCheckRequest()
		require.NoError(t, err)
		resp.Body.Close()
		assert.Equal(t, http.StatusOK, resp.StatusCode)

		s.Shutdown()

		_, err = sendHealthCheckRequest()
		assert.Error(t, err)
	})
}

// TestSupervisor_healthSurvivesOpAMPClientReplacement pins the health publication
// contract across an OpAMP client replacement: the health last reported survives
// it, and a newer Supervisor-detected failure is not replaced by an older
// agent-reported healthy status. See
// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/51009.
//
// startOpAMPClient replaces s.opampClient with a real opamp-go client before it
// publishes, and OpAMPClient has no getter for the health a client holds, so these
// cases assert what the Supervisor published rather than what a server received.
// TestSupervisorOpAMPConnectionSettings asserts the latter end to end.
func TestSupervisor_healthSurvivesOpAMPClientReplacement(t *testing.T) {
	// readHealthStatus returns the current value of supervisor.agent.health_status.
	// The instrument is an Int64UpDownCounter written only on transitions, so the
	// cumulative value is 1 while healthy and 0 while unhealthy.
	readHealthStatus := func(t *testing.T, reader metric.Reader) int64 {
		t.Helper()
		var rm metricdata.ResourceMetrics
		require.NoError(t, reader.Collect(t.Context(), &rm))
		for _, sm := range rm.ScopeMetrics {
			for _, m := range sm.Metrics {
				if m.Name != telemetry.CollectorHealthStatusMetric {
					continue
				}
				sum, ok := m.Data.(metricdata.Sum[int64])
				require.True(t, ok, "%s should be an int64 sum", m.Name)
				require.Len(t, sum.DataPoints, 1)
				return sum.DataPoints[0].Value
			}
		}
		t.Fatalf("%s not found in collected metrics", telemetry.CollectorHealthStatusMetric)
		return 0
	}

	freePort := func(t *testing.T) int {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		port := ln.Addr().(*net.TCPAddr).Port
		require.NoError(t, ln.Close())
		return port
	}

	// newTestSupervisor mirrors the harness in TestSupervisor_onOpampConnectionSettings,
	// exposing the metric reader so health can be observed after a client replacement.
	newTestSupervisor := func(t *testing.T) (*Supervisor, metric.Reader) {
		t.Helper()

		ctx, cancel := context.WithCancel(t.Context())

		reader := metric.NewManualReader()
		mp := metric.NewMeterProvider(metric.WithReader(reader))
		t.Cleanup(func() { _ = mp.Shutdown(t.Context()) })
		metrics, err := telemetry.NewMetrics(mp)
		require.NoError(t, err)

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "test-collector"},
					},
				},
			},
		})

		s := &Supervisor{
			runCtx:       ctx,
			runCtxCancel: cancel,
			telemetrySettings: telemetrySettings{
				TelemetrySettings: component.TelemetrySettings{
					Logger: zap.NewNop(),
				},
			},
			// Replaced by startOpAMPClient; it only serves the pre-replacement calls.
			opampClient: &mockOpAMPClient{setHealthFunc: func(*protobufs.ComponentHealth) {}},
			config: config.Supervisor{
				Server: config.OpAMPServer{
					Endpoint: fmt.Sprintf("http://127.0.0.1:%d", freePort(t)),
				},
			},
			heartbeatIntervalSeconds:       30,
			persistentState:                &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			agentDescription:               agentDesc,
			availableComponents:            &atomic.Value{},
			effectiveConfig:                &atomic.Value{},
			cfgState:                       &atomic.Value{},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			metrics:                        metrics,
		}

		t.Cleanup(func() {
			cancel()
			stopCtx, stopCancel := context.WithTimeout(t.Context(), time.Second)
			defer stopCancel()
			_ = s.opampClient.Stop(stopCtx)
		})

		return s, reader
	}

	acceptSettings := func(t *testing.T, s *Supervisor) {
		t.Helper()
		require.NoError(t, s.onOpampConnectionSettings(t.Context(), &protobufs.OpAMPConnectionSettings{
			DestinationEndpoint: fmt.Sprintf("http://127.0.0.1:%d", freePort(t)),
		}))
	}

	// reportedHealth returns the health the Supervisor last published, so that cases
	// can assert the whole message and not just the boolean the metric records.
	reportedHealth := func(s *Supervisor) *protobufs.ComponentHealth {
		s.healthMu.Lock()
		defer s.healthMu.Unlock()
		return s.lastReportedHealth
	}

	t.Run("a healthy agent stays healthy across client replacement", func(t *testing.T) {
		s, reader := newTestSupervisor(t)

		// The agent reported healthy, as handleAgentOpAMPMessage relays it: cached, then published.
		healthy := &protobufs.ComponentHealth{Healthy: true}
		s.lastHealthFromClient.Store(healthy)
		require.NoError(t, s.SetHealth(healthy))
		require.EqualValues(t, 1, readHealthStatus(t, reader), "precondition: health published as healthy")

		// A routine endpoint or heartbeat refresh. Nothing about the agent changed.
		acceptSettings(t, s)

		assert.EqualValues(t, 1, readHealthStatus(t, reader),
			"health must survive OpAMP client replacement: the Collector is still running and "+
				"nothing will restate its health, because the extension suppresses unchanged status")
	})

	t.Run("a newer Supervisor-detected failure is not replaced by stale healthy", func(t *testing.T) {
		s, reader := newTestSupervisor(t)

		// The agent reported healthy...
		healthy := &protobufs.ComponentHealth{Healthy: true}
		s.lastHealthFromClient.Store(healthy)
		require.NoError(t, s.SetHealth(healthy))
		require.EqualValues(t, 1, readHealthStatus(t, reader))

		// ...then its process exited and the Supervisor reported the failure itself.
		// That report leaves lastHealthFromClient holding the healthy value stored
		// above, so a replacement seeded from that cache would discard the exit error.
		exited := &protobufs.ComponentHealth{
			Healthy:   false,
			LastError: "Agent process PID=1 exited unexpectedly, exit code=1",
			ComponentHealthMap: map[string]*protobufs.ComponentHealth{
				"pipeline:metrics": {Healthy: false, LastError: "exporter shut down"},
			},
		}
		require.NoError(t, s.SetHealth(exited))
		require.EqualValues(t, 0, readHealthStatus(t, reader))

		acceptSettings(t, s)

		assert.EqualValues(t, 0, readHealthStatus(t, reader),
			"a client replacement must not revive a stale healthy status over a newer failure")
		assert.True(t, proto.Equal(exited, reportedHealth(s)),
			"the surviving report must carry the exit error and its component detail, "+
				"not a bare unhealthy status")
	})

	t.Run("a report is preserved whole and is not aliased to the caller's message", func(t *testing.T) {
		s, _ := newTestSupervisor(t)

		reported := &protobufs.ComponentHealth{
			Healthy:            true,
			StartTimeUnixNano:  uint64(time.Unix(1, 0).UnixNano()),
			StatusTimeUnixNano: uint64(time.Unix(2, 0).UnixNano()),
			Status:             "StatusOK",
			ComponentHealthMap: map[string]*protobufs.ComponentHealth{
				"pipeline:metrics": {Healthy: true, Status: "StatusOK"},
			},
		}
		want := proto.Clone(reported).(*protobufs.ComponentHealth)
		require.NoError(t, s.SetHealth(reported))

		// The agent callback owns the message it passed and may reuse it.
		reported.Healthy = false
		reported.ComponentHealthMap["pipeline:metrics"].Healthy = false

		acceptSettings(t, s)

		assert.True(t, proto.Equal(want, reportedHealth(s)),
			"the retained health must be a copy, so a caller cannot mutate what the "+
				"replacement client is seeded with")
	})

	t.Run("no health reported yet still starts unhealthy", func(t *testing.T) {
		s, reader := newTestSupervisor(t)

		// The agent has not started or has not reported: unhealthy stands.
		require.NoError(t, s.startOpAMPClient())

		assert.EqualValues(t, 0, readHealthStatus(t, reader))
		if assert.NotNil(t, reportedHealth(s)) {
			assert.False(t, reportedHealth(s).Healthy)
			assert.Empty(t, reportedHealth(s).LastError)
		}
	})

	t.Run("the whole message reaches a replacement client", func(t *testing.T) {
		s, _ := newTestSupervisor(t)

		reported := &protobufs.ComponentHealth{
			Healthy:            false,
			LastError:          "Agent process PID=1 exited unexpectedly, exit code=1",
			StartTimeUnixNano:  uint64(time.Unix(1, 0).UnixNano()),
			StatusTimeUnixNano: uint64(time.Unix(2, 0).UnixNano()),
			Status:             "StatusPermanentError",
			ComponentHealthMap: map[string]*protobufs.ComponentHealth{
				"pipeline:metrics": {Healthy: false, LastError: "exporter shut down"},
			},
		}
		require.NoError(t, s.SetHealth(reported))

		// Stand in for the client startOpAMPClient creates, then run the same seeding
		// it performs. Asserting the retained health alone would not catch a
		// replacement that was given only part of the message.
		var seeded *protobufs.ComponentHealth
		s.opampClient = &mockOpAMPClient{setHealthFunc: func(h *protobufs.ComponentHealth) { seeded = h }}
		require.NoError(t, s.publishLastReportedHealth())

		assert.True(t, proto.Equal(reported, seeded),
			"a replacement client must be given the whole health message, including LastError, "+
				"timestamps and nested component health")
	})

	t.Run("health survives a failed replacement and its rollback", func(t *testing.T) {
		s, reader := newTestSupervisor(t)

		healthy := &protobufs.ComponentHealth{Healthy: true}
		s.lastHealthFromClient.Store(healthy)
		require.NoError(t, s.SetHealth(healthy))
		require.EqualValues(t, 1, readHealthStatus(t, reader))

		oldEndpoint := s.config.Server.Endpoint

		// An invalid client certificate makes LoadTLSConfig fail synchronously, before the
		// replacement client is created, so only the rollback reaches the seeding.
		// onOpampConnectionSettings restores the previous settings and calls
		// startOpAMPClient again; requiring no error is what makes this case
		// meaningful, because a rollback that never produced a working client would
		// leave the assertions below true without publishing anything.
		require.NoError(t, s.onOpampConnectionSettings(t.Context(), &protobufs.OpAMPConnectionSettings{
			DestinationEndpoint: fmt.Sprintf("wss://127.0.0.1:%d", freePort(t)),
			Certificate: &protobufs.TLSCertificate{
				Cert:       []byte("not-a-valid-pem-certificate"),
				PrivateKey: []byte("not-a-valid-pem-key"),
			},
		}))
		require.Equal(t, oldEndpoint, s.config.Server.Endpoint, "the rollback must restore the previous endpoint")

		assert.EqualValues(t, 1, readHealthStatus(t, reader),
			"a failed replacement and its rollback must not reset health")
		if assert.NotNil(t, reportedHealth(s)) {
			assert.True(t, reportedHealth(s).Healthy)
		}
	})

	t.Run("a report after a replacement is preserved by the next one", func(t *testing.T) {
		s, reader := newTestSupervisor(t)

		require.NoError(t, s.SetHealth(&protobufs.ComponentHealth{Healthy: true}))
		acceptSettings(t, s)

		// The agent fails against the replacement client, and settings are offered again.
		require.NoError(t, s.SetHealth(&protobufs.ComponentHealth{
			Healthy: false, LastError: "exporter failure",
		}))
		require.EqualValues(t, 0, readHealthStatus(t, reader))

		acceptSettings(t, s)

		assert.EqualValues(t, 0, readHealthStatus(t, reader))
		if assert.NotNil(t, reportedHealth(s)) {
			assert.Equal(t, "exporter failure", reportedHealth(s).LastError,
				"each replacement must seed from the most recent report, not the first one")
		}
	})
}

func TestSupervisor_onOpampConnectionSettings(t *testing.T) {
	// newTestSupervisor builds a minimal Supervisor for onOpampConnectionSettings tests.
	// oldEndpoint should use the "http" scheme so that client.Start is asynchronous
	// and never fails due to the server being absent.
	newTestSupervisor := func(t *testing.T, oldEndpoint string, reportsHeartbeat bool) *Supervisor {
		t.Helper()

		ctx, cancel := context.WithCancel(t.Context())

		mp := metric.NewMeterProvider()
		t.Cleanup(func() { _ = mp.Shutdown(t.Context()) })
		metrics, err := telemetry.NewMetrics(mp)
		require.NoError(t, err)

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{StringValue: "test-collector"},
					},
				},
			},
		})
		availComp := &atomic.Value{}

		s := &Supervisor{
			runCtx:       ctx,
			runCtxCancel: cancel,
			telemetrySettings: telemetrySettings{
				TelemetrySettings: component.TelemetrySettings{
					Logger: zap.NewNop(),
				},
			},
			opampClient: &mockOpAMPClient{setHealthFunc: func(*protobufs.ComponentHealth) {}},
			config: config.Supervisor{
				Server: config.OpAMPServer{
					Endpoint: oldEndpoint,
				},
				Capabilities: config.Capabilities{
					ReportsHeartbeat: reportsHeartbeat,
				},
			},
			heartbeatIntervalSeconds:       30,
			persistentState:                &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
			agentDescription:               agentDesc,
			availableComponents:            availComp,
			effectiveConfig:                &atomic.Value{},
			cfgState:                       &atomic.Value{},
			agentConfigOwnTelemetrySection: &atomic.Value{},
			metrics:                        metrics,
		}

		t.Cleanup(func() {
			cancel()
			stopCtx, stopCancel := context.WithTimeout(t.Context(), time.Second)
			defer stopCancel()
			_ = s.opampClient.Stop(stopCtx)
		})

		return s
	}

	// freePort returns a TCP port that is not currently listening.
	// The WS opamp client will get "connection refused" when it tries to connect.
	freePort := func(t *testing.T) int {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(t, err)
		port := ln.Addr().(*net.TCPAddr).Port
		require.NoError(t, ln.Close())
		return port
	}

	t.Run("zero HeartbeatIntervalSeconds leaves interval unchanged when ReportsHeartbeat=true", func(t *testing.T) {
		// Server-sent zero must leave the current interval unchanged; the supervisor
		// must NOT pass 0 to the opamp-go client (HTTP rejects it, WS disables heartbeats).
		s := newTestSupervisor(t, fmt.Sprintf("http://127.0.0.1:%d", freePort(t)), true)
		err := s.onOpampConnectionSettings(t.Context(), &protobufs.OpAMPConnectionSettings{
			DestinationEndpoint:      fmt.Sprintf("http://127.0.0.1:%d", freePort(t)),
			HeartbeatIntervalSeconds: 0,
		})
		require.NoError(t, err)
		assert.EqualValues(t, 30, s.heartbeatIntervalSeconds, "interval should not change when server sends 0")
	})

	t.Run("positive HeartbeatIntervalSeconds updates interval when ReportsHeartbeat=true", func(t *testing.T) {
		s := newTestSupervisor(t, fmt.Sprintf("http://127.0.0.1:%d", freePort(t)), true)
		err := s.onOpampConnectionSettings(t.Context(), &protobufs.OpAMPConnectionSettings{
			DestinationEndpoint:      fmt.Sprintf("http://127.0.0.1:%d", freePort(t)),
			HeartbeatIntervalSeconds: 5,
		})
		require.NoError(t, err)
		assert.EqualValues(t, 5, s.heartbeatIntervalSeconds, "interval should be updated to server-provided value")
	})

	t.Run("HeartbeatIntervalSeconds is not updated when ReportsHeartbeat=false", func(t *testing.T) {
		s := newTestSupervisor(t, fmt.Sprintf("http://127.0.0.1:%d", freePort(t)), false)
		err := s.onOpampConnectionSettings(t.Context(), &protobufs.OpAMPConnectionSettings{
			DestinationEndpoint:      fmt.Sprintf("http://127.0.0.1:%d", freePort(t)),
			HeartbeatIntervalSeconds: 5,
		})
		require.NoError(t, err)
		assert.EqualValues(t, 30, s.heartbeatIntervalSeconds, "interval should not change when capability is disabled")
	})

	t.Run("heartbeat interval reverted when reconnect with new settings fails", func(t *testing.T) {
		// Old endpoint uses HTTP (Start is async → always returns nil).
		// New endpoint uses WSS with an invalid client certificate: LoadTLSConfig fails synchronously
		// before any connection is attempted, giving us a reliable way to trigger the
		// heartbeat rollback path in onOpampConnectionSettings.
		oldEndpoint := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))

		s := newTestSupervisor(t, oldEndpoint, true)
		err := s.onOpampConnectionSettings(t.Context(), &protobufs.OpAMPConnectionSettings{
			DestinationEndpoint:      fmt.Sprintf("wss://127.0.0.1:%d", freePort(t)),
			HeartbeatIntervalSeconds: 5,
			Certificate: &protobufs.TLSCertificate{
				// Invalid PEM causes LoadTLSConfig to fail synchronously.
				Cert:       []byte("not-a-valid-pem-certificate"),
				PrivateKey: []byte("not-a-valid-pem-key"),
			},
		})
		// The error may be nil (fallback succeeded) or non-nil (fallback also failed).
		// In either case the heartbeat interval must be reverted to the original value.
		if err != nil {
			t.Logf("fallback also failed (expected in some environments): %v", err)
		}
		assert.EqualValues(t, 30, s.heartbeatIntervalSeconds, "interval must be reverted after failed reconnect")
	})

	t.Run("missing Certificate keeps server verification settings and drops client certificate", func(t *testing.T) {
		s := newTestSupervisor(t, fmt.Sprintf("http://127.0.0.1:%d", freePort(t)), false)
		s.config.Server.TLS = configtls.ClientConfig{
			ServerName: "opamp.example.com",
			Config: configtls.Config{
				CAPem:   "ca-pem",
				CertPem: "cert-pem",
				KeyPem:  "key-pem",
			},
		}

		newEndpoint := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
		err := s.onOpampConnectionSettings(t.Context(), &protobufs.OpAMPConnectionSettings{
			DestinationEndpoint: newEndpoint,
		})
		require.NoError(t, err)
		require.Equal(t, newEndpoint, s.config.Server.Endpoint)
		assert.False(t, s.config.Server.TLS.InsecureSkipVerify)
		assert.Equal(t, "ca-pem", string(s.config.Server.TLS.CAPem))
		assert.Equal(t, "opamp.example.com", s.config.Server.TLS.ServerName)
		assert.Empty(t, s.config.Server.TLS.CertPem)
		assert.Empty(t, s.config.Server.TLS.KeyPem)
	})

	t.Run("Certificate offer keeps server verification settings and replaces client certificate", func(t *testing.T) {
		s := newTestSupervisor(t, fmt.Sprintf("http://127.0.0.1:%d", freePort(t)), false)
		s.config.Server.TLS = configtls.ClientConfig{
			ServerName: "opamp.example.com",
			Config: configtls.Config{
				CAPem:      "ca-pem",
				CertFile:   "cert.pem",
				KeyFile:    "key.pem",
				MinVersion: "1.3",
				TPMConfig:  configtls.TPMConfig{Enabled: true},
			},
		}

		newEndpoint := fmt.Sprintf("http://127.0.0.1:%d", freePort(t))
		err := s.onOpampConnectionSettings(t.Context(), &protobufs.OpAMPConnectionSettings{
			DestinationEndpoint: newEndpoint,
			Certificate: &protobufs.TLSCertificate{
				Cert:       []byte("offered-cert-pem"),
				PrivateKey: []byte("offered-key-pem"),
				CaCert:     []byte("offered-ca-pem"),
			},
		})
		require.NoError(t, err)
		require.Equal(t, newEndpoint, s.config.Server.Endpoint)
		assert.False(t, s.config.Server.TLS.InsecureSkipVerify)
		assert.Equal(t, "ca-pem", string(s.config.Server.TLS.CAPem))
		assert.Equal(t, "opamp.example.com", s.config.Server.TLS.ServerName)
		assert.Equal(t, "1.3", s.config.Server.TLS.MinVersion)
		assert.Equal(t, "offered-cert-pem", string(s.config.Server.TLS.CertPem))
		assert.Equal(t, "offered-key-pem", string(s.config.Server.TLS.KeyPem))
		assert.Empty(t, s.config.Server.TLS.CertFile)
		assert.Empty(t, s.config.Server.TLS.KeyFile)
		assert.False(t, s.config.Server.TLS.TPMConfig.Enabled)
	})
}

func TestRemoteConfigConcurrentAccess(t *testing.T) {
	cfg := setupSupervisorConfig(t, configTemplate)
	s, err := NewSupervisor(t.Context(), nil, cfg)
	require.NoError(t, err)

	config1 := &protobufs.AgentRemoteConfig{
		Config: &protobufs.AgentConfigMap{
			ConfigMap: map[string]*protobufs.AgentConfigObject{
				"test.yaml": {
					Body: []byte("receivers:\n  nop:\nprocessors:\n  nop:\nexporters:\n  nop:\nservice:\n  pipelines:\n    logs:\n      receivers: [nop]\n      processors: [nop]\n      exporters: [nop]"),
				},
			},
		},
		ConfigHash: []byte("confighash1"),
	}

	config2 := &protobufs.AgentRemoteConfig{
		Config: &protobufs.AgentConfigMap{
			ConfigMap: map[string]*protobufs.AgentConfigObject{
				"test.yaml": {
					Body: []byte("receivers:\n  nop:\nprocessors:\n  batch:\nexporters:\n  nop:\nservice:\n  pipelines:\n    logs:\n      receivers: [nop]\n      processors: [batch]\n      exporters: [nop]"),
				},
			},
		},
		ConfigHash: []byte("confighash2"),
	}

	s.remoteConfig.Store(config1)

	startSignal := make(chan struct{})
	var wg sync.WaitGroup

	wg.Go(func() {
		<-startSignal
		for i := range 1000 {
			if i%2 == 0 {
				s.remoteConfig.Store(config1)
			} else {
				s.remoteConfig.Store(config2)
			}
		}
	})

	wg.Go(func() {
		<-startSignal
		for range 1000 {
			cfg := s.remoteConfig.Load()
			if cfg != nil {
				_ = cfg.GetConfigHash()
			}
		}
	})

	close(startSignal)
	wg.Wait()
}

func TestSupervisor_composeFallbackConfig(t *testing.T) {
	const fallbackConfigInput = `receivers:
  nop:
exporters:
  nop:
service:
  pipelines:
    logs:
      receivers: [nop]
      exporters: [nop]
`

	const fallbackBaseConfigInput = `receivers:
  nop:
exporters:
  nop:
service:
  pipelines:
    logs:
      receivers: [nop]
      exporters: [nop]
`

	const fallbackOverrideConfigInput = `exporters:
  logging:
service:
  pipelines:
    logs:
      exporters: [logging]
`

	const expectedMergedConfig = `exporters:
    nop: null
extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 1234
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    nop: null
service:
    extensions:
        - opamp
    pipelines:
        logs:
            exporters:
                - nop
            receivers:
                - nop
    telemetry:
        logs:
            encoding: json
            error_output_paths:
                - stderr
            output_paths:
                - stdout
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
                - name: service.name
                  value: otelcol
`

	const expectedMergedConfigWithOwnTelemetry = `exporters:
    nop: null
extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 1234
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    nop: null
service:
    extensions:
        - opamp
    pipelines:
        logs:
            exporters:
                - nop
            receivers:
                - nop
    telemetry:
        logs:
            encoding: json
            error_output_paths:
                - stderr
            output_paths:
                - stdout
        metrics:
            readers:
                - periodic:
                    exporter:
                        otlp:
                            endpoint: http://localhost:4318
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
                - name: service.name
                  value: otelcol
`

	testUUID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")

	tests := []struct {
		name               string
		fallbackConfig     string
		ownTelemetryConfig string
		wantErr            bool
		wantErrContains    string
		wantChanged        bool
		wantConfig         string
	}{
		{
			name:           "fallback config with opamp extension and telemetry configs added",
			fallbackConfig: fallbackConfigInput,
			wantErr:        false,
			wantChanged:    true,
			wantConfig:     expectedMergedConfig,
		},
		{
			name:               "fallback config with own telemetry merged",
			fallbackConfig:     fallbackConfigInput,
			ownTelemetryConfig: "service:\n  telemetry:\n    metrics:\n      readers:\n        - periodic:\n            exporter:\n              otlp:\n                endpoint: http://localhost:4318\n",
			wantErr:            false,
			wantChanged:        true,
			wantConfig:         expectedMergedConfigWithOwnTelemetry,
		},
		{
			name:            "invalid YAML in fallback config",
			fallbackConfig:  "invalid: yaml: content: [",
			wantErr:         true,
			wantErrContains: "could not load fallback config",
			wantChanged:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fallbackConfigPath := filepath.Join(t.TempDir(), "fallback_config.yaml")
			require.NoError(t, os.WriteFile(fallbackConfigPath, []byte(tt.fallbackConfig), 0o600))

			s := Supervisor{
				telemetrySettings: newNopTelemetrySettings(),
				persistentState:   &persistentState{InstanceID: testUUID},
				pidProvider:       staticPIDProvider(1234),
				config: config.Supervisor{
					Storage: config.Storage{
						Directory: t.TempDir(),
					},
					Agent: config.Agent{
						StartupFallbackConfigs: []string{fallbackConfigPath},
					},
				},
				hasNewConfig:                   make(chan struct{}, 1),
				agentConfigOwnTelemetrySection: &atomic.Value{},
				cfgState:                       &atomic.Value{},
			}

			agentDesc := &atomic.Value{}
			agentDesc.Store(&protobufs.AgentDescription{
				IdentifyingAttributes: []*protobufs.KeyValue{
					{
						Key: "service.name",
						Value: &protobufs.AnyValue{
							Value: &protobufs.AnyValue_StringValue{
								StringValue: "otelcol",
							},
						},
					},
				},
			})
			s.agentDescription = agentDesc

			// Store own telemetry config if provided
			if tt.ownTelemetryConfig != "" {
				s.agentConfigOwnTelemetrySection.Store(tt.ownTelemetryConfig)
			}

			require.NoError(t, s.createTemplates())

			configChanged, err := s.composeFallbackConfig()

			if tt.wantErr {
				require.Error(t, err)
				require.ErrorContains(t, err, tt.wantErrContains)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.wantChanged, configChanged)

			cfgState := s.cfgState.Load().(*configState)
			require.NotNil(t, cfgState)

			gotConfig := strings.ReplaceAll(cfgState.mergedConfig, "\r\n", "\n")
			require.Equal(t, tt.wantConfig, gotConfig)
		})
	}

	t.Run("fallback config file not found", func(t *testing.T) {
		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			persistentState:   &persistentState{InstanceID: testUUID},
			pidProvider:       staticPIDProvider(1234),
			config: config.Supervisor{
				Storage: config.Storage{
					Directory: t.TempDir(),
				},
				Agent: config.Agent{
					StartupFallbackConfigs: []string{"/nonexistent/path/fallback_config.yaml"},
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
		}

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{})
		s.agentDescription = agentDesc

		require.NoError(t, s.createTemplates())

		configChanged, err := s.composeFallbackConfig()
		require.Error(t, err)
		require.ErrorContains(t, err, "could not read fallback config file")
		require.False(t, configChanged)
	})

	t.Run("second call with same config returns configChanged false", func(t *testing.T) {
		fallbackConfigPath := filepath.Join(t.TempDir(), "fallback_config.yaml")
		require.NoError(t, os.WriteFile(fallbackConfigPath, []byte(fallbackConfigInput), 0o600))

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			persistentState:   &persistentState{InstanceID: testUUID},
			pidProvider:       staticPIDProvider(1234),
			config: config.Supervisor{
				Storage: config.Storage{
					Directory: t.TempDir(),
				},
				Agent: config.Agent{
					StartupFallbackConfigs: []string{fallbackConfigPath},
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
		}

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "otelcol",
						},
					},
				},
			},
		})
		s.agentDescription = agentDesc

		require.NoError(t, s.createTemplates())

		// First call should return configChanged=true
		configChanged, err := s.composeFallbackConfig()
		require.NoError(t, err)
		require.True(t, configChanged)

		// Second call with same config should return configChanged=false
		configChanged, err = s.composeFallbackConfig()
		require.NoError(t, err)
		require.False(t, configChanged)
	})

	t.Run("multiple fallback configs are merged in order", func(t *testing.T) {
		// Base config defines exporters list as [nop], override changes it to [logging].
		// Confmap overrides lists by default except service.extensions, so this
		// validates later fallback configs override earlier ones.
		basePath := filepath.Join(t.TempDir(), "fallback_base.yaml")
		overridePath := filepath.Join(t.TempDir(), "fallback_override.yaml")
		require.NoError(t, os.WriteFile(basePath, []byte(fallbackBaseConfigInput), 0o600))
		require.NoError(t, os.WriteFile(overridePath, []byte(fallbackOverrideConfigInput), 0o600))

		const expectedMergedConfigMulti = `exporters:
    logging: null
    nop: null
extensions:
    opamp:
        capabilities:
            reports_available_components: false
        instance_uid: 018fee23-4a51-7303-a441-73faed7d9deb
        ppid: 1234
        ppid_poll_interval: 5s
        server:
            ws:
                endpoint: ws://127.0.0.1:0/v1/opamp
                tls:
                    insecure: true
receivers:
    nop: null
service:
    extensions:
        - opamp
    pipelines:
        logs:
            exporters:
                - logging
            receivers:
                - nop
    telemetry:
        logs:
            encoding: json
            error_output_paths:
                - stderr
            output_paths:
                - stdout
        resource:
            attributes:
                - name: service.instance.id
                  value: 018fee23-4a51-7303-a441-73faed7d9deb
                - name: service.name
                  value: otelcol
`

		s := Supervisor{
			telemetrySettings: newNopTelemetrySettings(),
			persistentState:   &persistentState{InstanceID: testUUID},
			pidProvider:       staticPIDProvider(1234),
			config: config.Supervisor{
				Storage: config.Storage{
					Directory: t.TempDir(),
				},
				Agent: config.Agent{
					StartupFallbackConfigs: []string{basePath, overridePath},
				},
			},
			hasNewConfig:                   make(chan struct{}, 1),
			agentConfigOwnTelemetrySection: &atomic.Value{},
			cfgState:                       &atomic.Value{},
		}

		agentDesc := &atomic.Value{}
		agentDesc.Store(&protobufs.AgentDescription{
			IdentifyingAttributes: []*protobufs.KeyValue{
				{
					Key: "service.name",
					Value: &protobufs.AnyValue{
						Value: &protobufs.AnyValue_StringValue{
							StringValue: "otelcol",
						},
					},
				},
			},
		})
		s.agentDescription = agentDesc

		require.NoError(t, s.createTemplates())

		configChanged, err := s.composeFallbackConfig()
		require.NoError(t, err)
		require.True(t, configChanged)

		cfgState := s.cfgState.Load().(*configState)
		require.NotNil(t, cfgState)
		gotConfig := strings.ReplaceAll(cfgState.mergedConfig, "\r\n", "\n")
		require.Equal(t, expectedMergedConfigMulti, gotConfig)
	})
}

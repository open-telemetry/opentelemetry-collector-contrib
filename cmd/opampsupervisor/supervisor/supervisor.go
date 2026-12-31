// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"text/template"
	"time"

	"github.com/google/uuid"
	"github.com/open-telemetry/opamp-go/client"
	"github.com/open-telemetry/opamp-go/client/types"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/open-telemetry/opamp-go/server"
	serverTypes "github.com/open-telemetry/opamp-go/server/types"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/config/confignet"
	"go.opentelemetry.io/collector/config/configopaque"
	"go.opentelemetry.io/collector/config/configtelemetry"
	"go.opentelemetry.io/collector/config/configtls"
	"go.opentelemetry.io/collector/confmap"
	"go.opentelemetry.io/contrib/bridges/otelzap"
	telemetryconfig "go.opentelemetry.io/contrib/otelconf/v0.3.0"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/trace"
	"go.uber.org/multierr"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	gyaml "go.yaml.in/yaml/v4"
	"google.golang.org/protobuf/proto"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/internal/metadata"
	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/commander"
	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/extensions"
	supervisorTelemetry "github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/telemetry"
)

var (
	//go:embed templates/nooppipeline.yaml
	noopPipelineTpl string

	//go:embed templates/extratelemetryconfig.yaml
	extraConfigTpl string

	//go:embed templates/opampextension.yaml
	opampextensionTpl string

	//go:embed templates/nooptelemetry.yaml
	noopTelemetry string

	lastRecvRemoteConfigFile       = "last_recv_remote_config.dat"
	lastWorkingRemoteConfigFile    = "last_working_remote_config.dat"
	lastRecvOwnTelemetryConfigFile = "last_recv_own_telemetry_config.dat"

	errNonMatchingInstanceUID = errors.New("received collector instance UID does not match expected UID set by the supervisor")
)

const (
	persistentStateFileName     = "persistent_state.yaml"
	agentConfigFileName         = "effective.yaml"
	agentLogFileName            = "agent.log"
	AllowNoPipelinesFeatureGate = "service.AllowNoPipelines"
)

const maxBufferedCustomMessages = 10

const configApplyInterruptedMessage = "Remote configuration application was interrupted by a Supervisor restart"

type configState struct {
	// Supervisor-assembled config to be given to the Collector.
	mergedConfig string
	// true if the server provided configmap was empty
	configMapIsEmpty bool
}

func (c *configState) equal(other *configState) bool {
	return other.mergedConfig == c.mergedConfig && other.configMapIsEmpty == c.configMapIsEmpty
}

type agentStartStatus string

var (
	agentStarting    agentStartStatus = "starting"
	agentNotStarting agentStartStatus = "notStarting"
)

type telemetrySettings struct {
	component.TelemetrySettings
	loggerProvider log.LoggerProvider
}

// Supervisor implements supervising of OpenTelemetry Collector and uses OpAMPClient
// to work with an OpAMP Server.
type Supervisor struct {
	runCtx       context.Context
	runCtxCancel context.CancelFunc

	pidProvider pidProvider

	// Commander that starts/stops the Agent process.
	commander *commander.Commander

	// Supervisor's own config.
	config config.Supervisor

	// configWriteMu is used to synchronize writes to the agent config file.
	// This ensures that configuration write through the OnConnect callback
	configWriteMu sync.Mutex

	agentDescription    *atomic.Value
	availableComponents *atomic.Value

	// Supervisor's persistent state
	persistentState *persistentState

	noopPipelineTemplate         *template.Template
	opampextensionTemplate       *template.Template
	extraTelemetryConfigTemplate *template.Template

	agentConn *atomic.Value

	// A config section to be added to the Collector's config to fetch its own telemetry.
	// TODO: store this persistently so that when starting we can compose the effective
	// config correctly.
	// https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/21078
	agentConfigOwnTelemetrySection *atomic.Value

	// Internal config state for agent use. See the [configState] struct for more details.
	cfgState *atomic.Value

	// Final effective config of the Collector, as reported by the agent.
	// Stores the full *protobufs.EffectiveConfig so all named config files
	// are preserved when forwarding to the OpAMP server.
	effectiveConfig *atomic.Value

	// Last received remote config.
	remoteConfig atomic.Pointer[protobufs.AgentRemoteConfig]
	// Last known-good remote config.
	lastWorkingRemoteConfig atomic.Pointer[protobufs.AgentRemoteConfig]
	// If true, we are starting from a last known-good remote configuration.
	// This is used to help control behavior that must be different in this scenario.
	usingLastWorkingRemoteConfig atomic.Bool

	// A channel to indicate there is a new config to apply.
	hasNewConfig chan struct{}
	// A channel to indicate the OpAMP server sent a restart command. Commands
	// arrive on the OpAMP client's goroutine, but only [Supervisor.runAgentProcess]
	// starts and stops the agent process.
	hasRestartCommand chan struct{}
	// configApplyTimeout is the maximum time to wait for the agent to apply a new config.
	// After this time passes without the agent reporting health as OK, the agent is considered unhealthy.
	configApplyTimeout time.Duration
	// lastHealthFromClient is the last health status of the agent received from the client.
	lastHealthFromClient atomic.Pointer[protobufs.ComponentHealth]

	// healthMu guards lastReportedHealth and its publication, so that a health
	// update and an OpAMP client replacement cannot interleave and lose the
	// newer value.
	healthMu sync.Mutex
	// lastReportedHealth is the last health the Supervisor published to the OpAMP
	// server, whether it originated from the agent or from process supervision.
	// A replacement OpAMP client is seeded from it, so that accepting connection
	// settings does not report a running agent as unhealthy. It is deliberately
	// distinct from lastHealthFromClient, which holds agent-reported health only
	// and takes part in config apply timeout decisions.
	lastReportedHealth *protobufs.ComponentHealth

	// The OpAMP client to connect to the OpAMP Server.
	opampClient client.OpAMPClient

	doneChan chan struct{}
	agentWG  sync.WaitGroup

	customMessageToServer chan *protobufs.CustomMessage
	customMessageWG       sync.WaitGroup

	// agentReady is true if the agent has started and is fully ready.
	agentReady atomic.Bool
	// agentReadyChan is a channel that can be used to wait for the agent to
	// start in case [agentReady] is false.
	agentReadyChan chan struct{}

	// agentRestarting is true if the agent is restarting.
	agentRestarting atomic.Bool

	// The OpAMP server to communicate with the Collector's OpAMP extension
	opampServer     server.OpAMPServer
	opampServerPort int
	// opampServerListener is the local IPC socket listener (Unix domain socket
	// or Windows named pipe) backing the local OpAMP server when
	// agent::opamp_server_socket is configured. It is nil in the default TCP
	// mode. The supervisor owns its lifecycle and closes it on shutdown, which
	// unlinks a Unix socket file.
	opampServerListener net.Listener
	// agentPID is the PID of the managed collector process, updated whenever it
	// is (re)started. It is read by the Unix domain socket peer-credential check
	// from the OpAMP server goroutine, so it is stored atomically rather than
	// reading s.commander (which is mutated on the agent goroutine). 0 means the
	// collector is not running, in which case connections are rejected.
	agentPID atomic.Int64

	// The HTTP server for health check endpoint
	healthCheckServer   *http.Server
	healthCheckServerWG sync.WaitGroup

	telemetrySettings telemetrySettings

	featureGates map[string]struct{}
	metrics      *supervisorTelemetry.Metrics

	// heartbeatInterval is the interval the OpAMP client is configured to send heartbeats.
	// Default is 30 seconds but can be overridden by the OpAMP server with an OpAMPConnectionSettings message.
	heartbeatIntervalSeconds uint64

	// initialOpampConnSuccess indicates whether the Supervisor's
	// OpAMP client achieved a successful connection to the OpAMP server
	// at least once.
	initialOpampConnSuccess atomic.Bool

	// extensions hosts configured supervisor extensions. nil when none are configured.
	extensions *extensions.Extensions

	// passthroughLogBuffer keeps the latest Collector log lines when passthrough logging is enabled.
	passthroughLogBuffer *logRingBuffer
	passthroughLogMu     sync.Mutex
}

func NewSupervisor(ctx context.Context, logger *zap.Logger, cfg config.Supervisor) (*Supervisor, error) {
	s := &Supervisor{
		pidProvider:                    defaultPIDProvider{},
		hasNewConfig:                   make(chan struct{}, 1),
		hasRestartCommand:              make(chan struct{}, 1),
		agentConfigOwnTelemetrySection: &atomic.Value{},
		cfgState:                       &atomic.Value{},
		effectiveConfig:                &atomic.Value{},
		agentDescription:               &atomic.Value{},
		availableComponents:            &atomic.Value{},
		doneChan:                       make(chan struct{}),
		customMessageToServer:          make(chan *protobufs.CustomMessage, maxBufferedCustomMessages),
		agentConn:                      &atomic.Value{},
		featureGates:                   map[string]struct{}{},
		agentReady:                     atomic.Bool{},
		agentReadyChan:                 make(chan struct{}, 1),
		metrics:                        &supervisorTelemetry.Metrics{},
		heartbeatIntervalSeconds:       30,
		initialOpampConnSuccess:        atomic.Bool{},
	}

	s.runCtx, s.runCtxCancel = context.WithCancel(ctx)

	// Validate extensions feature gate before continuing
	if len(cfg.Extensions) > 0 && !metadata.OpampsupervisorExtensionsFeatureGate.IsEnabled() {
		return nil, fmt.Errorf(
			"extensions are configured but the %q feature gate is not enabled; enable it with --feature-gates=%s",
			metadata.OpampsupervisorExtensionsFeatureGate.ID(), metadata.OpampsupervisorExtensionsFeatureGate.ID(),
		)
	}

	if err := s.createTemplates(); err != nil {
		return nil, err
	}

	if err := confmap.Validate(cfg); err != nil {
		return nil, fmt.Errorf("error validating config: %w", err)
	}
	s.config = cfg

	if err := os.MkdirAll(s.config.Storage.Directory, 0o700); err != nil {
		return nil, fmt.Errorf("error creating storage dir: %w", err)
	}

	var err error

	s.telemetrySettings, err = initTelemetrySettings(ctx, logger, s.config.Telemetry)
	if err != nil {
		return nil, err
	}

	s.metrics, err = supervisorTelemetry.NewMetrics(s.telemetrySettings.MeterProvider)
	if err != nil {
		return nil, fmt.Errorf("error creating internal metrics: %w", err)
	}

	s.configApplyTimeout = s.config.Agent.ConfigApplyTimeout

	return s, nil
}

func initTelemetrySettings(ctx context.Context, logger *zap.Logger, cfg config.Telemetry) (telemetrySettings, error) {
	readers := cfg.Metrics.Readers
	if cfg.Metrics.Level == configtelemetry.LevelNone {
		readers = []telemetryconfig.MetricReader{}
	}

	resourceCfg, err := buildSupervisorResourceConfig(ctx, logger, &cfg.Resource)
	if err != nil {
		return telemetrySettings{}, err
	}
	pcommonRes, err := resourceConfigToPcommon(ctx, resourceCfg)
	if err != nil {
		return telemetrySettings{}, err
	}

	sdk, err := telemetryconfig.NewSDK(
		telemetryconfig.WithContext(ctx),
		telemetryconfig.WithOpenTelemetryConfiguration(
			telemetryconfig.OpenTelemetryConfiguration{
				MeterProvider: &telemetryconfig.MeterProvider{
					Readers: readers,
				},
				TracerProvider: &telemetryconfig.TracerProvider{
					Processors: cfg.Traces.Processors,
				},
				LoggerProvider: &telemetryconfig.LoggerProvider{
					Processors: cfg.Logs.Processors,
				},
				Resource: resourceCfg,
			},
		),
	)
	if err != nil {
		return telemetrySettings{}, err
	}

	var lp log.LoggerProvider
	if len(cfg.Logs.Processors) > 0 {
		lp = sdk.LoggerProvider()
		logger = logger.WithOptions(zap.WrapCore(func(c zapcore.Core) zapcore.Core {
			core, err := zapcore.NewIncreaseLevelCore(zapcore.NewTee(
				c,
				otelzap.NewCore("github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor",
					otelzap.WithLoggerProvider(lp),
				),
			), zap.NewAtomicLevelAt(cfg.Logs.Level))
			if err != nil {
				panic(err)
			}
			return core
		}))
	}

	return telemetrySettings{
		component.TelemetrySettings{
			Logger:         logger,
			TracerProvider: sdk.TracerProvider(),
			MeterProvider:  sdk.MeterProvider(),
			Resource:       pcommonRes,
		},
		lp,
	}, nil
}

func (s *Supervisor) Start(ctx context.Context) error {
	var err error

	s.runCtx, s.runCtxCancel = context.WithCancel(ctx)

	// Start extensions first for any subsequent actions that use them
	if len(s.config.Extensions) > 0 {
		var exts *extensions.Extensions
		exts, err = extensions.New(
			s.runCtx,
			s.config.Extensions,
			extensions.Factories(),
			s.telemetrySettings.TelemetrySettings,
		)
		if err != nil {
			return fmt.Errorf("failed to create extensions: %w", err)
		}
		if err = exts.Start(s.runCtx); err != nil {
			return fmt.Errorf("failed to start extensions: %w", err)
		}
		s.extensions = exts
	}

	if err = s.startHealthCheckServer(); err != nil {
		return fmt.Errorf("failed to start health check server: %w", err)
	}

	s.persistentState, err = loadOrCreatePersistentState(s.persistentStateFilePath(), s.config.Agent.InstanceID, s.telemetrySettings.Logger)
	if err != nil {
		return err
	}
	// Complete the interrupted request before callbacks can replace it with a new config.
	// The persisted failure is sent on connect and participates in normal startup rollback.
	lastRemoteConfigStatus := s.persistentState.GetLastRemoteConfigStatus()
	if s.config.Capabilities.AcceptsRemoteConfig && lastRemoteConfigStatus.GetStatus() == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING {
		lastRemoteConfigStatus.Status = protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED
		lastRemoteConfigStatus.ErrorMessage = configApplyInterruptedMessage
		if saveErr := s.persistentState.SetLastRemoteConfigStatus(lastRemoteConfigStatus); saveErr != nil {
			s.telemetrySettings.Logger.Error("Could not save last remote config status", zap.Error(saveErr))
		}
	}

	if s.config.Capabilities.AcceptsPackages {
		s.telemetrySettings.Logger.Error(
			"accepts_packages capability is not yet fully implemented. " +
				"See https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/47272 for progress.",
		)
		return errors.New("accepts_packages capability is not yet fully implemented")
	}

	if err = s.getFeatureGates(); err != nil {
		return fmt.Errorf("could not get feature gates from the Collector: %w", err)
	}

	if err = s.getBootstrapInfo(); err != nil {
		return fmt.Errorf("could not get bootstrap info from the Collector: %w", err)
	}

	s.telemetrySettings.Logger.Info("Supervisor starting",
		zap.String("id", s.persistentState.InstanceID.String()))

	if err = s.startOpAMP(); err != nil {
		return fmt.Errorf("cannot start OpAMP client: %w", err)
	}

	s.configWriteMu.Lock()
	err = s.loadAndWriteInitialMergedConfig()
	s.configWriteMu.Unlock()
	if err != nil {
		return fmt.Errorf("failed loading initial config: %w", err)
	}

	flags := []string{
		"--config", s.agentConfigFilePath(),
	}
	featureGateFlag := s.getFeatureGateFlag()
	if len(featureGateFlag) > 0 {
		flags = append(flags, featureGateFlag...)
	}
	s.commander, err = commander.NewCommander(
		s.telemetrySettings.Logger,
		filepath.Join(s.config.Storage.Directory, agentLogFileName),
		s.config.Agent,
		flags...,
	)
	if err != nil {
		return err
	}
	s.commander.SetPassthroughLogHook(s.appendPassthroughLogLine)

	s.agentWG.Go(func() {
		s.runAgentProcess()
	})

	s.customMessageWG.Go(func() {
		s.forwardCustomMessagesToServerLoop()
	})

	return nil
}

func (s *Supervisor) getFeatureGates() error {
	cmd, err := commander.NewCommander(
		s.telemetrySettings.Logger,
		filepath.Join(s.config.Storage.Directory, agentLogFileName),
		s.config.Agent,
		"featuregate",
	)
	if err != nil {
		return err
	}

	stdout, _, err := cmd.StartOneShot()
	if err != nil {
		return err
	}
	scanner := bufio.NewScanner(bytes.NewBuffer(stdout))

	// First line only contains headers, discard it.
	_ = scanner.Scan()
	for scanner.Scan() {
		line := scanner.Text()
		before, _, _ := strings.Cut(line, " ")
		flag := before

		if flag == AllowNoPipelinesFeatureGate {
			s.featureGates[AllowNoPipelinesFeatureGate] = struct{}{}
		}
	}
	if err := scanner.Err(); err != nil {
		fmt.Fprintln(os.Stderr, "reading standard input:", err)
	}

	return nil
}

func (s *Supervisor) createTemplates() error {
	var err error

	if s.noopPipelineTemplate, err = template.New("nooppipeline").Parse(noopPipelineTpl); err != nil {
		return err
	}
	if s.extraTelemetryConfigTemplate, err = template.New("extratelemetryconfig").Parse(extraConfigTpl); err != nil {
		return err
	}
	if s.opampextensionTemplate, err = template.New("opampextension").Parse(opampextensionTpl); err != nil {
		return err
	}

	return nil
}

// getBootstrapInfo obtains the Collector's agent description by
// starting a Collector with a specific config that only starts
// an OpAMP extension, obtains the agent description, then
// shuts down the Collector. This only needs to happen
// once per Collector binary.
func (s *Supervisor) getBootstrapInfo() (err error) {
	_, span := s.getTracer().Start(s.runCtx, "GetBootstrapInfo")
	defer span.End()

	// In local socket mode no TCP port is used; the socket address comes from
	// config and is read by composeOpAMPExtensionConfig.
	if !s.usingLocalSocket() {
		s.opampServerPort, err = s.getSupervisorOpAMPServerPort()
		if err != nil {
			span.SetStatus(codes.Error, fmt.Sprintf("Could not get supervisor opamp service port: %v", err))
			return err
		}
	}

	bootstrapConfig, err := s.composeNoopConfig()
	if err != nil {
		span.SetStatus(codes.Error, fmt.Sprintf("Could not compose noop config config: %v", err))
		return err
	}

	err = os.WriteFile(s.agentConfigFilePath(), bootstrapConfig, 0o600)
	if err != nil {
		span.SetStatus(codes.Error, fmt.Sprintf("Failed to write agent config: %v", err))
		return fmt.Errorf("failed to write agent config: %w", err)
	}

	srv := server.New(newLoggerFromZap(s.telemetrySettings.Logger, "opamp-server"))

	done := make(chan error, 1)
	var connected atomic.Bool
	var doneReported atomic.Bool
	// bootstrapAgentPID holds the PID of the short-lived bootstrap collector once
	// started, for peer authentication over the Unix domain socket. It is 0 until
	// the collector is started, and connections are rejected while it is 0.
	var bootstrapAgentPID atomic.Int64

	// Start a one-shot server to get the Collector's agent description
	// and available components using the Collector's OpAMP extension.
	bootstrapSettings := flattenedSettings{
		onConnecting: func(*http.Request) (bool, int) {
			connected.Store(true)
			return true, http.StatusOK
		},
		onConnectionClose: func(serverTypes.Connection) {
			// Keep the flag accurate if a peer is rejected by peer-credential
			// authentication (disconnected during onConnected) so a subsequent
			// bootstrap timeout reports the right reason.
			connected.Store(false)
		},
		onMessage: func(_ serverTypes.Connection, message *protobufs.AgentToServer) *protobufs.ServerToAgent {
			response := &protobufs.ServerToAgent{}

			if !slices.Equal(message.GetInstanceUid(), s.persistentState.InstanceID[:]) {
				done <- fmt.Errorf(
					"the Collector's instance ID (%s) does not match with the instance ID set by the Supervisor (%s): %w",
					hex.EncodeToString(message.GetInstanceUid()),
					s.persistentState.InstanceID.String(),
					errNonMatchingInstanceUID,
				)
				return response
			}

			if message.GetAvailableComponents() != nil {
				s.setAvailableComponents(message.AvailableComponents)
			}

			if message.AgentDescription != nil {
				s.setAgentDescription(message.AgentDescription)
			}

			// agent description must be defined
			_, ok := s.agentDescription.Load().(*protobufs.AgentDescription)
			if !ok {
				return response
			}

			// if available components have not been reported, agent description is sufficient to continue
			availableComponents, availableComponentsOk := s.availableComponents.Load().(*protobufs.AvailableComponents)
			if availableComponentsOk {
				// must have a full list of components if available components have been reported
				if availableComponents.GetComponents() != nil {
					if !doneReported.Load() {
						done <- nil
						doneReported.Store(true)
					}
				} else {
					// if we don't have a full component list, ask for it
					response.Flags = uint64(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportAvailableComponents)
				}
				return response
			}

			// need to only report done once, not on each message - otherwise, we get a hung thread
			if !doneReported.Load() {
				done <- nil
				doneReported.Store(true)
			}

			return response
		},
	}

	if s.usingLocalSocket() {
		ln, lerr := s.createOpAMPServerListener()
		if lerr != nil {
			span.SetStatus(codes.Error, fmt.Sprintf("Could not create OpAMP server listener: %v", lerr))
			return lerr
		}
		// The bootstrap server is short-lived; close (and unlink) the socket when
		// done so the long-lived server can bind the same path.
		defer func() { _ = ln.Close() }()
		bootstrapSettings.listener = ln
		expectedPID := func() int { return int(bootstrapAgentPID.Load()) }
		bootstrapSettings.onConnected = s.authenticateAgentPeer(expectedPID)
		// Also gate message handling: the plain-HTTP OpAMP transport is served on
		// the same listener and is not stopped by a Disconnect in OnConnected.
		bootstrapSettings.onMessage = s.requirePeerAuth(expectedPID, bootstrapSettings.onMessage)
	} else {
		bootstrapSettings.endpoint = fmt.Sprintf("localhost:%d", s.opampServerPort)
	}

	err = srv.Start(bootstrapSettings.toServerSettings())
	if err != nil {
		span.SetStatus(codes.Error, fmt.Sprintf("Could not start OpAMP server: %v", err))
		return err
	}

	defer func() {
		if stopErr := srv.Stop(s.runCtx); stopErr != nil {
			err = errors.Join(err, fmt.Errorf("error when stopping the opamp server: %w", stopErr))
		}
	}()

	flags := []string{
		"--config", s.agentConfigFilePath(),
	}
	featuregateFlag := s.getFeatureGateFlag()
	if len(featuregateFlag) > 0 {
		flags = append(flags, featuregateFlag...)
	}
	cmd, err := commander.NewCommander(
		s.telemetrySettings.Logger,
		filepath.Join(s.config.Storage.Directory, agentLogFileName),
		s.config.Agent,
		flags...,
	)
	if err != nil {
		span.SetStatus(codes.Error, fmt.Sprintf("Could not start Agent: %v", err))
		return err
	}

	if err = cmd.Start(s.runCtx); err != nil {
		span.SetStatus(codes.Error, fmt.Sprintf("Could not start Agent: %v", err))
		return err
	}
	// Record the bootstrap collector PID so the peer-credential check can validate
	// the connecting peer when serving over a Unix domain socket.
	bootstrapAgentPID.Store(int64(cmd.Pid()))

	defer func() {
		if stopErr := cmd.Stop(s.runCtx); stopErr != nil {
			err = errors.Join(err, fmt.Errorf("error when stopping the collector: %w", stopErr))
		}
	}()

	select {
	case <-time.After(s.config.Agent.BootstrapTimeout):
		if connected.Load() {
			msg := "collector connected but never responded with an AgentDescription message"
			span.SetStatus(codes.Error, msg)
			return errors.New(msg)
		} else {
			msg := "collector's OpAMP client never connected to the Supervisor"
			span.SetStatus(codes.Error, msg)
			return errors.New(msg)
		}
	case err = <-done:
		if errors.Is(err, errNonMatchingInstanceUID) {
			// try to report the issue to the OpAMP server
			if startOpAMPErr := s.startOpAMPClient(); startOpAMPErr == nil {
				defer func(s *Supervisor) {
					if stopErr := s.stopOpAMPClient(); stopErr != nil {
						s.telemetrySettings.Logger.Error("Could not stop OpAmp client", zap.Error(stopErr))
					}
				}(s)
				err = s.SetHealth(&protobufs.ComponentHealth{Healthy: false, LastError: err.Error()})
				if err != nil {
					s.telemetrySettings.Logger.Error("Could not complete bootstrap", zap.Error(err))
				}
			} else {
				s.telemetrySettings.Logger.Error("Could not start OpAMP client to report health to server", zap.Error(startOpAMPErr))
			}
		}
		if err != nil {
			span.SetStatus(codes.Error, err.Error())
		} else {
			span.SetStatus(codes.Ok, "")
		}
		return err
	}
}

func (s *Supervisor) startOpAMP() error {
	if err := s.startOpAMPClient(); err != nil {
		return err
	}

	if err := s.startOpAMPServer(); err != nil {
		return err
	}

	return nil
}

func (s *Supervisor) startOpAMPClient() error {
	// determine if we need to load a TLS config or not
	var tlsConfig *tls.Config
	parsedURL, err := url.Parse(s.config.Server.Endpoint)
	if err != nil {
		return fmt.Errorf("parse server endpoint: %w", err)
	}
	if parsedURL.Scheme == "wss" || parsedURL.Scheme == "https" {
		tlsConfig, err = s.config.Server.TLS.LoadTLSConfig(s.runCtx)
		if err != nil {
			return err
		}
	}
	logger := newLoggerFromZap(s.telemetrySettings.Logger, "opamp-client")
	switch parsedURL.Scheme {
	case "ws", "wss":
		s.opampClient = client.NewWebSocket(logger)
	case "http", "https":
		s.opampClient = client.NewHTTP(logger)
	default:
		return fmt.Errorf("unsupported scheme in server endpoint: %q", parsedURL.Scheme)
	}

	s.telemetrySettings.Logger.Debug("Connecting to OpAMP server...", zap.String("endpoint", s.config.Server.Endpoint), zap.Any("headers", s.config.Server.OpaqueHeaders()))
	settings := types.StartSettings{
		OpAMPServerURL:     s.config.Server.Endpoint,
		Header:             s.config.Server.Headers,
		TLSConfig:          tlsConfig,
		InstanceUid:        types.InstanceUid(s.persistentState.InstanceID),
		RemoteConfigStatus: s.persistentState.GetLastRemoteConfigStatus(),
		Callbacks: types.Callbacks{
			OnConnect: s.onConnect,
			OnConnectFailed: func(_ context.Context, err error) {
				s.telemetrySettings.Logger.Error("Failed to connect to the OpAMP server", zap.Error(err))
			},
			OnError: func(_ context.Context, err *protobufs.ServerErrorResponse) {
				s.telemetrySettings.Logger.Error("Server returned an error response", zap.String("message", err.ErrorMessage))
			},
			OnMessage: s.onMessage,
			OnOpampConnectionSettings: func(ctx context.Context, settings *protobufs.OpAMPConnectionSettings) error {
				//nolint:errcheck
				go s.onOpampConnectionSettings(ctx, settings)
				return nil
			},
			OnCommand: func(_ context.Context, command *protobufs.ServerToAgentCommand) error {
				cmdType := command.GetType()
				if *cmdType.Enum() == protobufs.CommandType_CommandType_Restart {
					// The client can deliver a command before the commander is
					// created, or while the agent is being restarted for a new
					// config, so leave the restart to runAgentProcess.
					select {
					case s.hasRestartCommand <- struct{}{}:
					default:
					}
				}
				return nil
			},
			SaveRemoteConfigStatus: func(context.Context, *protobufs.RemoteConfigStatus) {
				// TODO: https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/21079
			},
			GetEffectiveConfig: func(context.Context) (*protobufs.EffectiveConfig, error) {
				return s.getEffectiveConfig(), nil
			},
		},
	}

	// Find and use auth extension if configured with non-empty reference
	if s.config.Server.Auth != (component.ID{}) {
		headerFunc, err := extensions.MakeHeadersFunc(
			s.telemetrySettings.Logger,
			s.config.Server.Auth,
			s.extensions.GetExtensions(),
		)
		if err != nil {
			return fmt.Errorf("failed to create auth header function: %w", err)
		}
		settings.HeaderFunc = headerFunc
	}

	ad := s.agentDescription.Load().(*protobufs.AgentDescription)
	if err := s.opampClient.SetAgentDescription(ad); err != nil {
		return err
	}

	// Replacing the client must not reset the agent's health. The agent reports
	// aggregate status changes only, so health published here is not corrected
	// until the agent's health changes again, which for a healthy agent means not
	// until its process restarts. When no health has been published yet this is
	// the initial client, and unhealthy is published as before.
	if err := s.publishLastReportedHealth(); err != nil {
		return err
	}

	if ac, ok := s.availableComponents.Load().(*protobufs.AvailableComponents); ok && ac != nil {
		if err := s.opampClient.SetAvailableComponents(ac); err != nil {
			return err
		}
	}

	supportedCapabilities := s.config.Capabilities.SupportedCapabilities()
	if err := s.opampClient.SetCapabilities(&supportedCapabilities); err != nil {
		return err
	}

	// Set heartbeat interval if the agent supports it
	if s.config.Capabilities.ReportsHeartbeat {
		d := time.Duration(s.heartbeatIntervalSeconds) * time.Second
		settings.HeartbeatInterval = &d
	}

	s.telemetrySettings.Logger.Debug("Starting OpAMP client...")
	if err := s.opampClient.Start(s.runCtx, settings); err != nil {
		return err
	}
	s.telemetrySettings.Logger.Debug("OpAMP client started.")

	return nil
}

func (s *Supervisor) startHealthCheckServer() error {
	if s.config.HealthCheck.Port() == 0 {
		return nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if s.persistentState == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("persistent state is nil"))
			return
		}

		cfg, ok := s.cfgState.Load().(*configState)
		if !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("config state is nil"))
			return
		}
		if cfg == nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("config state is nil"))
			return
		}

		w.WriteHeader(http.StatusOK)
	})

	healthCheckServerPort := s.config.HealthCheck.Port()
	server, err := s.config.HealthCheck.ServerConfig.ToServer(
		s.runCtx,
		nil,
		s.telemetrySettings.TelemetrySettings,
		mux,
	)
	if err != nil {
		return fmt.Errorf("failed to create health check server: %w", err)
	}
	s.healthCheckServer = server

	listener, err := s.config.HealthCheck.ServerConfig.ToListener(s.runCtx)
	if err != nil {
		return fmt.Errorf("failed to listen on port %d: %w", healthCheckServerPort, err)
	}

	s.healthCheckServerWG.Go(func() {
		s.telemetrySettings.Logger.Debug("Starting health check server", zap.Int64("port", healthCheckServerPort))
		if err := s.healthCheckServer.Serve(listener); err != nil && err != http.ErrServerClosed {
			s.telemetrySettings.Logger.Error("Health check server failed", zap.Error(err))
		}
	})

	return nil
}

type nopHost struct{}

var _ component.Host = nopHost{}

func (nopHost) GetExtensions() map[component.ID]component.Component {
	return nil
}

// startOpAMPServer starts an OpAMP server that will communicate
// with an OpAMP extension running inside a Collector to receive
// data from inside the Collector. The internal server's lifetime is not
// matched to the Collector's process, but may be restarted
// depending on information received by the Supervisor from the remote
// OpAMP server.
func (s *Supervisor) startOpAMPServer() error {
	s.opampServer = server.New(newLoggerFromZap(s.telemetrySettings.Logger, "opamp-server"))

	s.telemetrySettings.Logger.Debug("Starting OpAMP server...")

	// serverStarted gates the deferred Unix-socket cleanup below: the listener is
	// only retained if the server actually starts.
	var serverStarted bool
	connected := &atomic.Bool{}

	fs := flattenedSettings{
		onConnecting: func(*http.Request) (bool, int) {
			// Only allow one agent to be connected the this server at a time.
			alreadyConnected := connected.Swap(true)
			return !alreadyConnected, http.StatusConflict
		},
		onMessage: s.handleAgentOpAMPMessage,
		onConnectionClose: func(serverTypes.Connection) {
			connected.Store(false)
		},
	}

	if s.usingLocalSocket() {
		ln, err := s.createOpAMPServerListener()
		if err != nil {
			return err
		}
		s.opampServerListener = ln
		fs.listener = ln
		// Authenticate the connecting collector against the process we spawned.
		fs.onConnected = s.authenticateAgentPeer(s.expectedAgentPID)
		// Also gate message handling: the plain-HTTP OpAMP transport is served on
		// the same listener and is not stopped by a Disconnect in OnConnected.
		fs.onMessage = s.requirePeerAuth(s.expectedAgentPID, fs.onMessage)
		// If the server fails to start, close (and unlink) the socket we just
		// created so it does not leak; Shutdown is not called when Start fails.
		defer func() {
			if !serverStarted && s.opampServerListener != nil {
				_ = s.opampServerListener.Close()
				s.opampServerListener = nil
			}
		}()
	} else {
		port, err := s.getSupervisorOpAMPServerPort()
		if err != nil {
			return err
		}
		s.opampServerPort = port
		fs.endpoint = fmt.Sprintf("localhost:%d", s.opampServerPort)
	}

	if err := s.opampServer.Start(fs.toServerSettings()); err != nil {
		return err
	}
	serverStarted = true

	s.telemetrySettings.Logger.Debug("OpAMP server started.")

	return nil
}

// expectedAgentPID returns the PID of the managed collector process, or 0 if it
// is not currently running. It reads an atomic snapshot updated at each agent
// (re)start so the peer-credential check (which runs on the OpAMP server
// goroutine) never races with s.commander mutations on the agent goroutine.
func (s *Supervisor) expectedAgentPID() int {
	return int(s.agentPID.Load())
}

func (s *Supervisor) handleAgentOpAMPMessage(conn serverTypes.Connection, message *protobufs.AgentToServer) *protobufs.ServerToAgent {
	ctx, span := s.getTracer().Start(s.runCtx, "handleAgentOpAMPMessage")
	defer span.End()

	s.agentConn.Store(conn)

	s.telemetrySettings.Logger.Debug("Received OpAMP message from the agent")
	if message.AgentDescription != nil {
		s.setAgentDescription(message.AgentDescription)
		ad := s.agentDescription.Load().(*protobufs.AgentDescription)
		if err := s.opampClient.SetAgentDescription(ad); err != nil {
			span.SetStatus(codes.Error, fmt.Sprintf("Could not update agent description: %s", err.Error()))
			s.telemetrySettings.Logger.Error("The OpAMP client failed to update the agent description", zap.Error(err))
		}
	}

	if message.EffectiveConfig != nil {
		configMap := message.EffectiveConfig.GetConfigMap()
		if configMap == nil || len(configMap.GetConfigMap()) == 0 {
			s.telemetrySettings.Logger.Debug("Received effective config with empty config map, skipping")
		} else {
			span.AddEvent("Received effectiveConfig")
			s.telemetrySettings.Logger.Debug("Received effective config from agent")
			s.effectiveConfig.Store(message.EffectiveConfig)
			err := s.opampClient.UpdateEffectiveConfig(ctx)
			if err != nil {
				span.SetStatus(codes.Error, fmt.Sprintf("Could not update effective config: %s", err.Error()))
				s.telemetrySettings.Logger.Error("The OpAMP client failed to update the effective config", zap.Error(err))
			}
		}
	}

	// Proxy client capabilities to server
	if message.CustomCapabilities != nil {
		span.AddEvent("Received customCapabilities")
		err := s.opampClient.SetCustomCapabilities(message.CustomCapabilities)
		if err != nil {
			span.SetStatus(codes.Error, fmt.Sprintf("Failed to send custom capabilities to OpAMP server: %s", err.Error()))
			s.telemetrySettings.Logger.Error("Failed to send custom capabilities to OpAMP server")
		}
	}

	// Proxy agent custom messages to server
	if message.CustomMessage != nil {
		select {
		case s.customMessageToServer <- message.CustomMessage:
		default:
			s.telemetrySettings.Logger.Warn(
				"Buffer full, skipping forwarding custom message to server",
				zap.String("capability", message.CustomMessage.Capability),
				zap.String("type", message.CustomMessage.Type),
			)
		}
	}

	if message.Health != nil {
		span.AddEvent("Received health", trace.WithAttributes(attribute.KeyValue{
			Key:   "health",
			Value: attribute.BoolValue(message.Health.Healthy),
		}))
		s.telemetrySettings.Logger.Debug("Received health status from agent", zap.Bool("healthy", message.Health.Healthy))
		s.lastHealthFromClient.Store(message.Health)
		err := s.SetHealth(message.Health)
		if err != nil {
			s.telemetrySettings.Logger.Error("Could not report health to OpAMP server", zap.Error(err))
		}
		if !s.agentReady.Load() && message.Health.Healthy {
			s.usingLastWorkingRemoteConfig.Store(false)
			s.markAgentReady()
		}
	}

	return &protobufs.ServerToAgent{}
}

func (s *Supervisor) forwardCustomMessagesToServerLoop() {
	for {
		select {
		case cm := <-s.customMessageToServer:
			for {
				sendingChan, err := s.opampClient.SendCustomMessage(cm)
				switch {
				case errors.Is(err, types.ErrCustomMessagePending):
					s.telemetrySettings.Logger.Debug("Custom message pending, waiting to send...")
					<-sendingChan
					continue
				case err == nil: // OK
					s.telemetrySettings.Logger.Debug("Custom message forwarded to server.")
				default:
					s.telemetrySettings.Logger.Error("Failed to send custom message to OpAMP server")
				}
				break
			}
		case <-s.doneChan:
			return
		}
	}
}

// setAgentDescription sets the agent description, merging in any user-specified attributes from the supervisor configuration.
func (s *Supervisor) setAgentDescription(ad *protobufs.AgentDescription) {
	ad.IdentifyingAttributes = applyKeyValueOverrides(s.config.Agent.Description.IdentifyingAttributes, ad.IdentifyingAttributes)
	ad.NonIdentifyingAttributes = applyKeyValueOverrides(s.config.Agent.Description.NonIdentifyingAttributes, ad.NonIdentifyingAttributes)
	s.agentDescription.Store(ad)
}

// setAvailableComponents sets the available components of the OpAMP agent
func (s *Supervisor) setAvailableComponents(ac *protobufs.AvailableComponents) {
	s.availableComponents.Store(ac)
}

// applyKeyValueOverrides merges the overrides map into the array of key value pairs.
// If a key from overrides already exists in the array of key value pairs, it is overwritten by the value from the overrides map.
// An array of KeyValue pair is returned, with each key value pair having a distinct key.
func applyKeyValueOverrides(overrides map[string]string, orig []*protobufs.KeyValue) []*protobufs.KeyValue {
	kvMap := make(map[string]*protobufs.KeyValue, len(orig)+len(overrides))

	for _, kv := range orig {
		kvMap[kv.Key] = kv
	}

	for k, v := range overrides {
		kvMap[k] = &protobufs.KeyValue{
			Key: k,
			Value: &protobufs.AnyValue{
				Value: &protobufs.AnyValue_StringValue{
					StringValue: v,
				},
			},
		}
	}

	// Sort keys for stable output, makes it easier to test.
	keys := make([]string, 0, len(kvMap))
	for k := range kvMap {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	kvOut := make([]*protobufs.KeyValue, 0, len(kvMap))
	for _, k := range keys {
		v := kvMap[k]
		kvOut = append(kvOut, v)
	}

	return kvOut
}

func (s *Supervisor) stopOpAMPClient() error {
	s.telemetrySettings.Logger.Debug("Stopping OpAMP client...")
	ctx, cancel := context.WithTimeout(s.runCtx, 5*time.Second)
	defer cancel()
	err := s.opampClient.Stop(ctx)
	// TODO(srikanthccv): remove context.DeadlineExceeded after https://github.com/open-telemetry/opamp-go/pull/213
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	s.telemetrySettings.Logger.Debug("OpAMP client stopped.")

	return nil
}

func (*Supervisor) getHeadersFromSettings(protoHeaders *protobufs.Headers) http.Header {
	headers := make(http.Header)
	for _, header := range protoHeaders.Headers {
		headers.Add(header.Key, header.Value)
	}
	return headers
}

func (s *Supervisor) onConnect(ctx context.Context) {
	s.telemetrySettings.Logger.Info("Connected to the OpAMP server.")
	s.metrics.SetCollectorFallbackStatus(ctx, false)

	if s.initialOpampConnSuccess.Load() {
		return
	}
	s.initialOpampConnSuccess.Store(true)

	fallbackEnabled := s.config.Agent.FallbackEnabled()
	if !fallbackEnabled {
		return
	}
	s.configWriteMu.Lock()
	err := s.loadAndWriteInitialMergedConfig()
	s.configWriteMu.Unlock()
	if err != nil {
		s.telemetrySettings.Logger.Error("failed loading initial config", zap.Error(err))
		return
	}
	select {
	case s.hasNewConfig <- struct{}{}:
	default:
	}
}

func (s *Supervisor) onOpampConnectionSettings(_ context.Context, settings *protobufs.OpAMPConnectionSettings) error {
	if settings == nil {
		s.telemetrySettings.Logger.Debug("Received ConnectionSettings request with nil settings")
		return nil
	}

	// Preserve the configured auth extension reference across server-pushed
	// connection settings; the server only updates endpoint/headers/TLS.
	newServerConfig := config.OpAMPServer{
		Auth: s.config.Server.Auth,
	}

	if settings.DestinationEndpoint != "" {
		newServerConfig.Endpoint = settings.DestinationEndpoint
	}
	if settings.Headers != nil {
		newServerConfig.Headers = s.getHeadersFromSettings(settings.Headers)
	}
	// Per the OpAMP spec, TLS settings only change when an offer includes the tls field,
	// which the Supervisor doesn't support, so the configured settings are kept.
	// https://github.com/open-telemetry/opamp-spec/blob/61372c6916c4be08eb0409f7e1001e25cedb891f/specification.md?plain=1#L2303-L2311
	newServerConfig.TLS = s.config.Server.TLS
	// An offer without a certificate means no client certificate, and an offered certificate
	// replaces the previous one, so the client certificate is always reset. cert_file and
	// key_file can only come from the startup config, and clearing them lets the offered
	// PEMs take effect since configtls doesn't allow both a file and a PEM.
	// https://github.com/open-telemetry/opamp-spec/blob/61372c6916c4be08eb0409f7e1001e25cedb891f/specification.md?plain=1#L2109-L2116
	newServerConfig.TLS.CertFile = ""
	newServerConfig.TLS.CertPem = ""
	newServerConfig.TLS.KeyFile = ""
	newServerConfig.TLS.KeyPem = ""
	newServerConfig.TLS.TPMConfig = configtls.TPMConfig{}
	if settings.Certificate != nil {
		if len(settings.Certificate.Cert) != 0 {
			newServerConfig.TLS.CertPem = configopaque.String(settings.Certificate.Cert)
		}
		if len(settings.Certificate.PrivateKey) != 0 {
			newServerConfig.TLS.KeyPem = configopaque.String(settings.Certificate.PrivateKey)
		}
		// settings.Certificate.CaCert is ignored. It's the CA that signed the client certificate, not a CA
		// for verifying the server, and the proto says not to accept it as an authority for any purposes.
		// https://github.com/open-telemetry/opamp-spec/blob/61372c6916c4be08eb0409f7e1001e25cedb891f/proto/opamp/v1/opamp.proto#L498-L503
	}

	if err := newServerConfig.Validate(); err != nil {
		s.telemetrySettings.Logger.Error("New OpAMP settings resulted in invalid configuration", zap.Error(err))
		return err
	}

	// Update the heartbeat interval if the agent supports it.
	// Ignore non-positive intervals from the server and keep the current value.
	// This avoids passing a zero duration to the opamp-go sender, which rejects
	// it for HTTP transport and silently disables heartbeats for WebSocket
	// transport.
	oldHeartbeatIntervalSeconds := s.heartbeatIntervalSeconds
	if s.config.Capabilities.ReportsHeartbeat && settings.HeartbeatIntervalSeconds > 0 {
		s.heartbeatIntervalSeconds = settings.HeartbeatIntervalSeconds
	}

	if err := s.stopOpAMPClient(); err != nil {
		s.telemetrySettings.Logger.Error("Cannot stop the OpAMP client", zap.Error(err))
		return err
	}

	// take a copy of the current OpAMP server config
	oldServerConfig := s.config.Server
	// update the OpAMP server config
	s.config.Server = newServerConfig

	if err := s.startOpAMPClient(); err != nil {
		s.telemetrySettings.Logger.Error("Cannot connect to the OpAMP server using the new settings", zap.Error(err))
		// revert the OpAMP server config and heartbeat interval
		s.config.Server = oldServerConfig
		s.heartbeatIntervalSeconds = oldHeartbeatIntervalSeconds
		// start the OpAMP client with the old settings
		if err := s.startOpAMPClient(); err != nil {
			s.telemetrySettings.Logger.Error("Cannot reconnect to the OpAMP server after restoring old settings", zap.Error(err))
			return err
		}
	}
	return nil
}

func (s *Supervisor) addSpecialConfigFiles() []string {
	configFiles := slices.Clone(s.config.Agent.ConfigFiles)

	missingSpecialConfigFiles := make(map[config.SpecialConfigFile]struct{}, len(config.SpecialConfigFiles))
	for _, file := range config.SpecialConfigFiles {
		missingSpecialConfigFiles[file] = struct{}{}
	}
	for _, file := range configFiles {
		if strings.HasPrefix(file, "$") {
			delete(missingSpecialConfigFiles, config.SpecialConfigFile(file))
		}
	}

	// if missing builtin, add it to the beginning
	if _, ok := missingSpecialConfigFiles[config.SpecialConfigFileOwnTelemetry]; ok {
		configFiles = slices.Insert(configFiles, 0, string(config.SpecialConfigFileOwnTelemetry))
	}

	// if missing opamp extension, add it to the end
	if _, ok := missingSpecialConfigFiles[config.SpecialConfigFileOpAMPExtension]; ok {
		configFiles = append(configFiles, string(config.SpecialConfigFileOpAMPExtension))
	}

	// if missing remote config, add it to the end
	if _, ok := missingSpecialConfigFiles[config.SpecialConfigFileRemoteConfig]; ok {
		configFiles = append(configFiles, string(config.SpecialConfigFileRemoteConfig))
	}
	return configFiles
}

func (s *Supervisor) composeNoopPipeline() ([]byte, error) {
	var cfg bytes.Buffer

	if !s.isFeatureGateSupported(AllowNoPipelinesFeatureGate) {
		err := s.noopPipelineTemplate.Execute(&cfg, map[string]any{})
		if err != nil {
			return nil, err
		}
	}

	return cfg.Bytes(), nil
}

func (s *Supervisor) createRemoteConfigComposers(incomingConfig *protobufs.AgentRemoteConfig) []configComposer {
	if !s.config.Capabilities.AcceptsRemoteConfig {
		return []configComposer{}
	}

	hasIncomingConfigMap := len(incomingConfig.GetConfig().GetConfigMap()) != 0
	remoteConfigComposers := []configComposer{}
	if hasIncomingConfigMap {
		c := incomingConfig.GetConfig()

		// Sort to make sure the order of merging is stable.
		var names []string
		for name := range c.ConfigMap {
			if name == "" {
				// skip instance config
				continue
			}
			names = append(names, name)
		}

		sort.Strings(names)

		// Append instance config as the last item.
		names = append(names, "")

		// Merge received configs.
		for _, name := range names {
			item := c.ConfigMap[name]
			if item == nil {
				continue
			}
			if remoteConfigDeclaresResourceAttributes(item.Body) {
				remoteConfigComposers = append(remoteConfigComposers, composeClearResourceAttributesConfig)
			}
			remoteConfigComposers = append(remoteConfigComposers, func() []byte {
				return item.Body
			})
		}
		remoteConfigComposers = append(remoteConfigComposers, s.composeRequiredResourceAttributesConfig)
	}
	return remoteConfigComposers
}

func (s *Supervisor) composeNoopConfig() ([]byte, error) {
	cfg, err := s.composeNoopPipeline()
	if err != nil {
		return nil, err
	}
	conf, err := config.NewConfFromYAML(cfg)
	if err != nil {
		return nil, err
	}
	if err := config.MergeConfFromYAML(conf, s.composeOpAMPExtensionConfig()); err != nil {
		return nil, err
	}
	// The bootstrap Collector is stopped as soon as it has reported its
	// AgentDescription, so its internal metrics are never collected. Disabling
	// them keeps the Collector's default reader from binding localhost:8888,
	// which fails the bootstrap when that port is already in use.
	if err := config.MergeConfFromYAML(conf, []byte(noopTelemetry)); err != nil {
		return nil, err
	}

	return config.MarshalConfToYAML(conf)
}

func (s *Supervisor) composeOwnTelemetryConfig() []byte {
	ownMetricsCfg, ok := s.agentConfigOwnTelemetrySection.Load().(string)
	if !ok {
		return nil
	}
	return []byte(ownMetricsCfg)
}

func (s *Supervisor) composeExtraTelemetryConfig() []byte {
	var cfg bytes.Buffer
	resourceAttrs := map[string]string{}
	ad := s.agentDescription.Load().(*protobufs.AgentDescription)
	for _, attr := range ad.IdentifyingAttributes {
		resourceAttrs[attr.Key] = attr.Value.GetStringValue()
	}
	for _, attr := range ad.NonIdentifyingAttributes {
		resourceAttrs[attr.Key] = attr.Value.GetStringValue()
	}
	if s.config.Agent.Description.IncludeSupervisorInstanceID {
		if instanceID, ok := s.supervisorServiceInstanceID(); ok {
			resourceAttrs["supervisor.service.instance.id"] = instanceID
		}
	}
	attrNames := make([]string, 0, len(resourceAttrs))
	for name := range resourceAttrs {
		attrNames = append(attrNames, name)
	}
	sort.Strings(attrNames)

	resourceAttributeValues := make([]resourceAttributeTemplateValue, 0, len(attrNames))
	for _, name := range attrNames {
		resourceAttributeValues = append(resourceAttributeValues, resourceAttributeTemplateValue{
			Name:  name,
			Value: resourceAttrs[name],
		})
	}
	tplVars := map[string]any{
		"ResourceAttributes": resourceAttributeValues,
		"SupervisorPort":     s.opampServerPort,
	}
	err := s.extraTelemetryConfigTemplate.Execute(
		&cfg,
		tplVars,
	)
	if err != nil {
		s.telemetrySettings.Logger.Error("Could not compose local config", zap.Error(err))
		return nil
	}

	return cfg.Bytes()
}

func (s *Supervisor) supervisorServiceInstanceID() (string, bool) {
	instanceID, ok := s.telemetrySettings.Resource.Attributes().Get("service.instance.id")
	if !ok {
		return "", false
	}
	return instanceID.AsString(), true
}

func (s *Supervisor) composeRequiredResourceAttributesConfig() []byte {
	attributes := []map[string]any{
		{
			"name":  "service.instance.id",
			"value": s.persistentState.InstanceID.String(),
		},
	}
	if s.config.Agent.Description.IncludeSupervisorInstanceID {
		if instanceID, ok := s.supervisorServiceInstanceID(); ok {
			attributes = append(attributes, map[string]any{
				"name":  "supervisor.service.instance.id",
				"value": instanceID,
			})
		}
	}
	cfg, err := gyaml.Marshal(map[string]any{
		"service": map[string]any{
			"telemetry": map[string]any{
				"resource": map[string]any{
					"attributes": attributes,
				},
			},
		},
	})
	if err != nil {
		s.telemetrySettings.Logger.Error("Could not compose required resource attributes config", zap.Error(err))
		return nil
	}

	return cfg
}

func composeClearResourceAttributesConfig() []byte {
	return []byte("service:\n  telemetry:\n    resource:\n      " + config.ClearResourceAttributesKey + ": true\n")
}

func remoteConfigDeclaresResourceAttributes(body []byte) bool {
	conf, err := config.NewConfFromYAML(body)
	if err != nil {
		return false
	}
	return conf.IsSet("service::telemetry::resource::attributes")
}

func (s *Supervisor) composeOpAMPExtensionConfig() []byte {
	orphanPollInterval := 5 * time.Second
	if s.config.Agent.OrphanDetectionInterval > 0 {
		orphanPollInterval = s.config.Agent.OrphanDetectionInterval
	}

	var cfg bytes.Buffer
	tplVars := map[string]any{
		"InstanceUid":                s.persistentState.InstanceID.String(),
		"SupervisorPort":             s.opampServerPort,
		"Socket":                     s.config.Agent.OpAMPServerSocket,
		"PID":                        s.pidProvider.PID(),
		"PPIDPollInterval":           orphanPollInterval,
		"ReportsAvailableComponents": s.config.Capabilities.ReportsAvailableComponents,
		"ReportRawConfig":            s.config.Agent.ReportRawConfig,
		"IncludeResourceAttributes":  s.config.Agent.Description.IncludeResourceAttributes,
	}
	err := s.opampextensionTemplate.Execute(
		&cfg,
		tplVars,
	)
	if err != nil {
		s.telemetrySettings.Logger.Error("Could not compose local config", zap.Error(err))
		return nil
	}

	return cfg.Bytes()
}

type configComposer func() []byte

type resourceAttributeTemplateValue struct {
	Name  string
	Value string
}

func (s *Supervisor) composeAgentConfigFiles(incomingConfig *protobufs.AgentRemoteConfig, configFiles []string) ([]byte, error) {
	conf := confmap.New()

	specialConfigComposers := map[config.SpecialConfigFile][]configComposer{
		config.SpecialConfigFileOwnTelemetry:   {s.composeOwnTelemetryConfig, s.composeExtraTelemetryConfig},
		config.SpecialConfigFileOpAMPExtension: {s.composeOpAMPExtensionConfig},
		config.SpecialConfigFileRemoteConfig:   s.createRemoteConfigComposers(incomingConfig),
	}

	for _, file := range configFiles {
		// The special config files should always be valid yaml and most of them
		// will be due to the typing in the Supervisor's config struct and its
		// validation function.
		// The special config file for the remote configuration is the exception
		// here: it could be invalid yaml. In case it is, the confmap loader
		// will return an error.
		// Normal config files with invalid yaml should be just ignored.
		if strings.HasPrefix(file, "$") {
			cfgProviders := specialConfigComposers[config.SpecialConfigFile(file)]
			for _, cfgProvider := range cfgProviders {
				cfgBytes := cfgProvider()
				err := config.MergeConfFromYAML(conf, cfgBytes)
				if err != nil {
					s.telemetrySettings.Logger.Error("Could not merge special config file", zap.String("specialConfig", file), zap.Error(err))
					return nil, err
				}
			}
			continue
		}

		incomingConf, err := config.RetrieveURIAsConf(file, s.telemetrySettings.Logger)
		if err != nil {
			s.telemetrySettings.Logger.Error("Could not read local config file", zap.Error(err))
			continue
		}

		err = config.MergeConf(conf, incomingConf)
		if err != nil {
			s.telemetrySettings.Logger.Error("Could not merge local config file: "+file, zap.Error(err))
			continue
		}
	}

	if err := normalizeTelemetryResourceConfig(conf); err != nil {
		s.telemetrySettings.Logger.Error("Could not normalize telemetry resource config", zap.Error(err))
		return []byte(""), err
	}

	b, err := config.MarshalConfToYAML(conf)
	if err != nil {
		s.telemetrySettings.Logger.Error("Could not marshal merged local config files", zap.Error(err))
		return []byte(""), err
	}
	return b, nil
}

func normalizeTelemetryResourceConfig(conf *confmap.Conf) error {
	rawResourceCfg := conf.Get("service::telemetry::resource")
	if rawResourceCfg == nil {
		return nil
	}

	resourceMap, ok := rawResourceCfg.(map[string]any)
	if !ok {
		return nil
	}

	var resourceCfg config.ResourceConfig
	if err := confmap.NewFromStringMap(resourceMap).Unmarshal(&resourceCfg); err != nil {
		return err
	}

	if len(resourceCfg.Attributes) == 0 || len(resourceCfg.LegacyAttributes) == 0 {
		return nil
	}

	seen := make(map[string]int, len(resourceCfg.Attributes))
	for idx, attr := range resourceCfg.Attributes {
		seen[attr.Name] = idx
	}

	legacyNames := make([]string, 0, len(resourceCfg.LegacyAttributes))
	for name, value := range resourceCfg.LegacyAttributes {
		if value == nil {
			continue
		}
		if idx, exists := seen[name]; exists {
			resourceCfg.Attributes[idx].Value = value
			continue
		}
		legacyNames = append(legacyNames, name)
	}
	sort.Strings(legacyNames)

	for _, name := range legacyNames {
		resourceCfg.Attributes = append(resourceCfg.Attributes, telemetryconfig.AttributeNameValue{
			Name:  name,
			Value: resourceCfg.LegacyAttributes[name],
		})
	}
	resourceCfg.LegacyAttributes = nil

	normalized := confmap.New()
	if err := normalized.Marshal(resourceCfg); err != nil {
		return err
	}

	conf.Delete("service::telemetry::resource")
	return conf.Merge(confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"telemetry": map[string]any{
				"resource": normalized.ToStringMap(),
			},
		},
	}))
}

// loadAndWriteInitialMergedConfig loads and writes the initial config by
// merging the last received remote config, last received own metrics config,
// and any local configs.
func (s *Supervisor) loadAndWriteInitialMergedConfig() error {
	if !s.initialOpampConnSuccess.Load() && !s.hasAgentConfigState() && s.config.Agent.FallbackEnabled() && !s.hasPersistedRemoteConfig() {
		err := s.loadAndWriteFallbackConfig()
		if err != nil {
			return fmt.Errorf("could not switch to fallback config: %w", err)
		}
		s.metrics.SetCollectorFallbackStatus(s.runCtx, true)
		return nil
	}

	// load the last received remote config
	s.loadRemoteConfig()

	// load the last received own telemetry config
	s.loadLastReceivedOwnTelemetryConfig()

	// compose the initial merged config
	_, err := s.composeMergedConfig(s.remoteConfig.Load())
	if err != nil {
		return fmt.Errorf("could not compose initial merged config: %w", err)
	}

	// write the initial merged config to disk
	if err := s.writeAgentConfig(); err != nil {
		s.telemetrySettings.Logger.Error("Failed to write agent config.", zap.Error(err))
	}

	return nil
}

// loadRemoteConfig loads the last received remote config from file if the capability is supported.
func (s *Supervisor) loadRemoteConfig() {
	if !s.config.Capabilities.AcceptsRemoteConfig {
		s.telemetrySettings.Logger.Debug("Remote config is not supported, will not attempt to load config from file")
		return
	}

	if s.config.Agent.AutomaticConfigRollback {
		lastWorkingRemoteConfig, err := s.loadPersistedRemoteConfig(lastWorkingRemoteConfigFile)
		switch {
		case err == nil && lastWorkingRemoteConfig != nil:
			s.lastWorkingRemoteConfig.Store(lastWorkingRemoteConfig)
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			s.telemetrySettings.Logger.Error("Cannot parse last working remote config", zap.Error(err))
		}
	}

	lastReceivedRemoteConfig, err := s.loadPersistedRemoteConfig(lastRecvRemoteConfigFile)
	switch {
	case err == nil && lastReceivedRemoteConfig != nil:
		if s.config.Agent.AutomaticConfigRollback {
			s.remoteConfig.Store(s.remoteConfigForStartup(lastReceivedRemoteConfig))
		} else {
			s.remoteConfig.Store(lastReceivedRemoteConfig)
		}
	case errors.Is(err, os.ErrNotExist):
		s.telemetrySettings.Logger.Info("No last received remote config found")
	default:
		s.telemetrySettings.Logger.Error("error while reading last received config", zap.Error(err))
	}
}

func (s *Supervisor) loadPersistedRemoteConfig(fileName string) (*protobufs.AgentRemoteConfig, error) {
	cfg, err := os.ReadFile(filepath.Join(s.config.Storage.Directory, fileName))
	if err != nil {
		return nil, err
	}

	config := &protobufs.AgentRemoteConfig{}
	if err := proto.Unmarshal(cfg, config); err != nil {
		return nil, fmt.Errorf("parse %s: %w", fileName, err)
	}

	return config, nil
}

func (s *Supervisor) remoteConfigForStartup(lastReceivedRemoteConfig *protobufs.AgentRemoteConfig) *protobufs.AgentRemoteConfig {
	if lastReceivedRemoteConfig == nil {
		return nil
	}

	lastReceivedStatus := s.persistentState.GetLastRemoteConfigStatus()
	if lastReceivedStatus == nil || lastReceivedStatus.Status != protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED {
		return lastReceivedRemoteConfig
	}
	if !bytes.Equal(lastReceivedStatus.LastRemoteConfigHash, lastReceivedRemoteConfig.GetConfigHash()) {
		return lastReceivedRemoteConfig
	}

	lastWorkingRemoteConfig := s.lastWorkingRemoteConfig.Load()
	if lastWorkingRemoteConfig == nil {
		return nil
	}

	s.usingLastWorkingRemoteConfig.Store(true)
	return lastWorkingRemoteConfig
}

// restoreLastWorkingRemoteConfig attempts to restore the last working remote
// config if is available. In case the restoration works, it signals to the
// Supervisor that there's new configuration.
func (s *Supervisor) restoreLastWorkingRemoteConfig() bool {
	restored, err := s.composeWithLastWorkingRemoteConfig()
	if err != nil {
		s.telemetrySettings.Logger.Error("Could not restore last working remote config", zap.Error(err))
		return false
	}
	if restored {
		select {
		case s.hasNewConfig <- struct{}{}:
		default:
		}
	}
	return restored
}

// composeWithLastWorkingRemoteConfig composes the Collector configuration
// with the last working remote config, or with the local configuration
// when the active remote config is the first one to fail.
func (s *Supervisor) composeWithLastWorkingRemoteConfig() (bool, error) {
	if !s.config.Agent.AutomaticConfigRollback {
		return false, nil
	}

	// If the last working remote config is already applied and failing, restoring
	// it again would restart the agent in a tight loop, bypassing the restart
	// backoff.
	if s.usingLastWorkingRemoteConfig.Load() {
		return false, nil
	}

	rollbackRemoteConfig := s.lastWorkingRemoteConfig.Load()
	if rollbackRemoteConfig == nil && s.remoteConfig.Load() == nil {
		return false, nil
	}
	if rollbackRemoteConfig != nil {
		rollbackRemoteConfig = proto.Clone(rollbackRemoteConfig).(*protobufs.AgentRemoteConfig)
	}

	if _, err := s.composeMergedConfig(rollbackRemoteConfig); err != nil {
		return false, fmt.Errorf("compose rollback config: %w", err)
	}

	if err := s.writeAgentConfig(); err != nil {
		return false, fmt.Errorf("write rollback config: %w", err)
	}

	s.remoteConfig.Store(rollbackRemoteConfig)
	s.usingLastWorkingRemoteConfig.Store(rollbackRemoteConfig != nil)

	return true, nil
}

// shouldReportLastWorkingRemoteConfigStatus returns true when the active config
// is the restored last-working config, while persistent state still tracks the
// failed last-received config.
func (s *Supervisor) shouldReportLastWorkingRemoteConfigStatus() bool {
	lastReceivedStatus := s.persistentState.GetLastRemoteConfigStatus()
	if lastReceivedStatus == nil || lastReceivedStatus.Status != protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED {
		return false
	}

	remoteConfig := s.remoteConfig.Load()
	lastWorkingRemoteConfig := s.lastWorkingRemoteConfig.Load()
	if remoteConfig == nil || lastWorkingRemoteConfig == nil {
		return false
	}

	appliedLastWorkingRemoteConfig := bytes.Equal(remoteConfig.GetConfigHash(), lastWorkingRemoteConfig.GetConfigHash())
	gotStatusForLastWorkingRemoteConfig := bytes.Equal(lastReceivedStatus.LastRemoteConfigHash, lastWorkingRemoteConfig.GetConfigHash())
	return appliedLastWorkingRemoteConfig && !gotStatusForLastWorkingRemoteConfig
}

func (s *Supervisor) hasPersistedRemoteConfig() bool {
	if !s.config.Capabilities.AcceptsRemoteConfig {
		return false
	}
	_, err := os.Stat(filepath.Join(s.config.Storage.Directory, lastRecvRemoteConfigFile))
	return err == nil
}

// loadLastReceivedOwnTelemetryConfig loads the last received own telemetry config from file if the capability is supported.
func (s *Supervisor) loadLastReceivedOwnTelemetryConfig() {
	// If none of the own telemetry capabilities are supported, do nothing.
	if !s.config.Capabilities.ReportsOwnMetrics && !s.config.Capabilities.ReportsOwnTraces && !s.config.Capabilities.ReportsOwnLogs {
		s.telemetrySettings.Logger.Debug("Own telemetry is not supported, will not attempt to load config from file")
		return
	}

	// Try to load the last received own metrics config if it exists.
	var lastRecvOwnTelemetryConfig []byte
	var err error
	lastRecvOwnTelemetryConfig, err = os.ReadFile(filepath.Join(s.config.Storage.Directory, lastRecvOwnTelemetryConfigFile))
	if err == nil {
		set := &protobufs.ConnectionSettingsOffers{}
		err = proto.Unmarshal(lastRecvOwnTelemetryConfig, set)
		if err != nil {
			s.telemetrySettings.Logger.Error("Cannot parse last received own telemetry config", zap.Error(err))
		} else {
			if !s.config.Capabilities.ReportsOwnMetrics {
				set.OwnMetrics = nil
			}
			if !s.config.Capabilities.ReportsOwnTraces {
				set.OwnTraces = nil
			}
			if !s.config.Capabilities.ReportsOwnLogs {
				set.OwnLogs = nil
			}
			s.setupOwnTelemetry(s.runCtx, set)
		}
	}
}

// getEffectiveConfig returns the effective config last reported by the
// agent. It returns nil when the ReportsEffectiveConfig capability is disabled
// or the agent has not reported its effective config yet.
func (s *Supervisor) getEffectiveConfig() *protobufs.EffectiveConfig {
	if !s.config.Capabilities.ReportsEffectiveConfig {
		return nil
	}

	cfg, _ := s.effectiveConfig.Load().(*protobufs.EffectiveConfig)
	return cfg
}

// ownTelemetryConfig returns the Agent config section for the own telemetry
// settings offered by the OpAMP server, or nil if they have no destination.
// The section is marshaled and "$" is escaped in the offered values, so that
// each of them is a literal string in the Agent config. Header names are not
// escaped, because the Agent does not expand them.
func ownTelemetryConfig(settings *protobufs.ConnectionSettingsOffers) ([]byte, error) {
	metricsExporter, err := ownTelemetryExporter(settings.GetOwnMetrics())
	if err != nil {
		return nil, fmt.Errorf("own metrics settings: %w", err)
	}
	logsExporter, err := ownTelemetryExporter(settings.GetOwnLogs())
	if err != nil {
		return nil, fmt.Errorf("own logs settings: %w", err)
	}
	tracesExporter, err := ownTelemetryExporter(settings.GetOwnTraces())
	if err != nil {
		return nil, fmt.Errorf("own traces settings: %w", err)
	}

	telemetry := map[string]any{}
	if metricsExporter != nil {
		telemetry["metrics"] = map[string]any{
			"readers": []any{
				map[string]any{"periodic": map[string]any{"exporter": metricsExporter}},
			},
		}
	}
	if logsExporter != nil {
		telemetry["logs"] = map[string]any{
			"processors": []any{
				map[string]any{"batch": map[string]any{"exporter": logsExporter}},
			},
		}
	}
	if tracesExporter != nil {
		telemetry["traces"] = map[string]any{
			"processors": []any{
				map[string]any{"batch": map[string]any{"exporter": tracesExporter}},
			},
		}
	}
	if len(telemetry) == 0 {
		return nil, nil
	}

	return gyaml.Marshal(map[string]any{
		"service": map[string]any{
			"telemetry": telemetry,
		},
	})
}

// ownTelemetryExporter returns the exporter config for the own telemetry
// settings of one signal, or nil if they have no destination.
func ownTelemetryExporter(settings *protobufs.TelemetryConnectionSettings) (map[string]any, error) {
	endpoint := settings.GetDestinationEndpoint()
	if endpoint == "" {
		return nil, nil
	}

	// The Agent does not start with an endpoint that it cannot parse. It adds
	// a scheme to an endpoint that has none before parsing it.
	endpointToParse := endpoint
	if !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		endpointToParse = "https://" + endpoint
	}
	if _, err := url.ParseRequestURI(endpointToParse); err != nil {
		return nil, errors.New("destination endpoint is not a valid URL")
	}

	otlp := map[string]any{
		"protocol": "http/protobuf",
		"endpoint": strings.ReplaceAll(endpoint, "$", "$$"),
	}

	if len(settings.GetHeaders().GetHeaders()) > 0 {
		headers := map[string]any{}
		for _, header := range settings.GetHeaders().GetHeaders() {
			// The Agent does not start with a header that has no name.
			if header.GetKey() == "" {
				return nil, errors.New("header has no name")
			}
			headers[header.GetKey()] = strings.ReplaceAll(header.GetValue(), "$", "$$")
		}
		otlp["headers"] = headers
	}

	return map[string]any{"otlp": otlp}, nil
}

func (s *Supervisor) setupOwnTelemetry(_ context.Context, settings *protobufs.ConnectionSettingsOffers) (configChanged bool) {
	cfg, cfgErr := ownTelemetryConfig(settings)
	if cfgErr != nil {
		s.telemetrySettings.Logger.Error("Could not setup own telemetry", zap.Error(cfgErr))
		return configChanged
	}
	if len(cfg) == 0 {
		s.telemetrySettings.Logger.Debug("Disabling own telemetry pipeline in the config")
	}
	s.agentConfigOwnTelemetrySection.Store(string(cfg))

	// Need to recalculate the Agent config so that the metric config is included in it.
	configChanged, err := s.composeMergedConfig(s.remoteConfig.Load())
	if err != nil {
		s.telemetrySettings.Logger.Error("Error composing merged config for own metrics. Ignoring agent self metrics config", zap.Error(err))
		return configChanged
	}

	return configChanged
}

// composeMergedConfig composes the merged config from multiple sources:
// 1) the remote config from OpAMP Server
// 2) the own metrics config section
// 3) the local override config that is hard-coded in the Supervisor.
func (s *Supervisor) composeMergedConfig(incomingConfig *protobufs.AgentRemoteConfig) (configChanged bool, err error) {
	conf := confmap.New()

	configFiles := s.addSpecialConfigFiles()

	hasIncomingConfigMap := len(incomingConfig.GetConfig().GetConfigMap()) != 0
	if s.config.Capabilities.AcceptsRemoteConfig && !hasIncomingConfigMap {
		// Add noop pipeline
		var noopConfig []byte
		noopConfig, err = s.composeNoopPipeline()
		if err != nil {
			return false, fmt.Errorf("could not compose noop pipeline: %w", err)
		}

		if err = config.MergeConfFromYAML(conf, noopConfig); err != nil {
			return false, fmt.Errorf("could not merge noop pipeline: %w", err)
		}
	}

	agentConfigBytes, err := s.composeAgentConfigFiles(incomingConfig, configFiles)
	if err != nil {
		return false, err
	}

	err = config.MergeConfFromYAML(conf, agentConfigBytes)
	if err != nil {
		return false, err
	}

	// The merged final result is our new merged config.
	newMergedConfigBytes, err := config.MarshalConfToYAML(conf)
	if err != nil {
		return false, err
	}

	// Check if supervisor's merged config is changed.
	newConfigState := &configState{
		mergedConfig:     string(newMergedConfigBytes),
		configMapIsEmpty: (incomingConfig != nil && !hasIncomingConfigMap),
	}

	configChanged = false

	oldConfigStateInterface := s.cfgState.Load()
	var oldConfigState *configState
	if oldConfigStateInterface != nil {
		oldConfigState = oldConfigStateInterface.(*configState)
	}

	if oldConfigState == nil || !oldConfigState.equal(newConfigState) {
		s.telemetrySettings.Logger.Debug("Merged config changed.")

		// Validate BEFORE storing to prevent race condition where other goroutines read invalid config
		if s.config.Agent.ValidateConfig && !newConfigState.configMapIsEmpty {
			if err := s.validateConfig(newConfigState.mergedConfig); err != nil {
				s.telemetrySettings.Logger.Warn(
					"New configuration failed validation, keeping previous config. "+
						"Note: Validation may fail for valid configs if resources (e.g., ports) are temporarily unavailable.",
					zap.Error(err),
				)
				return false, fmt.Errorf("configuration validation failed: %w", err)
			}
		}

		// Only store after successful validation (or if validation is disabled/skipped)
		s.cfgState.Store(newConfigState)
		configChanged = true
	}

	return configChanged, nil
}

// composeFallbackConfig composes the agent configuration using the fallback config files
// (merged in order) instead of the remote config. This is used when the OpAMP server is unreachable.
func (s *Supervisor) composeFallbackConfig() (configChanged bool, err error) {
	if len(s.config.Agent.StartupFallbackConfigs) == 0 {
		return false, errors.New("no fallback configs configured")
	}

	conf := confmap.New()
	// Load and merge fallback config files in order. Unlike regular config files,
	// fallback config load failures are fatal because there is no alternate source.
	for _, fallbackPath := range s.config.Agent.StartupFallbackConfigs {
		fallbackConf, readErr := config.RetrieveURIAsConf(fallbackPath, s.telemetrySettings.Logger)
		if readErr != nil {
			if errors.Is(readErr, config.ErrConfigFileNotFound) {
				return false, fmt.Errorf("could not read fallback config file: %w", readErr)
			}
			return false, fmt.Errorf("could not load fallback config: %w", readErr)
		}

		if err = config.MergeConf(conf, fallbackConf); err != nil {
			return false, fmt.Errorf("could not load fallback config: %w", err)
		}
	}

	if extraCfgErr := s.loadFallbackExtraConfigs(conf); extraCfgErr != nil {
		return false, extraCfgErr
	}

	newMergedConfigBytes, err := config.MarshalConfToYAML(conf)
	if err != nil {
		return false, err
	}

	newConfigState := &configState{
		mergedConfig:     string(newMergedConfigBytes),
		configMapIsEmpty: false, // Fallback config is never empty
	}

	configChanged = false

	oldConfigState := s.cfgState.Swap(newConfigState)
	if oldConfigState == nil || !oldConfigState.(*configState).equal(newConfigState) {
		s.telemetrySettings.Logger.Debug("Merged config changed (using fallback).")
		configChanged = true
	}

	return configChanged, nil
}

func (s *Supervisor) loadFallbackExtraConfigs(conf *confmap.Conf) error {
	if err := config.MergeConfFromYAML(conf, s.composeOpAMPExtensionConfig()); err != nil {
		return fmt.Errorf("could not merge opamp extension config: %w", err)
	}

	if ownTelemetryConfig := s.composeOwnTelemetryConfig(); ownTelemetryConfig != nil {
		if err := config.MergeConfFromYAML(conf, ownTelemetryConfig); err != nil {
			return fmt.Errorf("could not merge own telemetry config: %w", err)
		}
	}

	if extraTelemetryConfig := s.composeExtraTelemetryConfig(); extraTelemetryConfig != nil {
		if err := config.MergeConfFromYAML(conf, extraTelemetryConfig); err != nil {
			return fmt.Errorf("could not merge extra telemetry config: %w", err)
		}
	}

	return nil
}

// loadAndWriteFallbackConfig switches the agent to use the fallback configuration.
func (s *Supervisor) loadAndWriteFallbackConfig() error {
	if s.initialOpampConnSuccess.Load() {
		s.telemetrySettings.Logger.Debug("Already connected to OpAMP backend, skipping switch to fallback config")
		return nil
	}

	s.telemetrySettings.Logger.Info("Switching to fallback configuration")

	// Compose the fallback config
	_, err := s.composeFallbackConfig()
	if err != nil {
		s.telemetrySettings.Logger.Error("Failed to compose fallback config", zap.Error(err))
		return err
	}
	if err := s.writeAgentConfig(); err != nil {
		s.telemetrySettings.Logger.Error("Failed to write fallback config", zap.Error(err))
		return err
	}

	return nil
}

func (s *Supervisor) handleRestartCommand() error {
	s.agentRestarting.Store(true)
	defer s.agentRestarting.Store(false)
	s.telemetrySettings.Logger.Debug("Received restart command")

	err := s.commander.Stop(s.runCtx)
	if err == nil {
		s.resetPassthroughLogBuffer()
		err = s.commander.Start(s.runCtx)
	}
	if err != nil {
		s.telemetrySettings.Logger.Error("Could not restart agent process", zap.Error(err))
	} else {
		// Pid() is safe to read here (same goroutine as Restart); publish it for
		// the Unix domain socket peer-credential check.
		s.agentPID.Store(int64(s.commander.Pid()))
	}
	s.resetAgentReady()
	return err
}

func (s *Supervisor) startAgent() (agentStartStatus, error) {
	if s.cfgState.Load().(*configState).configMapIsEmpty {
		// Don't start the agent if there is no config to run
		s.telemetrySettings.Logger.Info("No config present, not starting agent.")
		// need to manually trigger updating effective config
		err := s.opampClient.UpdateEffectiveConfig(s.runCtx)
		if err != nil {
			s.telemetrySettings.Logger.Error("The OpAMP client failed to update the effective config", zap.Error(err))
		}
		return agentNotStarting, nil
	}

	s.resetPassthroughLogBuffer()
	err := s.commander.Start(s.runCtx)
	if err != nil {
		s.telemetrySettings.Logger.Error("Cannot start the agent", zap.Error(err))
		startErr := fmt.Errorf("cannot start the agent: %w", err)
		if err := s.SetHealth(&protobufs.ComponentHealth{Healthy: false, LastError: startErr.Error()}); err != nil {
			s.telemetrySettings.Logger.Error("Could not report health to OpAMP server", zap.Error(err))
		}
		return "", startErr
	}
	// Pid() is safe to read here (same goroutine as Start); publish it for the
	// Unix domain socket peer-credential check.
	s.agentPID.Store(int64(s.commander.Pid()))

	return agentStarting, nil
}

func (s *Supervisor) runAgentProcess() {
	if _, err := os.Stat(s.agentConfigFilePath()); err == nil {
		// We have an effective config file saved previously. Use it to start the agent.
		s.telemetrySettings.Logger.Debug("Effective config found, starting agent initial time")
		_, err := s.startAgent()
		if err != nil {
			s.telemetrySettings.Logger.Error("starting agent failed", zap.Error(err))
			s.saveAndReportConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, err.Error())
		}
	}

	restartTimer := time.NewTimer(0)
	restartTimer.Stop()

	configApplyTimeoutTimer := time.NewTimer(0)
	configApplyTimeoutTimer.Stop()

	for {
		select {
		case <-s.hasNewConfig:
			s.lastHealthFromClient.Store(nil)
			s.telemetrySettings.Logger.Debug("agent has new config", zap.String("previous_health", s.lastHealthFromClient.Load().String()))
			if !configApplyTimeoutTimer.Stop() {
				select {
				case <-configApplyTimeoutTimer.C: // Try to drain the channel
				default:
				}
			}
			configApplyTimeoutTimer.Reset(s.config.Agent.ConfigApplyTimeout)
			restartTimer.Stop()

			if s.config.Agent.UseHUPConfigReload {
				if hupErr := s.hupReloadAgent(); hupErr != nil {
					s.telemetrySettings.Logger.Error("Failed to HUP restart agent", zap.Error(hupErr))
					reportedLastWorking := s.reportActiveConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, hupErr.Error())
					if healthErr := s.SetHealth(&protobufs.ComponentHealth{Healthy: false, LastError: hupErr.Error()}); healthErr != nil {
						s.telemetrySettings.Logger.Error("Could not report health to OpAMP server", zap.Error(healthErr))
					}
					if !reportedLastWorking {
						s.restoreLastWorkingRemoteConfig()
					}
					continue
				}
			} else {
				s.stopAgentApplyConfig()
			}

			s.telemetrySettings.Logger.Debug("Agent is not running, starting new instance")
			// This call to [startAgent] is useful for both the normal config reload
			// and the HUP one. It takes care of not starting the agent if the config
			// is empty and also of starting it when the config changes from empty
			// to non-empty.
			status, err := s.startAgent()
			if err != nil {
				s.telemetrySettings.Logger.Error("starting agent with new config failed", zap.Error(err))
				if !s.reportActiveConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, err.Error()) && s.restoreLastWorkingRemoteConfig() {
					continue
				}
				// The agent process never started, so no exit event will trigger a
				// restart; arm the restart backoff explicitly.
				restartTimer.Reset(5 * time.Second)
			}
			if status == agentNotStarting {
				// not starting agent because of nop config: clear timer, report applied status, report healthy status
				s.telemetrySettings.Logger.Debug("No config present, nothing to apply")
				configApplyTimeoutTimer.Stop()
				s.saveAndReportConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, "")
				if err := s.SetHealth(&protobufs.ComponentHealth{Healthy: true, LastError: ""}); err != nil {
					s.telemetrySettings.Logger.Error("Could not report healthy status to OpAMP server", zap.Error(err))
				}
				// need to clear exit channel to avoid triggering `s.commander.Exited()` case
				// because we stopped the agent and aren't restarting it this case will trigger
				// and report an unhealthy status (collector would be healthy, just choosing to not run)
				if len(s.commander.Exited()) > 0 {
					select {
					case <-s.commander.Exited():
					default:
					}
				}
			}
		case <-s.hasRestartCommand:
			// Failures are logged by handleRestartCommand.
			_ = s.handleRestartCommand()

		case <-s.commander.Exited():
			// an exit seen while the agent is being restarted or reloaded (see hupReloadAgent)
			// is expected and will not attempt to restart
			if s.agentRestarting.Load() {
				s.telemetrySettings.Logger.Debug("Agent restarted")
				continue
			}

			errMsg := fmt.Sprintf(
				"Agent process PID=%d exited unexpectedly, exit code=%d. Will restart in a bit...",
				s.commander.Pid(), s.commander.ExitCode(),
			)
			logFields := []zap.Field{
				zap.Int("pid", s.commander.Pid()),
				zap.Int("exit_code", s.commander.ExitCode()),
			}
			if snippet := s.collectorCrashLogSnippet(); snippet != "" {
				errMsg = fmt.Sprintf("%s\nCollector log tail:\n%s", errMsg, snippet)
				logFields = append(logFields, zap.String("collector_log_tail", snippet))
			}
			s.telemetrySettings.Logger.Debug("Agent process exited unexpectedly. Will restart in a bit...", logFields...)
			if err := s.SetHealth(&protobufs.ComponentHealth{Healthy: false, LastError: errMsg}); err != nil {
				s.telemetrySettings.Logger.Error("Could not report health to OpAMP server", zap.Error(err))
			}

			// If agent crashed while we were waiting for config to be applied (timeout timer is running),
			// report the config as FAILED immediately rather than waiting for the timeout.
			// Stop the timer and drain the channel to prevent it from firing later.
			if !configApplyTimeoutTimer.Stop() {
				// Timer already fired or was stopped, drain the channel
				select {
				case <-configApplyTimeoutTimer.C:
					// Timer had already fired but we handled the crash first
				default:
					// Timer was already stopped
				}
			} else {
				// Timer was running, which means we were waiting for config to be applied.
				// Report FAILED status immediately.
				s.telemetrySettings.Logger.Info("Agent crashed during config application, reporting FAILED status")
				failureMsg := fmt.Sprintf("Agent exited unexpectedly with exit code %d while applying configuration", s.commander.ExitCode())
				// When the restored last working remote config crashes as well, skip
				// restoring it again and retry it on the regular restart backoff.
				if !s.reportActiveConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, s.appendCollectorCrashDetails(failureMsg)) && s.restoreLastWorkingRemoteConfig() {
					continue
				}
			}

			// Wait 5 seconds before starting again.
			if !restartTimer.Stop() {
				select {
				case <-restartTimer.C: // Try to drain the channel
				default:
				}
			}
			restartTimer.Reset(5 * time.Second)

		case <-restartTimer.C:
			s.telemetrySettings.Logger.Debug("Agent starting after start backoff")
			_, err := s.startAgent()
			if err != nil {
				s.telemetrySettings.Logger.Error("restarting agent failed", zap.Error(err))
				s.reportActiveConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, err.Error())
			}

		case <-configApplyTimeoutTimer.C:
			lastHealth := s.lastHealthFromClient.Load()
			if lastHealth == nil || !lastHealth.Healthy {
				if !s.reportActiveConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, "Config apply timeout exceeded") {
					s.restoreLastWorkingRemoteConfig()
				}
				continue
			}
			s.reportActiveConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, "")

		case <-s.doneChan:
			err := s.commander.Stop(s.runCtx)
			if err != nil {
				s.telemetrySettings.Logger.Error("Could not stop agent process", zap.Error(err))
			}
			// The collector is gone; clear the expected PID so the Unix domain
			// socket peer check cannot match a recycled PID.
			s.agentPID.Store(0)
			return
		}
	}
}

// markAgentReady marks the agent as ready and sends a signal to
// [agentReadyChan].
func (s *Supervisor) markAgentReady() {
	s.agentReady.Store(true)
	select {
	case s.agentReadyChan <- struct{}{}:
	default:
	}
}

// resetAgentReady resets the agent as not ready and drains [agentReadyChan].
func (s *Supervisor) resetAgentReady() {
	s.agentReady.Store(false)
	select {
	case <-s.agentReadyChan:
	default:
	}
}

// waitForAgentReady waits for the agent to be ready. The agent is considered to
// be ready when its first health report is received by the Supervisor's opamp
// server.
// WARNING: this is not thread-safe! If there are two goroutines waiting for
// the agent to be ready, only one of them will be able to proceed.
func (s *Supervisor) waitForAgentReady() error {
	if s.agentReady.Load() {
		return nil
	}

	bootstrapTimer := time.NewTimer(s.config.Agent.BootstrapTimeout)
	defer bootstrapTimer.Stop()

	select {
	case <-s.agentReadyChan:
		return nil
	case <-bootstrapTimer.C:
		return fmt.Errorf("agent has not started after %s", s.config.Agent.BootstrapTimeout)
	}
}

// hupReloadAgent sends a HUP signal to the agent process  with the intent of
// triggering a configuration reload. There are 3 possible outcomes of this:
// 1. The agent is the "official" Otel Collector, which properly traps the HUP
// signal and reloads the config.
// 2. The agent is a custom process, which does not trap the HUP signal: in
// this case the default behavior of a process that receives a HUP signal is to
// exit. This ends up being the same behavior as the standard stop -> restart
// configuration reload method.
// 3. The agent traps the HUP signal, but does nothing. On the next health
// report the agent will be consiered healthy and ready, even though it might
// be running on old configuration.
func (s *Supervisor) hupReloadAgent() error {
	s.agentRestarting.Store(true)
	defer s.agentRestarting.Store(false)
	defer s.resetAgentReady()

	// If we have an empty config, the agent should be stopped.
	if s.cfgState.Load().(*configState).configMapIsEmpty {
		s.stopAgentApplyConfig()
		return nil
	}

	if err := s.writeAgentConfig(); err != nil {
		return fmt.Errorf("failed to write agent new config: %w", err)
	}

	// If the agent is not running, we can't send a HUP signal to it, so we
	// return and let it be started by the caller.
	if !s.commander.IsRunning() {
		return nil
	}

	if err := s.waitForAgentReady(); err != nil {
		return err
	}

	s.telemetrySettings.Logger.Debug("agent is running, reloading config")
	if err := s.reloadAgentConfig(); err != nil {
		return err
	}

	return nil
}

func (s *Supervisor) reloadAgentConfig() error {
	s.telemetrySettings.Logger.Debug("Reloading the agent config")
	err := s.commander.ReloadConfigFile()
	if err != nil {
		return err
	}
	return nil
}

func (s *Supervisor) writeAgentConfig() error {
	cfgState := s.cfgState.Load().(*configState)
	if err := os.WriteFile(s.agentConfigFilePath(), []byte(cfgState.mergedConfig), 0o600); err != nil {
		return err
	}
	return nil
}

func (s *Supervisor) hasAgentConfigState() bool {
	cfgState, ok := s.cfgState.Load().(*configState)
	if !ok {
		return false
	}
	return cfgState != nil && cfgState.mergedConfig != ""
}

// validateConfig validates a configuration string without storing it in cfgState.
// This prevents race conditions where other goroutines might read invalid config during validation.
// Returns an error if validation fails.
func (s *Supervisor) validateConfig(configContent string) error {
	if s.commander == nil {
		s.telemetrySettings.Logger.Debug("Skipping config validation: commander not initialized")
		return nil
	}

	// Write config to a temporary file for validation
	tempFile, err := os.CreateTemp(s.config.Storage.Directory, "validate-config-*.yaml")
	if err != nil {
		return fmt.Errorf("failed to create temp config file for validation: %w", err)
	}
	defer os.Remove(tempFile.Name())

	if _, err := tempFile.WriteString(configContent); err != nil {
		tempFile.Close()
		return fmt.Errorf("failed to write temp config file for validation: %w", err)
	}

	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("failed to close temp config file: %w", err)
	}

	parentCtx := s.runCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
	defer cancel()

	if err := s.commander.ValidateConfig(ctx, tempFile.Name(), s.getFeatureGateFlag()...); err != nil {
		return fmt.Errorf("configuration validation failed: %w", err)
	}

	s.telemetrySettings.Logger.Debug("Configuration validation succeeded")
	return nil
}

func (s *Supervisor) stopAgentApplyConfig() {
	s.telemetrySettings.Logger.Debug("Stopping the agent to apply new config")
	err := s.commander.Stop(s.runCtx)
	if err != nil {
		s.telemetrySettings.Logger.Error("Could not stop agent process", zap.Error(err))
	}
	// The collector is stopped; clear the expected PID so the Unix domain socket
	// peer check cannot match a recycled PID.
	s.agentPID.Store(0)

	if err := s.writeAgentConfig(); err != nil {
		s.telemetrySettings.Logger.Error("Failed to write agent config", zap.Error(err))
	}
}

func (s *Supervisor) Shutdown() {
	defer s.runCtxCancel()

	s.telemetrySettings.Logger.Debug("Supervisor shutting down...")

	close(s.doneChan)

	// Shutdown in order from producer to consumer (agent -> customMessageForwarder -> local OpAMP server -> client to remote OpAMP server).
	s.agentWG.Wait()
	s.customMessageWG.Wait()

	if s.opampServer != nil {
		s.telemetrySettings.Logger.Debug("Stopping OpAMP server...")
		ctx, cancel := context.WithTimeout(s.runCtx, 5*time.Second)
		defer cancel()

		err := s.opampServer.Stop(ctx)
		if err != nil {
			s.telemetrySettings.Logger.Error("Could not stop the OpAMP Server")
		} else {
			s.telemetrySettings.Logger.Debug("OpAMP server stopped.")
		}
	}

	// Close the Unix domain socket listener (if any) after the server has stopped
	// using it. Closing the listener unlinks the socket file from the filesystem.
	// opampServer.Stop above may already have closed it (http.Server.Shutdown
	// closes the listeners it serves on), so tolerate net.ErrClosed.
	if s.opampServerListener != nil {
		if err := s.opampServerListener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			s.telemetrySettings.Logger.Error("Could not close the OpAMP server unix socket listener", zap.Error(err))
		}
		s.opampServerListener = nil
	}

	if s.healthCheckServer != nil {
		s.telemetrySettings.Logger.Debug("Stopping health check server...")
		ctx, cancel := context.WithTimeout(s.runCtx, 5*time.Second)
		defer cancel()

		err := s.healthCheckServer.Shutdown(ctx)

		if err != nil {
			s.telemetrySettings.Logger.Error("Could not stop the health check server", zap.Error(err))
		} else {
			s.healthCheckServerWG.Wait()
			s.telemetrySettings.Logger.Debug("Health check server stopped.")
		}
	}

	if s.opampClient != nil {
		err := s.SetHealth(
			&protobufs.ComponentHealth{
				Healthy: false, LastError: "Supervisor is shutdown",
			},
		)
		if err != nil {
			s.telemetrySettings.Logger.Error("Could not report health to OpAMP server", zap.Error(err))
		}

		err = s.stopOpAMPClient()
		if err != nil {
			s.telemetrySettings.Logger.Error("Could not stop the OpAMP client", zap.Error(err))
		}
	}

	// Stop extensions after the OpAMP client (which may use their HeaderFunc)
	// and before self-telemetry shuts down (extensions may log on shutdown).
	if s.extensions != nil {
		ctx, cancel := context.WithTimeout(s.runCtx, 5*time.Second)
		if err := s.extensions.Shutdown(ctx); err != nil {
			s.telemetrySettings.Logger.Error("Failed to shutdown extensions", zap.Error(err))
		}
		cancel()
	}

	if err := s.shutdownTelemetry(); err != nil {
		s.telemetrySettings.Logger.Error("Could not shut down self telemetry", zap.Error(err))
	}
}

func (s *Supervisor) shutdownTelemetry() error {
	ctx, cancel := context.WithTimeout(s.runCtx, 5*time.Second)
	defer cancel()
	// The metric.MeterProvider and trace.TracerProvider interfaces do not have a Shutdown method.
	// To shutdown the providers we try to cast to this interface, which matches the type signature used in the SDK.
	type shutdownable interface {
		Shutdown(context.Context) error
	}

	var err error

	if prov, ok := s.telemetrySettings.MeterProvider.(shutdownable); ok {
		if shutdownErr := prov.Shutdown(ctx); shutdownErr != nil {
			err = multierr.Append(err, fmt.Errorf("failed to shutdown meter provider: %w", shutdownErr))
		}
	}

	if prov, ok := s.telemetrySettings.TracerProvider.(shutdownable); ok {
		if shutdownErr := prov.Shutdown(ctx); shutdownErr != nil {
			err = multierr.Append(err, fmt.Errorf("failed to shutdown tracer provider: %w", shutdownErr))
		}
	}

	if prov, ok := s.telemetrySettings.loggerProvider.(shutdownable); ok {
		if shutdownErr := prov.Shutdown(ctx); shutdownErr != nil {
			err = multierr.Append(err, fmt.Errorf("failed to shutdown logger provider: %w", shutdownErr))
		}
	}

	return err
}

func (s *Supervisor) saveLastReceivedConfig(config *protobufs.AgentRemoteConfig) error {
	cfg, err := proto.Marshal(config)
	if err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(s.config.Storage.Directory, lastRecvRemoteConfigFile), cfg, 0o600)
}

func (s *Supervisor) saveLastWorkingRemoteConfig(config *protobufs.AgentRemoteConfig) error {
	if config == nil {
		return nil
	}

	clonedConfig := proto.Clone(config).(*protobufs.AgentRemoteConfig)
	cfg, err := proto.Marshal(clonedConfig)
	if err != nil {
		return err
	}

	s.lastWorkingRemoteConfig.Store(clonedConfig)
	return os.WriteFile(filepath.Join(s.config.Storage.Directory, lastWorkingRemoteConfigFile), cfg, 0o600)
}

func (s *Supervisor) saveLastReceivedOwnTelemetrySettings(set *protobufs.ConnectionSettingsOffers, filePath string) error {
	cfg, err := proto.Marshal(set)
	if err != nil {
		return err
	}

	return os.WriteFile(filepath.Join(s.config.Storage.Directory, filePath), cfg, 0o600)
}

// saveAndReportConfigStatus saves the config status to the persistent state and reports it to the server.
func (s *Supervisor) saveAndReportConfigStatus(status protobufs.RemoteConfigStatuses, errorMessage string) {
	if !s.config.Capabilities.AcceptsRemoteConfig {
		s.telemetrySettings.Logger.Debug("supervisor is not configured to report remote config status")
		return
	}
	remoteConfig := s.remoteConfig.Load()
	// Preserve the failed remote config status when running the local config.
	if s.config.Agent.AutomaticConfigRollback && remoteConfig == nil &&
		s.persistentState.GetLastRemoteConfigStatus().GetStatus() == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED {
		return
	}
	rcs := &protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: remoteConfig.GetConfigHash(),
		Status:               status,
		ErrorMessage:         errorMessage,
	}

	// save status to persistent state
	if err := s.persistentState.SetLastRemoteConfigStatus(rcs); err != nil {
		s.telemetrySettings.Logger.Error("Could not save last remote config status", zap.Error(err))
	}
	if s.config.Agent.AutomaticConfigRollback && status == protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED {
		if err := s.saveLastWorkingRemoteConfig(remoteConfig); err != nil {
			s.telemetrySettings.Logger.Error("Could not save last working remote config", zap.Error(err))
		}
	}
	if err := s.opampClient.SetRemoteConfigStatus(rcs); err != nil {
		s.telemetrySettings.Logger.Error("Could not report OpAMP remote config status", zap.Error(err))
	}
}

// reportActiveConfigStatus reports the given status for the currently active
// config. When the active config is the restored last working remote config,
// the status is reported without overwriting the persisted status of the
// config that triggered the rollback, and true is returned.
func (s *Supervisor) reportActiveConfigStatus(status protobufs.RemoteConfigStatuses, errorMessage string) bool {
	if !s.config.Capabilities.AcceptsRemoteConfig {
		s.telemetrySettings.Logger.Debug("supervisor is not configured to report remote config status")
		return false
	}
	if s.shouldReportLastWorkingRemoteConfigStatus() {
		s.reportLastWorkingRemoteConfigStatus(status, errorMessage)
		return true
	}
	s.saveAndReportConfigStatus(status, errorMessage)
	return false
}

// reportLastWorkingRemoteConfigStatus reports the last working remote config status to the server.
func (s *Supervisor) reportLastWorkingRemoteConfigStatus(status protobufs.RemoteConfigStatuses, errorMessage string) {
	remoteConfig := s.lastWorkingRemoteConfig.Load()
	rcs := &protobufs.RemoteConfigStatus{
		LastRemoteConfigHash: remoteConfig.GetConfigHash(),
		Status:               status,
		ErrorMessage:         errorMessage,
	}
	if err := s.opampClient.SetRemoteConfigStatus(rcs); err != nil {
		s.telemetrySettings.Logger.Error("Could not report OpAMP remote config status", zap.Error(err))
	}
}

// SetHealth publishes the agent's health to the OpAMP server and records it as
// the health a replacement client is given. All health publication goes through
// it, whether the health came from the agent or from process supervision, so
// that replacing the client preserves what the server was last told.
func (s *Supervisor) SetHealth(componentHealth *protobufs.ComponentHealth) error {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()

	return s.setHealthLocked(componentHealth)
}

// publishLastReportedHealth publishes the health last reported to the OpAMP
// server, so that a newly created client reports it instead of resetting it. It
// publishes unhealthy when no health has been reported yet.
func (s *Supervisor) publishLastReportedHealth() error {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()

	componentHealth := s.lastReportedHealth
	if componentHealth == nil {
		componentHealth = &protobufs.ComponentHealth{Healthy: false}
	}
	return s.setHealthLocked(componentHealth)
}

// setHealthLocked publishes health to the OpAMP server and records it. s.healthMu
// must be held: the read and the publication in publishLastReportedHealth have to
// exclude a concurrent update, otherwise health reported while the client is being
// replaced would be overwritten by the older value being republished.
func (s *Supervisor) setHealthLocked(componentHealth *protobufs.ComponentHealth) error {
	s.telemetrySettings.Logger.Debug(
		"Setting health",
		zap.Bool("healthy", componentHealth.Healthy),
		zap.String("lastError", componentHealth.LastError),
	)
	s.metrics.SetCollectorHealthStatus(s.runCtx, componentHealth.Healthy)

	err := s.opampClient.SetHealth(componentHealth)
	if err != nil {
		return fmt.Errorf("failed to set health to OpAMP server: %w", err)
	}
	// Cloned because the caller retains ownership of the message it passed.
	s.lastReportedHealth = proto.Clone(componentHealth).(*protobufs.ComponentHealth)
	return nil
}

func (s *Supervisor) onMessage(ctx context.Context, msg *types.MessageData) {
	ctx, span := s.getTracer().Start(ctx, "onMessage")
	defer span.End()
	configChanged := false

	if msg.AgentIdentification != nil {
		configChanged = s.processAgentIdentificationMessage(msg.AgentIdentification) || configChanged
	}

	if msg.RemoteConfig != nil {
		configChanged = s.processRemoteConfigMessage(ctx, msg.RemoteConfig) || configChanged
	}

	if msg.OwnMetricsConnSettings != nil || msg.OwnTracesConnSettings != nil || msg.OwnLogsConnSettings != nil {
		configChanged = s.processOwnTelemetryConnSettingsMessage(ctx, &protobufs.ConnectionSettingsOffers{
			OwnMetrics: msg.OwnMetricsConnSettings,
			OwnTraces:  msg.OwnTracesConnSettings,
			OwnLogs:    msg.OwnLogsConnSettings,
		}) || configChanged
	}

	// Update the agent config if any messages have touched the config
	if configChanged {
		span.AddEvent("Config changed")
		err := s.opampClient.UpdateEffectiveConfig(ctx)
		if err != nil {
			s.telemetrySettings.Logger.Error("The OpAMP client failed to update the effective config", zap.Error(err))
		}

		s.telemetrySettings.Logger.Debug("Config is changed. Signal to restart the agent")
		// Signal that there is a new config.
		select {
		case s.hasNewConfig <- struct{}{}:
		default:
		}
	}

	messageToAgent := &protobufs.ServerToAgent{
		InstanceUid: s.persistentState.InstanceID[:],
	}
	haveMessageForAgent := false
	// Proxy server capabilities to opamp extension
	if msg.CustomCapabilities != nil {
		messageToAgent.CustomCapabilities = msg.CustomCapabilities
		haveMessageForAgent = true
	}

	// Proxy server messages to opamp extension
	if msg.CustomMessage != nil {
		messageToAgent.CustomMessage = msg.CustomMessage
		haveMessageForAgent = true
	}

	// Send any messages that need proxying to the agent.
	if haveMessageForAgent {
		conn, ok := s.agentConn.Load().(serverTypes.Connection)
		if ok {
			err := conn.Send(ctx, messageToAgent)
			if err != nil {
				s.telemetrySettings.Logger.Error("Error forwarding message to agent from server", zap.Error(err))
			}
		}
	}

	span.SetStatus(codes.Ok, "")
}

// processRemoteConfigMessage processes an AgentRemoteConfig message, returning true if the agent config has changed.
func (s *Supervisor) processRemoteConfigMessage(ctx context.Context, msg *protobufs.AgentRemoteConfig) bool {
	_, span := s.getTracer().Start(ctx, "processRemoteConfigMessage")
	defer span.End()
	if !s.config.Capabilities.AcceptsRemoteConfig {
		s.telemetrySettings.Logger.Warn("Got remote config message, but the agent does not accept remote config. Ignoring remote config.")
		return false
	}

	s.usingLastWorkingRemoteConfig.Store(false)

	if err := s.saveLastReceivedConfig(msg); err != nil {
		span.SetStatus(codes.Error, fmt.Sprintf("Could not save last received remote config: %s", err.Error()))
		s.telemetrySettings.Logger.Error("Could not save last received remote config", zap.Error(err))
	}

	// Clone the message to avoid race conditions when the protobuf is being unmarshaled
	// while another goroutine reads from it
	clonedMsg := proto.Clone(msg).(*protobufs.AgentRemoteConfig)
	s.remoteConfig.Store(clonedMsg)
	s.telemetrySettings.Logger.Debug("Received remote config from server", zap.String("hash", fmt.Sprintf("%x", msg.ConfigHash)))

	var err error
	configChanged, err := s.composeMergedConfig(s.remoteConfig.Load())
	if err != nil {
		span.SetStatus(codes.Error, fmt.Sprintf("Error composing merged config. Reporting failed remote config status: %s", err.Error()))
		s.telemetrySettings.Logger.Error("Error composing merged config. Reporting failed remote config status.", zap.Error(err))
		s.saveAndReportConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_FAILED, err.Error())
		return false
	}
	if configChanged {
		// only report applying if the config has changed and will run agent with new config
		s.saveAndReportConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLYING, "")
	} else {
		// if the config has not changed report applied status, we should still report a status to the server in this case
		s.saveAndReportConfigStatus(protobufs.RemoteConfigStatuses_RemoteConfigStatuses_APPLIED, "")
	}

	span.SetStatus(codes.Ok, "")
	return configChanged
}

// processOwnTelemetryConnSettingsMessage processes a TelemetryConnectionSettings message, returning true if the agent config has changed.
func (s *Supervisor) processOwnTelemetryConnSettingsMessage(ctx context.Context, msg *protobufs.ConnectionSettingsOffers) bool {
	// Settings that cannot be applied are not saved, so that they are not
	// loaded again on the next start.
	if _, err := ownTelemetryConfig(msg); err != nil {
		s.telemetrySettings.Logger.Error("Could not setup own telemetry", zap.Error(err))
		return false
	}
	if err := s.saveLastReceivedOwnTelemetrySettings(msg, lastRecvOwnTelemetryConfigFile); err != nil {
		s.telemetrySettings.Logger.Error("Could not save last received own telemetry settings", zap.Error(err))
	}
	return s.setupOwnTelemetry(ctx, msg)
}

// processAgentIdentificationMessage processes an AgentIdentification message, returning true if the agent config has changed.
func (s *Supervisor) processAgentIdentificationMessage(msg *protobufs.AgentIdentification) bool {
	newInstanceID, err := uuid.FromBytes(msg.NewInstanceUid)
	if err != nil {
		s.telemetrySettings.Logger.Error("Failed to parse instance UUID", zap.Error(err))
		return false
	}

	s.telemetrySettings.Logger.Debug("Agent identity is changing",
		zap.String("old_id", s.persistentState.InstanceID.String()),
		zap.String("new_id", newInstanceID.String()))

	err = s.persistentState.SetInstanceID(newInstanceID)
	if err != nil {
		s.telemetrySettings.Logger.Error("Failed to persist new instance ID, instance ID will revert on restart.", zap.String("new_id", newInstanceID.String()), zap.Error(err))
	}

	err = s.opampClient.SetAgentDescription(s.agentDescription.Load().(*protobufs.AgentDescription))
	if err != nil {
		s.telemetrySettings.Logger.Error("Failed to send agent description to OpAMP server")
	}

	// Need to recalculate the Agent config so that the new agent identification is included in it.
	configChanged, err := s.composeMergedConfig(s.remoteConfig.Load())
	if err != nil {
		s.telemetrySettings.Logger.Error("Error composing merged config with new instance ID", zap.Error(err))
		return false
	}

	return configChanged
}

func (s *Supervisor) persistentStateFilePath() string {
	return filepath.Join(s.config.Storage.Directory, persistentStateFileName)
}

func (s *Supervisor) agentConfigFilePath() string {
	return filepath.Join(s.config.Storage.Directory, agentConfigFileName)
}

func (s *Supervisor) getSupervisorOpAMPServerPort() (int, error) {
	if s.config.Agent.OpAMPServerPort != 0 {
		return s.config.Agent.OpAMPServerPort, nil
	}
	return s.findRandomPort()
}

// usingLocalSocket reports whether the local OpAMP server should be served over
// a local IPC socket (Unix domain socket or Windows named pipe) instead of a
// loopback TCP port.
func (s *Supervisor) usingLocalSocket() bool {
	return s.config.Agent.OpAMPServerSocket != nil
}

// createOpAMPServerListener opens the local IPC socket listener for the local
// OpAMP server. For a Unix domain socket it removes any stale socket left by a
// previous run and sets the socket file to the configured permission mode
// (default 0600, owner-only); the returned listener unlinks the socket file
// when closed. For a Windows named pipe none of that filesystem housekeeping
// applies: the pipe namespace is ephemeral and access is limited by the
// process-default DACL, with the peer-PID check authenticating each connection.
func (s *Supervisor) createOpAMPServerListener() (net.Listener, error) {
	if s.config.Agent.OpAMPServerSocket.Transport == confignet.TransportTypeNpipe {
		return s.config.Agent.OpAMPServerSocket.Listen(context.Background())
	}

	socketPath := s.config.Agent.OpAMPServerSocket.Endpoint

	// Ensure the parent directory exists and is private to the owning user, so
	// the socket is created in a location only this user can reach (defense in
	// depth alongside the peer-credential check). This also turns an otherwise
	// cryptic "no such file or directory" from net.Listen into a clear error.
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return nil, fmt.Errorf("create parent directory for opamp socket %q: %w", socketPath, err)
	}

	// net.Listen fails if the path already exists, so remove a stale socket left
	// by a previous run. This is the most common Unix domain socket footgun.
	if err := removeStaleUnixSocket(socketPath); err != nil {
		return nil, fmt.Errorf("remove stale opamp socket %q: %w", socketPath, err)
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen on opamp unix socket %q: %w", socketPath, err)
	}

	// Set the socket to the configured mode (default 0600, owner-only) so the
	// filesystem limits who can connect, as defense in depth alongside the
	// peer-credential check performed on each connection.
	if err := os.Chmod(socketPath, s.config.Agent.UnixSocketFileMode()); err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("chmod opamp unix socket %q: %w", socketPath, err)
	}

	return ln, nil
}

// removeStaleUnixSocket removes path if it exists and is a socket. It refuses to
// remove a symlink or a non-socket file so a misconfigured (or maliciously
// pre-created) path cannot delete or be redirected to arbitrary data. os.Lstat
// is used so a symlink is detected rather than followed.
func removeStaleUnixSocket(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing to remove %q: is a symlink", path)
	}
	if info.Mode().Type()&os.ModeSocket == 0 {
		return fmt.Errorf("refusing to remove %q: not a socket", path)
	}
	return os.Remove(path)
}

func (s *Supervisor) getFeatureGateFlag() []string {
	flags := []string{}
	for k := range s.featureGates {
		flags = append(flags, k)
	}

	if len(flags) == 0 {
		return []string{}
	}

	return []string{"--feature-gates", strings.Join(flags, ",")}
}

func (s *Supervisor) isFeatureGateSupported(gate string) bool {
	_, ok := s.featureGates[gate]
	return ok
}

func (*Supervisor) findRandomPort() (int, error) {
	l, err := net.Listen("tcp", "localhost:0")
	if err != nil {
		return 0, err
	}

	port := l.Addr().(*net.TCPAddr).Port

	err = l.Close()
	if err != nil {
		return 0, err
	}

	return port, nil
}

func (s *Supervisor) getTracer() trace.Tracer {
	tracer := s.telemetrySettings.TracerProvider.Tracer("github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor")
	return tracer
}

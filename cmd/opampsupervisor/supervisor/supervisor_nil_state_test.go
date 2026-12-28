// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package supervisor

import (
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/cmd/opampsupervisor/supervisor/config"
)

func TestSupervisor_startAgentWithoutConfigState(t *testing.T) {
	s := &Supervisor{}

	status, err := s.startAgent()

	require.ErrorIs(t, err, errConfigStateNotSet)
	assert.Empty(t, status)
}

func TestSupervisor_hupReloadAgentWithoutConfigState(t *testing.T) {
	s := &Supervisor{}

	err := s.hupReloadAgent()

	require.ErrorIs(t, err, errConfigStateNotSet)
}

func TestSupervisor_writeAgentConfigWithoutConfigState(t *testing.T) {
	s := &Supervisor{
		config: config.Supervisor{
			Storage: config.Storage{Directory: t.TempDir()},
		},
	}

	err := s.writeAgentConfig()

	require.ErrorIs(t, err, errConfigStateNotSet)
	_, statErr := os.Stat(s.agentConfigFilePath())
	require.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestSupervisor_hasAgentConfigStateWithoutConfigState(t *testing.T) {
	s := &Supervisor{}

	assert.False(t, s.hasAgentConfigState())
}

func TestSupervisor_composeExtraTelemetryConfigWithoutAgentDescription(t *testing.T) {
	extraTelemetrySettings := newNopTelemetrySettings()
	extraTelemetrySettings.Resource.Attributes().PutStr("service.instance.id", "supervisor-instance")
	s := &Supervisor{
		telemetrySettings: extraTelemetrySettings,
		config: config.Supervisor{
			Agent: config.Agent{
				Description: config.AgentDescription{
					IncludeSupervisorInstanceID: true,
				},
			},
		},
	}
	require.NoError(t, s.createTemplates())

	conf, err := config.NewConfFromYAML(s.composeExtraTelemetryConfig())
	require.NoError(t, err)

	attrs, ok := conf.Get("service::telemetry::resource::attributes").([]any)
	require.True(t, ok)
	assert.Equal(t, []any{
		map[string]any{
			"name":  "supervisor.service.instance.id",
			"value": "supervisor-instance",
		},
	}, attrs)
}

func TestSupervisor_startOpAMPClientWithoutAgentDescription(t *testing.T) {
	s := &Supervisor{
		runCtx:                   t.Context(),
		telemetrySettings:        newNopTelemetrySettings(),
		availableComponents:      &atomic.Value{},
		persistentState:          &persistentState{InstanceID: uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")},
		heartbeatIntervalSeconds: 30,
		config: config.Supervisor{
			Server: config.OpAMPServer{Endpoint: "http://localhost:0"},
		},
	}

	err := s.startOpAMPClient()

	require.Error(t, err)
}

func TestSupervisor_processAgentIdentificationWithoutAgentDescription(t *testing.T) {
	initialID := uuid.MustParse("018fee23-4a51-7303-a441-73faed7d9deb")
	newID := uuid.MustParse("018fef3f-14a8-73ef-b63e-3b96b146ea38")
	expectedErr := errors.New("agent description is missing")

	logCore, observedLogs := observer.New(zapcore.DebugLevel)
	observedTelemetrySettings := newNopTelemetrySettings()
	observedTelemetrySettings.Logger = zap.New(logCore)
	opampClient := &mockOpAMPClient{
		setAgentDescriptionFunc: func(descr *protobufs.AgentDescription) error {
			assert.Nil(t, descr)
			return expectedErr
		},
	}
	s := &Supervisor{
		telemetrySettings:              observedTelemetrySettings,
		pidProvider:                    defaultPIDProvider{},
		persistentState:                &persistentState{InstanceID: initialID},
		opampClient:                    opampClient,
		agentConfigOwnTelemetrySection: &atomic.Value{},
		hasNewConfig:                   make(chan struct{}, 1),
	}
	require.NoError(t, s.createTemplates())

	changed := s.processAgentIdentificationMessage(&protobufs.AgentIdentification{
		NewInstanceUid: newID[:],
	})

	assert.Equal(t, newID, s.persistentState.InstanceID)
	assert.Nil(t, opampClient.agentDesc)
	assert.True(t, changed)
	entries := observedLogs.FilterMessage("Failed to send agent description to OpAMP server").All()
	require.Len(t, entries, 1)
	assert.Equal(t, expectedErr.Error(), entries[0].ContextMap()["error"])
}

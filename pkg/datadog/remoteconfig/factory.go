// Copyright The OpenTelemetry Authors
// Copyright 2026-present Datadog, Inc.
// SPDX-License-Identifier: Apache-2.0

package remoteconfig // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/remoteconfig"

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/DataDog/datadog-agent/pkg/config/model"
	rcservice "github.com/DataDog/datadog-agent/pkg/config/remote/service"
	pbgo "github.com/DataDog/datadog-agent/pkg/proto/pbgo/core"
	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/extension"
)

type remoteConfigService interface {
	Start()
	Stop() error
	ClientGetConfigs(context.Context, *pbgo.ClientGetConfigsRequest) (*pbgo.ClientGetConfigsResponse, error)
}

// New hosts the Agent RC engine without a core Agent or IPC connection.
func New(set extension.Settings, c *Config, cfg model.Reader, hostname string) (*Server, error) {
	if err := ValidateConfig(c); err != nil {
		return nil, err
	}
	if cfg == nil {
		return nil, errors.New("Collector configuration is required")
	}
	if strings.TrimSpace(hostname) == "" {
		return nil, errors.New("resolved Collector hostname is required")
	}
	reporter, err := newServiceReporter(set)
	if err != nil {
		return nil, err
	}
	e := &Server{config: c, settings: set}
	e.newService = func(context.Context, component.Host) (remoteConfigService, error) {
		id := sha256.Sum256([]byte(set.ID.String()))
		cache := filepath.Join(c.CacheDirectory, hex.EncodeToString(id[:]))
		if err := os.MkdirAll(cache, 0o700); err != nil {
			return nil, err
		}
		options := []rcservice.Option{
			rcservice.WithAPIKey(string(c.API.Key)),
			rcservice.WithDatabasePath(cache),
			rcservice.WithConfigRootOverride(c.API.Site, ""),
			rcservice.WithDirectorRootOverride(c.API.Site, ""),
		}
		if c.RefreshInterval != 0 {
			options = append(options, rcservice.WithRefreshInterval(c.RefreshInterval, "datadog.remote_config.refresh_interval"))
		}
		endpoint := "https://config." + c.API.Site
		return rcservice.NewService(
			staticConfig{cfg}, "OpenTelemetry Collector Remote Config", endpoint,
			hostname, func() []string { return nil }, reporter, c.AgentVersion,
			options...,
		)
	}
	return e, nil
}

// Extension credentials are reloaded through Collector component restart, not
// through unrelated core-Agent configuration updates.
type staticConfig struct{ model.Reader }

func (staticConfig) OnUpdate(model.NotificationReceiver) {}

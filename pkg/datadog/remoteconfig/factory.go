// Copyright The OpenTelemetry Authors
// Copyright 2026-present Datadog, Inc.
// SPDX-License-Identifier: Apache-2.0

package remoteconfig // import "github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog/remoteconfig"

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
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
		if err := clearStaleCache(cache, cacheVersion(set.BuildInfo.Version)); err != nil {
			return nil, fmt.Errorf("remote_config.cache_directory %q: %w", c.CacheDirectory, err)
		}
		options := []rcservice.Option{
			rcservice.WithAPIKey(string(c.API.Key)),
			rcservice.WithDatabasePath(cache),
			rcservice.WithDatabaseFileName(cacheFileName),
			rcservice.WithConfigRootOverride(c.API.Site, ""),
			rcservice.WithDirectorRootOverride(c.API.Site, ""),
		}
		if c.RefreshInterval != 0 {
			options = append(options, rcservice.WithRefreshInterval(c.RefreshInterval, "datadog.remote_config.refresh_interval"))
		}
		endpoint := "https://config." + c.API.Site
		service, err := rcservice.NewService(
			staticConfig{cfg}, "OpenTelemetry Collector Remote Config", endpoint,
			hostname, func() []string { return nil }, reporter, c.AgentVersion,
			options...,
		)
		// The engine reports a held cache lock with an untyped error that names
		// the Agent's run_path setting.
		if err != nil && strings.Contains(err.Error(), "rc db is locked") {
			return nil, fmt.Errorf("remote_config.cache_directory %q is in use by another Collector instance; give each instance its own directory: %w", c.CacheDirectory, err)
		}
		return service, err
	}
	return e, nil
}

const (
	cacheFileName        = "remote-config.db"
	cacheVersionFileName = "collector-version"
	rcEngineModule       = "github.com/DataDog/datadog-agent/pkg/config/remote"
)

// cacheVersion identifies the build that writes the cache. The engine clears
// its database only when the Agent version it reports changes, and the
// Collector always reports agentCompatibilityVersion.
func cacheVersion(collectorVersion string) string {
	engine := "unknown"
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, dep := range info.Deps {
			if dep.Path == rcEngineModule {
				engine = dep.Version
				if dep.Replace != nil {
					engine = dep.Replace.Path + "@" + dep.Replace.Version
				}
			}
		}
	}
	return "collector=" + collectorVersion + " engine=" + engine
}

// clearStaleCache removes a database written by a different build, so an
// upgraded Collector starts from an empty cache as an upgraded Agent does.
func clearStaleCache(dir, version string) error {
	marker := filepath.Join(dir, cacheVersionFileName)
	previous, err := os.ReadFile(marker)
	switch {
	case err == nil && string(previous) == version:
		return nil
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := os.Remove(filepath.Join(dir, cacheFileName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.WriteFile(marker, []byte(version), 0o600)
}

// Extension credentials are reloaded through Collector component restart, not
// through unrelated core-Agent configuration updates.
type staticConfig struct{ model.Reader }

func (staticConfig) OnUpdate(model.NotificationReceiver) {}

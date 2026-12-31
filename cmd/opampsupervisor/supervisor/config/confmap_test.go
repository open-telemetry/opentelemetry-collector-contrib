// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/confmap"
)

func TestRetrieveURIForProvider(t *testing.T) {
	tests := []struct {
		name         string
		uri          string
		wantURI      string
		wantProvider string
	}{
		{
			name:         "absolute path with colon is file",
			uri:          "/etc/otel/configs:prod.yaml",
			wantURI:      "file:/etc/otel/configs:prod.yaml",
			wantProvider: "file",
		},
		{
			name:         "relative path with colon is file",
			uri:          "./config:prod.yaml",
			wantURI:      "file:./config:prod.yaml",
			wantProvider: "file",
		},
		{
			name:         "absolute path is file",
			uri:          "/etc/otel/configs.prod.yaml",
			wantURI:      "file:/etc/otel/configs.prod.yaml",
			wantProvider: "file",
		},
		{
			name:         "relative path is file",
			uri:          "./config.prod.yaml",
			wantURI:      "file:./config.prod.yaml",
			wantProvider: "file",
		},
		{
			name:         "env URI keeps env scheme",
			uri:          "env:OTELCOL_CONFIG",
			wantURI:      "env:OTELCOL_CONFIG",
			wantProvider: "env",
		},
		{
			name:         "unsupported URI keeps original scheme",
			uri:          "objstore:configs/otel.yaml",
			wantURI:      "objstore:configs/otel.yaml",
			wantProvider: "objstore",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotURI, gotProvider := retrieveURIForProvider(tt.uri)
			require.Equal(t, tt.wantURI, gotURI)
			require.Equal(t, tt.wantProvider, gotProvider)
		})
	}
}

func TestRetrieveURIAsConf_EnvURIWithoutLogger_DoesNotPanic(t *testing.T) {
	t.Run("unset environment variable", func(t *testing.T) {
		const envVar = "OTELCOLCONTRIB_OPAMPSUPERVISOR_TEST_UNSET_ENV"
		_ = os.Unsetenv(envVar)

		conf, err := RetrieveURIAsConf("env:"+envVar, nil)
		require.NoError(t, err)
		require.NotNil(t, conf)
		require.Empty(t, conf.ToStringMap())
	})

	t.Run("empty environment variable", func(t *testing.T) {
		const envVar = "OTELCOLCONTRIB_OPAMPSUPERVISOR_TEST_EMPTY_ENV"
		t.Setenv(envVar, "")

		conf, err := RetrieveURIAsConf("env:"+envVar, nil)
		require.NoError(t, err)
		require.NotNil(t, conf)
		require.Empty(t, conf.ToStringMap())
	})
}

func TestRetrieveURIAsConf_FilePathWithColon(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path semantics on Windows differ for ':'")
	}

	configPath := filepath.Join(t.TempDir(), "config:prod.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("extensions:\n  health_check:\n    endpoint: localhost:13133\n"), 0o600))

	conf, err := RetrieveURIAsConf(configPath, nil)
	require.NoError(t, err)
	require.Equal(t, "localhost:13133", conf.Get("extensions::health_check::endpoint"))
}

func TestRetrieveURIAsConf_UnsupportedObjstoreURI(t *testing.T) {
	_, err := RetrieveURIAsConf("objstore:configs/otel.yaml", nil)
	require.ErrorContains(t, err, `unsupported scheme on URI "objstore:configs/otel.yaml"`)
}

func TestRetrieveURIAsConf_UnsupportedS3URI(t *testing.T) {
	_, err := RetrieveURIAsConf("s3://bucket.s3.us-east-1.amazonaws.com/config.yaml", nil)
	require.ErrorContains(t, err, `unsupported scheme on URI "s3://bucket.s3.us-east-1.amazonaws.com/config.yaml"`)
}

func TestRetrieveURIAsConf_FileNotFound(t *testing.T) {
	_, err := RetrieveURIAsConf(filepath.Join(t.TempDir(), "missing.yaml"), nil)
	require.ErrorIs(t, err, ErrConfigFileNotFound)
	require.ErrorIs(t, err, os.ErrNotExist)
}

func TestResolveURIs_PropagatesShutdownError(t *testing.T) {
	shutdownErr := errors.New("resolver shutdown failed")
	useFakeProvider(t, &fakeProvider{
		scheme:      "env",
		shutdownErr: shutdownErr,
	})

	conf, err := ResolveURIs([]string{"env:config"})

	require.ErrorIs(t, err, shutdownErr)
	require.Nil(t, conf)
}

func TestResolveURIs_JoinsResolveAndShutdownErrors(t *testing.T) {
	resolveErr := errors.New("resolve failed")
	shutdownErr := errors.New("resolver shutdown failed")
	useFakeProvider(t, &fakeProvider{
		scheme:      "env",
		retrieveErr: resolveErr,
		shutdownErr: shutdownErr,
	})

	conf, err := ResolveURIs([]string{"env:config"})

	require.ErrorIs(t, err, resolveErr)
	require.ErrorIs(t, err, shutdownErr)
	require.Nil(t, conf)
}

func TestRetrieveURIAsConf_PropagatesShutdownError(t *testing.T) {
	shutdownErr := errors.New("provider shutdown failed")
	useFakeProvider(t, &fakeProvider{
		scheme:      "test",
		shutdownErr: shutdownErr,
	})

	conf, err := RetrieveURIAsConf("test:config", nil)

	require.ErrorIs(t, err, shutdownErr)
	require.Nil(t, conf)
}

func TestRetrieveURIAsConf_JoinsNotFoundAndShutdownErrors(t *testing.T) {
	shutdownErr := errors.New("provider shutdown failed")
	useFakeProvider(t, &fakeProvider{
		scheme:      "test",
		retrieveErr: os.ErrNotExist,
		shutdownErr: shutdownErr,
	})

	conf, err := RetrieveURIAsConf("test:config", nil)

	require.ErrorIs(t, err, ErrConfigFileNotFound)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.ErrorIs(t, err, shutdownErr)
	require.Nil(t, conf)
}

type fakeProvider struct {
	scheme      string
	retrieveErr error
	shutdownErr error
}

func (p *fakeProvider) Retrieve(context.Context, string, confmap.WatcherFunc) (*confmap.Retrieved, error) {
	if p.retrieveErr != nil {
		return nil, p.retrieveErr
	}
	return confmap.NewRetrievedFromYAML([]byte("key: value"))
}

func (p *fakeProvider) Scheme() string {
	return p.scheme
}

func (p *fakeProvider) Shutdown(context.Context) error {
	return p.shutdownErr
}

func useFakeProvider(t *testing.T, provider confmap.Provider) {
	t.Helper()
	originalProviderFactories := providerFactories
	t.Cleanup(func() {
		providerFactories = originalProviderFactories
	})
	providerFactories = func() []confmap.ProviderFactory {
		return []confmap.ProviderFactory{
			confmap.NewProviderFactory(func(confmap.ProviderSettings) confmap.Provider {
				return provider
			}),
		}
	}
}

func TestResolveURIs_ExpandsEnvByDefaultScheme(t *testing.T) {
	const envVar = "OTELCOLCONTRIB_OPAMPSUPERVISOR_TEST_ENDPOINT"
	const envValue = "ws://localhost/v1/opamp"

	t.Setenv(envVar, envValue)

	tempDir := t.TempDir()
	// Do a chdir into a temp dir on Windows so [filepath.Rel], used under the
	// hood by confmap, does not cross volumes when the repository and temporary
	// directory use different drives. In the Windows CI, for some reason, the
	// repository is being cloned on the `D:` drive, but `t.TempDir()` is on `C:`.
	if runtime.GOOS == "windows" {
		t.Chdir(tempDir)
	}

	configPath := filepath.Join(tempDir, "supervisor.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("server:\n  endpoint: ${"+envVar+"}\n"), 0o600))
	workingDir, err := os.Getwd()
	require.NoError(t, err)
	relativeConfigPath, err := filepath.Rel(workingDir, configPath)
	require.NoError(t, err)

	conf, err := ResolveURI(relativeConfigPath)
	require.NoError(t, err)
	require.Equal(t, envValue, conf.Get("server::endpoint"))
}

func TestMergeConf_PreservesServiceExtensions(t *testing.T) {
	base := confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"extensions": []any{"health_check", "opamp"},
		},
	})
	incoming := confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"extensions": []any{"opamp", "pprof"},
		},
	})

	require.NoError(t, MergeConf(base, incoming))
	require.Equal(t, []any{"health_check", "opamp", "pprof"}, base.Get("service::extensions"))
}

func TestMergeConf_ClearsResourceAttributesAndPreservesMetadata(t *testing.T) {
	schemaURL := "https://opentelemetry.io/schemas/1.38.0"
	detectors := map[string]any{
		"attributes": map[string]any{
			"included": []any{"host"},
		},
	}
	base := confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"telemetry": map[string]any{
				"resource": map[string]any{
					"schema_url": schemaURL,
					"detectors":  detectors,
					"attributes": []any{
						map[string]any{"name": "service.name", "value": "base"},
					},
				},
			},
		},
	})
	incoming := confmap.NewFromStringMap(map[string]any{
		"service": map[string]any{
			"telemetry": map[string]any{
				"resource": map[string]any{
					ClearResourceAttributesKey: true,
				},
			},
		},
	})

	require.NoError(t, MergeConf(base, incoming))

	require.Equal(t, schemaURL, base.Get("service::telemetry::resource::schema_url"))
	require.Equal(t, detectors, base.Get("service::telemetry::resource::detectors"))
	require.Nil(t, base.Get("service::telemetry::resource::attributes"))
	require.False(t, base.IsSet("service::telemetry::resource::"+ClearResourceAttributesKey))
}

func TestNewConfFromYAML_Empty(t *testing.T) {
	conf, err := NewConfFromYAML(nil)
	require.NoError(t, err)
	require.Empty(t, conf.ToStringMap())
}

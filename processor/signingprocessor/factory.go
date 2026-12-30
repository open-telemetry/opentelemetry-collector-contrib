// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package signingprocessor // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/signingprocessor"

import (
	"context"
	"fmt"

	"go.opentelemetry.io/collector/component"
	"go.opentelemetry.io/collector/consumer"
	"go.opentelemetry.io/collector/processor"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/processor/signingprocessor/internal/metadata"
)

func NewFactory() processor.Factory {
	return processor.NewFactory(
		metadata.Type,
		createDefaultConfig,
		processor.WithLogs(createLogsProcessor, metadata.LogsStability),
		processor.WithTraces(createTracesProcessor, metadata.TracesStability),
	)
}

func createLogsProcessor(
	ctx context.Context,
	settings processor.Settings,
	cfg component.Config,
	nextConsumer consumer.Logs,
) (processor.Logs, error) {
	proc, err := newConfiguredProcessor(ctx, settings, cfg)
	if err != nil {
		return nil, err
	}
	proc.nextLogs = nextConsumer
	return proc, nil
}

func createTracesProcessor(
	ctx context.Context,
	settings processor.Settings,
	cfg component.Config,
	nextConsumer consumer.Traces,
) (processor.Traces, error) {
	proc, err := newConfiguredProcessor(ctx, settings, cfg)
	if err != nil {
		return nil, err
	}
	proc.nextTraces = nextConsumer
	return proc, nil
}

func newConfiguredProcessor(ctx context.Context, settings processor.Settings, cfg component.Config) (*signingProcessor, error) {
	processorCfg, ok := cfg.(*Config)
	if !ok {
		return nil, fmt.Errorf("invalid config type: %+v", cfg)
	}

	if err := processorCfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid config: %w", err)
	}

	proc, err := newProcessor(ctx, processorCfg, settings)
	if err != nil {
		return nil, fmt.Errorf("error creating processor: %w", err)
	}

	return proc, nil
}

func newKeyMaterialProvider(ctx context.Context, cfg *Config, logger *zap.Logger) (KeyMaterialProvider, error) {
	switch cfg.KeySource.Type {
	case KeySourceK8sSecret:
		logger.Info("Initializing key material provider from Kubernetes Secret",
			zap.String("name", cfg.KeySource.K8sSecret.Name),
			zap.String("namespace", cfg.KeySource.K8sSecret.Namespace),
		)
		return loadWithRetry(ctx, cfg.KeySource.RetryOnFailure, logger, KeySourceK8sSecret,
			func(ctx context.Context) (KeyMaterialProvider, error) {
				return newK8sKeyMaterialProvider(ctx, cfg.KeySource.K8sSecret, logger)
			})
	case KeySourceEnv:
		logger.Info("Initializing key material provider from inline env config (use ${env:VAR} in YAML)")
		return newInlineKeyMaterialProvider(cfg.KeySource.Env)
	case KeySourceFile:
		if cfg.Algorithm == AlgorithmHMACSHA256 {
			logger.Info("Initializing HMAC key material provider from file",
				zap.String("hmac_key", cfg.KeySource.File.HMACKey),
			)
		} else {
			logger.Info("Initializing key material provider from files",
				zap.String("certificate", cfg.KeySource.File.Certificate),
				zap.String("private_key", cfg.KeySource.File.PrivateKey),
			)
		}
		return newFileKeyMaterialProvider(cfg.KeySource.File)
	case KeySourceBao:
		logger.Info("Initializing key material provider from OpenBao/Vault",
			zap.String("secret_path", cfg.KeySource.Bao.SecretPath),
		)
		return loadWithRetry(ctx, cfg.KeySource.RetryOnFailure, logger, KeySourceBao,
			func(ctx context.Context) (KeyMaterialProvider, error) {
				return newBaoKeyMaterialProvider(ctx, cfg.KeySource.Bao)
			})
	default:
		return nil, fmt.Errorf("unknown key_source.type: %q", cfg.KeySource.Type)
	}
}

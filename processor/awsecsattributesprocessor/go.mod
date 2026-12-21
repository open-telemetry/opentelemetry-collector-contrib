module github.com/open-telemetry/opentelemetry-collector-contrib/processor/awsecsattributesprocessor

go 1.26.0

require (
	github.com/moby/moby/api v1.57.1
	github.com/moby/moby/client v0.6.4
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/common v0.167.0
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/component v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/component/componenttest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/confmap v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/consumer v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/consumer/consumertest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/consumer/xconsumer v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/pdata v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/pdata/pprofile v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/processor v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/processor/processorhelper v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/processor/processorhelper/xprocessorhelper v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/processor/processortest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/processor/xprocessor v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/otel v1.48.0
	go.uber.org/goleak v1.3.0
	go.uber.org/zap v1.28.0
)

require (
	github.com/Microsoft/go-winio v0.6.2 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/containerd/errdefs v1.0.0 // indirect
	github.com/containerd/errdefs/pkg v0.3.0 // indirect
	github.com/distribution/reference v0.6.0 // indirect
	github.com/docker/go-connections v0.8.2 // indirect
	github.com/docker/go-units v0.5.0 // indirect
	github.com/felixge/httpsnoop v1.0.4 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/moby/docker-image-spec v1.3.1 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/opencontainers/go-digest v1.0.0 // indirect
	github.com/opencontainers/image-spec v1.1.1 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/collector/component/componentstatus v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/featuregate v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pdata/testdata v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pipeline v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.60.0 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/common => ../../internal/common

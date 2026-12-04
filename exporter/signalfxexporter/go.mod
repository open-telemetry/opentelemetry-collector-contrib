module github.com/open-telemetry/opentelemetry-collector-contrib/exporter/signalfxexporter

go 1.26.0

require (
	github.com/cenkalti/backoff/v7 v7.0.3
	github.com/gobwas/glob v1.1.0
	github.com/gogo/protobuf v1.3.2
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/common v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/gopsutilenv v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/splunk v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/batchperresourceattr v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/experimentalmetricmetadata v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/signalfx v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression v0.166.0
	github.com/shirou/gopsutil/v4 v4.26.10
	github.com/signalfx/com_signalfx_metrics_protobuf v0.0.3
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/client v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/component v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/component/componenttest v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/configcompression v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/confighttp v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/configopaque v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/configoptional v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/configretry v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/configtls v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/confmap v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/consumer v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/consumer/consumererror v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/exporter v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/exporter/exporterhelper v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/exporter/exportertest v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/featuregate v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/pdata v1.72.1-0.20261202074122-3e0413406cee
	go.uber.org/goleak v1.3.0
	go.uber.org/multierr v1.11.0
	go.uber.org/zap v1.28.0
	go.yaml.in/yaml/v4 v4.0.0
	golang.org/x/sys v0.50.0
)

require (
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/ebitengine/purego v0.11.2 // indirect
	github.com/felixge/httpsnoop v1.1.0 // indirect
	github.com/foxboron/go-tpm-keyfiles v0.0.0-20260902202739-8c9c2d1005f4 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-ole/go-ole v1.3.0 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/golang/protobuf v1.5.4 // indirect
	github.com/golang/snappy v1.0.0 // indirect
	github.com/google/go-tpm v0.9.9-0.20260124013517-8f8f42cba0de // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/lufia/plan9stats v0.0.0-20260330125221-c963978e514e // indirect
	github.com/mdlayher/socket v0.8.0 // indirect
	github.com/mdlayher/vsock v1.4.0 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/pierrec/lz4 v2.6.1+incompatible // indirect
	github.com/pierrec/lz4/v4 v4.1.34 // indirect
	github.com/power-devops/perfstat v0.0.0-20260805114148-88456608a4f6 // indirect
	github.com/rs/cors v1.11.1 // indirect
	github.com/tklauser/go-sysconf v0.4.0 // indirect
	github.com/tklauser/numcpus v0.12.0 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/collector/config/configauth v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/config/configmiddleware v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/config/confignet v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/config/configstorage v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/consumer/consumertest v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/consumer/xconsumer v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/exporter/xexporter v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/extension v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/extension/extensionauth v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/extension/extensionmiddleware v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/extension/xextension v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/internal/telemetry v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/pdata/pprofile v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/pdata/xpdata v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/pipeline v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/receiver v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/receiver/receivertest v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/receiver/xreceiver v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.72.0 // indirect
	go.opentelemetry.io/otel v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/crypto v0.59.0 // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260817212433-ac3dfec99bb1 // indirect
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/common => ../../internal/common

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/splunk => ../../internal/splunk

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/batchperresourceattr => ../../pkg/batchperresourceattr

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/experimentalmetricmetadata => ../../pkg/experimentalmetricmetadata

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/signalfx => ../../pkg/translator/signalfx

retract (
	v0.76.2
	v0.76.1
	v0.65.0
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../pkg/pdatatest

// https://github.com/go-openapi/spec/issues/156
replace github.com/go-openapi/spec v0.20.5 => github.com/go-openapi/spec v0.20.6

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../pkg/golden

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/gopsutilenv => ../../internal/gopsutilenv

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression => ../../pkg/xcompression

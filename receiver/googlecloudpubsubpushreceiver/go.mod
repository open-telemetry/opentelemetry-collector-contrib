module github.com/open-telemetry/opentelemetry-collector-contrib/receiver/googlecloudpubsubpushreceiver

go 1.26.0

require (
	cloud.google.com/go/storage v1.71.1
	github.com/goccy/go-json v0.12.0
	github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding v0.166.0
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/client v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/component v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/component/componentstatus v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/component/componenttest v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/confighttp v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/configoptional v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/config/configtls v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/confmap v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/consumer v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/consumer/consumererror v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/consumer/consumertest v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/extension v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/pdata v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/receiver v1.72.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/collector/receiver/receivertest v0.166.1-0.20261202074122-3e0413406cee
	go.opentelemetry.io/otel v1.47.0
	go.opentelemetry.io/otel/metric v1.47.0
	go.opentelemetry.io/otel/sdk/metric v1.47.0
	go.opentelemetry.io/otel/trace v1.47.0
	go.uber.org/goleak v1.3.0
	go.uber.org/zap v1.28.0
)

require (
	cel.dev/expr v0.25.3 // indirect
	cloud.google.com/go v0.123.0 // indirect
	cloud.google.com/go/auth v0.24.4 // indirect
	cloud.google.com/go/auth/oauth2adapt v0.3.1 // indirect
	cloud.google.com/go/compute/metadata v0.10.0 // indirect
	cloud.google.com/go/iam v1.15.1 // indirect
	cloud.google.com/go/monitoring v1.31.0 // indirect
	github.com/GoogleCloudPlatform/opentelemetry-operations-go/exporter/metric v0.63.0 // indirect
	github.com/GoogleCloudPlatform/opentelemetry-operations-go/internal/resourcemapping v0.63.0 // indirect
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/cncf/xds/go v0.0.0-20260202195803-dba9d589def2 // indirect
	github.com/envoyproxy/go-control-plane/envoy v1.39.1-0.20260819172001-e6e3fd93e4be // indirect
	github.com/envoyproxy/protoc-gen-validate v1.3.3 // indirect
	github.com/felixge/httpsnoop v1.1.0 // indirect
	github.com/foxboron/go-tpm-keyfiles v0.0.0-20260902202739-8c9c2d1005f4 // indirect
	github.com/go-jose/go-jose/v4 v4.1.6 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/golang/snappy v1.0.0 // indirect
	github.com/google/go-tpm v0.9.9-0.20260124013517-8f8f42cba0de // indirect
	github.com/google/s2a-go v0.1.11 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/googleapis/enterprise-certificate-proxy v0.3.25 // indirect
	github.com/googleapis/gax-go/v2 v2.27.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/mdlayher/socket v0.8.0 // indirect
	github.com/mdlayher/vsock v1.4.0 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/pierrec/lz4/v4 v4.1.34 // indirect
	github.com/planetscale/vtprotobuf v0.6.1-0.20240319094008-0393e58bdf10 // indirect
	github.com/rs/cors v1.11.1 // indirect
	github.com/spiffe/go-spiffe/v2 v2.8.1 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/collector/config/configauth v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/config/configcompression v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/config/configmiddleware v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/config/confignet v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/config/configopaque v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/consumer/xconsumer v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/extension/extensionauth v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/extension/extensionmiddleware v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/featuregate v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/pdata/pprofile v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/pipeline v1.72.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/collector/receiver/xreceiver v0.166.1-0.20261202074122-3e0413406cee // indirect
	go.opentelemetry.io/contrib/detectors/gcp v1.47.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc v0.72.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.72.0 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk v1.47.0 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/crypto v0.59.0 // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	google.golang.org/api v0.317.0 // indirect
	google.golang.org/genproto v0.0.0-20261012220534-4341edf3f941 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261118221215-c8830f628b3f // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261118221215-c8830f628b3f // indirect
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding => ../../extension/encoding

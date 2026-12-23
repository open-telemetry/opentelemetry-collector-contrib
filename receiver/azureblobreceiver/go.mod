module github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureblobreceiver

go 1.26.0

require (
	github.com/Azure/azure-sdk-for-go/sdk/azcore v1.24.1
	github.com/Azure/azure-sdk-for-go/sdk/azidentity v1.15.0
	github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs/v2 v2.0.2
	github.com/Azure/azure-sdk-for-go/sdk/storage/azblob v1.8.4
	github.com/klauspost/compress v1.21.0
	github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/textencodingextension v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/common v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xstreamencoding v0.167.0
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/component v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/component/componenttest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/config/configcompression v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/config/configopaque v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/confmap v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/consumer v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/consumer/consumererror v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/consumer/consumertest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/extension/extensiontest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/otelcol/otelcoltest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/pdata v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/receiver v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/receiver/receiverhelper v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/receiver/receivertest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/receiver/xreceiver v0.167.1-0.20261218190251-85ffb9cdea48
	go.uber.org/goleak v1.3.0
	go.uber.org/multierr v1.11.0
	go.uber.org/zap v1.28.0
)

require (
	github.com/Azure/azure-sdk-for-go/sdk/internal v1.13.1 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/storage/internal v0.1.0 // indirect
	github.com/Azure/go-amqp v1.5.0 // indirect
	github.com/AzureAD/microsoft-authentication-library-for-go v1.10.1 // indirect
	github.com/apache/arrow-go/v18 v18.7.0 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cenkalti/backoff/v7 v7.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-ole/go-ole v1.3.0 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/goccy/go-json v0.10.6 // indirect
	github.com/golang-jwt/jwt/v5 v5.4.0 // indirect
	github.com/google/flatbuffers v25.12.19+incompatible // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.34.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/cpuid/v2 v2.4.0 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/kylelemons/godebug v1.1.0 // indirect
	github.com/lufia/plan9stats v0.0.0-20260330125221-c963978e514e // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal v0.167.0 // indirect
	github.com/pandatix/go-abnf v0.5.5 // indirect
	github.com/pierrec/lz4 v2.6.1+incompatible // indirect
	github.com/pierrec/lz4/v4 v4.1.35 // indirect
	github.com/pkg/browser v0.0.0-20240102092130-5ac0b6a4141c // indirect
	github.com/power-devops/perfstat v0.0.0-20260916203055-22a1a467d9f0 // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.74.0 // indirect
	github.com/prometheus/otlptranslator v1.0.0 // indirect
	github.com/prometheus/procfs v0.23.0 // indirect
	github.com/shirou/gopsutil/v4 v4.26.11 // indirect
	github.com/spf13/cobra v1.10.2 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	github.com/stretchr/objx v0.5.3 // indirect
	github.com/tklauser/go-sysconf v0.4.0 // indirect
	github.com/tklauser/numcpus v0.12.0 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	github.com/zeebo/xxh3 v1.1.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/collector/client v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/component/componentstatus v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/config/configtelemetry v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/confmap/provider/envprovider v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/confmap/provider/fileprovider v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/confmap/provider/httpprovider v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/confmap/provider/yamlprovider v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/confmap/xconfmap v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/connector v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/connector/connectortest v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/connector/xconnector v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/consumer/xconsumer v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/exporter v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/exporter/exportertest v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/exporter/xexporter v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/extension v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/extension/extensioncapabilities v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/featuregate v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/internal/fanoutconsumer v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/internal/telemetry v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/otelcol v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pdata/pprofile v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pdata/testdata v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pdata/xpdata v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pipeline v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/processor v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/processor/processortest v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/processor/xprocessor v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/service v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/service/hostcapabilities v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/contrib/otelconf v0.28.0 // indirect
	go.opentelemetry.io/otel v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc v0.24.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp v0.24.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/prometheus v0.70.0 // indirect
	go.opentelemetry.io/otel/exporters/stdout/stdoutlog v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/stdout/stdoutmetric v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/stdout/stdouttrace v1.48.0 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk/log v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	go.opentelemetry.io/proto/otlp v1.11.1 // indirect
	go.opentelemetry.io/proto/slim/otlp v1.12.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/exp v0.0.0-20261204235906-32bfc6760be1 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	gonum.org/v1/gonum v0.17.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261202194610-22e8acf14972 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261202194610-22e8acf14972 // indirect
	google.golang.org/grpc v1.86.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent => ../../internal/sharedcomponent

retract (
	v0.76.2
	v0.76.1
	v0.65.0
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression => ../../pkg/xcompression

replace github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding => ../../extension/encoding

replace github.com/open-telemetry/opentelemetry-collector-contrib/extension/encoding/textencodingextension => ../../extension/encoding/textencodingextension

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xstreamencoding => ../../pkg/xstreamencoding

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal => ../../internal/coreinternal

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../pkg/golden

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../pkg/pdatatest

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/common => ../../internal/common

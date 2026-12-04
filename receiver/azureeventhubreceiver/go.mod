module github.com/open-telemetry/opentelemetry-collector-contrib/receiver/azureeventhubreceiver

go 1.26.0

require (
	github.com/Azure/azure-sdk-for-go/sdk/azcore v1.24.0
	github.com/Azure/azure-sdk-for-go/sdk/messaging/azeventhubs/v2 v2.0.2
	github.com/Azure/azure-sdk-for-go/sdk/storage/azblob v1.8.3
	github.com/goccy/go-json v0.12.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/azure v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/azurelogs v0.166.0
	github.com/relvacode/iso8601 v1.8.3
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/component v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/component/componentstatus v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/component/componenttest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/configopaque v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/confmap v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/consumer v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/consumer/consumertest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/extension/xextension v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/featuregate v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/pdata v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/pipeline v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/receiver v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/receiver/receiverhelper v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/receiver/receivertest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/receiver/xreceiver v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/otel v1.47.0
	go.opentelemetry.io/otel/sdk/metric v1.47.0
	go.uber.org/goleak v1.3.0
	go.uber.org/zap v1.28.0
)

require (
	github.com/Azure/azure-sdk-for-go/sdk/internal v1.13.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/storage/internal v0.1.0 // indirect
	github.com/Azure/go-amqp v1.5.0 // indirect
	github.com/apache/arrow-go/v18 v18.7.0 // indirect
	github.com/cenkalti/backoff/v4 v4.3.0 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/elastic/lunes v0.2.2 // indirect
	github.com/expr-lang/expr v1.18.1 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/google/flatbuffers v25.12.19+incompatible // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/compress v1.20.3 // indirect
	github.com/klauspost/cpuid/v2 v2.4.0 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/leodido/go-syslog/v4 v4.6.0 // indirect
	github.com/leodido/ragel-machinery v0.0.0-20190525184631-5f46317e436b // indirect
	github.com/magefile/mage v1.15.0 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal v0.166.0 // indirect
	github.com/pierrec/lz4/v4 v4.1.28 // indirect
	github.com/valyala/fastjson v1.6.10 // indirect
	github.com/zeebo/xxh3 v1.1.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.1 // indirect
	go.opentelemetry.io/collector/config/configauth v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer/consumererror v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer/xconsumer v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/extensionauth v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata/pprofile v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/otel/log v1.47.0 // indirect
	go.opentelemetry.io/otel/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.47.0 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/exp v0.0.0-20260813180055-c1d0aacb2297 // indirect
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	gonum.org/v1/gonum v0.17.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260817212433-ac3dfec99bb1 // indirect
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage => ../../extension/storage

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza => ../../pkg/stanza

retract (
	v0.76.2
	v0.76.1
	v0.65.0
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal => ../../internal/coreinternal

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../pkg/pdatatest

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent => ../../internal/sharedcomponent

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/azure => ../../pkg/translator/azure

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/azurelogs => ../../pkg/translator/azurelogs

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../pkg/golden

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/common => ../../internal/common

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/semconvtest => ../../pkg/semconvtest

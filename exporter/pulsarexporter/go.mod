module github.com/open-telemetry/opentelemetry-collector-contrib/exporter/pulsarexporter

go 1.26.0

require (
	github.com/apache/pulsar-client-go v0.21.0
	github.com/cenkalti/backoff/v7 v7.0.3
	github.com/gogo/protobuf v1.3.2
	github.com/jaegertracing/jaeger-idl v0.14.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/jaeger v0.166.0
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/component v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/component/componenttest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/configopaque v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/configoptional v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/configretry v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/confmap v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/consumer v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/consumer/consumererror v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/exporter v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/exporter/exporterhelper v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/exporter/exportertest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/featuregate v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/pdata v1.72.1-0.20261203103250-3502ec9ed331
	go.uber.org/goleak v1.3.0
	go.uber.org/multierr v1.11.0
	go.uber.org/zap v1.28.0
)

require (
	github.com/AthenZ/athenz v1.12.27 // indirect
	github.com/DataDog/zstd v1.5.0 // indirect
	github.com/RoaringBitmap/roaring/v2 v2.8.0 // indirect
	github.com/apache/thrift v0.24.0 // indirect
	github.com/ardielle/ardielle-go v1.5.2 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/bits-and-blooms/bitset v1.12.0 // indirect
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/emirpasic/gods v1.18.1 // indirect
	github.com/felixge/httpsnoop v1.1.0 // indirect
	github.com/fsnotify/fsnotify v1.10.1 // indirect
	github.com/fxamacker/cbor/v2 v2.9.0 // indirect
	github.com/go-jose/go-jose/v4 v4.1.6 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
	github.com/google/shlex v0.0.0-20191202100458-e7afc7fbc510 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.28.0 // indirect
	github.com/hamba/avro/v2 v2.29.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/iskorotkov/avro/v2 v2.33.1 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/compress v1.20.3 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/mschoch/smat v0.2.0 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/core/xidutils v0.166.0 // indirect
	github.com/pierrec/lz4/v4 v4.1.22 // indirect
	github.com/pkg/errors v0.9.1 // indirect
	github.com/prometheus/client_golang v1.23.2 // indirect
	github.com/prometheus/client_model v0.6.2 // indirect
	github.com/prometheus/common v0.69.0 // indirect
	github.com/prometheus/procfs v0.16.1 // indirect
	github.com/sirupsen/logrus v1.10.2 // indirect
	github.com/spaolacci/murmur3 v1.1.0 // indirect
	github.com/theparanoids/crypki v1.20.9 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/collector/client v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configstorage v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer/consumertest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer/xconsumer v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/exporter/xexporter v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/xextension v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/telemetry v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata/pprofile v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata/xpdata v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pipeline v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/receivertest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/xreceiver v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.69.0 // indirect
	go.opentelemetry.io/otel v1.48.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp v1.43.0 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.opentelemetry.io/otel/metric v1.48.0 // indirect
	go.opentelemetry.io/otel/sdk v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.47.0 // indirect
	go.opentelemetry.io/otel/trace v1.48.0 // indirect
	go.opentelemetry.io/proto/otlp v1.10.0 // indirect
	go.uber.org/atomic v1.11.0 // indirect
	go.yaml.in/yaml/v2 v2.4.4 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/mod v0.42.0 // indirect
	golang.org/x/net v0.60.0 // indirect
	golang.org/x/oauth2 v0.36.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20260817212433-ac3dfec99bb1 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260817212433-ac3dfec99bb1 // indirect
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/inf.v0 v0.9.1 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
	k8s.io/apimachinery v0.35.3 // indirect
	k8s.io/client-go v0.35.3 // indirect
	k8s.io/klog/v2 v2.140.0 // indirect
	k8s.io/kube-openapi v0.0.0-20250910181357-589584f1c912 // indirect
	k8s.io/utils v0.0.0-20251002143259-bc988d571ff4 // indirect
	sigs.k8s.io/json v0.0.0-20250730193827-2d320260d730 // indirect
	sigs.k8s.io/randfill v1.0.0 // indirect
	sigs.k8s.io/structured-merge-diff/v6 v6.3.0 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal => ../../internal/coreinternal

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/core/xidutils => ../../pkg/core/xidutils

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/jaeger => ../../pkg/translator/jaeger

retract (
	v0.76.2
	v0.76.1
	v0.65.0
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../pkg/pdatatest

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../pkg/golden

replace github.com/hamba/avro/v2 => github.com/iskorotkov/avro/v2 v2.35.0

module github.com/open-telemetry/opentelemetry-collector-contrib/extension/tailstorage/pebbletailstorageextension/integrationtest

go 1.26.0

require (
	github.com/open-telemetry/opentelemetry-collector-contrib/extension/tailstorage/pebbletailstorageextension v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor v0.167.0
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/component v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/component/componenttest v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/confmap v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/confmap/provider/fileprovider v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/consumer/consumertest v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/exporter v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/exporter/nopexporter v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/extension v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/extension/extensiontest v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/featuregate v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/otelcol v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/pdata v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/processor v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/processor/processortest v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/receiver v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/receiver/otlpreceiver v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/service v0.167.1-0.20261210221126-e13c5f55ef80
	google.golang.org/grpc v1.85.0
)

require (
	cloud.google.com/go/compute/metadata v0.10.0 // indirect
	github.com/DataDog/zstd v1.5.7 // indirect
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/RaduBerinde/axisds v0.1.0 // indirect
	github.com/RaduBerinde/btreemap v0.0.0-20250419174037-3d62b7205d54 // indirect
	github.com/alecthomas/participle/v2 v2.1.4 // indirect
	github.com/antchfx/xmlquery v1.5.2 // indirect
	github.com/antchfx/xpath v1.3.9 // indirect
	github.com/aws/aws-sdk-go-v2 v1.49.0 // indirect
	github.com/aws/aws-sdk-go-v2/config v1.33.26 // indirect
	github.com/aws/aws-sdk-go-v2/credentials v1.21.7 // indirect
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.12 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.15 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.15 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.15 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.27 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.15 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.14.3 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.39.8 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.44.8 // indirect
	github.com/aws/aws-sdk-go-v2/service/sts v1.54.0 // indirect
	github.com/aws/smithy-go v1.28.13 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/brunoscheufler/aws-ecs-metadata-go v0.0.0-20221221133751-67e37ae746cd // indirect
	github.com/cenkalti/backoff/v7 v7.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/cockroachdb/crlib v0.0.0-20241112164430-1264a2edc35b // indirect
	github.com/cockroachdb/errors v1.13.0 // indirect
	github.com/cockroachdb/logtags v0.0.0-20230118201751-21c54148d20b // indirect
	github.com/cockroachdb/pebble/v2 v2.1.7 // indirect
	github.com/cockroachdb/redact v1.1.5 // indirect
	github.com/cockroachdb/swiss v0.0.0-20260820225851-333444432258 // indirect
	github.com/cockroachdb/tokenbucket v0.0.0-20230807174530-cc333fc44b06 // indirect
	github.com/davecgh/go-spew v1.1.2-0.20180830191138-d8f796af33cc // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/elastic/go-grok v0.3.1 // indirect
	github.com/elastic/lunes v0.2.2 // indirect
	github.com/felixge/httpsnoop v1.1.0 // indirect
	github.com/foxboron/go-tpm-keyfiles v0.0.0-20260902202739-8c9c2d1005f4 // indirect
	github.com/fxamacker/cbor/v2 v2.10.0 // indirect
	github.com/getsentry/sentry-go v0.46.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-ole/go-ole v1.3.0 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/goccy/go-json v0.12.0 // indirect
	github.com/gogo/protobuf v1.3.2 // indirect
	github.com/golang/groupcache v0.0.0-20241129210726-2c02b8208cf8 // indirect
	github.com/golang/snappy v1.0.0 // indirect
	github.com/google/go-tpm v0.9.9-0.20260124013517-8f8f42cba0de // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.34.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/golang-lru v1.0.2 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/iancoleman/strcase v0.3.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/kr/pretty v0.3.1 // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/lufia/plan9stats v0.0.0-20260330125221-c963978e514e // indirect
	github.com/magefile/mage v1.15.0 // indirect
	github.com/mdlayher/socket v0.8.0 // indirect
	github.com/mdlayher/vsock v1.4.0 // indirect
	github.com/minio/minlz v1.0.1-0.20250507153514-87eb42fe8882 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal v0.167.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter v0.167.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl v1.6.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile v0.167.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl v0.167.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/sampling v0.167.0 // indirect
	github.com/pandatix/go-abnf v0.5.5 // indirect
	github.com/pierrec/lz4/v4 v4.1.35 // indirect
	github.com/pkg/errors v0.9.1 // indirect
	github.com/power-devops/perfstat v0.0.0-20260916203055-22a1a467d9f0 // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.74.0 // indirect
	github.com/prometheus/otlptranslator v1.0.0 // indirect
	github.com/prometheus/procfs v0.23.0 // indirect
	github.com/rogpeppe/go-internal v1.14.1 // indirect
	github.com/rs/cors v1.11.1 // indirect
	github.com/shirou/gopsutil/v4 v4.26.11 // indirect
	github.com/spf13/cobra v1.10.2 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	github.com/tklauser/go-sysconf v0.4.0 // indirect
	github.com/tklauser/numcpus v0.12.0 // indirect
	github.com/twmb/murmur3 v1.2.2 // indirect
	github.com/ua-parser/uap-go v0.0.0-20251207011819-db9adb27a0b8 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	github.com/zeebo/xxh3 v1.2.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/collector/client v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/component/componentstatus v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configauth v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configcompression v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configgrpc v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/confighttp v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configmiddleware v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/confignet v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configopaque v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configoptional v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configtelemetry v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configtls v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/confmap/xconfmap v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/connector v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/connector/connectortest v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/connector/xconnector v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/consumer v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/consumer/consumererror v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/consumer/xconsumer v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/exporter/exportertest v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/exporter/xexporter v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/extension/extensionauth v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/extension/extensioncapabilities v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/extension/extensionmiddleware v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/fanoutconsumer v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/sharedcomponent v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/statusutil v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/telemetry v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/pdata/pprofile v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/pdata/testdata v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/pdata/xpdata v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/pipeline v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/processor/xprocessor v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/receiver/receiverhelper v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/receiver/receiverhelper/xreceiverhelper v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/receiver/receivertest v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/receiver/xreceiver v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/service/hostcapabilities v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/contrib/bridges/otelzap v0.21.0 // indirect
	go.opentelemetry.io/contrib/detectors/aws/ec2/v2 v2.7.0 // indirect
	go.opentelemetry.io/contrib/detectors/aws/ecs v1.48.0 // indirect
	go.opentelemetry.io/contrib/detectors/aws/eks v1.48.0 // indirect
	go.opentelemetry.io/contrib/detectors/aws/lambda v0.73.0 // indirect
	go.opentelemetry.io/contrib/detectors/azure/azurevm v0.20.0 // indirect
	go.opentelemetry.io/contrib/detectors/gcp v1.48.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc v0.72.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.72.0 // indirect
	go.opentelemetry.io/contrib/otelconf v0.28.0 // indirect
	go.opentelemetry.io/contrib/propagators/autoprop v0.73.0 // indirect
	go.opentelemetry.io/contrib/propagators/aws v1.48.0 // indirect
	go.opentelemetry.io/contrib/propagators/b3 v1.48.0 // indirect
	go.opentelemetry.io/contrib/propagators/jaeger v1.48.0 // indirect
	go.opentelemetry.io/contrib/propagators/ot v1.48.0 // indirect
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
	go.uber.org/multierr v1.11.0 // indirect
	go.uber.org/zap v1.28.0 // indirect
	go.yaml.in/yaml/v2 v2.4.5 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/crypto v0.60.0 // indirect
	golang.org/x/exp v0.0.0-20261204235906-32bfc6760be1 // indirect
	golang.org/x/net v0.64.0 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/term v0.48.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	gonum.org/v1/gonum v0.17.0 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261202194610-22e8acf14972 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261202194610-22e8acf14972 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/inf.v0 v0.9.1 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
	k8s.io/apimachinery v0.37.3 // indirect
	k8s.io/client-go v0.37.3 // indirect
	k8s.io/klog/v2 v2.140.0 // indirect
	k8s.io/kube-openapi v0.0.0-20260821135717-be32def86098 // indirect
	k8s.io/utils v0.0.0-20261203222508-229abab9d2c4 // indirect
	sigs.k8s.io/json v0.0.0-20260909141634-11ed52e25bc5 // indirect
	sigs.k8s.io/randfill v1.0.0 // indirect
	sigs.k8s.io/structured-merge-diff/v6 v6.4.2 // indirect
	sigs.k8s.io/yaml v1.6.0 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter => ../../../../internal/filter

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal => ../../../../internal/coreinternal

replace github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor => ../../../../processor/tailsamplingprocessor

replace github.com/open-telemetry/opentelemetry-collector-contrib/extension/tailstorage/pebbletailstorageextension => ../

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl => ../../../../pkg/ottl

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../../../pkg/pdatatest

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../../../pkg/golden

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/sampling => ../../../../pkg/sampling

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile => ../../../../pkg/ottl/contexts/xprofile

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/common => ../../../../internal/common

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl => ../../../../pkg/ottl/xottl

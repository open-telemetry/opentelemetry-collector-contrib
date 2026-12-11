module github.com/open-telemetry/opentelemetry-collector-contrib/receiver/receivercreator

go 1.26.0

require (
	github.com/expr-lang/expr v1.18.1
	github.com/go-viper/mapstructure/v2 v2.5.0
	github.com/google/uuid v1.6.0
	github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xk8stest v0.0.0-00010101000000-000000000000
	github.com/spf13/cast v1.10.0
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/component v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/component/componentstatus v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/component/componenttest v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/config/configoptional v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/confmap v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/consumer v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/consumer/consumertest v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/consumer/xconsumer v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/extension v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/otelcol v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/otelcol/otelcoltest v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/pdata v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/pdata/pprofile v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/pipeline v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/receiver v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/receiver/otlpreceiver v1.73.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/receiver/receivertest v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/receiver/xreceiver v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/collector/service/hostcapabilities v0.167.1-0.20261210221126-e13c5f55ef80
	go.opentelemetry.io/otel v1.48.0
	go.uber.org/goleak v1.3.0
	go.uber.org/multierr v1.11.0
	go.uber.org/zap v1.28.0
	go.yaml.in/yaml/v4 v4.0.0
)

require (
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cenkalti/backoff/v7 v7.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/containerd/errdefs v1.0.0 // indirect
	github.com/containerd/errdefs/pkg v0.3.0 // indirect
	github.com/davecgh/go-spew v1.1.2-0.20180830191138-d8f796af33cc // indirect
	github.com/distribution/reference v0.6.0 // indirect
	github.com/docker/go-connections v0.8.2 // indirect
	github.com/docker/go-units v0.5.0 // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/emicklei/go-restful/v3 v3.13.0 // indirect
	github.com/felixge/httpsnoop v1.1.0 // indirect
	github.com/foxboron/go-tpm-keyfiles v0.0.0-20260902202739-8c9c2d1005f4 // indirect
	github.com/fxamacker/cbor/v2 v2.10.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-ole/go-ole v1.2.6 // indirect
	github.com/go-openapi/jsonpointer v1.0.0 // indirect
	github.com/go-openapi/jsonreference v1.0.0 // indirect
	github.com/go-openapi/swag v0.27.1 // indirect
	github.com/go-openapi/swag/cmdutils v0.27.1 // indirect
	github.com/go-openapi/swag/conv v0.27.1 // indirect
	github.com/go-openapi/swag/fileutils v0.27.1 // indirect
	github.com/go-openapi/swag/jsonutils v0.27.1 // indirect
	github.com/go-openapi/swag/loading v0.27.1 // indirect
	github.com/go-openapi/swag/mangling v0.27.1 // indirect
	github.com/go-openapi/swag/netutils v0.27.1 // indirect
	github.com/go-openapi/swag/pools v0.27.1 // indirect
	github.com/go-openapi/swag/stringutils v0.27.1 // indirect
	github.com/go-openapi/swag/typeutils v0.27.1 // indirect
	github.com/go-openapi/swag/yamlutils v0.27.1 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/golang/snappy v1.0.0 // indirect
	github.com/google/gnostic-models v0.7.1 // indirect
	github.com/google/go-tpm v0.9.9-0.20260124013517-8f8f42cba0de // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.34.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/lufia/plan9stats v0.0.0-20251013123823-9fd1530e3ec3 // indirect
	github.com/mdlayher/socket v0.8.0 // indirect
	github.com/mdlayher/vsock v1.4.0 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/moby/docker-image-spec v1.3.1 // indirect
	github.com/moby/moby/api v1.57.0 // indirect
	github.com/moby/moby/client v0.6.3 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/opencontainers/go-digest v1.0.0 // indirect
	github.com/opencontainers/image-spec v1.1.1 // indirect
	github.com/pandatix/go-abnf v0.5.5 // indirect
	github.com/pierrec/lz4/v4 v4.1.35 // indirect
	github.com/power-devops/perfstat v0.0.0-20260916203055-22a1a467d9f0 // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.74.0 // indirect
	github.com/prometheus/otlptranslator v1.0.0 // indirect
	github.com/prometheus/procfs v0.23.0 // indirect
	github.com/rs/cors v1.11.1 // indirect
	github.com/shirou/gopsutil/v4 v4.26.11 // indirect
	github.com/spf13/cobra v1.10.2 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	github.com/tklauser/go-sysconf v0.4.0 // indirect
	github.com/tklauser/numcpus v0.12.0 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/collector/client v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configauth v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configcompression v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configgrpc v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/confighttp v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configmiddleware v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/confignet v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configopaque v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configtelemetry v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/config/configtls v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/confmap/provider/envprovider v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/confmap/provider/fileprovider v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/confmap/provider/httpprovider v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/confmap/provider/yamlprovider v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/confmap/xconfmap v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/connector v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/connector/connectortest v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/connector/xconnector v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/consumer/consumererror v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/exporter v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/exporter/exportertest v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/exporter/xexporter v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/extension/extensionauth v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/extension/extensioncapabilities v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/extension/extensionmiddleware v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/extension/extensiontest v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/featuregate v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/fanoutconsumer v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/sharedcomponent v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/statusutil v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/internal/telemetry v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/pdata/testdata v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/pdata/xpdata v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/processor v1.73.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/processor/processortest v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/processor/xprocessor v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/receiver/receiverhelper v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/receiver/receiverhelper/xreceiverhelper v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/collector/service v0.167.1-0.20261210221126-e13c5f55ef80 // indirect
	go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc v0.72.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.72.0 // indirect
	go.opentelemetry.io/contrib/otelconf v0.28.0 // indirect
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
	go.yaml.in/yaml/v2 v2.4.5 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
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
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/evanphx/json-patch.v4 v4.13.0 // indirect
	gopkg.in/inf.v0 v0.9.1 // indirect
	k8s.io/api v0.37.3 // indirect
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

replace github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer => ../../extension/observer

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../pkg/pdatatest

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent => ../../internal/sharedcomponent

retract (
	v0.76.2
	v0.76.1
	v0.65.0
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../pkg/golden

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xk8stest => ../../pkg/xk8stest

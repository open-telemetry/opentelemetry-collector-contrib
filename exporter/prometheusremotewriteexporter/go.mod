module github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter

go 1.26.10

require (
	github.com/cenkalti/backoff/v7 v7.0.3
	github.com/gogo/protobuf v1.3.2
	github.com/golang/snappy v1.0.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/common v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry v0.167.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheusremotewrite v0.167.0
	github.com/prometheus/client_golang/exp v0.0.0-20261126113921-fa68a132eaca
	github.com/prometheus/otlptranslator v1.0.0
	github.com/prometheus/prometheus v0.317.0
	github.com/stretchr/testify v1.12.1
	github.com/tidwall/wal v1.2.1
	go.opentelemetry.io/collector/client v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/component v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/component/componenttest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/config/confighttp v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/config/configopaque v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/config/configoptional v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/config/configretry v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/config/configtls v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/confmap v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/consumer/consumererror v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/exporter v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/exporter/exporterhelper v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/exporter/exportertest v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/exporter/xexporter v0.167.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/featuregate v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/collector/pdata v1.73.1-0.20261218190251-85ffb9cdea48
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.73.0
	go.opentelemetry.io/otel v1.48.0
	go.opentelemetry.io/otel/metric v1.48.0
	go.opentelemetry.io/otel/sdk v1.48.0
	go.opentelemetry.io/otel/sdk/metric v1.48.0
	go.opentelemetry.io/otel/trace v1.48.0
	go.uber.org/goleak v1.3.0
	go.uber.org/multierr v1.11.0
	go.uber.org/zap v1.28.0
)

require (
	cloud.google.com/go/auth v0.24.1-0.20261001053825-dbc26066f70a // indirect
	cloud.google.com/go/auth/oauth2adapt v0.3.1 // indirect
	cloud.google.com/go/compute/metadata v0.10.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/azcore v1.24.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/azidentity v1.15.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/internal v1.13.0 // indirect
	github.com/AzureAD/microsoft-authentication-library-for-go v1.10.1 // indirect
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/alecthomas/units v0.0.0-20240927000941-0f3dac36c52b // indirect
	github.com/aws/aws-sdk-go-v2 v1.48.1 // indirect
	github.com/aws/aws-sdk-go-v2/config v1.33.22 // indirect
	github.com/aws/aws-sdk-go-v2/credentials v1.21.4 // indirect
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.10 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.13 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.13 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.13 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.26 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.13 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.14.1 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.39.6 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.44.6 // indirect
	github.com/aws/aws-sdk-go-v2/service/sts v1.53.1 // indirect
	github.com/aws/smithy-go v1.28.10 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/dennwc/varint v1.0.0 // indirect
	github.com/felixge/httpsnoop v1.1.0 // indirect
	github.com/foxboron/go-tpm-keyfiles v0.0.0-20260902202739-8c9c2d1005f4 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
	github.com/google/go-tpm v0.9.9-0.20260124013517-8f8f42cba0de // indirect
	github.com/google/s2a-go v0.1.11 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/googleapis/enterprise-certificate-proxy v0.3.25 // indirect
	github.com/googleapis/gax-go/v2 v2.27.0 // indirect
	github.com/grafana/regexp v0.0.0-20261125153703-2a302228d4e4 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/jpillora/backoff v1.0.0 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/compress v1.21.0 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/kylelemons/godebug v1.1.0 // indirect
	github.com/mdlayher/socket v0.8.0 // indirect
	github.com/mdlayher/vsock v1.4.0 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/mwitkow/go-conntrack v0.0.0-20190716064945-2f068394615f // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus v0.167.0 // indirect
	github.com/pandatix/go-abnf v0.5.5 // indirect
	github.com/pierrec/lz4/v4 v4.1.35 // indirect
	github.com/pkg/browser v0.0.0-20240102092130-5ac0b6a4141c // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.74.0 // indirect
	github.com/prometheus/procfs v0.22.0 // indirect
	github.com/prometheus/sigv4 v0.5.0 // indirect
	github.com/rs/cors v1.11.1 // indirect
	github.com/tidwall/gjson v1.10.2 // indirect
	github.com/tidwall/match v1.1.1 // indirect
	github.com/tidwall/pretty v1.2.0 // indirect
	github.com/tidwall/tinylru v1.1.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/collector/config/configauth v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/config/configcompression v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/config/configmiddleware v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/config/confignet v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/config/configstorage v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/consumer v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/consumer/consumertest v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/consumer/xconsumer v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/extension v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/extension/extensionauth v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/extension/extensionmiddleware v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/extension/xextension v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/internal/telemetry v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pdata/pprofile v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pdata/xpdata v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pipeline v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/receiver v1.73.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/receiver/receivertest v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/collector/receiver/xreceiver v0.167.1-0.20261218190251-85ffb9cdea48 // indirect
	go.opentelemetry.io/otel/log v1.48.0 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	go.yaml.in/yaml/v2 v2.4.5 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/crypto v0.61.0 // indirect
	golang.org/x/net v0.65.0 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/text v0.45.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	google.golang.org/api v0.317.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261118221215-c8830f628b3f // indirect
	google.golang.org/grpc v1.86.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	k8s.io/apimachinery v0.37.3 // indirect
	k8s.io/client-go v0.37.3 // indirect
	k8s.io/klog/v2 v2.140.0 // indirect
	k8s.io/utils v0.0.0-20260626114624-be93311217bd // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/common => ../../internal/common

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal => ../../internal/coreinternal

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry => ../../pkg/resourcetotelemetry

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheusremotewrite => ../../pkg/translator/prometheusremotewrite

retract (
	v0.76.2
	v0.76.1
	v0.65.0
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../pkg/pdatatest

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../pkg/golden

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus => ../../pkg/translator/prometheus

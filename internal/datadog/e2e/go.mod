module github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog/e2e

go 1.26.9

require (
	github.com/open-telemetry/opentelemetry-collector-contrib/connector/datadogconnector v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/exporter/datadogexporter v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor v1.5.0
	github.com/open-telemetry/opentelemetry-collector-contrib/processor/probabilisticsamplerprocessor v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/processor/transformprocessor v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/receiver/dockerstatsreceiver v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/receiver/filelogreceiver v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver v0.166.0
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/connector v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/exporter v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/otelcol v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/otelcol/otelcoltest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/processor v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/processor/batchprocessor v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/processor/memorylimiterprocessor v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/receiver v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/receiver/otlpreceiver v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/service v0.166.1-0.20261203103250-3502ec9ed331
	go.yaml.in/yaml/v4 v4.0.0
)

require (
	cloud.google.com/go/auth v0.24.1-0.20261001053825-dbc26066f70a // indirect
	cloud.google.com/go/auth/oauth2adapt v0.3.0 // indirect
	cloud.google.com/go/compute v1.75.0 // indirect
	cloud.google.com/go/compute/metadata v0.10.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/azcore v1.23.3 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/azidentity v1.15.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/internal v1.13.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/compute/armcompute/v8 v8.4.0 // indirect
	github.com/Azure/azure-sdk-for-go/sdk/resourcemanager/network/armnetwork/v8 v8.0.0 // indirect
	github.com/AzureAD/microsoft-authentication-library-for-go v1.10.1 // indirect
	github.com/Code-Hex/go-generics-cache v1.5.1 // indirect
	github.com/DataDog/agent-payload/v5 v5.0.217 // indirect
	github.com/DataDog/datadog-agent/comp/api/api/def v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/core/config v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/core/configstreamconsumer/def v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/delegatedauth v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/core/flare/builder v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/flare/types v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/hostname/hostnameinterface/def v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/log/def v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/secrets/def v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/secrets/noop-impl v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/core/status v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/tagger/def v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/core/tagger/origindetection v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/tagger/tags v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/tagger/types v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/tagger/utils v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/core/telemetry v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/def v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/forwarder/defaultforwarder v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/forwarder/orchestrator/orchestratorinterface v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/logs-library v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/logs/agent/config v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/otelcol/logsagentpipeline v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/otelcol/logsagentpipeline/logsagentpipelineimpl v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/otelcol/otlp/components/datadogconfig v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/otelcol/otlp/components/exporter/logsagentexporter v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/otelcol/otlp/components/exporter/serializerexporter v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/otelcol/otlp/components/metricsclient v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/serializer/logscompression v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/serializer/metricscompression v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/comp/trace/compression/def v0.85.0 // indirect
	github.com/DataDog/datadog-agent/comp/trace/compression/impl-gzip v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/aggregator/ckey v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/api v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/basic v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/config/create v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/env v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/helper v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/mock v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/model v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/nodetreemodel v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/setup v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/setup/constants v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/setup/generatedsettings v0.0.0-20261028224924-1c255663adbd // indirect
	github.com/DataDog/datadog-agent/pkg/config/structure v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/config/utils v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/fips v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/logs/message v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/logs/sources v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/logs/status/statusinterface v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/logs/status/utils v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/logs/types v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/metrics v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/obfuscate v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/inframetadata v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/attributes v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/logs v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/metrics v0.84.0-devel.0.20261201123825-949f1ac28c4c // indirect
	github.com/DataDog/datadog-agent/pkg/opentelemetry-mapping-go/otlp/rum v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/orchestrator/model v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/orchestrator/util v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/process/util/api v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/proto v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/remoteconfig/state v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/serializer v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/status/health v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/tagger/types v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/tagset v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/template v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/trace v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/trace/log v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/trace/otel v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/trace/stats v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/trace/traceutil v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/backoff v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/buf v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/cgroups v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/compression v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/defaultpaths v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/executable v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/filesystem v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/fxutil v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/hostname/validate v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/hostport v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/http v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/json v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/log v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/option v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/otel v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/pointer v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/quantile v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/scrubber v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/sort v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/startstop v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/statstracker v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/util/system v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/util/winutil v0.84.0-devel.0.20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-agent/pkg/version v0.85.0 // indirect
	github.com/DataDog/datadog-agent/pkg/zstd v0.0.0-20261030015547-4fcf7d423463 // indirect
	github.com/DataDog/datadog-api-client-go/v2 v2.67.0 // indirect
	github.com/DataDog/datadog-go/v5 v5.9.1 // indirect
	github.com/DataDog/go-acl v1.0.1 // indirect
	github.com/DataDog/go-sqllexer v0.2.6 // indirect
	github.com/DataDog/go-tuf v1.1.1-0.5.2 // indirect
	github.com/DataDog/gohai v0.0.0-20230524154621-4316413895ee // indirect
	github.com/DataDog/mmh3 v0.0.0-20210722141835-012dc69a9e49 // indirect
	github.com/DataDog/sketches-go v1.4.8 // indirect
	github.com/DataDog/zstd v1.5.8-0.20260421145859-31a7e515a571 // indirect
	github.com/GoogleCloudPlatform/opentelemetry-operations-go/detectors/gcp v1.39.0 // indirect
	github.com/Masterminds/semver/v3 v3.5.0 // indirect
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/Showmax/go-fqdn v1.0.0 // indirect
	github.com/alecthomas/participle/v2 v2.1.4 // indirect
	github.com/alecthomas/units v0.0.0-20240927000941-0f3dac36c52b // indirect
	github.com/antchfx/xmlquery v1.5.2 // indirect
	github.com/antchfx/xpath v1.3.9 // indirect
	github.com/aws/aws-sdk-go v1.55.8 // indirect
	github.com/aws/aws-sdk-go-v2 v1.48.2 // indirect
	github.com/aws/aws-sdk-go-v2/config v1.33.23 // indirect
	github.com/aws/aws-sdk-go-v2/credentials v1.21.5 // indirect
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.11 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.14 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.14 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.14 // indirect
	github.com/aws/aws-sdk-go-v2/service/ec2 v1.351.0 // indirect
	github.com/aws/aws-sdk-go-v2/service/ecs v1.106.2 // indirect
	github.com/aws/aws-sdk-go-v2/service/elasticache v1.63.3 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.27 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.14 // indirect
	github.com/aws/aws-sdk-go-v2/service/kafka v1.65.5 // indirect
	github.com/aws/aws-sdk-go-v2/service/lightsail v1.66.5 // indirect
	github.com/aws/aws-sdk-go-v2/service/rds v1.130.3 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.14.2 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.39.7 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.44.7 // indirect
	github.com/aws/aws-sdk-go-v2/service/sts v1.53.2 // indirect
	github.com/aws/smithy-go v1.28.11 // indirect
	github.com/bahlo/generic-list-go v0.2.0 // indirect
	github.com/bboreham/go-loser v0.0.0-20230920113527-fcc2c21820a3 // indirect
	github.com/benbjohnson/clock v1.3.5 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/bmatcuk/doublestar/v4 v4.10.7 // indirect
	github.com/brunoscheufler/aws-ecs-metadata-go v0.0.0-20221221133751-67e37ae746cd // indirect
	github.com/buger/jsonparser v1.1.2 // indirect
	github.com/cenkalti/backoff/v4 v4.3.0 // indirect
	github.com/cenkalti/backoff/v5 v5.0.3 // indirect
	github.com/cenkalti/backoff/v7 v7.0.3 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/cihub/seelog v0.0.0-20170130134532-f561c5e57575 // indirect
	github.com/cncf/xds/go v0.0.0-20260202195803-dba9d589def2 // indirect
	github.com/containerd/errdefs v1.0.0 // indirect
	github.com/containerd/errdefs/pkg v0.3.0 // indirect
	github.com/coreos/go-systemd/v22 v22.7.0 // indirect
	github.com/davecgh/go-spew v1.1.2-0.20180830191138-d8f796af33cc // indirect
	github.com/dennwc/varint v1.0.0 // indirect
	github.com/digitalocean/go-metadata v0.0.0-20250129100319-e3650a3df44b // indirect
	github.com/digitalocean/godo v1.229.0 // indirect
	github.com/distribution/reference v0.6.0 // indirect
	github.com/docker/go-connections v0.8.2 // indirect
	github.com/docker/go-units v0.5.0 // indirect
	github.com/dustin/go-humanize v1.1.0 // indirect
	github.com/ebitengine/purego v0.11.3 // indirect
	github.com/edsrzf/mmap-go v1.2.1-0.20241212181136-fad1cd13edbd // indirect
	github.com/elastic/go-grok v0.3.1 // indirect
	github.com/elastic/lunes v0.2.2 // indirect
	github.com/emicklei/go-restful/v3 v3.14.0 // indirect
	github.com/envoyproxy/go-control-plane/envoy v1.40.0 // indirect
	github.com/envoyproxy/protoc-gen-validate v1.3.3 // indirect
	github.com/expr-lang/expr v1.18.1 // indirect
	github.com/facette/natsort v0.0.0-20181210072756-2cd4dd1e2dcb // indirect
	github.com/fatih/color v1.19.0 // indirect
	github.com/felixge/fgprof v0.9.5 // indirect
	github.com/felixge/httpsnoop v1.1.0 // indirect
	github.com/foxboron/go-tpm-keyfiles v0.0.0-20260902202739-8c9c2d1005f4 // indirect
	github.com/fsnotify/fsnotify v1.10.1 // indirect
	github.com/fxamacker/cbor/v2 v2.10.0 // indirect
	github.com/go-kit/log v0.2.1 // indirect
	github.com/go-logfmt/logfmt v0.6.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-ole/go-ole v1.3.0 // indirect
	github.com/go-openapi/analysis v1.0.0 // indirect
	github.com/go-openapi/errors v0.22.9 // indirect
	github.com/go-openapi/jsonpointer v1.0.3 // indirect
	github.com/go-openapi/jsonreference v1.0.3 // indirect
	github.com/go-openapi/loads v0.25.3 // indirect
	github.com/go-openapi/spec v1.0.1 // indirect
	github.com/go-openapi/strfmt v0.27.4 // indirect
	github.com/go-openapi/swag v0.29.2 // indirect
	github.com/go-openapi/swag/cmdutils v0.29.2 // indirect
	github.com/go-openapi/swag/conv v0.29.2 // indirect
	github.com/go-openapi/swag/fileutils v0.29.2 // indirect
	github.com/go-openapi/swag/jsonutils v0.29.2 // indirect
	github.com/go-openapi/swag/loading v0.29.2 // indirect
	github.com/go-openapi/swag/mangling v0.29.2 // indirect
	github.com/go-openapi/swag/netutils v0.29.2 // indirect
	github.com/go-openapi/swag/pools v0.29.2 // indirect
	github.com/go-openapi/swag/stringutils v0.29.2 // indirect
	github.com/go-openapi/swag/typeutils v0.29.2 // indirect
	github.com/go-openapi/swag/yamlutils v0.29.2 // indirect
	github.com/go-openapi/validate v1.0.0 // indirect
	github.com/go-resty/resty/v2 v2.17.2 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/go-zookeeper/zk v1.0.4 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/goccy/go-json v0.12.0 // indirect
	github.com/goccy/go-yaml v1.19.2 // indirect
	github.com/gofrs/flock v0.13.1 // indirect
	github.com/gogo/protobuf v1.3.2 // indirect
	github.com/golang-jwt/jwt/v5 v5.3.1 // indirect
	github.com/golang/groupcache v0.0.0-20241129210726-2c02b8208cf8 // indirect
	github.com/golang/snappy v1.0.0 // indirect
	github.com/google/gnostic-models v0.7.1 // indirect
	github.com/google/go-cmp v0.7.0 // indirect
	github.com/google/go-querystring v1.2.0 // indirect
	github.com/google/go-tpm v0.9.9-0.20260124013517-8f8f42cba0de // indirect
	github.com/google/pprof v0.0.0-20261016150608-1facf8f91b50 // indirect
	github.com/google/s2a-go v0.1.11 // indirect
	github.com/google/uuid v1.6.0 // indirect
	github.com/googleapis/enterprise-certificate-proxy v0.3.23 // indirect
	github.com/googleapis/gax-go/v2 v2.27.0 // indirect
	github.com/gophercloud/gophercloud/v2 v2.15.0 // indirect
	github.com/gorilla/websocket v1.5.4-0.20250319132907-e064f32e3674 // indirect
	github.com/grafana/regexp v0.0.0-20250905093917-f7b3be9d1853 // indirect
	github.com/grpc-ecosystem/grpc-gateway/v2 v2.32.0 // indirect
	github.com/hashicorp/consul/api v1.34.5 // indirect
	github.com/hashicorp/cronexpr v1.1.3 // indirect
	github.com/hashicorp/errwrap v1.1.0 // indirect
	github.com/hashicorp/go-cleanhttp v0.5.2 // indirect
	github.com/hashicorp/go-hclog v1.6.3 // indirect
	github.com/hashicorp/go-immutable-radix v1.3.1 // indirect
	github.com/hashicorp/go-metrics v0.7.0 // indirect
	github.com/hashicorp/go-multierror v1.1.1 // indirect
	github.com/hashicorp/go-retryablehttp v0.7.8 // indirect
	github.com/hashicorp/go-rootcerts v1.1.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/golang-lru v1.0.2 // indirect
	github.com/hashicorp/golang-lru/v2 v2.0.7 // indirect
	github.com/hashicorp/nomad/api v0.0.0-20261016150620-df630b26e78a // indirect
	github.com/hashicorp/serf v0.11.0 // indirect
	github.com/hetznercloud/hcloud-go/v2 v2.52.0 // indirect
	github.com/iancoleman/strcase v0.3.0 // indirect
	github.com/inconshreveable/mousetrap v1.1.0 // indirect
	github.com/ionos-cloud/sdk-go/v6 v6.3.11 // indirect
	github.com/jmespath/go-jmespath v0.4.0 // indirect
	github.com/jonboulle/clockwork v0.5.0 // indirect
	github.com/jpillora/backoff v1.1.0 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/julienschmidt/httprouter v1.3.0 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/klauspost/cpuid/v2 v2.3.0 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/kolo/xmlrpc v0.0.0-20220921171641-a4b6fa1dd06b // indirect
	github.com/kylelemons/godebug v1.1.0 // indirect
	github.com/leodido/go-syslog/v4 v4.6.0 // indirect
	github.com/leodido/ragel-machinery v0.0.0-20190525184631-5f46317e436b // indirect
	github.com/lightstep/go-expohisto v1.0.0 // indirect
	github.com/linode/go-metadata v0.3.1 // indirect
	github.com/linode/linodego v1.69.1 // indirect
	github.com/lufia/plan9stats v0.0.0-20260802145828-341c2f0c90b5 // indirect
	github.com/magefile/mage v1.15.0 // indirect
	github.com/mattn/go-colorable v0.1.16 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/mdlayher/socket v0.8.0 // indirect
	github.com/mdlayher/vsock v1.4.0 // indirect
	github.com/miekg/dns v1.1.73 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/go-homedir v1.1.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/moby/docker-image-spec v1.3.1 // indirect
	github.com/moby/moby/api v1.57.0 // indirect
	github.com/moby/moby/client v0.6.3 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/mohae/deepcopy v0.0.0-20170929034955-c48cc78d4826 // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/mwitkow/go-conntrack v0.0.0-20190716064945-2f068394615f // indirect
	github.com/oklog/ulid/v2 v2.1.2 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/ecsutil v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/common v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/docker v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/exp/metrics v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/gopsutilenv v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/kubelet v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/metadataproviders v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/pdatautil v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/experimentalmetricmetadata v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/expohisto v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl v1.5.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xspanlink v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/sampling v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/winperfcounters v0.166.0 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/processor/deltatocumulativeprocessor v0.166.0 // indirect
	github.com/opencontainers/go-digest v1.0.0 // indirect
	github.com/opencontainers/image-spec v1.1.1 // indirect
	github.com/openshift/api v0.0.0-20251015095338-264e80a2b6e7 // indirect
	github.com/openshift/client-go v0.0.0-20251015124057-db0dee36e235 // indirect
	github.com/oracle/oci-go-sdk/v65 v65.127.0 // indirect
	github.com/outcaste-io/ristretto v0.2.3 // indirect
	github.com/outscale/osc-sdk-go/v2 v2.35.0 // indirect
	github.com/ovh/go-ovh v1.9.0 // indirect
	github.com/pandatix/go-abnf v0.5.5 // indirect
	github.com/patrickmn/go-cache v2.1.0+incompatible // indirect
	github.com/pb33f/go-yaml v0.1.1 // indirect
	github.com/pb33f/jsonpath v0.8.4 // indirect
	github.com/pb33f/libopenapi v0.41.6 // indirect
	github.com/pb33f/ordered-map/v2 v2.3.2 // indirect
	github.com/philhofer/fwd v1.2.0 // indirect
	github.com/pierrec/lz4/v4 v4.1.34 // indirect
	github.com/pkg/browser v0.0.0-20240102092130-5ac0b6a4141c // indirect
	github.com/pkg/errors v0.9.1 // indirect
	github.com/planetscale/vtprotobuf v0.6.1-0.20240319094008-0393e58bdf10 // indirect
	github.com/pmezard/go-difflib v1.0.1-0.20181226105442-5d4384ee4fb2 // indirect
	github.com/power-devops/perfstat v0.0.0-20260916203055-22a1a467d9f0 // indirect
	github.com/prometheus/alertmanager v0.34.1 // indirect
	github.com/prometheus/client_golang v1.25.0 // indirect
	github.com/prometheus/client_golang/exp v0.0.0-20261019101427-217707f26b14 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.74.0 // indirect
	github.com/prometheus/common/assets v0.2.0 // indirect
	github.com/prometheus/exporter-toolkit v0.21.0 // indirect
	github.com/prometheus/otlptranslator v1.0.0 // indirect
	github.com/prometheus/procfs v0.23.0 // indirect
	github.com/prometheus/prometheus v0.316.0 // indirect
	github.com/prometheus/sigv4 v0.5.0 // indirect
	github.com/puzpuzpuz/xsync/v4 v4.5.0 // indirect
	github.com/richardartoul/molecule v1.0.1-0.20240531184615-7ca0df43c0b3 // indirect
	github.com/rs/cors v1.11.1 // indirect
	github.com/scaleway/scaleway-sdk-go v1.39.0 // indirect
	github.com/secure-systems-lab/go-securesystemslib v0.11.1 // indirect
	github.com/shirou/gopsutil/v3 v3.24.5 // indirect
	github.com/shirou/gopsutil/v4 v4.26.11 // indirect
	github.com/shoenig/go-m1cpu v0.1.6 // indirect
	github.com/shurcooL/httpfs v0.0.0-20230704072500-f1e31cf0ba5c // indirect
	github.com/sony/gobreaker/v2 v2.4.0 // indirect
	github.com/spf13/cast v1.10.0 // indirect
	github.com/spf13/cobra v1.10.2 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	github.com/stackitcloud/stackit-sdk-go/core v0.27.1 // indirect
	github.com/stretchr/objx v0.5.3 // indirect
	github.com/tilinna/clock v1.1.0 // indirect
	github.com/tinylib/msgp v1.6.5 // indirect
	github.com/tklauser/go-sysconf v0.4.0 // indirect
	github.com/tklauser/numcpus v0.12.0 // indirect
	github.com/twmb/murmur3 v1.2.2 // indirect
	github.com/ua-parser/uap-go v0.0.0-20251207011819-db9adb27a0b8 // indirect
	github.com/valyala/fastjson v1.6.10 // indirect
	github.com/vultr/govultr/v3 v3.33.2 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	github.com/youmark/pkcs8 v0.0.0-20240726163527-a2c0da244d78 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	github.com/zeebo/xxh3 v1.1.0 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/collector/client v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/component v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/component/componentstatus v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/component/componenttest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configauth v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configcompression v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configgrpc v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/confighttp v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configmiddleware v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/confignet v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configopaque v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configoptional v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configretry v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configstorage v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configtelemetry v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configtls v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/confmap v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/confmap/provider/envprovider v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/confmap/provider/fileprovider v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/confmap/provider/httpprovider v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/confmap/provider/yamlprovider v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/confmap/xconfmap v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/connector/connectortest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/connector/xconnector v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer/consumererror v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer/consumertest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer/xconsumer v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/exporter/exporterhelper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/exporter/exportertest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/exporter/xexporter v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/extensionauth v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/extensioncapabilities v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/extensionmiddleware v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/extensiontest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/xextension v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/featuregate v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/fanoutconsumer v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/memorylimiter v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/sharedcomponent v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/statusutil v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/telemetry v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata/pprofile v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata/testdata v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata/xpdata v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pipeline v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/processor/processorhelper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/processor/processorhelper/xprocessorhelper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/processor/processortest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/processor/xprocessor v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/receiverhelper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/receiverhelper/xreceiverhelper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/receivertest v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/xreceiver v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/scraper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/scraper/scraperhelper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/service/hostcapabilities v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/strmatch v0.0.0-20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/contrib/bridges/otelzap v0.21.0 // indirect
	go.opentelemetry.io/contrib/detectors/akamai v0.0.0-20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/alibaba/ecs v0.0.0-20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/aws/ec2/v2 v2.6.0 // indirect
	go.opentelemetry.io/contrib/detectors/aws/ecs v1.47.0 // indirect
	go.opentelemetry.io/contrib/detectors/aws/eks v1.47.0 // indirect
	go.opentelemetry.io/contrib/detectors/aws/elasticbeanstalk v0.19.0 // indirect
	go.opentelemetry.io/contrib/detectors/aws/lambda v0.72.1-0.20261123093453-857c9bedc28f // indirect
	go.opentelemetry.io/contrib/detectors/azure/azureaks v0.0.0-20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/azure/azureappservice v0.19.0 // indirect
	go.opentelemetry.io/contrib/detectors/azure/azurecontainerapps v0.19.0 // indirect
	go.opentelemetry.io/contrib/detectors/azure/azurefunctions v0.19.0 // indirect
	go.opentelemetry.io/contrib/detectors/azure/azurevm v0.19.1-0.20261116111143-95d7d47ab65a // indirect
	go.opentelemetry.io/contrib/detectors/consul v0.0.0-20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/digitalocean v0.0.0-20261125100424-e9f7990aef3b // indirect
	go.opentelemetry.io/contrib/detectors/docker v0.19.1-0.20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/dynatrace v0.0.0-20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/gcp v1.47.0 // indirect
	go.opentelemetry.io/contrib/detectors/heroku v0.0.0-20261202091459-fa906a78c4cf // indirect
	go.opentelemetry.io/contrib/detectors/hetzner v0.19.0 // indirect
	go.opentelemetry.io/contrib/detectors/ibmcloud/classic v0.0.0-20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/ibmcloud/vpc v0.19.1-0.20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/k8sapi v0.19.1-0.20261123093453-857c9bedc28f // indirect
	go.opentelemetry.io/contrib/detectors/kubeadm v0.19.0 // indirect
	go.opentelemetry.io/contrib/detectors/openshift v0.19.0 // indirect
	go.opentelemetry.io/contrib/detectors/openstack/nova v0.0.0-20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/scaleway v0.0.0-20261106092722-ca27f49bc143 // indirect
	go.opentelemetry.io/contrib/detectors/tencent/cvm v0.0.0-20261123093453-857c9bedc28f // indirect
	go.opentelemetry.io/contrib/detectors/upcloud v0.0.0-20261125100424-e9f7990aef3b // indirect
	go.opentelemetry.io/contrib/detectors/vultr v0.19.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc v0.72.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/httptrace/otelhttptrace v0.72.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.72.0 // indirect
	go.opentelemetry.io/contrib/otelconf v0.27.0 // indirect
	go.opentelemetry.io/contrib/propagators/autoprop v0.72.0 // indirect
	go.opentelemetry.io/contrib/propagators/aws v1.47.0 // indirect
	go.opentelemetry.io/contrib/propagators/b3 v1.47.0 // indirect
	go.opentelemetry.io/contrib/propagators/jaeger v1.47.0 // indirect
	go.opentelemetry.io/contrib/propagators/ot v1.47.0 // indirect
	go.opentelemetry.io/otel v1.47.1-0.20261123090150-69dad8df23be // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc v0.23.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp v0.23.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/prometheus v0.69.0 // indirect
	go.opentelemetry.io/otel/exporters/stdout/stdoutlog v0.23.0 // indirect
	go.opentelemetry.io/otel/exporters/stdout/stdoutmetric v1.47.0 // indirect
	go.opentelemetry.io/otel/exporters/stdout/stdouttrace v1.47.0 // indirect
	go.opentelemetry.io/otel/log v1.47.1-0.20261119094326-34915e1fc1ec // indirect
	go.opentelemetry.io/otel/metric v1.47.1-0.20261119094326-34915e1fc1ec // indirect
	go.opentelemetry.io/otel/sdk v1.47.1-0.20261119094326-34915e1fc1ec // indirect
	go.opentelemetry.io/otel/sdk/log v1.47.0 // indirect
	go.opentelemetry.io/otel/sdk/metric v1.47.1-0.20261112115731-9f099277e0af // indirect
	go.opentelemetry.io/otel/trace v1.47.1-0.20261119094326-34915e1fc1ec // indirect
	go.opentelemetry.io/proto/otlp v1.11.1 // indirect
	go.uber.org/atomic v1.12.0 // indirect
	go.uber.org/dig v1.19.0 // indirect
	go.uber.org/fx v1.24.0 // indirect
	go.uber.org/goleak v1.3.0 // indirect
	go.uber.org/mock v0.6.0 // indirect
	go.uber.org/multierr v1.11.0 // indirect
	go.uber.org/zap v1.28.0 // indirect
	go.uber.org/zap/exp v0.3.0 // indirect
	go.yaml.in/yaml/v2 v2.4.5 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	golang.org/x/crypto v0.59.0 // indirect
	golang.org/x/exp v0.0.0-20261014143641-f0251eb4aa3e // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/term v0.48.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	gonum.org/v1/gonum v0.17.0 // indirect
	google.golang.org/api v0.305.0 // indirect
	google.golang.org/genproto v0.0.0-20261012220534-4341edf3f941 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261019180522-ce908d29299b // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261019180522-ce908d29299b // indirect
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/evanphx/json-patch.v4 v4.13.0 // indirect
	gopkg.in/inf.v0 v0.9.1 // indirect
	gopkg.in/ini.v1 v1.67.2 // indirect
	gopkg.in/yaml.v2 v2.4.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
	k8s.io/api v0.37.3 // indirect
	k8s.io/apimachinery v0.37.3 // indirect
	k8s.io/client-go v0.37.3 // indirect
	k8s.io/klog/v2 v2.140.0 // indirect
	k8s.io/kube-openapi v0.0.0-20260821135717-be32def86098 // indirect
	k8s.io/utils v0.0.0-20261023123148-ca04ba58ecab // indirect
	sigs.k8s.io/json v0.0.0-20260909141634-11ed52e25bc5 // indirect
	sigs.k8s.io/randfill v1.0.0 // indirect
	sigs.k8s.io/structured-merge-diff/v6 v6.4.2 // indirect
	sigs.k8s.io/yaml v1.6.0 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/processor/k8sattributesprocessor => ../../../processor/k8sattributesprocessor

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/pdatautil => ../../pdatautil

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/sharedcomponent => ../../sharedcomponent

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/core/xidutils => ../../../pkg/core/xidutils

replace github.com/open-telemetry/opentelemetry-collector-contrib/processor/deltatocumulativeprocessor => ../../../processor/deltatocumulativeprocessor

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/datadog => ../../datadog

replace github.com/open-telemetry/opentelemetry-collector-contrib/receiver/filelogreceiver => ../../../receiver/filelogreceiver

replace github.com/open-telemetry/opentelemetry-collector-contrib/receiver/dockerstatsreceiver => ../../../receiver/dockerstatsreceiver

replace github.com/open-telemetry/opentelemetry-collector-contrib/processor/transformprocessor => ../../../processor/transformprocessor

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/stanza => ../../../pkg/stanza

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/metadataproviders => ../../metadataproviders

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig => ../../k8sconfig

replace github.com/open-telemetry/opentelemetry-collector-contrib/exporter/datadogexporter => ../../../exporter/datadogexporter

replace github.com/open-telemetry/opentelemetry-collector-contrib/extension/storage => ../../../extension/storage

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl => ../../../pkg/ottl

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../../pkg/pdatatest

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/experimentalmetricmetadata => ../../../pkg/experimentalmetricmetadata

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/docker => ../../docker

replace github.com/open-telemetry/opentelemetry-collector-contrib/receiver/prometheusreceiver => ../../../receiver/prometheusreceiver

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheusremotewrite => ../../../pkg/translator/prometheusremotewrite

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/resourcetotelemetry => ../../../pkg/resourcetotelemetry

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/translator/prometheus => ../../../pkg/translator/prometheus

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/sampling => ../../../pkg/sampling

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../../pkg/golden

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/datadog => ../../../pkg/datadog

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/gopsutilenv => ../../gopsutilenv

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/exp/metrics => ../../exp/metrics

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/common => ../../common

replace github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor => ../../../processor/resourcedetectionprocessor

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/winperfcounters => ../../../pkg/winperfcounters

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/filter => ../../filter

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/ecsutil => ../../aws/ecsutil

replace github.com/open-telemetry/opentelemetry-collector-contrib/receiver/hostmetricsreceiver => ../../../receiver/hostmetricsreceiver

replace github.com/open-telemetry/opentelemetry-collector-contrib/connector/datadogconnector => ../../../connector/datadogconnector

replace github.com/open-telemetry/opentelemetry-collector-contrib/processor/tailsamplingprocessor => ../../../processor/tailsamplingprocessor

replace github.com/open-telemetry/opentelemetry-collector-contrib/exporter/prometheusremotewriteexporter => ../../../exporter/prometheusremotewriteexporter

replace github.com/open-telemetry/opentelemetry-collector-contrib/processor/probabilisticsamplerprocessor => ../../../processor/probabilisticsamplerprocessor

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xk8stest => ../../../pkg/xk8stest

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/coreinternal => ../../coreinternal

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/kubelet => ../../kubelet

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/semconvtest => ../../../pkg/semconvtest

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xprofile => ../../../pkg/ottl/contexts/xprofile

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/expohisto => ../../../pkg/expohisto

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/xottl => ../../../pkg/ottl/xottl

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/ottl/contexts/xspanlink => ../../../pkg/ottl/contexts/xspanlink

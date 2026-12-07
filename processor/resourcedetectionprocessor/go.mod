module github.com/open-telemetry/opentelemetry-collector-contrib/processor/resourcedetectionprocessor

go 1.26.9

require (
	cloud.google.com/go/compute v1.75.0
	cloud.google.com/go/compute/metadata v0.10.0
	github.com/GoogleCloudPlatform/opentelemetry-operations-go/detectors/gcp v1.39.0
	github.com/aws/aws-sdk-go-v2 v1.48.2
	github.com/aws/aws-sdk-go-v2/config v1.33.23
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.11
	github.com/aws/aws-sdk-go-v2/service/ec2 v1.351.0
	github.com/aws/aws-sdk-go-v2/service/ecs v1.106.2
	github.com/aws/smithy-go v1.28.11
	github.com/cenkalti/backoff/v7 v7.0.3
	github.com/google/go-cmp v0.7.0
	github.com/google/uuid v1.6.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/ecsutil v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/metadataproviders v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest v0.166.0
	github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xk8stest v0.166.0
	github.com/shirou/gopsutil/v4 v4.26.10
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/component v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/component/componenttest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/confighttp v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/configopaque v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/configoptional v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/configretry v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/config/configtls v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/confmap v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/consumer v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/consumer/consumertest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/consumer/xconsumer v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/featuregate v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/pdata v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/pdata/pprofile v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/processor v1.72.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/processor/processorhelper v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/processor/processorhelper/xprocessorhelper v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/processor/processortest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/processor/xprocessor v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/receiver/otlpreceiver v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/collector/receiver/receivertest v0.166.1-0.20261203103250-3502ec9ed331
	go.opentelemetry.io/contrib/detectors/akamai v0.0.0-20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/alibaba/ecs v0.0.0-20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/aws/elasticbeanstalk v0.19.0
	go.opentelemetry.io/contrib/detectors/aws/lambda v0.72.1-0.20261123093453-857c9bedc28f
	go.opentelemetry.io/contrib/detectors/azure/azureaks v0.0.0-20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/azure/azureappservice v0.19.0
	go.opentelemetry.io/contrib/detectors/azure/azurecontainerapps v0.19.0
	go.opentelemetry.io/contrib/detectors/azure/azurefunctions v0.19.0
	go.opentelemetry.io/contrib/detectors/azure/azurevm v0.19.1-0.20261116111143-95d7d47ab65a
	go.opentelemetry.io/contrib/detectors/consul v0.0.0-20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/digitalocean v0.0.0-20261125100424-e9f7990aef3b
	go.opentelemetry.io/contrib/detectors/docker v0.19.1-0.20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/dynatrace v0.0.0-20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/heroku v0.0.0-20261202091459-fa906a78c4cf
	go.opentelemetry.io/contrib/detectors/hetzner v0.19.0
	go.opentelemetry.io/contrib/detectors/ibmcloud/classic v0.0.0-20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/ibmcloud/vpc v0.19.1-0.20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/k8sapi v0.19.1-0.20261123093453-857c9bedc28f
	go.opentelemetry.io/contrib/detectors/kubeadm v0.19.0
	go.opentelemetry.io/contrib/detectors/openshift v0.19.0
	go.opentelemetry.io/contrib/detectors/openstack/nova v0.0.0-20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/scaleway v0.0.0-20261106092722-ca27f49bc143
	go.opentelemetry.io/contrib/detectors/tencent/cvm v0.0.0-20261123093453-857c9bedc28f
	go.opentelemetry.io/contrib/detectors/upcloud v0.0.0-20261125100424-e9f7990aef3b
	go.opentelemetry.io/contrib/detectors/vultr v0.19.0
	go.opentelemetry.io/otel v1.47.1-0.20261123090150-69dad8df23be
	go.opentelemetry.io/otel/metric v1.47.1-0.20261119094326-34915e1fc1ec
	go.opentelemetry.io/otel/sdk v1.47.1-0.20261119094326-34915e1fc1ec
	go.opentelemetry.io/otel/sdk/metric v1.47.0
	go.opentelemetry.io/otel/trace v1.47.1-0.20261119094326-34915e1fc1ec
	go.uber.org/goleak v1.3.0
	go.uber.org/multierr v1.11.0
	go.uber.org/zap v1.28.0
	k8s.io/api v0.37.3
	k8s.io/apimachinery v0.37.3
	k8s.io/client-go v0.37.3
)

require (
	cloud.google.com/go/auth v0.24.1-0.20261001053825-dbc26066f70a // indirect
	cloud.google.com/go/auth/oauth2adapt v0.3.0 // indirect
	github.com/Microsoft/go-winio v0.6.4 // indirect
	github.com/Showmax/go-fqdn v1.0.0 // indirect
	github.com/aws/aws-sdk-go-v2/credentials v1.21.5 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.14 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.14 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.14 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.27 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.14 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.14.2 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.39.7 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.44.7 // indirect
	github.com/aws/aws-sdk-go-v2/service/sts v1.53.2 // indirect
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/cespare/xxhash/v2 v2.3.0 // indirect
	github.com/containerd/errdefs v1.0.0 // indirect
	github.com/containerd/errdefs/pkg v0.3.0 // indirect
	github.com/davecgh/go-spew v1.1.2-0.20180830191138-d8f796af33cc // indirect
	github.com/digitalocean/go-metadata v0.0.0-20250129100319-e3650a3df44b // indirect
	github.com/distribution/reference v0.6.0 // indirect
	github.com/docker/go-connections v0.8.2 // indirect
	github.com/docker/go-units v0.5.0 // indirect
	github.com/ebitengine/purego v0.11.2 // indirect
	github.com/emicklei/go-restful/v3 v3.14.0 // indirect
	github.com/fatih/color v1.19.0 // indirect
	github.com/felixge/httpsnoop v1.1.0 // indirect
	github.com/foxboron/go-tpm-keyfiles v0.0.0-20260902202739-8c9c2d1005f4 // indirect
	github.com/fxamacker/cbor/v2 v2.10.0 // indirect
	github.com/go-logr/logr v1.4.4 // indirect
	github.com/go-logr/stdr v1.2.2 // indirect
	github.com/go-ole/go-ole v1.2.6 // indirect
	github.com/go-openapi/jsonpointer v1.0.3 // indirect
	github.com/go-openapi/jsonreference v1.0.3 // indirect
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
	github.com/go-resty/resty/v2 v2.17.2 // indirect
	github.com/go-viper/mapstructure/v2 v2.5.0 // indirect
	github.com/gobwas/glob v1.1.0 // indirect
	github.com/gogo/protobuf v1.3.2 // indirect
	github.com/golang/snappy v1.0.0 // indirect
	github.com/google/gnostic-models v0.7.1 // indirect
	github.com/google/go-tpm v0.9.9-0.20260124013517-8f8f42cba0de // indirect
	github.com/google/s2a-go v0.1.11 // indirect
	github.com/googleapis/enterprise-certificate-proxy v0.3.23 // indirect
	github.com/googleapis/gax-go/v2 v2.27.0 // indirect
	github.com/hashicorp/consul/api v1.34.4 // indirect
	github.com/hashicorp/errwrap v1.1.0 // indirect
	github.com/hashicorp/go-cleanhttp v0.5.2 // indirect
	github.com/hashicorp/go-hclog v1.6.3 // indirect
	github.com/hashicorp/go-immutable-radix v1.3.1 // indirect
	github.com/hashicorp/go-metrics v0.7.0 // indirect
	github.com/hashicorp/go-multierror v1.1.1 // indirect
	github.com/hashicorp/go-rootcerts v1.1.0 // indirect
	github.com/hashicorp/go-version v1.9.0 // indirect
	github.com/hashicorp/golang-lru v1.0.2 // indirect
	github.com/hashicorp/serf v0.11.0 // indirect
	github.com/hetznercloud/hcloud-go/v2 v2.49.0 // indirect
	github.com/json-iterator/go v1.1.12 // indirect
	github.com/klauspost/compress v1.20.5 // indirect
	github.com/knadh/koanf/maps v0.1.3 // indirect
	github.com/knadh/koanf/providers/confmap v1.0.1 // indirect
	github.com/knadh/koanf/v2 v2.4.1 // indirect
	github.com/linode/go-metadata v0.3.1 // indirect
	github.com/lufia/plan9stats v0.0.0-20211012122336-39d0f177ccd0 // indirect
	github.com/mattn/go-colorable v0.1.16 // indirect
	github.com/mattn/go-isatty v0.0.24 // indirect
	github.com/mdlayher/socket v0.8.0 // indirect
	github.com/mdlayher/vsock v1.4.0 // indirect
	github.com/mitchellh/copystructure v1.2.0 // indirect
	github.com/mitchellh/go-homedir v1.1.0 // indirect
	github.com/mitchellh/reflectwalk v1.0.2 // indirect
	github.com/moby/docker-image-spec v1.3.1 // indirect
	github.com/moby/moby/api v1.57.0 // indirect
	github.com/moby/moby/client v0.6.3 // indirect
	github.com/modern-go/concurrent v0.0.0-20180306012644-bacd9c7ef1dd // indirect
	github.com/modern-go/reflect2 v1.0.3-0.20250322232337-35a7c28c31ee // indirect
	github.com/munnerz/goautoneg v0.0.0-20191010083416-a7dc8b61c822 // indirect
	github.com/open-telemetry/opentelemetry-collector-contrib/internal/common v0.166.0 // indirect
	github.com/opencontainers/go-digest v1.0.0 // indirect
	github.com/opencontainers/image-spec v1.1.1 // indirect
	github.com/openshift/api v0.0.0-20251015095338-264e80a2b6e7 // indirect
	github.com/openshift/client-go v0.0.0-20251015124057-db0dee36e235 // indirect
	github.com/pierrec/lz4/v4 v4.1.34 // indirect
	github.com/pmezard/go-difflib v1.0.1-0.20181226105442-5d4384ee4fb2 // indirect
	github.com/power-devops/perfstat v0.0.0-20260805114148-88456608a4f6 // indirect
	github.com/prometheus/client_golang v1.24.1 // indirect
	github.com/prometheus/client_model v0.6.3 // indirect
	github.com/prometheus/common v0.72.0 // indirect
	github.com/prometheus/procfs v0.22.0 // indirect
	github.com/rs/cors v1.11.1 // indirect
	github.com/spf13/pflag v1.0.10 // indirect
	github.com/stretchr/objx v0.5.3 // indirect
	github.com/tklauser/go-sysconf v0.4.0 // indirect
	github.com/tklauser/numcpus v0.12.0 // indirect
	github.com/x448/float16 v0.8.4 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	go.opentelemetry.io/auto/sdk v1.2.2 // indirect
	go.opentelemetry.io/collector/client v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/component/componentstatus v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configauth v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configcompression v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configgrpc v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/configmiddleware v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/config/confignet v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/consumer/consumererror v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/extensionauth v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/extension/extensionmiddleware v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/componentalias v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/sharedcomponent v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/statusutil v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/internal/telemetry v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata/testdata v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pdata/xpdata v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pipeline v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/pipeline/xpipeline v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver v1.72.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/receiverhelper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/receiverhelper/xreceiverhelper v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/collector/receiver/xreceiver v0.166.1-0.20261203103250-3502ec9ed331 // indirect
	go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc v0.72.0 // indirect
	go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp v0.72.0 // indirect
	go.opentelemetry.io/otel/log v1.47.1-0.20261119094326-34915e1fc1ec // indirect
	go.yaml.in/yaml/v2 v2.4.5 // indirect
	go.yaml.in/yaml/v3 v3.0.6 // indirect
	go.yaml.in/yaml/v4 v4.0.0 // indirect
	golang.org/x/crypto v0.59.0 // indirect
	golang.org/x/exp v0.0.0-20261014143641-f0251eb4aa3e // indirect
	golang.org/x/net v0.63.0 // indirect
	golang.org/x/oauth2 v0.38.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.50.0 // indirect
	golang.org/x/term v0.48.0 // indirect
	golang.org/x/text v0.44.0 // indirect
	golang.org/x/time v0.16.0 // indirect
	google.golang.org/api v0.304.0 // indirect
	google.golang.org/genproto v0.0.0-20261012220534-4341edf3f941 // indirect
	google.golang.org/genproto/googleapis/api v0.0.0-20261012220534-4341edf3f941 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20261012220534-4341edf3f941 // indirect
	google.golang.org/grpc v1.85.0 // indirect
	google.golang.org/protobuf v1.36.12 // indirect
	gopkg.in/evanphx/json-patch.v4 v4.13.0 // indirect
	gopkg.in/inf.v0 v0.9.1 // indirect
	k8s.io/klog/v2 v2.140.0 // indirect
	k8s.io/kube-openapi v0.0.0-20260821135717-be32def86098 // indirect
	k8s.io/utils v0.0.0-20261023123148-ca04ba58ecab // indirect
	sigs.k8s.io/json v0.0.0-20260909141634-11ed52e25bc5 // indirect
	sigs.k8s.io/randfill v1.0.0 // indirect
	sigs.k8s.io/structured-merge-diff/v6 v6.4.2 // indirect
	sigs.k8s.io/yaml v1.6.0 // indirect
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/common => ../../internal/common

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/aws/ecsutil => ../../internal/aws/ecsutil

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/metadataproviders => ../../internal/metadataproviders

retract (
	v0.76.2
	v0.76.1
	v0.65.0
)

replace github.com/open-telemetry/opentelemetry-collector-contrib/internal/k8sconfig => ../../internal/k8sconfig

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/golden => ../../pkg/golden

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/pdatatest => ../../pkg/pdatatest

replace github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xk8stest => ../../pkg/xk8stest

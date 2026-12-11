module github.com/open-telemetry/opentelemetry-collector-contrib/pkg/xcompression

go 1.26.0

require (
	github.com/klauspost/compress v1.20.5
	github.com/pierrec/lz4 v2.6.1+incompatible
	github.com/stretchr/testify v1.12.1
	go.opentelemetry.io/collector/config/configcompression v1.73.1-0.20261210221126-e13c5f55ef80
	go.uber.org/goleak v1.3.0
)

require (
	github.com/frankban/quicktest v1.14.6 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
)

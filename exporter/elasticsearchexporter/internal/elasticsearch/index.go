// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package elasticsearch // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/elasticsearchexporter/internal/elasticsearch"

type Index struct {
	Index     string
	Type      string
	Dataset   string
	Namespace string
}

func NewDataStreamIndex(typ, dataset, namespace string) Index {
	return NewDataStreamIndexWithSuffix(typ, dataset, "", namespace)
}

// NewDataStreamIndexWithSuffix builds the index "<typ>-<dataset><datasetSuffix>-<namespace>"
// with a single allocation. The Type, Dataset and Namespace fields are
// substrings of Index.
func NewDataStreamIndexWithSuffix(typ, dataset, datasetSuffix, namespace string) Index {
	index := typ + "-" + dataset + datasetSuffix + "-" + namespace
	datasetStart := len(typ) + 1
	datasetEnd := datasetStart + len(dataset) + len(datasetSuffix)
	return Index{
		Index:     index,
		Type:      index[:len(typ)],
		Dataset:   index[datasetStart:datasetEnd],
		Namespace: index[len(index)-len(namespace):],
	}
}

func (i Index) IsDataStream() bool {
	return i.Type != "" && i.Dataset != "" && i.Namespace != ""
}

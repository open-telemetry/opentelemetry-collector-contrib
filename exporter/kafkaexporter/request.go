// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package kafkaexporter // import "github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter"

import (
	"context"
	"errors"
	"fmt"

	"github.com/twmb/franz-go/pkg/kgo"
	"go.opentelemetry.io/collector/exporter/exporterhelper/xexporterhelper"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/kafkaclient"
	"github.com/open-telemetry/opentelemetry-collector-contrib/exporter/kafkaexporter/internal/kafkarequest"
)

// newRequestConverter builds the converter for the Request-type path.
// It marshals pdata to kgo.Records at request-creation time so the queue
// holds pre-serialized data with a precomputed BytesSize.
//
// Records are not pooled here (unlike the immediate-send exportData path),
// because the queue may hold a request well past the converter's return.
func newRequestConverter[T any](exp *kafkaExporter[T]) xexporterhelper.RequestConverterFunc[T] {
	return func(ctx context.Context, data T) (xexporterhelper.Request, error) {
		if exp.messenger == nil {
			return nil, errors.New("kafkaexporter: not started")
		}
		var records []*kgo.Record
		err := exp.convertData(ctx, data, func(record kgo.Record) {
			records = append(records, &record)
		}, nil)
		if err != nil {
			return nil, err
		}
		return kafkarequest.New(records), nil
	}
}

// newRequestPusher hands the request's records to the producer.
// Headers (config + context-metadata) are applied by ExportData itself,
// matching the immediate-send path behavior.
func newRequestPusher[T any](exp *kafkaExporter[T]) xexporterhelper.RequestConsumeFunc {
	return func(ctx context.Context, req xexporterhelper.Request) error {
		if exp.producer == nil {
			return errors.New("kafkaexporter: not started")
		}
		kr, ok := req.(*kafkarequest.Request)
		if !ok {
			return fmt.Errorf("kafkaexporter: pusher got %T, expected *kafkarequest.Request", req)
		}
		err := exp.producer.ExportData(ctx, kr.Records())
		if err == nil {
			return nil
		}
		if msgTooLarge, ok := errors.AsType[*kafkaclient.MessageTooLargeError](err); ok {
			exp.logger.Error("kafka record exceeds max message size",
				zap.Int("actual_message_bytes", msgTooLarge.RecordBytes),
				zap.Int("max_message_bytes", msgTooLarge.MaxMessageBytes),
			)
		}
		if pe, ok := errors.AsType[*kafkaclient.ProduceError](err); ok {
			if permanentErr := exp.permanentWithoutRetries(pe, err); permanentErr != nil {
				return permanentErr
			}
		}
		return err
	}
}

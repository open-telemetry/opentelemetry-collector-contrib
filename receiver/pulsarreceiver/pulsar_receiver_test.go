// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !aix && !solaris

package pulsarreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/pulsarreceiver"

import (
	"errors"
	"testing"

	"github.com/apache/pulsar-client-go/pulsar"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/consumer/consumertest"
	"go.opentelemetry.io/collector/receiver/receivertest"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/pulsarreceiver/internal/metadata"
)

func Test_newTracesReceiver_err(t *testing.T) {
	c := Config{
		Encoding: defaultEncoding,
	}
	_, err := newTracesReceiver(c, receivertest.NewNopSettings(metadata.Type), defaultTracesUnmarshalers(), consumertest.NewNop())
	assert.Error(t, err)
}

type recordingAckConsumer struct {
	pulsar.Consumer
	messages []pulsar.Message
	err      error
}

func (c *recordingAckConsumer) Ack(message pulsar.Message) error {
	c.messages = append(c.messages, message)
	return c.err
}

func TestAcknowledgeMessage(t *testing.T) {
	ackErr := errors.New("ack failed")
	for name, err := range map[string]error{"success": nil, "failure": ackErr} {
		t.Run(name, func(t *testing.T) {
			core, logs := observer.New(zap.WarnLevel)
			consumer := &recordingAckConsumer{err: err}
			message := &struct{ pulsar.Message }{}

			acknowledgeMessage(consumer, message, zap.New(core))

			require.Len(t, consumer.messages, 1)
			assert.Same(t, message, consumer.messages[0])
			if err == nil {
				assert.Empty(t, logs.All())
				return
			}
			entries := logs.All()
			require.Len(t, entries, 1)
			assert.Equal(t, zap.WarnLevel, entries[0].Level)
			assert.Equal(t, "Failed to acknowledge Pulsar message", entries[0].Message)
			assert.Equal(t, ackErr.Error(), entries[0].ContextMap()["error"])
		})
	}
}

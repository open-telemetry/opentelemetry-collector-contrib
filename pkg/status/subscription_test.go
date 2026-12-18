// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package status

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSubscriptionsSkipInvalidEntries(t *testing.T) {
	agg := NewAggregator(PriorityPermanent)
	events, unsubscribe := agg.Subscribe(ScopeAll, Concise)
	t.Cleanup(unsubscribe)
	<-events // Discard the initial snapshot so the next read verifies notification.
	subList := agg.subscriptions[ScopeAll.toKey()]
	subList.PushFront("unexpected value")
	subList.PushFront((*subscription)(nil))

	agg.notifySubscribers(ScopeAll, agg.aggregateStatus)
	select {
	case event := <-events:
		require.NotNil(t, event)
	default:
		t.Fatal("valid subscriber did not receive an event")
	}

	agg.Close()
	select {
	case _, open := <-events:
		require.False(t, open)
	default:
		t.Fatal("valid subscription was not closed")
	}
}

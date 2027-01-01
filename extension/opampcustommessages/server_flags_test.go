// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opampcustommessages_test

import (
	"testing"

	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/stretchr/testify/require"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/opampcustommessages"
)

type stubHandler struct {
	opampcustommessages.CustomCapabilityHandler
}

type stubSubscriberHandler struct {
	stubHandler
	flagsCh chan protobufs.ServerToAgentFlags
}

func (s *stubSubscriberHandler) EnableServerFlagsChannel() opampcustommessages.CustomCapabilityHandlerWithServerFlags {
	return s
}

func (*stubSubscriberHandler) OnServerFlags(_ protobufs.ServerToAgentFlags) {}

func (s *stubSubscriberHandler) ServerFlags() <-chan protobufs.ServerToAgentFlags {
	return s.flagsCh
}

func TestWithServerFlags(t *testing.T) {
	t.Run("nil handler returns error", func(t *testing.T) {
		got, err := opampcustommessages.WithServerFlags(nil)
		require.Nil(t, got)
		require.ErrorContains(t, err, "handler cannot be nil")
	})

	t.Run("unsupported handler returns error", func(t *testing.T) {
		got, err := opampcustommessages.WithServerFlags(&stubHandler{})
		require.Nil(t, got)
		require.ErrorContains(t, err, "does not support server flags notifications")
	})

	t.Run("subscriber handler returns wrapped handler with ServerFlags channel", func(t *testing.T) {
		ch := make(chan protobufs.ServerToAgentFlags, 1)
		sub := &stubSubscriberHandler{flagsCh: ch}

		got, err := opampcustommessages.WithServerFlags(sub)
		require.NoError(t, err)
		var want <-chan protobufs.ServerToAgentFlags = ch
		require.Equal(t, want, got.ServerFlags())
	})
}

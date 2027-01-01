// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opampcustommessages // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/opampcustommessages"

import (
	"errors"
	"fmt"

	"github.com/open-telemetry/opamp-go/protobufs"
)

// CustomCapabilityHandlerWithServerFlags extends CustomCapabilityHandler with the
// ability to receive ServerToAgentFlags from the OpAMP server.
type CustomCapabilityHandlerWithServerFlags interface {
	CustomCapabilityHandler

	// ServerFlags returns a channel that receives ServerToAgentFlags bitmasks
	// whenever the server sends non-zero flags (such as ServerToAgentFlags_ReportFullState).
	// Like Message(), the channel is never closed; it stops receiving values after Unregister.
	ServerFlags() <-chan protobufs.ServerToAgentFlags
}

// serverFlagsSubscriber is an internal interface implemented by concrete handlers
// created via CustomCapabilityRegistry.Register.
// The methods are exported so that concrete types in other packages can satisfy this interface.
type serverFlagsSubscriber interface {
	CustomCapabilityHandler
	// EnableServerFlagsChannel activates server-flags delivery for this handler and returns
	// a CustomCapabilityHandlerWithServerFlags that exposes the flags channel.
	EnableServerFlagsChannel() CustomCapabilityHandlerWithServerFlags
	// OnServerFlags delivers a non-zero ServerToAgentFlags bitmask to the handler.
	OnServerFlags(flags protobufs.ServerToAgentFlags)
}

// ServerFlagsNotifier is an optional interface that may be implemented by
// CustomCapabilityRegistry implementations to support forwarding
// ServerToAgentFlags to registered handlers.
// Callers should type-assert the registry to this interface before invoking it.
type ServerFlagsNotifier interface {
	// NotifyServerFlags delivers non-zero ServerToAgentFlags to all registered
	// handlers that have opted in via WithServerFlags.
	NotifyServerFlags(flags protobufs.ServerToAgentFlags)
}

// WithServerFlags wraps handler to also implement CustomCapabilityHandlerWithServerFlags,
// enabling the caller to receive ServerToAgentFlags notifications from the OpAMP server.
// handler must have been obtained from CustomCapabilityRegistry.Register.
func WithServerFlags(handler CustomCapabilityHandler) (CustomCapabilityHandlerWithServerFlags, error) {
	if handler == nil {
		return nil, errors.New("handler cannot be nil")
	}

	sub, ok := handler.(serverFlagsSubscriber)
	if !ok {
		return nil, fmt.Errorf("handler %T does not support server flags notifications", handler)
	}

	return sub.EnableServerFlagsChannel(), nil
}

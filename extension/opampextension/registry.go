// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opampextension // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/opampextension"

import (
	"container/list"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/open-telemetry/opamp-go/protobufs"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/opampcustommessages"
)

// customCapabilityClient is a subset of OpAMP client containing only the methods needed for the customCapabilityRegistry.
type customCapabilityClient interface {
	SetCustomCapabilities(customCapabilities *protobufs.CustomCapabilities) error
	SendCustomMessage(message *protobufs.CustomMessage) (messageSendingChannel chan struct{}, err error)
}

type customCapabilityRegistry struct {
	mux                     *sync.Mutex
	capabilityToMsgChannels map[string]*list.List
	handlers                *list.List // all registered customMessageHandler instances
	client                  customCapabilityClient
	logger                  *zap.Logger
}

var _ opampcustommessages.CustomCapabilityRegistry = (*customCapabilityRegistry)(nil)
var _ opampcustommessages.ServerFlagsNotifier = (*customCapabilityRegistry)(nil)

func newCustomCapabilityRegistry(logger *zap.Logger, client customCapabilityClient) *customCapabilityRegistry {
	return &customCapabilityRegistry{
		mux:                     &sync.Mutex{},
		capabilityToMsgChannels: make(map[string]*list.List),
		handlers:                list.New(),
		client:                  client,
		logger:                  logger,
	}
}

// Register implements CustomCapabilityRegistry.Register
func (cr *customCapabilityRegistry) Register(capability string, opts ...opampcustommessages.CustomCapabilityRegisterOption) (opampcustommessages.CustomCapabilityHandler, error) {
	optsStruct := opampcustommessages.DefaultCustomCapabilityRegisterOptions()
	for _, opt := range opts {
		opt(optsStruct)
	}

	cr.mux.Lock()
	defer cr.mux.Unlock()

	capabilities := cr.capabilities()
	if !slices.Contains(capabilities, capability) {
		capabilities = append(capabilities, capability)
	}

	err := cr.client.SetCustomCapabilities(&protobufs.CustomCapabilities{
		Capabilities: capabilities,
	})
	if err != nil {
		return nil, fmt.Errorf("set custom capabilities: %w", err)
	}

	capabilityList := cr.capabilityToMsgChannels[capability]
	if capabilityList == nil {
		capabilityList = list.New()
		cr.capabilityToMsgChannels[capability] = capabilityList
	}

	msgChan := make(chan *protobufs.CustomMessage, optsStruct.MaxQueuedMessages)
	callbackElem := capabilityList.PushBack(msgChan)

	// Chicken-and-egg: removeCapabilityFunc needs handlerElem, handlerElem needs
	// sender, so we create sender first (nil unregister func) and wire it after.
	sender := newCustomMessageHandler(cr, cr.client, capability, msgChan, nil)
	handlerElem := cr.handlers.PushBack(sender)
	sender.unregisterCapabilityFunc = cr.removeCapabilityFunc(capability, callbackElem, handlerElem)

	return sender, nil
}

// ProcessMessage processes a custom message, asynchronously broadcasting it to all registered capability handlers for
// the messages capability.
func (cr customCapabilityRegistry) ProcessMessage(cm *protobufs.CustomMessage) {
	cr.mux.Lock()
	defer cr.mux.Unlock()

	msgChannels, ok := cr.capabilityToMsgChannels[cm.Capability]
	if !ok {
		return
	}

	for node := msgChannels.Front(); node != nil; node = node.Next() {
		msgChan, ok := node.Value.(chan *protobufs.CustomMessage)
		if !ok {
			continue
		}

		// If the channel is full, we will skip sending the message to the receiver.
		// We do this because we don't want a misbehaving component to be able to
		// block the opamp extension, or block other components from receiving messages.
		select {
		case msgChan <- cm:
		default:
		}
	}
}

// removeCapabilityFunc returns a func that removes the custom capability with the given msg channel list element and sender,
// then recalculates and sets the list of custom capabilities on the OpAMP client.
func (cr *customCapabilityRegistry) removeCapabilityFunc(capability string, callbackElement *list.Element, handlerElement *list.Element) func() {
	return func() {
		cr.mux.Lock()
		defer cr.mux.Unlock()

		msgChanList := cr.capabilityToMsgChannels[capability]
		if msgChanList == nil {
			return
		}
		msgChanList.Remove(callbackElement)

		if msgChanList.Front() == nil {
			// Since there are no more callbacks for this capability,
			// this capability is no longer supported
			delete(cr.capabilityToMsgChannels, capability)
		}

		capabilities := cr.capabilities()
		err := cr.client.SetCustomCapabilities(&protobufs.CustomCapabilities{
			Capabilities: capabilities,
		})
		if err != nil {
			// It's OK if we couldn't actually remove the capability, it just means we won't
			// notify the server properly, and the server may send us messages that we have no associated callbacks for.
			cr.logger.Error("Failed to set new capabilities", zap.Error(err))
		}

		cr.handlers.Remove(handlerElement)
	}
}

// NotifyServerFlags delivers non-zero ServerToAgentFlags to all registered handlers
// that have opted into server-flag notifications via opampcustommessages.WithServerFlags.
func (cr *customCapabilityRegistry) NotifyServerFlags(flags protobufs.ServerToAgentFlags) {
	if flags == protobufs.ServerToAgentFlags_ServerToAgentFlags_Unspecified {
		return
	}

	// Snapshot the handler list under the registry lock, then notify outside it.
	// This prevents a lock-order deadlock: Unregister holds unregisteredMux then
	// acquires cr.mux (via removeCapabilityFunc), so we must never hold cr.mux
	// while calling OnServerFlags (which acquires unregisteredMux).
	type onServerFlagsNotifier interface {
		OnServerFlags(protobufs.ServerToAgentFlags)
	}
	cr.mux.Lock()
	var handlers []onServerFlagsNotifier
	for node := cr.handlers.Front(); node != nil; node = node.Next() {
		if h, ok := node.Value.(onServerFlagsNotifier); ok {
			handlers = append(handlers, h)
		}
	}
	cr.mux.Unlock()

	for _, h := range handlers {
		h.OnServerFlags(flags)
	}
}

// capabilities gives the current set of custom capabilities with at least one
// callback registered.
func (cr *customCapabilityRegistry) capabilities() []string {
	return slices.Collect(maps.Keys(cr.capabilityToMsgChannels))
}

type customMessageHandler struct {
	// unregisteredMux protects unregistered, and makes sure that a message cannot be sent
	// on an unregistered capability.
	unregisteredMux *sync.Mutex

	capability               string
	opampClient              customCapabilityClient
	registry                 *customCapabilityRegistry
	sendChan                 <-chan *protobufs.CustomMessage
	unregisterCapabilityFunc func()

	unregistered bool

	// serverFlagsChan is set by EnableServerFlagsChannel and nilled on Unregister so
	// that OnServerFlags never sends to a closed channel.
	serverFlagsChan chan protobufs.ServerToAgentFlags
	// serverFlagsClosedCh holds the same channel but is never nilled, so that
	// ServerFlags() can return a closed (not nil) channel after Unregister.
	serverFlagsClosedCh chan protobufs.ServerToAgentFlags
}

var _ opampcustommessages.CustomCapabilityHandler = (*customMessageHandler)(nil)

func newCustomMessageHandler(
	registry *customCapabilityRegistry,
	opampClient customCapabilityClient,
	capability string,
	sendChan <-chan *protobufs.CustomMessage,
	unregisterCapabilityFunc func(),
) *customMessageHandler {
	return &customMessageHandler{
		unregisteredMux: &sync.Mutex{},

		capability:               capability,
		opampClient:              opampClient,
		registry:                 registry,
		sendChan:                 sendChan,
		unregisterCapabilityFunc: unregisterCapabilityFunc,
	}
}

// Message implements CustomCapabilityHandler.Message
func (c *customMessageHandler) Message() <-chan *protobufs.CustomMessage {
	return c.sendChan
}

// SendMessage implements CustomCapabilityHandler.SendMessage
func (c *customMessageHandler) SendMessage(messageType string, message []byte) (messageSendingChannel chan struct{}, err error) {
	c.unregisteredMux.Lock()
	defer c.unregisteredMux.Unlock()

	if c.unregistered {
		return nil, errors.New("capability has already been unregistered")
	}

	cm := &protobufs.CustomMessage{
		Capability: c.capability,
		Type:       messageType,
		Data:       message,
	}

	return c.opampClient.SendCustomMessage(cm)
}

// Unregister implements CustomCapabilityHandler.Unregister
func (c *customMessageHandler) Unregister() {
	c.unregisteredMux.Lock()
	defer c.unregisteredMux.Unlock()

	if c.unregistered {
		return
	}
	c.unregistered = true

	if c.serverFlagsChan != nil {
		close(c.serverFlagsChan)
		// nil serverFlagsChan so OnServerFlags never sends to the closed channel,
		// but keep serverFlagsClosedCh pointing at it so ServerFlags() returns a
		// closed (non-nil) channel that callers can drain with ok==false.
		c.serverFlagsChan = nil
	}

	c.unregisterCapabilityFunc()
}

// EnableServerFlagsChannel implements opampcustommessages.serverFlagsSubscriber.
// It activates server-flags delivery for this handler and returns a wrapper that
// exposes the flags channel via ServerFlags().
// Calling it multiple times is idempotent: the same underlying channel is reused.
// If called after Unregister, a pre-closed channel is returned so callers never
// block forever on a dead handler.
func (c *customMessageHandler) EnableServerFlagsChannel() opampcustommessages.CustomCapabilityHandlerWithServerFlags {
	c.unregisteredMux.Lock()
	defer c.unregisteredMux.Unlock()

	if c.serverFlagsClosedCh == nil {
		// First call: create the channel (or a pre-closed one if already unregistered).
		if c.unregistered {
			// Handler is gone — give callers a closed channel so ServerFlags()
			// never blocks.
			ch := make(chan protobufs.ServerToAgentFlags)
			close(ch)
			c.serverFlagsClosedCh = ch
			// serverFlagsChan stays nil so OnServerFlags remains a no-op.
		} else {
			// Size-1 buffer + OR-coalescing in OnServerFlags: no flag bit is ever
			// dropped, and consumers only need to wake up once per batch.
			ch := make(chan protobufs.ServerToAgentFlags, 1)
			c.serverFlagsChan = ch
			c.serverFlagsClosedCh = ch
		}
	}

	return &customMessageHandlerWithServerFlags{customMessageHandler: c}
}

// OnServerFlags implements opampcustommessages.serverFlagsSubscriber.
// It delivers a non-zero ServerToAgentFlags bitmask to the handler's flags channel,
// coalescing with any unread value already in the buffer via bitwise OR.
// It is a no-op if EnableServerFlagsChannel has not been called or the handler has
// been unregistered.
//
// The lock is held for the entire drain-then-send sequence so that:
//   - Unregister cannot close the channel between the nil-check and the send.
//   - Concurrent callers serialize, keeping the OR-coalescing atomic.
func (c *customMessageHandler) OnServerFlags(flags protobufs.ServerToAgentFlags) {
	c.unregisteredMux.Lock()
	defer c.unregisteredMux.Unlock()

	ch := c.serverFlagsChan
	if ch == nil {
		return
	}

	// Drain any pending unread bitmask and fold it into the new flags so no
	// bit is ever discarded (size-1 channel means at most one value pending).
	select {
	case prev := <-ch:
		flags |= prev
	default:
	}

	// The channel is now empty; this send is guaranteed to succeed without
	// blocking because the buffer size is 1.
	ch <- flags
}

// customMessageHandlerWithServerFlags wraps customMessageHandler to additionally
// implement opampcustommessages.CustomCapabilityHandlerWithServerFlags.
type customMessageHandlerWithServerFlags struct {
	*customMessageHandler
}

var _ opampcustommessages.CustomCapabilityHandlerWithServerFlags = (*customMessageHandlerWithServerFlags)(nil)

// ServerFlags implements CustomCapabilityHandlerWithServerFlags.ServerFlags.
// Returns the flags channel; after Unregister the channel is closed but non-nil,
// so callers can range over it or check the ok value without blocking forever.
func (c *customMessageHandlerWithServerFlags) ServerFlags() <-chan protobufs.ServerToAgentFlags {
	c.unregisteredMux.Lock()
	defer c.unregisteredMux.Unlock()

	return c.serverFlagsClosedCh
}

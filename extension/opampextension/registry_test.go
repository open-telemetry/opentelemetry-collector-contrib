// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package opampextension

import (
	"errors"
	"sync"
	"testing"

	"github.com/open-telemetry/opamp-go/protobufs"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/opampcustommessages"
)

func TestRegistry_Register(t *testing.T) {
	t.Run("Registers successfully", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"

		client := mockCustomCapabilityClient{
			setCustomCapabilities: func(customCapabilities *protobufs.CustomCapabilities) error {
				require.Equal(t,
					&protobufs.CustomCapabilities{
						Capabilities: []string{capabilityString},
					},
					customCapabilities)
				return nil
			},
		}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		sender, err := registry.Register(capabilityString)
		require.NoError(t, err)
		require.NotNil(t, sender)
	})

	t.Run("Setting capabilities fails", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"
		capabilityErr := errors.New("network error")

		client := mockCustomCapabilityClient{
			setCustomCapabilities: func(_ *protobufs.CustomCapabilities) error {
				return capabilityErr
			},
		}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		sender, err := registry.Register(capabilityString)
		require.Nil(t, sender)
		require.ErrorIs(t, err, capabilityErr)
		require.Empty(t, registry.capabilityToMsgChannels, "Setting capability failed, but callback ended up in the map anyways")
	})
}

func TestRegistry_ProcessMessage(t *testing.T) {
	t.Run("Calls registered callback", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"
		messageType := "steep"
		messageBytes := []byte("blackTea")
		customMessage := &protobufs.CustomMessage{
			Capability: capabilityString,
			Type:       messageType,
			Data:       messageBytes,
		}

		client := mockCustomCapabilityClient{}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		sender, err := registry.Register(capabilityString)
		require.NotNil(t, sender)
		require.NoError(t, err)

		registry.ProcessMessage(customMessage)

		require.Equal(t, customMessage, <-sender.Message())
	})

	t.Run("Skips blocked message channels", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"
		messageType := "steep"
		messageBytes := []byte("blackTea")
		customMessage := &protobufs.CustomMessage{
			Capability: capabilityString,
			Type:       messageType,
			Data:       messageBytes,
		}

		client := mockCustomCapabilityClient{}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		sender, err := registry.Register(capabilityString, opampcustommessages.WithMaxQueuedMessages(0))
		require.NotNil(t, sender)
		require.NoError(t, err)

		// If we did not skip sending on blocked channels, we'd expect this to never return.
		registry.ProcessMessage(customMessage)

		require.Empty(t, sender.Message())
	})

	t.Run("Callback is called only for its own capability", func(t *testing.T) {
		teapotCapabilityString1 := "io.opentelemetry.teapot"
		coffeeMakerCapabilityString2 := "io.opentelemetry.coffeeMaker"

		messageType1 := "steep"
		messageBytes1 := []byte("blackTea")

		messageType2 := "brew"
		messageBytes2 := []byte("blackCoffee")

		customMessageSteep := &protobufs.CustomMessage{
			Capability: teapotCapabilityString1,
			Type:       messageType1,
			Data:       messageBytes1,
		}

		customMessageBrew := &protobufs.CustomMessage{
			Capability: coffeeMakerCapabilityString2,
			Type:       messageType2,
			Data:       messageBytes2,
		}

		client := mockCustomCapabilityClient{}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		teapotSender, err := registry.Register(teapotCapabilityString1)
		require.NotNil(t, teapotSender)
		require.NoError(t, err)

		coffeeMakerSender, err := registry.Register(coffeeMakerCapabilityString2)
		require.NotNil(t, coffeeMakerSender)
		require.NoError(t, err)

		registry.ProcessMessage(customMessageSteep)
		registry.ProcessMessage(customMessageBrew)

		require.Equal(t, customMessageSteep, <-teapotSender.Message())
		require.Empty(t, teapotSender.Message())
		require.Equal(t, customMessageBrew, <-coffeeMakerSender.Message())
		require.Empty(t, coffeeMakerSender.Message())
	})
}

func TestCustomCapability_SendMessage(t *testing.T) {
	t.Run("Sends message", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"
		messageType := "brew"
		messageBytes := []byte("black")

		client := mockCustomCapabilityClient{
			sendCustomMessage: func(message *protobufs.CustomMessage) (chan struct{}, error) {
				require.Equal(t, &protobufs.CustomMessage{
					Capability: capabilityString,
					Type:       messageType,
					Data:       messageBytes,
				}, message)
				return nil, nil
			},
		}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		sender, err := registry.Register(capabilityString)
		require.NoError(t, err)
		require.NotNil(t, sender)

		channel, err := sender.SendMessage(messageType, messageBytes)
		require.NoError(t, err)
		require.Nil(t, channel)
	})
}

func TestCustomCapability_Unregister(t *testing.T) {
	t.Run("Unregistered capability callback is no longer called", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"
		messageType := "steep"
		messageBytes := []byte("blackTea")
		customMessage := &protobufs.CustomMessage{
			Capability: capabilityString,
			Type:       messageType,
			Data:       messageBytes,
		}

		client := mockCustomCapabilityClient{}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		unregisteredSender, err := registry.Register(capabilityString)
		require.NotNil(t, unregisteredSender)
		require.NoError(t, err)

		unregisteredSender.Unregister()

		registry.ProcessMessage(customMessage)

		select {
		case <-unregisteredSender.Message():
			t.Fatalf("Unregistered capability should not be called")
		default: // OK
		}
	})

	t.Run("Unregister is successful even if set capabilities fails", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"
		messageType := "steep"
		messageBytes := []byte("blackTea")
		customMessage := &protobufs.CustomMessage{
			Capability: capabilityString,
			Type:       messageType,
			Data:       messageBytes,
		}

		client := &mockCustomCapabilityClient{}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		unregisteredSender, err := registry.Register(capabilityString)
		require.NotNil(t, unregisteredSender)
		require.NoError(t, err)

		client.setCustomCapabilities = func(_ *protobufs.CustomCapabilities) error {
			return errors.New("failed to set capabilities")
		}

		unregisteredSender.Unregister()

		registry.ProcessMessage(customMessage)

		select {
		case <-unregisteredSender.Message():
			t.Fatalf("Unregistered capability should not be called")
		default: // OK
		}
	})

	t.Run("Does not send if unregistered", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"
		messageType := "steep"
		messageBytes := []byte("blackTea")

		client := mockCustomCapabilityClient{}

		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		unregisteredSender, err := registry.Register(capabilityString)
		require.NotNil(t, unregisteredSender)
		require.NoError(t, err)

		unregisteredSender.Unregister()

		_, err = unregisteredSender.SendMessage(messageType, messageBytes)
		require.ErrorContains(t, err, "capability has already been unregistered")

		select {
		case <-unregisteredSender.Message():
			t.Fatalf("Unregistered capability should not be called")
		default: // OK
		}
	})

	t.Run("Repeated unregister is a no-op and does not panic", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"

		setCapsCalls := 0
		client := mockCustomCapabilityClient{
			setCustomCapabilities: func(_ *protobufs.CustomCapabilities) error {
				setCapsCalls++
				return nil
			},
		}
		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		sender, err := registry.Register(capabilityString)
		require.NoError(t, err)
		require.NotNil(t, sender)

		// Record the call count after Register (1 call expected).
		callsAfterRegister := setCapsCalls

		// First Unregister: should trigger a SetCustomCapabilities call.
		require.NotPanics(t, func() { sender.Unregister() })
		callsAfterFirstUnregister := setCapsCalls

		// Second Unregister: must be a no-op — no additional SetCustomCapabilities call.
		require.NotPanics(t, func() { sender.Unregister() })
		require.Equal(t, callsAfterFirstUnregister, setCapsCalls,
			"second Unregister must not trigger SetCustomCapabilities again")
		_ = callsAfterRegister
	})

	t.Run("Repeated unregister with multiple handlers does not panic and sender2 still works", func(t *testing.T) {
		capabilityString := "io.opentelemetry.teapot"
		messageType := "steep"
		messageBytes := []byte("blackTea")
		customMessage := &protobufs.CustomMessage{
			Capability: capabilityString,
			Type:       messageType,
			Data:       messageBytes,
		}

		client := mockCustomCapabilityClient{}
		registry := newCustomCapabilityRegistry(zap.NewNop(), client)

		sender1, err := registry.Register(capabilityString)
		require.NoError(t, err)
		require.NotNil(t, sender1)

		sender2, err := registry.Register(capabilityString)
		require.NoError(t, err)
		require.NotNil(t, sender2)

		// Double-unregister sender1 — must not panic.
		require.NotPanics(t, func() {
			sender1.Unregister()
			sender1.Unregister()
		})

		// sender2 must still receive messages after sender1 was unregistered twice.
		registry.ProcessMessage(customMessage)
		require.Equal(t, customMessage, <-sender2.Message(),
			"sender2 must still receive messages after sender1 is unregistered twice")

		// Fully clean up sender2.
		require.NotPanics(t, func() {
			sender2.Unregister()
			sender2.Unregister()
		})
	})
}

func TestWithServerFlags(t *testing.T) {
	t.Run("Returns error for nil handler", func(t *testing.T) {
		h, err := opampcustommessages.WithServerFlags(nil)
		require.Nil(t, h)
		require.ErrorContains(t, err, "handler cannot be nil")
	})

	t.Run("Returns error for non-subscriber handler", func(t *testing.T) {
		// A plain mock that implements CustomCapabilityHandler but NOT
		// the internal serverFlagsSubscriber interface.
		type plainHandler struct {
			opampcustommessages.CustomCapabilityHandler
		}
		h, err := opampcustommessages.WithServerFlags(plainHandler{})
		require.Nil(t, h)
		require.ErrorContains(t, err, "does not support server flags notifications")
	})

	t.Run("Returns CustomCapabilityHandlerWithServerFlags for a registered handler", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		withFlags, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)
		require.NotNil(t, withFlags)
		require.NotNil(t, withFlags.ServerFlags())
	})

	t.Run("ServerFlags channel is not closed after Unregister, matching Message()", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		withFlags, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)

		// Leave an unread value pending; Unregister must drop it.
		registry.NotifyServerFlags(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState)

		withFlags.Unregister()

		select {
		case <-withFlags.ServerFlags():
			t.Fatal("flags channel should neither be closed nor deliver values after Unregister")
		case <-withFlags.Message():
			t.Fatal("message channel should neither be closed nor deliver values after Unregister")
		default: // OK: both channels behave the same, no spinning select loop.
		}
	})

	t.Run("Idempotent: calling twice returns the same channel and preserves unread flags", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		wf1, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)

		// Put an unread flag in the channel before the second call.
		registry.NotifyServerFlags(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState)

		wf2, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)

		// Both wrappers must expose the same underlying channel.
		require.Equal(t, wf1.ServerFlags(), wf2.ServerFlags(), "second call should reuse the same channel")

		// The unread flag must still be there, not reset by the second call.
		select {
		case got := <-wf1.ServerFlags():
			require.Equal(t, protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState, got)
		default:
			t.Fatal("unread flag was dropped by the second WithServerFlags call")
		}
	})

	t.Run("After Unregister: returns a non-nil channel that receives nothing", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		handler.Unregister()

		wf, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)
		require.NotNil(t, wf.ServerFlags())

		registry.NotifyServerFlags(protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState)
		select {
		case <-wf.ServerFlags():
			t.Fatal("dead handler should not receive flags")
		default: // OK
		}
	})
}

func TestRegistry_NotifyServerFlags(t *testing.T) {
	reportFull := protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState

	t.Run("Delivers flags to an opted-in handler", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		withFlags, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)

		registry.NotifyServerFlags(reportFull)

		select {
		case got := <-withFlags.ServerFlags():
			require.Equal(t, reportFull, got)
		default:
			t.Fatal("expected flags on channel but got none")
		}
	})

	t.Run("Is a no-op for handlers that did not opt in", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		registry.NotifyServerFlags(reportFull)

		select {
		case <-handler.Message():
			t.Fatal("non-opted-in handler should not receive anything on Message()")
		default: // OK
		}
	})

	t.Run("Is a no-op for ServerToAgentFlags_Unspecified", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		withFlags, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)

		registry.NotifyServerFlags(protobufs.ServerToAgentFlags_ServerToAgentFlags_Unspecified)

		select {
		case <-withFlags.ServerFlags():
			t.Fatal("Unspecified flags should not be delivered")
		default: // OK
		}
	})

	t.Run("Delivers flags to multiple opted-in handlers", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})

		h1, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)
		wf1, err := opampcustommessages.WithServerFlags(h1)
		require.NoError(t, err)

		h2, err := registry.Register("io.opentelemetry.coffeeMaker")
		require.NoError(t, err)
		wf2, err := opampcustommessages.WithServerFlags(h2)
		require.NoError(t, err)

		// h3 is registered but does not opt in.
		_, err = registry.Register("io.opentelemetry.juicer")
		require.NoError(t, err)

		registry.NotifyServerFlags(reportFull)

		select {
		case got := <-wf1.ServerFlags():
			require.Equal(t, reportFull, got)
		default:
			t.Fatal("h1 expected flags")
		}
		select {
		case got := <-wf2.ServerFlags():
			require.Equal(t, reportFull, got)
		default:
			t.Fatal("h2 expected flags")
		}
	})

	t.Run("Does not deliver to unregistered handlers", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		withFlags, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)

		withFlags.Unregister()

		registry.NotifyServerFlags(reportFull)

		select {
		case <-withFlags.ServerFlags():
			t.Fatal("unregistered handler should not receive flags")
		default: // OK
		}
	})

	t.Run("Coalesces multiple flags via bitwise OR when unread", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		withFlags, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)

		f1 := protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportFullState
		f2 := protobufs.ServerToAgentFlags_ServerToAgentFlags_ReportAvailableComponents

		// Two sends while the consumer is not reading — must coalesce, not drop.
		registry.NotifyServerFlags(f1)
		registry.NotifyServerFlags(f2)

		select {
		case got := <-withFlags.ServerFlags():
			require.Equal(t, f1|f2, got, "both flag bits must be present in the coalesced value")
		default:
			t.Fatal("expected coalesced flags on channel")
		}

		// Channel must be empty now — no duplicate wakeup.
		select {
		case <-withFlags.ServerFlags():
			t.Fatal("unexpected second value: should have been coalesced into one")
		default: // OK
		}
	})

	t.Run("Concurrent NotifyServerFlags and Unregister do not race", func(t *testing.T) {
		registry := newCustomCapabilityRegistry(zap.NewNop(), mockCustomCapabilityClient{})
		handler, err := registry.Register("io.opentelemetry.teapot")
		require.NoError(t, err)

		withFlags, err := opampcustommessages.WithServerFlags(handler)
		require.NoError(t, err)

		const iterations = 1000
		var wg sync.WaitGroup
		wg.Add(2)

		go func() {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				registry.NotifyServerFlags(reportFull)
			}
		}()

		go func() {
			defer wg.Done()
			// Unregister midway through to exercise the concurrent unregister path.
			for i := 0; i < iterations/2; i++ {
				registry.NotifyServerFlags(reportFull)
			}
			withFlags.Unregister()
		}()

		wg.Wait()
		// No panic and no data-race report from the race detector — that's the pass condition.
	})
}

type mockCustomCapabilityClient struct {
	sendCustomMessage     func(message *protobufs.CustomMessage) (chan struct{}, error)
	setCustomCapabilities func(customCapabilities *protobufs.CustomCapabilities) error
}

func (m mockCustomCapabilityClient) SetCustomCapabilities(customCapabilities *protobufs.CustomCapabilities) error {
	if m.setCustomCapabilities != nil {
		return m.setCustomCapabilities(customCapabilities)
	}
	return nil
}

func (m mockCustomCapabilityClient) SendCustomMessage(message *protobufs.CustomMessage) (messageSendingChannel chan struct{}, err error) {
	if m.sendCustomMessage != nil {
		return m.sendCustomMessage(message)
	}

	return make(chan struct{}), nil
}

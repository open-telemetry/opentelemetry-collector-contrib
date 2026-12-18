// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudpubsubreceiver

import (
	"testing"

	pubsub "cloud.google.com/go/pubsub/v2/apiv1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/featuregate"
	"google.golang.org/api/option"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/googlecloudpubsubreceiver/internal/metadata"
)

func TestGenerateClientOptions(t *testing.T) {
	setKeepaliveFeatureGate(t, true)
	factory := NewFactory()

	t.Run("defaults", func(t *testing.T) {
		cfg := factory.CreateDefaultConfig().(*Config)
		cfg.ProjectID = "my-project"
		cfg.Subscription = "projects/my-project/subscriptions/otlp-subscription"

		require.NoError(t, cfg.validate())

		gotOptions, closeConnFn, err := generateClientOptions(cfg, "test-user-agent 6789")
		assert.NoError(t, err)
		assert.Empty(t, closeConnFn)

		expectedOptions := []option.ClientOption{
			option.WithUserAgent("test-user-agent 6789"),
		}
		assert.ElementsMatch(t, expectedOptions, requireKeepaliveDialOption(t, gotOptions))
	})

	t.Run("secure custom endpoint", func(t *testing.T) {
		cfg := factory.CreateDefaultConfig().(*Config)
		cfg.ProjectID = "my-project"
		cfg.Subscription = "projects/my-project/subscriptions/otlp-subscription"
		cfg.Endpoint = "defg"

		require.NoError(t, cfg.validate())

		gotOptions, closeConnFn, err := generateClientOptions(cfg, "test-user-agent 4321")
		assert.NoError(t, err)
		assert.Empty(t, closeConnFn)

		expectedOptions := []option.ClientOption{
			option.WithUserAgent("test-user-agent 4321"),
			option.WithEndpoint("defg"),
		}
		assert.ElementsMatch(t, expectedOptions, requireKeepaliveDialOption(t, gotOptions))
	})

	t.Run("insecure endpoint", func(t *testing.T) {
		cfg := factory.CreateDefaultConfig().(*Config)
		cfg.ProjectID = "my-project"
		cfg.Subscription = "projects/my-project/subscriptions/otlp-subscription"
		cfg.Endpoint = "abcd"
		cfg.Insecure = true

		require.NoError(t, cfg.validate())

		gotOptions, closeConnFn, err := generateClientOptions(cfg, "test-user-agent 1234")
		assert.NoError(t, err)
		assert.NotEmpty(t, closeConnFn)
		assert.NoError(t, closeConnFn())

		require.Len(t, gotOptions, 2)
		assert.Equal(t, option.WithUserAgent("test-user-agent 1234"), gotOptions[0])
		assert.IsType(t, option.WithGRPCConn(nil), gotOptions[1])
	})

	t.Run("universe domain", func(t *testing.T) {
		cfg := factory.CreateDefaultConfig().(*Config)
		cfg.ProjectID = "my-sovereign-project"
		cfg.Subscription = "projects/my-sovereign-project/subscriptions/otlp-subscription"
		cfg.UniverseDomain = "apis.example.com"

		require.NoError(t, cfg.validate())

		gotOptions, closeConnFn, err := generateClientOptions(cfg, "")
		assert.NoError(t, err)
		assert.Empty(t, closeConnFn)

		expectedOptions := []option.ClientOption{
			option.WithUniverseDomain("apis.example.com"),
		}
		assert.ElementsMatch(t, expectedOptions, requireKeepaliveDialOption(t, gotOptions))
	})
}

func TestGenerateClientOptionsKeepaliveFeatureGateDisabled(t *testing.T) {
	setKeepaliveFeatureGate(t, false)
	cfg := NewFactory().CreateDefaultConfig().(*Config)
	cfg.ProjectID = "my-project"
	cfg.Subscription = "projects/my-project/subscriptions/otlp-subscription"
	require.NoError(t, cfg.validate())

	gotOptions, closeConnFn, err := generateClientOptions(cfg, "test-user-agent 6789")
	assert.NoError(t, err)
	assert.Empty(t, closeConnFn)

	expectedOptions := []option.ClientOption{
		option.WithUserAgent("test-user-agent 6789"),
	}
	assert.ElementsMatch(t, expectedOptions, gotOptions)
}

func TestKeepaliveDialOptions(t *testing.T) {
	t.Run("feature gate enabled", func(t *testing.T) {
		setKeepaliveFeatureGate(t, true)
		assert.Len(t, keepaliveDialOptions(), 1)
	})

	t.Run("feature gate disabled", func(t *testing.T) {
		setKeepaliveFeatureGate(t, false)
		assert.Empty(t, keepaliveDialOptions())
	})
}

// setKeepaliveFeatureGate sets the receiver.googlecloudpubsub.grpcKeepalive feature gate for the
// duration of the test.
func setKeepaliveFeatureGate(t *testing.T, enabled bool) {
	t.Helper()
	gate := metadata.ReceiverGooglecloudpubsubGrpcKeepaliveFeatureGate
	previouslyEnabled := gate.IsEnabled()
	require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), enabled))
	t.Cleanup(func() {
		require.NoError(t, featuregate.GlobalRegistry().Set(gate.ID(), previouslyEnabled))
	})
}

// requireKeepaliveDialOption asserts that the last option is the gRPC dial option carrying the
// keepalive parameters and returns the remaining options. The dial option wraps a closure, so it
// can't be compared by value; TestReceiverRecoversFromSilentlyDroppedConnection covers its effect.
func requireKeepaliveDialOption(t *testing.T, opts []option.ClientOption) []option.ClientOption {
	t.Helper()
	require.NotEmpty(t, opts)
	assert.IsType(t, option.WithGRPCDialOption(nil), opts[len(opts)-1])
	return opts[:len(opts)-1]
}

func TestNewSubscriberClient(t *testing.T) {
	// The subscriber client checks for credentials during init
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "testdata/gcp-fake-creds.json")

	ctx := t.Context()
	factory := NewFactory()

	t.Run("defaults", func(t *testing.T) {
		cfg := factory.CreateDefaultConfig().(*Config)
		cfg.ProjectID = "my-project"
		cfg.Subscription = "projects/my-project/subscriptions/otlp-subscription"

		require.NoError(t, cfg.validate())

		client, err := newSubscriberClient(ctx, cfg, "test-user-agent 6789")
		assert.NoError(t, err)
		require.NotEmpty(t, client)
		assert.IsType(t, &pubsub.SubscriptionAdminClient{}, client)
		assert.NoError(t, client.Close())
	})

	t.Run("secure custom endpoint", func(t *testing.T) {
		cfg := factory.CreateDefaultConfig().(*Config)
		cfg.ProjectID = "my-project"
		cfg.Subscription = "projects/my-project/subscriptions/otlp-subscription"
		cfg.Endpoint = "xyz"

		require.NoError(t, cfg.validate())

		client, err := newSubscriberClient(ctx, cfg, "test-user-agent 6789")
		assert.NoError(t, err)
		require.NotEmpty(t, client)
		assert.IsType(t, &pubsub.SubscriptionAdminClient{}, client)
		assert.NoError(t, client.Close())
	})

	t.Run("insecure endpoint", func(t *testing.T) {
		cfg := factory.CreateDefaultConfig().(*Config)
		cfg.ProjectID = "my-project"
		cfg.Subscription = "projects/my-project/subscriptions/otlp-subscription"
		cfg.Endpoint = "abc"
		cfg.Insecure = true

		require.NoError(t, cfg.validate())

		client, err := newSubscriberClient(ctx, cfg, "test-user-agent 6789")
		assert.NoError(t, err)
		require.NotEmpty(t, client)
		assert.IsType(t, &wrappedSubscriberClient{}, client)
		assert.NoError(t, client.Close())
	})
}

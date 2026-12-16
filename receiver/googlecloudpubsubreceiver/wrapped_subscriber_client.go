// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package googlecloudpubsubreceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/googlecloudpubsubreceiver"

import (
	"context"
	"fmt"
	"time"

	pubsub "cloud.google.com/go/pubsub/v2/apiv1"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"

	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/googlecloudpubsubreceiver/internal"
	"github.com/open-telemetry/opentelemetry-collector-contrib/receiver/googlecloudpubsubreceiver/internal/metadata"
)

// keepaliveParams enables gRPC keepalive pings so a silently dropped connection is
// detected and the stream is recovered, instead of waiting for the OS TCP keepalive
// (2 hours by default on Linux). This matches cloud.google.com/go/pubsub/v2.NewClient.
// It is a variable so tests can shorten it.
var keepaliveParams = keepalive.ClientParameters{Time: 5 * time.Minute}

// keepaliveDialOptions returns the gRPC dial options enabling keepalive, or none when the
// receiver.googlecloudpubsub.grpcKeepalive feature gate is disabled.
func keepaliveDialOptions() []grpc.DialOption {
	if !metadata.ReceiverGooglecloudpubsubGrpcKeepaliveFeatureGate.IsEnabled() {
		return nil
	}
	return []grpc.DialOption{grpc.WithKeepaliveParams(keepaliveParams)}
}

// wrappedSubscriberClient allows to override the close function
type wrappedSubscriberClient struct {
	internal.SubscriberClient
	closeFn func() error
}

func (c *wrappedSubscriberClient) Close() error {
	if c.closeFn != nil {
		return c.closeFn()
	}
	return c.SubscriberClient.Close()
}

func newSubscriberClient(ctx context.Context, config *Config, userAgent string) (internal.SubscriberClient, error) {
	clientOptions, closeFn, err := generateClientOptions(config, userAgent)
	if err != nil {
		return nil, fmt.Errorf("failed preparing the gRPC client options to PubSub: %w", err)
	}

	client, err := pubsub.NewSubscriptionAdminClient(ctx, clientOptions...)
	if err != nil {
		return nil, fmt.Errorf("failed creating the gRPC client to PubSub: %w", err)
	}

	if closeFn == nil {
		return client, nil
	}

	return &wrappedSubscriberClient{
		SubscriberClient: client,
		closeFn:          closeFn,
	}, nil
}

func generateClientOptions(config *Config, userAgent string) ([]option.ClientOption, func() error, error) {
	var copts []option.ClientOption
	var closeFn func() error

	if userAgent != "" {
		copts = append(copts, option.WithUserAgent(userAgent))
	}
	if config.UniverseDomain != "" {
		copts = append(copts, option.WithUniverseDomain(config.UniverseDomain))
	}
	if config.Endpoint != "" {
		if config.Insecure {
			dialOpts := keepaliveDialOptions()
			if userAgent != "" {
				dialOpts = append(dialOpts, grpc.WithUserAgent(userAgent))
			}
			client, err := grpc.NewClient(config.Endpoint, append(dialOpts, grpc.WithTransportCredentials(insecure.NewCredentials()))...)
			if err != nil {
				return nil, nil, err
			}
			copts = append(copts, option.WithGRPCConn(client))
			closeFn = client.Close // we need to be able to properly close the grpc client otherwise it'll leak goroutines
		} else {
			copts = append(copts, option.WithEndpoint(config.Endpoint))
		}
	}
	// option.WithGRPCDialOption is ignored when option.WithGRPCConn is set, which is why
	// the insecure connection above sets the keepalive on its own dial options.
	if closeFn == nil {
		for _, dialOpt := range keepaliveDialOptions() {
			copts = append(copts, option.WithGRPCDialOption(dialOpt))
		}
	}
	return copts, closeFn, nil
}

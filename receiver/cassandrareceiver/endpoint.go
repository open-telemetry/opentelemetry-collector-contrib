// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package cassandrareceiver // import "github.com/open-telemetry/opentelemetry-collector-contrib/receiver/cassandrareceiver"

import (
	"net"
	"os"
	"strconv"

	"github.com/google/uuid"
)

var otelInstanceIDNamespace = uuid.MustParse("4d63009a-8d0f-11ee-aad7-4c796ed8e320")

type resolvedEndpoint struct {
	host    string
	address string
	port    int64
	seed    string
}

func resolveEndpoint(endpoint string) (resolvedEndpoint, error) {
	host, portText, err := net.SplitHostPort(endpoint)
	if err != nil {
		return resolvedEndpoint{}, err
	}
	port, err := strconv.ParseInt(portText, 10, 64)
	if err != nil {
		return resolvedEndpoint{}, err
	}
	resolved := resolvedEndpoint{host: host, address: host, port: port, seed: endpoint}
	ip := net.ParseIP(host)
	if host == "localhost" || (ip != nil && ip.IsLoopback()) {
		if hostname, err := os.Hostname(); err == nil {
			resolved.address = hostname
			resolved.seed = net.JoinHostPort(hostname, portText)
		}
	}
	return resolved, nil
}

func newServiceInstanceID(seed string) string {
	return uuid.NewSHA1(otelInstanceIDNamespace, []byte(seed)).String()
}

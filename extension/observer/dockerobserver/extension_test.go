// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package dockerobserver

import (
	"encoding/json"
	"net/netip"
	"os"
	"path/filepath"
	"testing"

	ctypes "github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/collector/component"
	"go.uber.org/zap"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer/dockerobserver/internal/metadata"
)

func containerJSON(t *testing.T) ctypes.InspectResponse {
	containerRaw, err := os.ReadFile(filepath.Join("testdata", "container.json"))
	require.NoError(t, err)

	var container ctypes.InspectResponse
	require.NoError(t, json.Unmarshal(containerRaw, &container))
	return container
}

func TestPortTypeToProtocol(t *testing.T) {
	tests := []struct {
		name string
		want observer.Transport
	}{
		{
			name: "tcp",
			want: observer.ProtocolTCP,
		},
		{
			name: "udp",
			want: observer.ProtocolUDP,
		},
		{
			name: "unsupported",
			want: observer.ProtocolUnknown,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, portProtoToTransport(tt.name))
		})
	}
}

func TestContainerNetworkAddress(t *testing.T) {
	tests := []struct {
		name            string
		networkSettings *network.EndpointSettings
		want            string
	}{
		{
			name: "IPv4 address",
			networkSettings: &network.EndpointSettings{
				IPAddress: netip.MustParseAddr("192.0.2.10"),
			},
			want: "192.0.2.10",
		},
		{
			name: "IPv6-only address",
			networkSettings: &network.EndpointSettings{
				GlobalIPv6Address: netip.MustParseAddr("2001:db8::10"),
			},
			want: "2001:db8::10",
		},
		{
			name: "IPv4 address preferred",
			networkSettings: &network.EndpointSettings{
				IPAddress:         netip.MustParseAddr("192.0.2.10"),
				GlobalIPv6Address: netip.MustParseAddr("2001:db8::10"),
			},
			want: "192.0.2.10",
		},
		{
			name:            "no address",
			networkSettings: &network.EndpointSettings{},
		},
		{
			name: "nil network settings",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			networks := map[string]*network.EndpointSettings{"network": tt.networkSettings}
			require.Equal(t, tt.want, containerNetworkAddress(networks))
		})
	}
}

func TestCollectEndpointsDefaultConfig(t *testing.T) {
	factory := NewFactory()
	ext, err := newObserver(zap.NewNop(), factory.CreateDefaultConfig().(*Config))
	require.NoError(t, err)
	require.NotNil(t, ext)

	obvs, ok := ext.(*dockerObserver)
	require.True(t, ok)

	c := containerJSON(t)
	cEndpoints := obvs.containerEndpoints(&c)

	want := []observer.Endpoint{
		{
			ID:     "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c:8080/tcp",
			Target: "172.17.0.2:80",
			Details: &observer.Container{
				Name:        "agitated_wu",
				Image:       "nginx",
				Tag:         "1.17",
				Command:     "nginx -g daemon off;",
				ContainerID: "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
				Transport:   observer.ProtocolTCP,
				Labels: map[string]string{
					"hello":      "world",
					"maintainer": "NGINX Docker Maintainers",
					"mstumpf":    "",
				},
				Port:          80,
				AlternatePort: 8080,
				Host:          "172.17.0.2",
			},
		},
	}

	require.Equal(t, want, cEndpoints)
}

func TestCollectEndpointsAllConfigSettings(t *testing.T) {
	extAllSettings := loadConfig(t, component.NewIDWithName(metadata.Type, "all_settings"))
	ext, err := newObserver(zap.NewNop(), extAllSettings)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obvs := ext.(*dockerObserver)

	c := containerJSON(t)
	cEndpoints := obvs.containerEndpoints(&c)

	want := []observer.Endpoint{
		{
			ID:     "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c:8080/tcp",
			Target: "127.0.0.1:8080",
			Details: &observer.Container{
				Name:        "agitated_wu",
				Image:       "nginx",
				Tag:         "1.17",
				Command:     "nginx -g daemon off;",
				ContainerID: "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
				Transport:   observer.ProtocolTCP,
				Labels: map[string]string{
					"hello":      "world",
					"maintainer": "NGINX Docker Maintainers",
					"mstumpf":    "",
				},
				Port:          8080,
				AlternatePort: 80,
				Host:          "127.0.0.1",
			},
		},
		{
			ID:     "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
			Target: "babc5a6d7af2",
			Details: &observer.Container{
				Name:        "agitated_wu",
				Image:       "nginx",
				Tag:         "1.17",
				Command:     "nginx -g daemon off;",
				ContainerID: "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
				Transport:   observer.ProtocolUnknown,
				Labels: map[string]string{
					"hello":      "world",
					"maintainer": "NGINX Docker Maintainers",
					"mstumpf":    "",
				},
				Host: "babc5a6d7af2",
			},
		},
	}

	require.Equal(t, want, cEndpoints)
}

func TestCollectEndpointsUseHostnameIfPresent(t *testing.T) {
	extUseHostname := loadConfig(t, component.NewIDWithName(metadata.Type, "use_hostname_if_present"))
	ext, err := newObserver(zap.NewNop(), extUseHostname)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obvs := ext.(*dockerObserver)

	c := containerJSON(t)
	cEndpoints := obvs.containerEndpoints(&c)

	want := []observer.Endpoint{
		{
			ID:     "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c:8080/tcp",
			Target: "babc5a6d7af2:80",
			Details: &observer.Container{
				Name:        "agitated_wu",
				Image:       "nginx",
				Tag:         "1.17",
				Command:     "nginx -g daemon off;",
				ContainerID: "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
				Transport:   observer.ProtocolTCP,
				Labels: map[string]string{
					"hello":      "world",
					"maintainer": "NGINX Docker Maintainers",
					"mstumpf":    "",
				},
				Port:          80,
				AlternatePort: 8080,
				Host:          "babc5a6d7af2",
			},
		},
	}

	require.Equal(t, want, cEndpoints)
}

func TestCollectEndpointsUseHostBindings(t *testing.T) {
	extHostBindings := loadConfig(t, component.NewIDWithName(metadata.Type, "use_host_bindings"))
	ext, err := newObserver(zap.NewNop(), extHostBindings)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obvs := ext.(*dockerObserver)

	c := containerJSON(t)
	cEndpoints := obvs.containerEndpoints(&c)

	want := []observer.Endpoint{
		{
			ID:     "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c:8080/tcp",
			Target: "127.0.0.1:8080",
			Details: &observer.Container{
				Name:        "agitated_wu",
				Image:       "nginx",
				Tag:         "1.17",
				Command:     "nginx -g daemon off;",
				ContainerID: "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
				Transport:   observer.ProtocolTCP,
				Labels: map[string]string{
					"hello":      "world",
					"maintainer": "NGINX Docker Maintainers",
					"mstumpf":    "",
				},
				Port:          8080,
				AlternatePort: 80,
				Host:          "127.0.0.1",
			},
		},
	}

	require.Equal(t, want, cEndpoints)
}

func TestCollectEndpointsIncludeAllContainers(t *testing.T) {
	extIncludeAll := loadConfig(t, component.NewIDWithName(metadata.Type, "include_all_containers"))
	ext, err := newObserver(zap.NewNop(), extIncludeAll)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obvs := ext.(*dockerObserver)

	c := containerJSON(t)
	cEndpoints := obvs.containerEndpoints(&c)

	want := []observer.Endpoint{
		{
			ID:     "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c:8080/tcp",
			Target: "172.17.0.2:80",
			Details: &observer.Container{
				Name:        "agitated_wu",
				Image:       "nginx",
				Tag:         "1.17",
				Command:     "nginx -g daemon off;",
				ContainerID: "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
				Transport:   observer.ProtocolTCP,
				Labels: map[string]string{
					"hello":      "world",
					"maintainer": "NGINX Docker Maintainers",
					"mstumpf":    "",
				},
				Port:          80,
				AlternatePort: 8080,
				Host:          "172.17.0.2",
			},
		},
		{
			ID:     "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
			Target: "172.17.0.2",
			Details: &observer.Container{
				Name:        "agitated_wu",
				Image:       "nginx",
				Tag:         "1.17",
				Command:     "nginx -g daemon off;",
				ContainerID: "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
				Transport:   observer.ProtocolUnknown,
				Labels: map[string]string{
					"hello":      "world",
					"maintainer": "NGINX Docker Maintainers",
					"mstumpf":    "",
				},
				Host: "172.17.0.2",
			},
		},
	}

	require.Equal(t, want, cEndpoints)
}

func TestCollectEndpointsIPv6Only(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	config.IncludeAllContainers = true
	ext, err := newObserver(zap.NewNop(), config)
	require.NoError(t, err)

	c := containerJSON(t)
	for _, networkSettings := range c.NetworkSettings.Networks {
		networkSettings.IPAddress = netip.Addr{}
		networkSettings.GlobalIPv6Address = netip.MustParseAddr("2001:db8::30")
	}

	endpoints := ext.(*dockerObserver).containerEndpoints(&c)
	require.Len(t, endpoints, 2)

	tests := []struct {
		name         string
		endpoint     observer.Endpoint
		wantTarget   string
		wantEndpoint string
		wantPort     uint16
	}{
		{
			name:         "port",
			endpoint:     endpoints[0],
			wantTarget:   "[2001:db8::30]:80",
			wantEndpoint: "[2001:db8::30]:80",
			wantPort:     80,
		},
		{
			name:         "container",
			endpoint:     endpoints[1],
			wantTarget:   "2001:db8::30",
			wantEndpoint: "2001:db8::30",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.wantTarget, tt.endpoint.Target)
			details, ok := tt.endpoint.Details.(*observer.Container)
			require.True(t, ok)
			require.Equal(t, "2001:db8::30", details.Host)
			require.Equal(t, tt.wantPort, details.Port)

			env, err := tt.endpoint.Env()
			require.NoError(t, err)
			require.Equal(t, tt.wantEndpoint, env["endpoint"])
			require.Equal(t, "2001:db8::30", env["host"])
			require.Equal(t, string(observer.ContainerType), env["type"])
		})
	}
}

func TestCollectEndpointsIPv6HostBinding(t *testing.T) {
	factory := NewFactory()
	config := factory.CreateDefaultConfig().(*Config)
	config.UseHostBindings = true
	ext, err := newObserver(zap.NewNop(), config)
	require.NoError(t, err)

	tests := []struct {
		name       string
		hostIP     string
		wantHost   string
		wantTarget string
	}{
		{
			name:       "explicit address",
			hostIP:     "2001:db8::40",
			wantHost:   "2001:db8::40",
			wantTarget: "[2001:db8::40]:8080",
		},
		{
			name:       "IPv4 unspecified address",
			hostIP:     "0.0.0.0",
			wantHost:   "127.0.0.1",
			wantTarget: "127.0.0.1:8080",
		},
		{
			name:       "IPv6 unspecified address",
			hostIP:     "::",
			wantHost:   "::1",
			wantTarget: "[::1]:8080",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := containerJSON(t)
			port := network.MustParsePort("80/tcp")
			bindings := c.NetworkSettings.Ports[port]
			require.NotEmpty(t, bindings)
			bindings[0].HostIP = netip.MustParseAddr(tt.hostIP)
			c.NetworkSettings.Ports[port] = bindings

			endpoints := ext.(*dockerObserver).containerEndpoints(&c)
			require.Len(t, endpoints, 1)
			require.Equal(t, tt.wantTarget, endpoints[0].Target)
			details, ok := endpoints[0].Details.(*observer.Container)
			require.True(t, ok)
			require.Equal(t, tt.wantHost, details.Host)
		})
	}
}

func TestCollectEndpointsIgnoreNonHostBindings(t *testing.T) {
	extIgnoreHostBindings := loadConfig(t, component.NewIDWithName(metadata.Type, "ignore_non_host_bindings"))
	ext, err := newObserver(zap.NewNop(), extIgnoreHostBindings)
	require.NoError(t, err)
	require.NotNil(t, ext)

	obvs := ext.(*dockerObserver)

	c := containerJSON(t)
	cEndpoints := obvs.containerEndpoints(&c)

	want := []observer.Endpoint{
		{
			ID:     "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c:8080/tcp",
			Target: "172.17.0.2:80",
			Details: &observer.Container{
				Name:        "agitated_wu",
				Image:       "nginx",
				Tag:         "1.17",
				Command:     "nginx -g daemon off;",
				ContainerID: "babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c",
				Transport:   observer.ProtocolTCP,
				Labels: map[string]string{
					"hello":      "world",
					"maintainer": "NGINX Docker Maintainers",
					"mstumpf":    "",
				},
				Port:          80,
				AlternatePort: 8080,
				Host:          "172.17.0.2",
			},
		},
	}

	require.Equal(t, want, cEndpoints)
}

func TestCollectEndpointsSamePortTCPAndUDP(t *testing.T) {
	obvs, err := newObserver(zap.NewNop(), NewFactory().CreateDefaultConfig().(*Config))
	require.NoError(t, err)

	c := containerJSON(t)
	c.Config.ExposedPorts = network.PortSet{
		network.MustParsePort("53/tcp"): {},
		network.MustParsePort("53/udp"): {},
	}
	c.NetworkSettings.Ports = network.PortMap{}

	endpoints := obvs.(*dockerObserver).containerEndpoints(&c)
	require.Len(t, endpoints, 2)

	ids := map[observer.EndpointID]observer.Transport{}
	for _, endpoint := range endpoints {
		details, ok := endpoint.Details.(*observer.Container)
		require.True(t, ok)
		ids[endpoint.ID] = details.Transport
	}

	require.Equal(t, map[observer.EndpointID]observer.Transport{
		"babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c:53/tcp": observer.ProtocolTCP,
		"babc5a6d7af2a48e7f52e1da26047024dcf98b737e754c9c3459bb84d1e4f80c:53/udp": observer.ProtocolUDP,
	}, ids)
}

func TestContainerNetworkAddress_Sorting(t *testing.T) {
	tests := []struct {
		name     string
		networks map[string]*network.EndpointSettings
		want     string
	}{
		{
			name: "Tie-breaker alphabetical",
			networks: map[string]*network.EndpointSettings{
				"observer-b": {IPAddress: netip.MustParseAddr("172.29.202.2")},
				"observer-a": {IPAddress: netip.MustParseAddr("172.29.201.2")},
			},
			want: "172.29.201.2",
		},
		{
			name: "GwPriority wins",
			networks: map[string]*network.EndpointSettings{
				"observer-b": {IPAddress: netip.MustParseAddr("172.29.202.2"), GwPriority: 10},
				"observer-a": {IPAddress: netip.MustParseAddr("172.29.201.2"), GwPriority: 0},
			},
			want: "172.29.202.2",
		},
		{
			name: "Ignore empty IP",
			networks: map[string]*network.EndpointSettings{
				"observer-a": {IPAddress: netip.Addr{}},
				"observer-b": {IPAddress: netip.MustParseAddr("172.29.202.2")},
			},
			want: "172.29.202.2",
		},
		{
			name:     "No valid networks",
			networks: map[string]*network.EndpointSettings{},
			want:     "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := containerNetworkAddress(tt.networks)
			assert.Equal(t, tt.want, got)
		})
	}
}

// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package observer

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEndpointEnv(t *testing.T) {
	tests := []struct {
		name     string
		endpoint Endpoint
		want     EndpointEnv
	}{
		{
			name: "Pod",
			endpoint: Endpoint{
				ID:     EndpointID("pod_id"),
				Target: "192.68.73.2",
				Details: &Pod{
					Name: "pod_name",
					UID:  "pod-uid",
					Labels: map[string]string{
						"label_key": "label_val",
					},
					Annotations: map[string]string{
						"annotation_1": "value_1",
					},
					Namespace: "pod-namespace",
				},
			},
			want: EndpointEnv{
				"type":     "pod",
				"endpoint": "192.68.73.2",
				"id":       "pod_id",
				"name":     "pod_name",
				"labels": map[string]string{
					"label_key": "label_val",
				},
				"annotations": map[string]string{
					"annotation_1": "value_1",
				},
				"uid":       "pod-uid",
				"namespace": "pod-namespace",
				"host":      "192.68.73.2",
			},
		},
		{
			name: "K8s pod port",
			endpoint: Endpoint{
				ID:     EndpointID("port_id"),
				Target: "192.68.73.2",
				Details: &Port{
					Name: "port_name",
					Pod: Pod{
						Name: "pod_name",
						Labels: map[string]string{
							"label_key": "label_val",
						},
						Annotations: map[string]string{
							"annotation_1": "value_1",
						},
						Namespace: "pod-namespace",
						UID:       "pod-uid",
					},
					Port:           2379,
					Transport:      ProtocolTCP,
					ContainerName:  "test-container",
					ContainerID:    "container-id-123456",
					ContainerImage: "test-app:v1.0.0",
				},
			},
			want: EndpointEnv{
				"type":     "port",
				"endpoint": "192.68.73.2",
				"id":       "port_id",
				"name":     "port_name",
				"port":     uint16(2379),
				"pod": EndpointEnv{
					"name": "pod_name",
					"labels": map[string]string{
						"label_key": "label_val",
					},
					"annotations": map[string]string{
						"annotation_1": "value_1",
					},
					"uid":       "pod-uid",
					"namespace": "pod-namespace",
				},
				"transport":       ProtocolTCP,
				"host":            "192.68.73.2",
				"container_name":  "test-container",
				"container_id":    "container-id-123456",
				"container_image": "test-app:v1.0.0",
			},
		},
		{
			name: "Service",
			endpoint: Endpoint{
				ID:     EndpointID("service_id"),
				Target: "service.namespace",
				Details: &K8sService{
					Name: "service_name",
					UID:  "service-uid",
					Labels: map[string]string{
						"label_key": "label_val",
					},
					Annotations: map[string]string{
						"annotation_1": "value_1",
					},
					Namespace:   "service-namespace",
					ServiceType: "LoadBalancer",
					ClusterIP:   "192.68.73.2",
				},
			},
			want: EndpointEnv{
				"type":     "k8s.service",
				"endpoint": "service.namespace",
				"id":       "service_id",
				"name":     "service_name",
				"labels": map[string]string{
					"label_key": "label_val",
				},
				"annotations": map[string]string{
					"annotation_1": "value_1",
				},
				"uid":          "service-uid",
				"namespace":    "service-namespace",
				"cluster_ip":   "192.68.73.2",
				"service_type": "LoadBalancer",
				"host":         "service.namespace",
			},
		},
		{
			name: "EndpointSlice",
			endpoint: Endpoint{
				ID:     EndpointID("endpointslice_id"),
				Target: "10.0.0.1:8080",
				Details: &K8sEndpointSlice{
					Name:        "service_name-abcde",
					UID:         "slice-uid",
					Namespace:   "service-namespace",
					Address:     "10.0.0.1",
					AddressType: "IPv4",
					Service: K8sService{
						Name: "service_name",
						UID:  "service-uid",
						Labels: map[string]string{
							"label_key": "label_val",
						},
						Annotations: map[string]string{
							"prometheus.io/scrape": "true",
						},
						Namespace:   "service-namespace",
						ServiceType: "ClusterIP",
						ClusterIP:   "10.96.0.1",
					},
					PodName:       "pod-1",
					PodUID:        "pod-uid-1",
					PodNamespace:  "service-namespace",
					NodeName:      "node-1",
					Zone:          "us-east-1a",
					TargetRefKind: "Pod",
					TargetRefName: "pod-1",
					PortName:      "metrics",
					Port:          8080,
					Protocol:      "TCP",
					Ready:         new(true),
					Serving:       new(true),
					Terminating:   new(false),
				},
			},
			want: EndpointEnv{
				"type":         "k8s.endpointslice",
				"endpoint":     "10.0.0.1:8080",
				"id":           "endpointslice_id",
				"host":         "10.0.0.1",
				"namespace":    "service-namespace",
				"address":      "10.0.0.1",
				"address_type": "IPv4",
				"service": EndpointEnv{
					"name": "service_name",
					"uid":  "service-uid",
					"labels": map[string]string{
						"label_key": "label_val",
					},
					"annotations": map[string]string{
						"prometheus.io/scrape": "true",
					},
					"namespace":    "service-namespace",
					"cluster_ip":   "10.96.0.1",
					"service_type": "ClusterIP",
				},
				"pod": EndpointEnv{
					"name":      "pod-1",
					"uid":       "pod-uid-1",
					"namespace": "service-namespace",
				},
				"node_name":       "node-1",
				"zone":            "us-east-1a",
				"target_ref_kind": "Pod",
				"target_ref_name": "pod-1",
				"port_name":       "metrics",
				"port":            uint16(8080),
				"protocol":        "TCP",
				"ready":           true,
				"serving":         true,
				"terminating":     false,
			},
		},
		{
			name: "EndpointSlice IPv6 with nil conditions",
			endpoint: Endpoint{
				ID:     EndpointID("endpointslice_ipv6_id"),
				Target: "[fd00::1]:9090",
				Details: &K8sEndpointSlice{
					Name:        "service_name-v6",
					UID:         "slice-uid-v6",
					Namespace:   "service-namespace",
					Address:     "fd00::1",
					AddressType: "IPv6",
					Service: K8sService{
						Name:      "service_name",
						Namespace: "service-namespace",
					},
					PortName: "http",
					Port:     9090,
					Protocol: "TCP",
				},
			},
			want: EndpointEnv{
				"type":         "k8s.endpointslice",
				"endpoint":     "[fd00::1]:9090",
				"id":           "endpointslice_ipv6_id",
				"host":         "fd00::1",
				"namespace":    "service-namespace",
				"address":      "fd00::1",
				"address_type": "IPv6",
				"service": EndpointEnv{
					"name":         "service_name",
					"uid":          "",
					"labels":       map[string]string(nil),
					"annotations":  map[string]string(nil),
					"namespace":    "service-namespace",
					"cluster_ip":   "",
					"service_type": "",
				},
				"pod": EndpointEnv{
					"name":      "",
					"uid":       "",
					"namespace": "",
				},
				"node_name":       "",
				"zone":            "",
				"target_ref_kind": "",
				"target_ref_name": "",
				"port_name":       "http",
				"port":            uint16(9090),
				"protocol":        "TCP",
				"ready":           nil,
				"serving":         nil,
				"terminating":     nil,
			},
		},
		{
			name: "Host port",
			endpoint: Endpoint{
				ID:     EndpointID("port_id"),
				Target: "127.0.0.1",
				Details: &HostPort{
					ProcessName: "process_name",
					Command:     "./cmd --config config.yaml",
					Port:        2379,
					Transport:   ProtocolUDP,
					IsIPv6:      true,
				},
			},
			want: EndpointEnv{
				"type":         "hostport",
				"endpoint":     "127.0.0.1",
				"id":           "port_id",
				"process_name": "process_name",
				"os":           runtime.GOOS,
				"command":      "./cmd --config config.yaml",
				"is_ipv6":      true,
				"port":         uint16(2379),
				"transport":    ProtocolUDP,
				"host":         "127.0.0.1",
			},
		},
		{
			name: "Container",
			endpoint: Endpoint{
				ID:     EndpointID("container_endpoint_id"),
				Target: "127.0.0.1",
				Details: &Container{
					Name:          "otel-collector",
					Image:         "otel-collector-image",
					Tag:           "1.0.0",
					Port:          2379,
					AlternatePort: 2380,
					Command:       "./cmd --config config.yaml",
					ContainerID:   "abcdefg123456",
					Host:          "127.0.0.1",
					Transport:     ProtocolTCP,
					Labels: map[string]string{
						"label_key": "label_val",
					},
				},
			},
			want: EndpointEnv{
				"type":           "container",
				"id":             "container_endpoint_id",
				"name":           "otel-collector",
				"image":          "otel-collector-image",
				"tag":            "1.0.0",
				"port":           uint16(2379),
				"alternate_port": uint16(2380),
				"command":        "./cmd --config config.yaml",
				"container_id":   "abcdefg123456",
				"host":           "127.0.0.1",
				"transport":      ProtocolTCP,
				"labels": map[string]string{
					"label_key": "label_val",
				},
				"endpoint": "127.0.0.1",
			},
		},
		{
			name: "Kubernetes Node",
			endpoint: Endpoint{
				ID:     EndpointID("k8s_node_endpoint_id"),
				Target: "127.0.0.1:1234",
				Details: &K8sNode{
					Name:        "a-k8s-node",
					UID:         "a-k8s-node-uid",
					Hostname:    "a-k8s-node-hostname",
					ExternalIP:  "1.2.3.4",
					InternalIP:  "127.0.0.1",
					ExternalDNS: "an-external-dns",
					InternalDNS: "an-internal-dns",
					Annotations: map[string]string{
						"annotation_key": "annotation_val",
					},
					Labels: map[string]string{
						"label_key": "label_val",
					},
					KubeletEndpointPort: 1234,
				},
			},
			want: EndpointEnv{
				"type":                  "k8s.node",
				"id":                    "k8s_node_endpoint_id",
				"name":                  "a-k8s-node",
				"uid":                   "a-k8s-node-uid",
				"hostname":              "a-k8s-node-hostname",
				"endpoint":              "127.0.0.1:1234",
				"external_dns":          "an-external-dns",
				"external_ip":           "1.2.3.4",
				"internal_dns":          "an-internal-dns",
				"internal_ip":           "127.0.0.1",
				"kubelet_endpoint_port": uint16(1234),
				"annotations": map[string]string{
					"annotation_key": "annotation_val",
				},
				"labels": map[string]string{
					"label_key": "label_val",
				},
				"host": "127.0.0.1",
				"port": "1234",
			},
		},
		{
			// This is an invalid test case, to ensure "port" keeps the original value and
			// isn't overwritten by a port parsed from the "Target". The two ports shouldn't mismatch
			// if they're exposed in both places.
			name: "K8s pod port - conflicting ports",
			endpoint: Endpoint{
				ID:     EndpointID("port_id"),
				Target: "192.68.73.2:4321",
				Details: &Port{
					Name: "port_name",
					Pod: Pod{
						Name: "pod_name",
						Labels: map[string]string{
							"label_key": "label_val",
						},
						Annotations: map[string]string{
							"annotation_1": "value_1",
						},
						Namespace: "pod-namespace",
						UID:       "pod-uid",
					},
					Port:           2379,
					Transport:      ProtocolTCP,
					ContainerName:  "test-container",
					ContainerID:    "container-id-123456",
					ContainerImage: "test-app:v1.0.0",
				},
			},
			want: EndpointEnv{
				"type":     "port",
				"endpoint": "192.68.73.2:4321",
				"id":       "port_id",
				"name":     "port_name",
				"port":     uint16(2379),
				"pod": EndpointEnv{
					"name": "pod_name",
					"labels": map[string]string{
						"label_key": "label_val",
					},
					"annotations": map[string]string{
						"annotation_1": "value_1",
					},
					"uid":       "pod-uid",
					"namespace": "pod-namespace",
				},
				"transport":       ProtocolTCP,
				"host":            "192.68.73.2",
				"container_name":  "test-container",
				"container_id":    "container-id-123456",
				"container_image": "test-app:v1.0.0",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.endpoint.Env()
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

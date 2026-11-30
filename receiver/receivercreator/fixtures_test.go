// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package receivercreator

import (
	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
)

var pod = observer.Pod{
	UID:       "uid-1",
	Namespace: "default",
	Name:      "pod-1",
	Labels: map[string]string{
		"app":    "redis",
		"region": "west-1",
	},
	Annotations: map[string]string{
		"scrape": "true",
	},
}

var podEndpoint = observer.Endpoint{
	ID:      "pod-1",
	Target:  "localhost",
	Details: &pod,
}

var service = observer.K8sService{
	UID:       "uid-1",
	Namespace: "default",
	Name:      "service-1",
	Labels: map[string]string{
		"app":    "redis2",
		"region": "west-1",
	},
	Annotations: map[string]string{
		"scrape": "true",
	},
}

var serviceEndpoint = observer.Endpoint{
	ID:      "service-1",
	Target:  "localhost",
	Details: &service,
}

var endpointSliceEndpoint = observer.Endpoint{
	ID:     "k8s_observer/default/service-1/10.0.0.1:8080/TCP/metrics",
	Target: "10.0.0.1:8080",
	Details: &observer.K8sEndpointSlice{
		Name:        "service-1-abcde",
		UID:         "slice-uid-1",
		Namespace:   "default",
		Address:     "10.0.0.1",
		AddressType: "IPv4",
		Service: observer.K8sService{
			UID:       "uid-1",
			Namespace: "default",
			Name:      "service-1",
			Labels: map[string]string{
				"app":    "redis2",
				"region": "west-1",
			},
			Annotations: map[string]string{
				"prometheus.io/scrape": "true",
				"prometheus.io/port":   "8080",
			},
			ClusterIP:   "10.96.0.1",
			ServiceType: "ClusterIP",
		},
		PodName:       "pod-1",
		PodUID:        "pod-uid-1",
		PodNamespace:  "default",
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
}

var endpointSliceEndpointUDP = observer.Endpoint{
	ID:     "k8s_observer/default/service-1/10.0.0.1:8080/UDP/metrics-udp",
	Target: "10.0.0.1:8080",
	Details: &observer.K8sEndpointSlice{
		Name:        "service-1-abcde",
		UID:         "slice-uid-1",
		Namespace:   "default",
		Address:     "10.0.0.1",
		AddressType: "IPv4",
		Service: observer.K8sService{
			UID:       "uid-1",
			Namespace: "default",
			Name:      "service-1",
			Labels: map[string]string{
				"app":    "redis2",
				"region": "west-1",
			},
			Annotations: map[string]string{
				"prometheus.io/scrape": "true",
				"prometheus.io/port":   "8080",
			},
			ClusterIP:   "10.96.0.1",
			ServiceType: "ClusterIP",
		},
		PodName:       "pod-1",
		PodUID:        "pod-uid-1",
		PodNamespace:  "default",
		NodeName:      "node-1",
		Zone:          "us-east-1a",
		TargetRefKind: "Pod",
		TargetRefName: "pod-1",
		PortName:      "metrics-udp",
		Port:          8080,
		Protocol:      "UDP",
		Ready:         new(true),
		Serving:       new(true),
		Terminating:   new(false),
	},
}

var endpointSliceEndpointNilConditions = observer.Endpoint{
	ID:     "k8s_observer/default/service-1/[fd00::1]:9090/TCP/metrics",
	Target: "[fd00::1]:9090",
	Details: &observer.K8sEndpointSlice{
		Name:        "service-1-v6",
		UID:         "slice-uid-2",
		Namespace:   "default",
		Address:     "fd00::1",
		AddressType: "IPv6",
		Service: observer.K8sService{
			UID:       "uid-1",
			Namespace: "default",
			Name:      "service-1",
			Annotations: map[string]string{
				"prometheus.io/scrape": "true",
			},
		},
		PortName: "metrics",
		Port:     9090,
		Protocol: "TCP",
	},
}

var portEndpoint = observer.Endpoint{
	ID:     "port-1",
	Target: "localhost:1234",
	Details: &observer.Port{
		Name:           "http",
		Pod:            pod,
		Port:           1234,
		Transport:      observer.ProtocolTCP,
		ContainerName:  "container-1",
		ContainerID:    "container-id-1",
		ContainerImage: "redis:latest",
	},
}

var config = `
int_field: 20`

var portEndpointWithHints = observer.Endpoint{
	ID:     "namespace/pod-2-UID/redis(6379)",
	Target: "1.2.3.4:6379",
	Details: &observer.Port{
		Name: "redis", Pod: observer.Pod{
			Name:      "pod-2",
			Namespace: "default",
			UID:       "pod-2-UID",
			Labels:    map[string]string{"env": "prod"},
			Annotations: map[string]string{
				otelMetricsHints + "/enabled": "true",
				otelMetricsHints + "/scraper": "with_endpoint",
				otelMetricsHints + "/config":  config,
			},
		},
		Port:           6379,
		ContainerName:  "redis",
		ContainerID:    "container-id-redis",
		ContainerImage: "redis:6.0",
	},
}

var podContainerEndpointWithHints = observer.Endpoint{
	ID:     "namespace/pod-2-UID/redis(6379)",
	Target: "1.2.3.4:6379",
	Details: &observer.PodContainer{
		Image: "redis",
		Name:  "redis", Pod: observer.Pod{
			Name:      "pod-2",
			Namespace: "default",
			UID:       "pod-2-UID",
			Labels:    map[string]string{"env": "prod"},
			Annotations: map[string]string{
				otelLogsHints + "/enabled": "true",
			},
		},
	},
}

var hostportEndpoint = observer.Endpoint{
	ID:     "port-1",
	Target: "localhost:1234",
	Details: &observer.HostPort{
		ProcessName: "splunk",
		Command:     "./splunk",
		Port:        1234,
		Transport:   observer.ProtocolTCP,
	},
}

var container = observer.Container{
	Name:          "otel-agent",
	Image:         "otelcol",
	Port:          8080,
	AlternatePort: 80,
	Transport:     observer.ProtocolTCP,
	Command:       "otelcol -c",
	Host:          "localhost",
	ContainerID:   "abc123",
	Labels: map[string]string{
		"env":    "prod",
		"region": "east-1",
	},
}

var containerEndpoint = observer.Endpoint{
	ID:      "container-1",
	Target:  "localhost:1234",
	Details: &container,
}

var k8sNodeEndpoint = observer.Endpoint{
	ID:     "k8s.node-1",
	Target: "2.3.4.5",
	Details: &observer.K8sNode{
		Annotations: map[string]string{
			"node.alpha.kubernetes.io/ttl":                           "0",
			"volumes.kubernetes.io/controller-managed-attach-detach": "true",
		},
		ExternalDNS:         "an.external.dns",
		ExternalIP:          "1.2.3.4",
		Hostname:            "a.hostname",
		InternalDNS:         "an.internal.dns",
		InternalIP:          "2.3.4.5",
		KubeletEndpointPort: 10250,
		Labels: map[string]string{
			"kubernetes.io/arch": "amd64",
			"kubernetes.io/os":   "linux",
		},
		Name: "a.name",
		UID:  "b344f2a7-1ec1-40f0-8557-8a9bfd8b6f99",
	},
}

var unsupportedEndpoint = observer.Endpoint{
	ID:      "endpoint-1",
	Target:  "localhost:1234",
	Details: nil,
}

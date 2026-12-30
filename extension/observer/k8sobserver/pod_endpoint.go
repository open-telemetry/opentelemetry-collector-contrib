// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobserver // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer/k8sobserver"

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	v1 "k8s.io/api/core/v1"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
)

// The kinds of a container, by where the pod spec declares it.
const (
	containerKindApp       = "app"
	containerKindEphemeral = "ephemeral"
	containerKindSidecar   = "sidecar"
)

// podEndpointOptions selects the containers of a pod that get endpoints, next to its app
// containers.
type podEndpointOptions struct {
	// sidecarContainers also reports the native sidecars of a pod, which are init containers having restartPolicy Always.
	sidecarContainers bool
	// ephemeralContainers also reports the ephemeral containers of a pod.
	ephemeralContainers bool
}

// convertPodToEndpoints converts a pod instance into a slice of endpoints. The endpoints
// include the pod itself as well as an endpoint for each container port that is mapped
// to a container that is in a running state.
func convertPodToEndpoints(idNamespace string, pod *v1.Pod, opts podEndpointOptions) []observer.Endpoint {
	podID := observer.EndpointID(fmt.Sprintf("%s/%s", idNamespace, pod.UID))
	podIP := pod.Status.PodIP

	podDetails := observer.Pod{
		UID:         string(pod.UID),
		Annotations: pod.Annotations,
		Labels:      pod.Labels,
		Name:        pod.Name,
		Namespace:   pod.Namespace,
	}

	// Return no endpoints if the Pod is not running
	if pod.Status.Phase != v1.PodRunning {
		return nil
	}

	endpoints := []observer.Endpoint{{
		ID:      podID,
		Target:  podIP,
		Details: &podDetails,
	}}

	// Map of running containers by name.
	runningContainers := map[string]runningContainer{}

	for _, statuses := range [][]v1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for i := range statuses {
			container := &statuses[i]
			if container.State.Running != nil {
				runningContainers[container.Name] = containerIDWithRuntime(container)
			}
		}
	}

	appendContainer := func(name, image, kind string, rc runningContainer) {
		endpoints = append(endpoints, observer.Endpoint{
			ID:     observer.EndpointID(fmt.Sprintf("%s/%s", podID, name)),
			Target: podIP,
			Details: &observer.PodContainer{
				Name:        name,
				ContainerID: rc.ID,
				Image:       image,
				Kind:        kind,
				Pod:         podDetails,
			},
		})
	}

	appendContainerAndPorts := func(container *v1.Container, kind string) {
		rc, ok := runningContainers[container.Name]
		if !ok {
			return
		}
		appendContainer(container.Name, container.Image, kind, rc)

		// Create endpoint for each named container port.
		for _, port := range container.Ports {
			endpointID := observer.EndpointID(
				fmt.Sprintf(
					"%s/%s(%d)", podID, port.Name, port.ContainerPort,
				),
			)
			endpoints = append(endpoints, observer.Endpoint{
				ID:     endpointID,
				Target: net.JoinHostPort(podIP, strconv.Itoa(int(port.ContainerPort))),
				Details: &observer.Port{
					Pod:            podDetails,
					Name:           port.Name,
					Port:           uint16(port.ContainerPort),
					Transport:      getTransport(port.Protocol),
					ContainerName:  container.Name,
					ContainerID:    rc.ID,
					ContainerImage: container.Image,
				},
			})
		}
	}

	// Native sidecars are init containers with restartPolicy Always; they run for the pod's lifetime.
	if opts.sidecarContainers {
		for i := range pod.Spec.InitContainers {
			container := &pod.Spec.InitContainers[i]
			if container.RestartPolicy != nil && *container.RestartPolicy == v1.ContainerRestartPolicyAlways {
				appendContainerAndPorts(container, containerKindSidecar)
			}
		}
	}
	for i := range pod.Spec.Containers {
		appendContainerAndPorts(&pod.Spec.Containers[i], containerKindApp)
	}

	// Ephemeral containers cannot have ports, so they get no port endpoints.
	if opts.ephemeralContainers {
		for i := range pod.Spec.EphemeralContainers {
			container := &pod.Spec.EphemeralContainers[i].EphemeralContainerCommon
			for j := range pod.Status.EphemeralContainerStatuses {
				status := &pod.Status.EphemeralContainerStatuses[j]
				if status.Name == container.Name && status.State.Running != nil {
					appendContainer(container.Name, container.Image, containerKindEphemeral, containerIDWithRuntime(status))
					break
				}
			}
		}
	}

	return endpoints
}

func getTransport(protocol v1.Protocol) observer.Transport {
	switch protocol {
	case v1.ProtocolTCP:
		return observer.ProtocolTCP
	case v1.ProtocolUDP:
		return observer.ProtocolUDP
	}
	return observer.ProtocolUnknown
}

// containerIDWithRuntime parses the container ID to get the actual ID string
func containerIDWithRuntime(c *v1.ContainerStatus) runningContainer {
	cID := c.ContainerID
	if cID != "" {
		parts := strings.Split(cID, "://")
		if len(parts) == 2 {
			return runningContainer{parts[1], parts[0]}
		}
	}
	return runningContainer{}
}

type runningContainer struct {
	ID      string
	Runtime string
}

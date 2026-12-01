// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobserver // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer/k8sobserver"

import (
	"cmp"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"

	"go.uber.org/zap"
	v1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/client-go/tools/cache"

	"github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer"
)

// listEndpointSliceEndpoints ranges over all EndpointSlice stores and joins each slice
// with its backing Service at list time.
// shortcut: rebuilds slice endpoints every tick; memoize per slice ResourceVersion+Service ResourceVersion if profiling shows cost on very large clusters.
func listEndpointSliceEndpoints(
	idNamespace, node string,
	sliceStores, serviceStores []cache.Store,
	logger *zap.Logger,
) []observer.Endpoint {
	var allSlices []*discoveryv1.EndpointSlice
	for _, store := range sliceStores {
		for _, obj := range store.List() {
			allSlices = append(allSlices, obj.(*discoveryv1.EndpointSlice))
		}
	}

	// Sort deterministically by namespace then slice name so first-wins
	// deduplication is independent of store iteration order.
	slices.SortFunc(allSlices, func(a, b *discoveryv1.EndpointSlice) int {
		if c := cmp.Compare(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})

	deduped := make(map[observer.EndpointID]observer.Endpoint)
	for _, slice := range allSlices {
		serviceName := slice.Labels[discoveryv1.LabelServiceName]
		if serviceName == "" {
			continue
		}
		// Skip until the Service is present in the cache to avoid startup flaps
		// and guarantee Service metadata is populated.
		svc := lookupService(serviceStores, slice.Namespace+"/"+serviceName, logger)
		if svc == nil || !sliceMatchesServiceOwner(slice, svc) {
			continue
		}
		// Emit only the Service's primary IP family; v1.IPFamily and AddressType share values.
		family := discoveryv1.AddressTypeIPv4
		if len(svc.Spec.IPFamilies) > 0 {
			family = discoveryv1.AddressType(svc.Spec.IPFamilies[0])
		}
		if slice.AddressType != family {
			continue
		}
		for _, endpoint := range convertEndpointSlice(idNamespace, node, slice, svc) {
			if _, seen := deduped[endpoint.ID]; !seen {
				deduped[endpoint.ID] = endpoint
			}
		}
	}

	return slices.SortedFunc(maps.Values(deduped), func(a, b observer.Endpoint) int {
		return cmp.Compare(a.ID, b.ID)
	})
}

func convertEndpointSlice(
	idNamespace, node string,
	slice *discoveryv1.EndpointSlice,
	svc *v1.Service,
) []observer.Endpoint {
	svcDetails := observer.K8sService{
		UID:         string(svc.UID),
		Annotations: svc.Annotations,
		Labels:      svc.Labels,
		Name:        svc.Name,
		Namespace:   svc.Namespace,
		ClusterIP:   svc.Spec.ClusterIP,
		ServiceType: string(svc.Spec.Type),
	}

	var endpoints []observer.Endpoint
	for i := range slice.Endpoints {
		ep := &slice.Endpoints[i]
		if !isEndpointEligible(ep) {
			continue
		}
		if node != "" && (ep.NodeName == nil || *ep.NodeName != node) {
			continue
		}

		var nodeName string
		if ep.NodeName != nil {
			nodeName = *ep.NodeName
		}

		var podName, podUID, podNamespace string
		if ep.TargetRef != nil && ep.TargetRef.Kind == "Pod" {
			podName, podUID, podNamespace = ep.TargetRef.Name, string(ep.TargetRef.UID), ep.TargetRef.Namespace
		}

		for _, addr := range ep.Addresses {
			if addr == "" {
				continue
			}
			if parsed, err := netip.ParseAddr(addr); err == nil {
				addr = parsed.String()
			}
			for j := range slice.Ports {
				p := &slice.Ports[j]
				if p.Port == nil {
					continue
				}
				portName := ""
				if p.Name != nil {
					portName = *p.Name
				}
				protocol := string(v1.ProtocolTCP)
				if p.Protocol != nil && *p.Protocol != "" {
					protocol = string(*p.Protocol)
				}

				target := net.JoinHostPort(addr, strconv.Itoa(int(*p.Port)))
				endpointID := observer.EndpointID(fmt.Sprintf("%s/%s/%s/%s/%s/%s", idNamespace, slice.Namespace, svc.Name, target, protocol, portName))

				endpoints = append(endpoints, observer.Endpoint{
					ID:     endpointID,
					Target: target,
					Details: &observer.K8sEndpointSlice{
						Namespace:    slice.Namespace,
						Service:      svcDetails,
						PodName:      podName,
						PodUID:       podUID,
						PodNamespace: podNamespace,
						NodeName:     nodeName,
						PortName:     portName,
						Port:         uint16(*p.Port),
						Protocol:     protocol,
						Ready:        ep.Conditions.Ready,
						Terminating:  ep.Conditions.Terminating,
					},
				})
			}
		}
	}

	return endpoints
}

// isEndpointEligible returns true when ready != false and terminating != true.
// A nil Ready condition is treated as eligible per the Kubernetes EndpointSlice API.
func isEndpointEligible(ep *discoveryv1.Endpoint) bool {
	if ep.Conditions.Ready != nil && !*ep.Conditions.Ready {
		return false
	}
	if ep.Conditions.Terminating != nil && *ep.Conditions.Terminating {
		return false
	}
	return true
}

// sliceMatchesServiceOwner guards against attaching a replacement Service's metadata
// to a stale EndpointSlice during same-name Service recreation. When a slice declares
// a core Service ownerReference, require its UID to match the joined Service's UID.
// Ownerless (manually managed) slices continue to join by service-name label.
func sliceMatchesServiceOwner(slice *discoveryv1.EndpointSlice, svc *v1.Service) bool {
	hasServiceOwner := false
	for _, ref := range slice.OwnerReferences {
		if ref.Kind == "Service" && (ref.APIVersion == "" || ref.APIVersion == "v1") {
			hasServiceOwner = true
			if ref.UID != "" && ref.UID == svc.UID {
				return true
			}
		}
	}
	return !hasServiceOwner
}

func lookupService(serviceStores []cache.Store, key string, logger *zap.Logger) *v1.Service {
	for _, store := range serviceStores {
		obj, exists, err := store.GetByKey(key)
		if err != nil {
			logger.Debug("failed retrieving service for endpointslice join", zap.String("key", key), zap.Error(err))
			continue
		}
		if !exists {
			continue
		}
		if svc, ok := obj.(*v1.Service); ok {
			return svc
		}
	}
	return nil
}

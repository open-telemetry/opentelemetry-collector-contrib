// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package k8sobserver // import "github.com/open-telemetry/opentelemetry-collector-contrib/extension/observer/k8sobserver"

import (
	"cmp"
	"fmt"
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

type endpointSliceCandidate struct {
	endpoint  observer.Endpoint
	ready     bool
	sliceName string
}

type serviceEndpointSliceCandidates struct {
	svc      *v1.Service
	byFamily map[discoveryv1.AddressType]map[observer.EndpointID]endpointSliceCandidate
}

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
			slice, ok := obj.(*discoveryv1.EndpointSlice)
			if !ok || slice == nil {
				continue
			}
			allSlices = append(allSlices, slice)
		}
	}

	if len(allSlices) == 0 {
		return nil
	}

	// Sort deterministically by namespace then slice name so deduplication
	// is independent of store iteration order.
	slices.SortFunc(allSlices, func(a, b *discoveryv1.EndpointSlice) int {
		if c := cmp.Compare(a.Namespace, b.Namespace); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})

	perService := make(map[string]*serviceEndpointSliceCandidates)

	for _, slice := range allSlices {
		if slice.AddressType != discoveryv1.AddressTypeIPv4 && slice.AddressType != discoveryv1.AddressTypeIPv6 {
			continue
		}

		serviceName := slice.Labels[discoveryv1.LabelServiceName]
		if serviceName == "" {
			continue
		}

		svcKey := serviceStoreKey(slice.Namespace, serviceName)
		svc := lookupService(serviceStores, svcKey, logger)
		if svc == nil {
			// Skip until the Service is present in the cache to avoid startup flaps
			// and guarantee Service metadata is populated.
			continue
		}

		if !sliceMatchesServiceOwner(slice, svc) {
			continue
		}

		if svc.Spec.ClusterIP != v1.ClusterIPNone {
			if primaryFamily, hasPrimary := servicePrimaryAddressType(svc); hasPrimary && slice.AddressType != primaryFamily {
				continue
			}
		}

		cands := convertEndpointSliceToCandidates(idNamespace, node, slice, svc)
		if len(cands) == 0 {
			continue
		}

		entry, ok := perService[svcKey]
		if !ok {
			entry = &serviceEndpointSliceCandidates{
				svc:      svc,
				byFamily: make(map[discoveryv1.AddressType]map[observer.EndpointID]endpointSliceCandidate),
			}
			perService[svcKey] = entry
		}
		familyDeduped, ok := entry.byFamily[slice.AddressType]
		if !ok {
			familyDeduped = make(map[observer.EndpointID]endpointSliceCandidate)
			entry.byFamily[slice.AddressType] = familyDeduped
		}
		for _, cand := range cands {
			if existing, exists := familyDeduped[cand.endpoint.ID]; !exists || isBetterCandidate(cand, existing) {
				familyDeduped[cand.endpoint.ID] = cand
			}
		}
	}

	var endpoints []observer.Endpoint
	for _, entry := range perService {
		for _, family := range serviceAddressFamilyOrder(entry.svc) {
			familyDeduped := entry.byFamily[family]
			if len(familyDeduped) == 0 {
				continue
			}
			for _, cand := range familyDeduped {
				endpoints = append(endpoints, cand.endpoint)
			}
			break
		}
	}

	if len(endpoints) == 0 {
		return nil
	}

	slices.SortFunc(endpoints, func(a, b observer.Endpoint) int {
		return cmp.Compare(a.ID, b.ID)
	})
	return endpoints
}

func convertEndpointSliceToCandidates(
	idNamespace, node string,
	slice *discoveryv1.EndpointSlice,
	svc *v1.Service,
) []endpointSliceCandidate {
	if len(slice.Ports) == 0 || len(slice.Endpoints) == 0 {
		return nil
	}

	svcDetails := observer.K8sService{
		UID:         string(svc.UID),
		Annotations: svc.Annotations,
		Labels:      svc.Labels,
		Name:        svc.Name,
		Namespace:   svc.Namespace,
		ClusterIP:   svc.Spec.ClusterIP,
		ServiceType: string(svc.Spec.Type),
	}

	var candidates []endpointSliceCandidate
	for i := range slice.Endpoints {
		ep := &slice.Endpoints[i]
		if !isEndpointEligible(ep) {
			continue
		}
		if node != "" && (ep.NodeName == nil || *ep.NodeName != node) {
			continue
		}

		var nodeName, zone string
		if ep.NodeName != nil {
			nodeName = *ep.NodeName
		}
		if ep.Zone != nil {
			zone = *ep.Zone
		}

		var targetRefKind, targetRefName, podName, podUID, podNamespace string
		if ep.TargetRef != nil {
			targetRefKind = ep.TargetRef.Kind
			targetRefName = ep.TargetRef.Name
			if ep.TargetRef.Kind == "Pod" {
				podName = ep.TargetRef.Name
				podUID = string(ep.TargetRef.UID)
				podNamespace = ep.TargetRef.Namespace
			}
		}

		isExplicitlyReady := ep.Conditions.Ready != nil && *ep.Conditions.Ready

		for _, addr := range ep.Addresses {
			if addr == "" {
				continue
			}
			if parsed, err := netip.ParseAddr(addr); err == nil {
				addr = parsed.String()
			}
			for j := range slice.Ports {
				p := &slice.Ports[j]
				if p.Port == nil || *p.Port <= 0 || *p.Port > 65535 {
					continue
				}
				portNum := uint16(*p.Port)
				portName := ""
				if p.Name != nil {
					portName = *p.Name
				}
				protocol := string(v1.ProtocolTCP)
				if p.Protocol != nil && *p.Protocol != "" {
					protocol = string(*p.Protocol)
				}

				target := net.JoinHostPort(addr, strconv.Itoa(int(portNum)))
				endpointID := observer.EndpointID(fmt.Sprintf("%s/%s/%s/%s/%s/%s", idNamespace, slice.Namespace, svc.Name, target, protocol, portName))

				details := &observer.K8sEndpointSlice{
					Name:          slice.Name,
					UID:           string(slice.UID),
					Namespace:     slice.Namespace,
					Address:       addr,
					AddressType:   string(slice.AddressType),
					Service:       svcDetails,
					PodName:       podName,
					PodUID:        podUID,
					PodNamespace:  podNamespace,
					NodeName:      nodeName,
					Zone:          zone,
					TargetRefKind: targetRefKind,
					TargetRefName: targetRefName,
					PortName:      portName,
					Port:          portNum,
					Protocol:      protocol,
					Ready:         cloneBoolPtr(ep.Conditions.Ready),
					Serving:       cloneBoolPtr(ep.Conditions.Serving),
					Terminating:   cloneBoolPtr(ep.Conditions.Terminating),
				}

				candidates = append(candidates, endpointSliceCandidate{
					endpoint: observer.Endpoint{
						ID:      endpointID,
						Target:  target,
						Details: details,
					},
					ready:     isExplicitlyReady,
					sliceName: slice.Name,
				})
			}
		}
	}

	return candidates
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

// isBetterCandidate deterministically chooses between duplicate endpoints with the same ID:
// prefer explicitly ready endpoints, then lexicographically smaller slice name.
func isBetterCandidate(cand, existing endpointSliceCandidate) bool {
	if cand.ready != existing.ready {
		return cand.ready
	}
	return cand.sliceName < existing.sliceName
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

// serviceAddressFamilyOrder returns the ordered IP address families eligible for a Service.
// Ordinary Services with a known primary family emit only that primary family.
// Headless Services prefer their primary family (if known) and fall back to the other IP
// family only when no primary-family endpoints are eligible after filtering.
// Services without family metadata use a fixed IPv4-then-IPv6 order.
func serviceAddressFamilyOrder(svc *v1.Service) []discoveryv1.AddressType {
	primaryFamily, hasPrimary := servicePrimaryAddressType(svc)
	if !hasPrimary {
		return []discoveryv1.AddressType{discoveryv1.AddressTypeIPv4, discoveryv1.AddressTypeIPv6}
	}
	if svc.Spec.ClusterIP != v1.ClusterIPNone {
		return []discoveryv1.AddressType{primaryFamily}
	}
	if primaryFamily == discoveryv1.AddressTypeIPv6 {
		return []discoveryv1.AddressType{discoveryv1.AddressTypeIPv6, discoveryv1.AddressTypeIPv4}
	}
	return []discoveryv1.AddressType{discoveryv1.AddressTypeIPv4, discoveryv1.AddressTypeIPv6}
}

// servicePrimaryAddressType determines the primary IP family of a Service from
// spec.ipFamilies[0] or, if unset, from spec.clusterIP. Returns ("", false) when
// neither is specified (e.g. a headless Service without ipFamilies).
func servicePrimaryAddressType(svc *v1.Service) (discoveryv1.AddressType, bool) {
	if svc == nil {
		return "", false
	}
	if len(svc.Spec.IPFamilies) > 0 {
		switch svc.Spec.IPFamilies[0] {
		case v1.IPv4Protocol:
			return discoveryv1.AddressTypeIPv4, true
		case v1.IPv6Protocol:
			return discoveryv1.AddressTypeIPv6, true
		}
	}
	if svc.Spec.ClusterIP != "" && svc.Spec.ClusterIP != v1.ClusterIPNone {
		if addr, err := netip.ParseAddr(svc.Spec.ClusterIP); err == nil {
			if addr.Is4() {
				return discoveryv1.AddressTypeIPv4, true
			}
			if addr.Is6() {
				return discoveryv1.AddressTypeIPv6, true
			}
		}
	}
	return "", false
}

func serviceStoreKey(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}

func lookupService(serviceStores []cache.Store, key string, logger *zap.Logger) *v1.Service {
	for _, store := range serviceStores {
		obj, exists, err := store.GetByKey(key)
		if err != nil {
			if logger != nil {
				logger.Debug("failed retrieving service for endpointslice join", zap.String("key", key), zap.Error(err))
			}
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

func cloneBoolPtr(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

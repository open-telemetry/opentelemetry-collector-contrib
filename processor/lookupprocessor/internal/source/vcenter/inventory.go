// Copyright The OpenTelemetry Authors
// SPDX-License-Identifier: Apache-2.0

package vcenter // import "github.com/open-telemetry/opentelemetry-collector-contrib/processor/lookupprocessor/internal/source/vcenter"

import (
	"context"
	"fmt"
	"strings"

	"github.com/vmware/govmomi/view"
	"github.com/vmware/govmomi/vim25"
	"github.com/vmware/govmomi/vim25/mo"
	"github.com/vmware/govmomi/vim25/types"
)

// Field names returned by a lookup. They are the attribute names of the vCenter
// receiver, so telemetry enriched here and metrics from the receiver share names.
// Like in the receiver, the VM ID is the instance UUID of the virtual machine.
const (
	fieldVMName         = "vcenter.vm.name"
	fieldVMID           = "vcenter.vm.id"
	fieldHostName       = "vcenter.host.name"
	fieldClusterName    = "vcenter.cluster.name"
	fieldDatacenterName = "vcenter.datacenter.name"
	fieldResourcePool   = "vcenter.resource_pool.name"
)

const clusterKind = "ClusterComputeResource"

// Properties read for the inventory. Only what is needed is requested, because
// without a list vCenter returns every property of every object.
var (
	// vmProperties are the virtual machine properties the inventory is built from.
	vmProperties = []string{
		"name",
		"config.instanceUuid",
		"config.template",
		"runtime.host",
		"resourcePool",
		"guest.hostName",
	}

	// entityKinds and entityProperties describe the objects that locate a virtual machine.
	entityKinds      = []string{"HostSystem", "ClusterComputeResource", "ResourcePool"}
	entityProperties = []string{"name", "parent"}
)

// entry is the placement of one virtual machine. Keys that refer to the same
// virtual machine share one entry, which is how they are told apart from keys
// that refer to different virtual machines.
type entry struct {
	fields map[string]any
}

// snapshot is an immutable lookup table. It is built on every refresh and
// swapped in atomically, so lookups never block on a refresh.
type snapshot struct {
	byKey map[string]*entry
	// ambiguous is the number of keys left out because they matched several virtual machines.
	ambiguous int
}

// snapshotBuilder collects keys while the inventory is read.
type snapshotBuilder struct {
	byKey     map[string]*entry
	ambiguous map[string]struct{}
}

func newSnapshotBuilder() *snapshotBuilder {
	return &snapshotBuilder{
		byKey:     make(map[string]*entry),
		ambiguous: make(map[string]struct{}),
	}
}

// add registers key for e. A key that identifies more than one virtual machine,
// for example a name used in two folders, is removed: enriching with the wrong
// host is worse than not enriching.
func (b *snapshotBuilder) add(key string, e *entry) {
	key = normalizeKey(key)
	if key == "" {
		return
	}
	if _, dropped := b.ambiguous[key]; dropped {
		return
	}
	existing, taken := b.byKey[key]
	switch {
	case !taken:
		b.byKey[key] = e
	case existing != e:
		delete(b.byKey, key)
		b.ambiguous[key] = struct{}{}
	}
}

func (b *snapshotBuilder) build() *snapshot {
	return &snapshot{byKey: b.byKey, ambiguous: len(b.ambiguous)}
}

// normalizeKey makes lookup keys comparable: names are not case sensitive.
func normalizeKey(key string) string {
	return strings.ToLower(strings.TrimSpace(key))
}

// loadSnapshot reads the inventory of every datacenter and builds a lookup table.
// Like the vCenter receiver it reads one datacenter at a time, which keeps each
// response small and lets the raw data of a datacenter be freed before the next.
func loadSnapshot(ctx context.Context, c *vim25.Client) (*snapshot, error) {
	m := view.NewManager(c)

	var datacenters []mo.Datacenter
	if err := retrieve(ctx, m, c.ServiceContent.RootFolder, []string{"Datacenter"}, []string{"name"}, &datacenters); err != nil {
		return nil, fmt.Errorf("list datacenters: %w", err)
	}

	b := newSnapshotBuilder()
	for i := range datacenters {
		if err := loadDatacenter(ctx, m, &datacenters[i], b); err != nil {
			return nil, fmt.Errorf("read datacenter %q: %w", datacenters[i].Name, err)
		}
	}
	return b.build(), nil
}

// loadDatacenter adds the virtual machines of one datacenter to b.
func loadDatacenter(ctx context.Context, m *view.Manager, dc *mo.Datacenter, b *snapshotBuilder) error {
	var entities []mo.ManagedEntity
	if err := retrieve(ctx, m, dc.Reference(), entityKinds, entityProperties, &entities); err != nil {
		return err
	}
	var vms []mo.VirtualMachine
	if err := retrieve(ctx, m, dc.Reference(), []string{"VirtualMachine"}, vmProperties, &vms); err != nil {
		return err
	}

	byRef := make(map[types.ManagedObjectReference]mo.ManagedEntity, len(entities))
	for i := range entities {
		byRef[entities[i].Self] = entities[i]
	}

	for i := range vms {
		vm := &vms[i]
		// A template never runs, so it cannot emit telemetry. Leaving it out avoids name clashes.
		if vm.Config != nil && vm.Config.Template {
			continue
		}
		e := buildEntry(vm, byRef, dc.Name)
		b.add(vm.Name, e)
		if vm.Guest != nil {
			b.add(vm.Guest.HostName, e)
		}
	}
	return nil
}

// retrieve reads properties of all objects of the given kinds below container.
func retrieve(ctx context.Context, m *view.Manager, container types.ManagedObjectReference, kinds, properties []string, dst any) error {
	v, err := m.CreateContainerView(ctx, container, kinds, true)
	if err != nil {
		return err
	}
	// Best effort: vCenter drops the view when the session ends, so a failure here is harmless.
	defer func() { _ = v.Destroy(context.WithoutCancel(ctx)) }()

	return v.Retrieve(ctx, kinds, properties, dst)
}

// buildEntry collects the placement of a virtual machine. Fields that are not
// known are left out.
func buildEntry(vm *mo.VirtualMachine, byRef map[types.ManagedObjectReference]mo.ManagedEntity, datacenter string) *entry {
	fields := map[string]any{
		fieldVMName:         vm.Name,
		fieldDatacenterName: datacenter,
	}
	if vm.Config != nil && vm.Config.InstanceUuid != "" {
		fields[fieldVMID] = vm.Config.InstanceUuid
	}
	if pool := vm.ResourcePool; pool != nil {
		if e, ok := byRef[*pool]; ok {
			fields[fieldResourcePool] = e.Name
		}
	}
	if host := vm.Runtime.Host; host != nil {
		if e, ok := byRef[*host]; ok {
			fields[fieldHostName] = e.Name
			// A host is a direct child of its cluster, or of a plain compute resource
			// when it is not part of a cluster. Only a cluster has a cluster name.
			if e.Parent != nil && e.Parent.Type == clusterKind {
				if cluster, ok := byRef[*e.Parent]; ok {
					fields[fieldClusterName] = cluster.Name
				}
			}
		}
	}
	return &entry{fields: fields}
}

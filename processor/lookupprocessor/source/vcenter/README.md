# vcenter Source

Adds the vSphere placement of a virtual machine (ESXi host, cluster, datacenter, resource pool) to telemetry.

## The problem

Applications and Kubernetes clusters often run on virtual machines in VMware vSphere (for example VMware Cloud
Foundation). Telemetry collected from inside those machines only knows about the virtual machine: a Kubernetes
node name, or the host name of the guest operating system. It does not know which ESXi host, cluster or
datacenter the virtual machine runs on, and that placement can change at any time, for example with a vMotion.

Without it, operators cannot answer questions such as: do these two Kubernetes nodes share one ESXi host? Which
workloads are affected by a problem on this host? Is the latency of this database related to the host it moved to?
The [vCenter receiver](../../../../../receiver/vcenterreceiver/README.md) reports metrics about the infrastructure,
but nothing joins them with the telemetry of the workloads.

## What this source does

It looks up the virtual machine that produced the telemetry and adds its placement as attributes, so application
and infrastructure telemetry can be filtered and grouped by the same host, cluster or datacenter.

The source reads the inventory from vCenter and keeps it in memory. vCenter reports changes (for example a
vMotion, or a virtual machine that is created or deleted), and the source refreshes the inventory when they
arrive. A lookup only reads the in-memory copy and never calls vCenter. If no virtual machine matches the key,
the telemetry is passed through unchanged.

## Example: before and after

A Kubernetes cluster runs on virtual machines. The `k8s_cluster` receiver reports a pod metric. Before the lookup,
the only thing that links it to the infrastructure is the node name:

```text
metric: k8s.pod.phase = 2                      (the pod is running)
resource attributes:
  k8s.pod.name       = checkout-7d9f
  k8s.namespace.name = shop
  k8s.node.name      = worker-01
```

vCenter knows that the virtual machine `worker-01` runs on the ESXi host `esx-03.example.com` in the cluster
`prod-cluster`. With the example configuration below, the same metric leaves the collector with that placement added:

```text
metric: k8s.pod.phase = 2
resource attributes:
  k8s.pod.name              = checkout-7d9f
  k8s.namespace.name        = shop
  k8s.node.name             = worker-01
  vcenter.vm.name           = worker-01                    <- added
  vcenter.vm.id             = 5035a1d2-...                 <- added
  vcenter.host.name         = esx-03.example.com           <- added
  vcenter.cluster.name      = prod-cluster                 <- added
  vcenter.datacenter.name   = dc-1                         <- added
  vcenter.resource_pool.name = Resources                   <- added
```

Now a query such as "group pods by `vcenter.host.name`" shows which workloads share one ESXi host, and when the
virtual machine moves to another host with a vMotion, the new host appears on the telemetry after the next refresh.

The same works without Kubernetes. A database metric from a collector running on a virtual machine carries
`host.name = db-01.example.com`. Looked up with the `host.name` key, it gets the same `vcenter.*` attributes, so a
slow database can be tied to the ESXi host it runs on.

## Configuration

| Field | Description | Default |
| ----- | ----------- | ------- |
| `endpoint` | URL of the vCenter Server, for example `https://vcenter.example.com` (required) | - |
| `username` | vCenter user. A read-only user is sufficient (required) | - |
| `password` | Password of the vCenter user (required) | - |
| `tls` | TLS settings, see the [configtls](https://github.com/open-telemetry/opentelemetry-collector/tree/main/config/configtls#client-configuration) client configuration | - |
| `timeout` | Maximum time to wait for a vCenter call such as logging in or loading the inventory. Must be `> 0` | `30s` |
| `wait_for_metadata` | Make the collector wait at startup until the inventory is loaded. See [Startup and failures](#startup-and-failures) | `false` |
| `wait_for_metadata_timeout` | How long to wait for the first load when `wait_for_metadata` is set. Must be `> 0` | `30s` |
| `min_refresh_interval` | Minimum time between two inventory refreshes. A burst of changes causes one refresh. Must be `> 0` | `1m` |

Behind a proxy, set the standard `HTTPS_PROXY` (or `HTTP_PROXY`) environment variable of the collector.

## Startup and failures

The collector does not wait for vCenter. The source connects and loads the inventory in the background, and until
the first load succeeds lookups find nothing, so telemetry passes through unchanged. If vCenter cannot be reached,
the source logs a warning and retries with a growing wait of up to 5 minutes.

To make sure no telemetry passes through unenriched, set `wait_for_metadata: true`. The collector then does not start
until the first load has succeeded, and connecting is retried during that time. If this takes longer than
`wait_for_metadata_timeout`, the source fails to start and so does the collector. This works like the option of the
same name of the [k8sattributes processor](../../../../k8sattributesprocessor/README.md).

If a refresh fails, the previous inventory stays in use and the source reconnects and loads the inventory again,
with the same growing wait. A virtual machine that was deleted disappears with the next successful refresh. A
connection to vCenter that is lost without notice is detected within about a minute plus `timeout`.

## Lookup keys

The key is matched against these properties of a virtual machine. Keys are not case sensitive.

- the name of the virtual machine.
- the host name of the guest operating system. This needs VMware Tools to be running in the virtual machine.

A key that matches more than one virtual machine, for example a name that is used in two folders, matches
nothing. Enriching with the wrong host would be worse than not enriching. Virtual machine templates are not
part of the inventory.

### Choosing the key expression

The `key` of a lookup is an expression of your choice, so use the attribute of your telemetry that holds the name
of the virtual machine. Which attribute that is depends on the receiver, so check what yours emits.

| Telemetry from | Attribute to try | Matches |
| -------------- | ---------------- | ------- |
| Kubernetes node, pod and container metrics | `k8s.node.name` | name or guest host name, when the node name is the VM name or its host name |
| A collector running on the virtual machine | `host.name`, added for example by the `system` detector of the resource detection processor | name or guest host name |
| A collector scraping a service on a virtual machine remotely | the attribute holding the target host, for example `server.address` where the receiver sets it | name or guest host name, if the value is a host name |

## Result fields

Select the fields with `source` in an attribute mapping. The names are those of the attributes of the
[vCenter receiver](../../../../../receiver/vcenterreceiver/README.md), so enriched telemetry and metrics of the
receiver share attribute names. Fields that are not known for a virtual machine are left out, for example
`vcenter.cluster.name` for a host that is not part of a cluster.

| Field | Description |
| ----- | ----------- |
| `vcenter.vm.name` | Name of the virtual machine |
| `vcenter.vm.id` | Instance UUID of the virtual machine |
| `vcenter.host.name` | Name of the ESXi host |
| `vcenter.cluster.name` | Name of the cluster |
| `vcenter.datacenter.name` | Name of the datacenter |
| `vcenter.resource_pool.name` | Name of the resource pool |

## Example

Kubernetes telemetry, keyed on the node name:

```yaml
processors:
  lookup:
    source:
      type: vcenter
      endpoint: https://vcenter.example.com
      username: ${env:VCENTER_USERNAME}
      password: ${env:VCENTER_PASSWORD}
    lookups:
      - key: resource.attributes["k8s.node.name"]
        context: resource
        attributes:
          - source: vcenter.vm.name
            destination: vcenter.vm.name
          - source: vcenter.vm.id
            destination: vcenter.vm.id
          - source: vcenter.host.name
            destination: vcenter.host.name
          - source: vcenter.cluster.name
            destination: vcenter.cluster.name
          - source: vcenter.datacenter.name
            destination: vcenter.datacenter.name
          - source: vcenter.resource_pool.name
            destination: vcenter.resource_pool.name
```

Telemetry of a collector running on a virtual machine only needs a different key:

```yaml
      - key: resource.attributes["host.name"]
```

## Size

The inventory is read in full and kept in memory. In a test against a simulated vCenter the table held about
0.7 KB per virtual machine, so 40,000 virtual machines need about 30 MB. Reading the inventory needs more memory
temporarily: about 9 KB per virtual machine in the same test, so a refresh of 40,000 virtual machines peaks
at roughly 400 MB. Real inventories have longer names and more properties, so treat these as an order of
magnitude. Each datacenter is read separately, which limits the peak to the largest datacenter. For very large
inventories, raise `min_refresh_interval` and `timeout`.

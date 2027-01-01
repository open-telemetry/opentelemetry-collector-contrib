# Observers

Observers are implemented as an extension to discover networked endpoints like a Kubernetes pod, Docker container, or local listening port. Other components can subscribe to an observer instance to be notified of endpoints coming and going.

Currently the only component that uses observers is the [receiver_creator](../../receiver/receivercreator/README.md).

## Current Observers

* [docker_observer](dockerobserver/README.md)
* [ecs_observer](ecsobserver/README.md)
* [host_observer](hostobserver/README.md)
* [k8s_observer](k8sobserver/README.md)

## Security considerations

Observers read metadata from a discovery source (for example the Kubernetes API, the Docker daemon, or the local
host) and expose it to the [receiver_creator](../../receiver/receivercreator/README.md) as endpoint variables, such as
labels, annotations, names, hosts, and ports. The receiver creator can use these values in rules and in the
configuration of the receivers it starts, and those receivers run with the same permissions as the Collector.

Because of this, it is recommended to treat access to the discovery source as part of the Collector's configuration
surface. Some general steps to take when configuring an observer:

* Make sure that only trusted users and automation can create or modify the resources the observer watches. If the
  source is shared among users with different levels of trust, restrict the observer to the subset that is trusted, for
  example by using the namespace, node, or filter options of the observer.
* Grant the observer only the permissions it needs to read the discovery source, typically read-only access.
* Run the Collector with the least privileges needed, since dynamically created receivers can use any file, network
  location, or environment variable available to the Collector process.
* Prefer receiver creator rules that select endpoints narrowly and that use fixed values for sensitive settings, rather
  than values taken from labels or annotations. See the
  [receiver creator security considerations](../../receiver/receivercreator/README.md#security-considerations).

Each observer's documentation lists the sources of the information it exposes and steps specific to it.

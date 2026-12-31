# OpAMP for OpenTelemetry Collector

Author: Tigran Najaryan

## Introduction

[OpAMP](https://github.com/open-telemetry/opamp-spec) has been one of
the most requested capabilities at Kubecon 2022. We can implement OpAMP
for the Collector in 2 different ways:

- As a Collector extension, with limited functionality,
- As an external Supervisor, that implements all or most of OpAMP
    capabilities.

In discussions with users and Collector contributors we found that both
of these approaches are wanted. This document describes how to implement
both while minimizing duplicate work.

The main idea is to implement a Collector extension with a limited set
of OpAMP capabilities, where the extension can be used on its own, then
additionally create an external Supervisor that uses the exact same
extension as a helper and implements the remaining OpAMP capabilities on
top of what the extension implements. This way most of OpAMP-related
functionality is implemented once only, there is virtually no code
duplication.

## Supervised Operation

This section describes a specialized Supervisor made for OpenTelemetry
Collector. The Supervisor will have the benefit of knowing for example
how to inject desirable values into the Collector's configuration file.

Here is how a Supervisor-based management works:

![Supervisor architecture diagram](supervisor-diagram.png)

The Supervisor process does the following:

- Implements the client-side of OpAMP protocol and communicates with
    the OpAMP Backend.
- Starts/stops the Collector process as necessary.
- Receives configuration from the OpAMP Backend and pushes it to the
    Collector, using the Collector config.yaml file as an intermediary,
    restarting the Collector process as necessary.
- Serves as a watchdog, restarts the Collector process if the
    Collector crashes.
- Accepts an OpAMP connection from Collectors' [*opamp
    extension*](#collectors-opamp-extension), receives the Collector's
    AgentDescription, HealthStatus and EffectiveConfig messages and
    forwards them to the OpAMP Backend.
- Optionally: downloads Collector executable packages offered by the
    Backend and performs the Collector updates.
- Optionally: configures Collector to collect Collector's own metrics
    and report the metrics to the OTLP telemetry backend requested by
    OpAMP Backend.
- Optionally: collects Collector logs and sends them to the Telemetry
    Backend via OTLP.

Supervisor is implemented as a Go library that may be customized and
rebuilt by vendors with useful default configurations, such as the OpAMP
Backend endpoint to connect to, in order to minimize the manual
configuration required.

*Important: the Supervisor needs to be highly stable, so we need to keep
its complexity and functionality to minimum. The features listed in this
section need a critical review and may be removed (responsibility moved
elsewhere, e.g. to the Collector itself).*

### Supervisor Configuration

The Supervisor is configured via a yaml config file:

```yaml
# OpAMP backend server settings.
server:
  # endpoint is a URL and is mandatory.
  # ws,wss,http,https schemes are supported.
  # Other connection settings, e.g. TLS cert, etc.
  endpoint: wss://example.com/opamp

# Keys with boolean true/false values that enable a particular
# OpAMP capability.
capabilities:
  # The Supervisor will accept remote configuration from the Server and
  # report remote configuration status to the Server. Enables both the
  # AcceptsRemoteConfig and ReportsRemoteConfig OpAMP capabilities.
  accepts_remote_config: # false if unspecified

  # The Supervisor will accept restart requests.
  accepts_restart_command: # false if unspecified

  # The Supervisor will accept connections settings for OpAMP from the Server.
  accepts_opamp_connection_settings: # false if unspecified

  # The Supervisor can accept Collector executable package updates.
  # Enables both the AcceptsPackages and ReportsPackageStatuses OpAMP
  # capabilities.
  # NOTE: This capability is not yet fully implemented.
  accepts_packages: # false if unspecified

  # The Supervisor will report EffectiveConfig to the Server.
  reports_effective_config: # true if unspecified

  # The Collector will report own metrics to the destination specified by
  # the Server.
  reports_own_metrics: # true if unspecified

  # The Collector will report own logs to the destination specified by
  # the Server.
  reports_own_logs: # false if unspecified

  # The Collector will report own traces to the destination specified by
  # the Server.
  reports_own_traces: # false if unspecified

  # The Collector will report Health.
  reports_health: # true if unspecified

  # The Supervisor will report available Collector components to the Server.
  reports_available_components: # false if unspecified

  # The Supervisor will report OpAMP heartbeats to the Server.
  reports_heartbeat: # true if unspecified

storage:
  # A writable directory where the Supervisor can store data
  # (e.g. cached remote config).
  # defaults to /var/lib/otelcol/supervisor on posix systems
  # and %ProgramData%/Otelcol/Supervisor on Windows.
  directory: /path/to/dir

agent:
  # Path to Collector executable. Required.
  executable: /opt/otelcol/bin/otelcol

  # The interval on which the Collector checks to see if it's been orphaned.
  orphan_detection_interval: 5s

  # The maximum wait duration for retrieving bootstrapping information from the agent
  bootstrap_timeout: 3s

  # How long the Supervisor waits for the Collector to exit after sending it the
  # graceful shutdown signal before killing it forcibly. Must be positive.
  stop_grace_period: 10s

  # Extra command line flags to pass to the Collector executable.
  args:

  # Extra environment variables to set when executing the Collector.
  env:

  # Optional user name to drop the privileges to when running the
  # Collector process.
  run_as: myuser
  # List of configuration files to be merged to build the Collector's effective
  # configuration. It includes a few "special" files. Read the "Config Files" section
  # below for more details.
  config_files:
    - $OPAMP_EXTENSION_CONFIG
    - $OWN_TELEMETRY_CONFIG
    - $REMOTE_CONFIG

  # Optional directories that are allowed to be read/written by the
  # Collector.
  # If unspecified then NO access to the filesystem is allowed.
  access_dirs:
    read:
      allow: \[/var/log\]
      deny: \[/var/log/secret_logs\]
    write:
      allow: \[/var/otelcol\]

  # Optional key-value pairs to add to either the identifying attributes or
  # non-identifying attributes of the agent description sent to the OpAMP server.
  # Values here override the values in the agent description retrieved from the collector's
  # OpAMP extension (self-reported by the Collector).
  description:
    # Passed to the Supervisor-injected OpAMP extension to copy the collector's 
    # resource attributes into the non-identifying attributes.
    include_resource_attributes: true
    # Adds the Supervisor's service.instance.id to the Collector's own telemetry
    # as `supervisor.service.instance.id`. Defaults to false.
    include_supervisor_instance_id: true
    identifying_attributes:
      client.id: "01HWWSK84BMT7J45663MBJMTPJ"
    non_identifying_attributes:
      custom.attribute: "custom-value"

  # The port the Supervisor will start its OpAmp server on and the Collector's
  # OpAmp extension will connect to
  opamp_server_port:

  # Optional configuration for how collector executable updates are identified
  # and verified. The archive format is not configured here; the supervisor
  # detects it from the download URL and Content-Type header.
  # NOTE: This functionality is not yet fully implemented.
  package:
    # Name of the collector binary as it appears inside the archive the supervisor
    # downloads. Used to locate the binary in archives that bundle multiple files.
    agent_binary: "otelcol-contrib"

  # List of paths to fallback configuration files to use when the OpAMP server is
  # unreachable. If more than one path is specified, they are merged in order.
  # Together, these must be complete, standalone Collector configuration.
  # The fallback configs are intentionally not merged with config_files to ensure
  # predictable fallback behavior.
  startup_fallback_configs:
  - /etc/otelcol/fallback.yaml

# Supervisor's internal telemetry settings.
telemetry:
  # Logs configuration.
  logs:
    # Minimum enabled logging level.
    # Defaults to info.
    level: debug
    # URLs or file paths to write logging output to.
    # Defaults to stderr.
    output_paths:
      - stderr
      - supervisor.log
    # Log processors to emit logs.
    processors:
      - batch:
          exporter:
            otlp:
              protocol: http/protobuf
              endpoint: https://backend:4318
  # Metrics configuration.
  metrics:
    # Verbosity of the metrics output.
    level: detailed
    # Metric readers to emit metrics.
    readers:
      - periodic:
          exporter:
            otlp:
              protocol: http/protobuf
              endpoint: https://backend:4318
  # Traces configuration.
  traces:
    # Verbosity of the spans emitted.
    level: detailed
    # Enabled context propagators.
    propagators:
      - tracecontext
    # Span processors to emit spans.
    processors:
      - batch:
          exporter:
            otlp:
              protocol: http/protobuf
              endpoint: https://backend:4318
  # Resource attributes.
  resource:
    service.namespace: otel-demo

# Supervisor-side extensions. See "Supervisor Extensions" below.
# Requires the `opampsupervisor.Extensions` feature gate (alpha).
extensions:
  # Single instance of an extension with default settings.
  nop:
  # Named instance with custom settings.
  extension_a/primary:
    option_a: value
```

#### Notes on `agent::config_files`, `agent::args`, and `agent::env`

Please be aware that when using the `agent::config_files` parameter,
the configuration files specified are applied in the order they are specified.
In other words, configuration files are merged from the top of the list to the bottom.
Configuration added by files at the top of the list may be overwritten by the later ones.

The indicated configuration files are merged in memory and the resulting configuration
is written to `<storage::directory>/effective.yaml`.

There are a few "special" configuration files that can be used to completely
customize final configuration given to the Collector. Below are the available
values and what they represent:

- `$OPAMP_EXTENSION_CONFIG`: configuration for the OpAMP extension to connect to the Supervisor.
- `$OWN_TELEMETRY_CONFIG`: configuration for the agent to report its own telemetry.
- `$REMOTE_CONFIG`: remote configuration received by the Supervisor.

**NOTE**: These configuration snippets, particularly `$OPAMP_EXTENSION_CONFIG`, are essential for the Supervisor and Collector to work together. Overriding values in these may result in the Supervisor failing to properly start the Collector and should be done with caution.

These special files can be mixed with user-provided configuration files to create complex
configuration merge orders, for instance, creating base-layer configuration at the
lowest priority while keeping compliance configuration at the highest priority:

```yaml
agent:
  config_files:
    - base_config.yaml
    - $OWN_TELEMETRY_CONFIG
    - $OPAMP_EXTENSION_CONFIG
    - $REMOTE_CONFIG
    - compliance_config.yaml
```

If **one or more** of the special files are not specified, they are automatically
added at predetermined positions in the list. The order is as follows:

- `$OWN_TELEMETRY_CONFIG`
- <USER_PROVIDED_CONFIG_FILES>
- `$OPAMP_EXTENSION_CONFIG`
- `$REMOTE_CONFIG`

Arguments present in `agent::args` are passed to the executable binary **after** the configuration files.
The environment variables specified in `agent::env` are set in the Collector process environment.

Take the configuration below as an example:

```yaml
agent:
  executable: ./otel-binary
  config_files:
    - './custom-config.yaml'
    - './another-custom-config.yaml'
  args:
    - '--feature-gates'
    - 'service.AllowNoPipelines'
  env:
    HOME: '/dev/home'
    GO_HOME: '~/go'
```

This results in the following Collector process invocation:

```shell
./otel-binary --config /var/lib/otelcol/supervisor/effective.yaml --feature-gates service.AllowNoPipelines
```

### Supervisor Extensions

**Note:** This functionality is experimental and only a subset of extensions have support.
If you want to see support for an extension added, open an issue.

**Note:** This capability is experimental and must be manually enabled via the
`opampsupervisor.Extensions` feature gate (alpha, introduced in v0.153.0).
If `extensions` are configured but the gate is disabled, the Supervisor
will not start and the error message names the gate to enable.

These are instances of extensions specific to the Supervisor and are
distinct from any extensions configured to run inside the managed
Collector configuration. Supervisor extensions are loaded and managed by the
Supervisor process itself.

Supervisor extensions are configured under a top-level `extensions:` key
using the same `type` or `type/name` component ID form used by the
Collector:

```yaml
extensions:
  # Single instance, default settings.
  nop:
  # Named instance with custom settings.
  some_extension/primary:
    option_a: value
```

Only extensions bundled with the Supervisor binary are
supported. The allowlist is intentionally narrow and extensions are
added on a case-by-case basis as their functionality is integrated.
Referencing an unknown extension type, or providing invalid configuration
for a known one, produces a startup error.

The list of available extensions is below:

- [Bearer Token Authenticator Extension](../../../extension/bearertokenauthextension/README.md)
- [Basic Auth Authenticator Extension](../../../extension/basicauthextension/README.md)
- [OAuth2 Client Credentials Authenticator Extension](../../../extension/oauth2clientauthextension/README.md)

#### Lifecycle

1. On startup, each configured extension is parsed and validated
   against its factory's config schema. Validation errors are reported
   before any extension instance is created.
2. Extensions are started in a deterministic order based on the
   lexicographic ordering of their component IDs. If any extension
   fails to start, previously started extensions are shut down in
   reverse order before the failure is reported.
3. On Supervisor shutdown, extensions are stopped in reverse start
   order. Shutdown errors from individual extensions are aggregated
   and reported together rather than aborting the shutdown sequence.

### Operation When OpAMP Server is Unavailable

When the supervisor cannot connect to the OpAMP server, the collector will
be run with the last known configuration if a previous configuration is persisted.
If no previous configuration has been persisted, the collector does not run.
The supervisor will continually attempt to reconnect to the OpAMP server with exponential backoff.

#### Fallback Configuration

For enhanced resilience, the Supervisor supports a startup fallback configuration mechanism.
When configured, the Supervisor can automatically switch to this startup fallback configuration
if the OpAMP server is unreachable or unavailable.

To enable this feature, the user must set the `agent::startup_fallback_configs`
configuration option. The Supervisor will validate the configurations
using the binary indicated by the `agent::executable` via the `validate` subcommand
to ensure that they are valid configurations.

If more than one startup fallback configurations are specified, the Supervisor
will merge them in order.

**Recovery**: When the connection to the OpAMP server is restored after using the
fallback configurations, the Supervisor automatically switches back to the regular
configuration (indicated by `agent::config_files`) and any potential remote configuration
received from the OpAMP server.

Note that the fallback configurations are intentionally a standalone configuration files
and is not merged with the `agent::config_files` setting. This ensures predictable fallback
behavior without dependencies on other configuration files. The OpAMP extension
configuration is automatically added to maintain Supervisor-Collector communication.

### Automatic Remote Configuration Rollback

The Supervisor supports automatic rollback when a remote configuration received from
the OpAMP backend causes the Collector to fail to start correctly. This feature is
disabled by default and can be enabled in the Supervisor configuration file:

```yaml
agent:
  automatic_config_rollback: true
```

When enabled, the Supervisor will watch the health of the Collector after applying remote
configurations received from the OpAMP backend and it will cache the last working one in
disk, besides the last received. If a remote configurations causes the Collector
to fail to start correctly, the Supervisor will automatically swap to the last working one
and restart the Collector.

If the Collector becomes healthy again, a new "APPLIED" status
will be reported for the last working configuration. In case it fails to start the last
working remote configuration, the Supervisor will continue to retry to start it following
its normal retry strategy.

This helps to avoid the Collector being stuck in a non-working state due to issues with the
remote configuration received from the OpAMP backend.

### Executing Collector

The Supervisor starts and stops the Collector process as necessary. When
run_as setting is provided, the Supervisor will execute the Collector
process as the specified user. This is highly recommended in situations
when the Supervisor itself is running as root and it is desirable to
drop the root privileges and run the Collector as a more restricted
user.

#### Stopping Collector

To stop the Collector the Supervisor will issue a SIGTERM signal first,
wait for the process to exit, then force exit via SIGKILL if necessary.

### Collector Config

The Supervisor creates a Collector config file in a temp directory and
passes to the Collector via --config command line option. The config
file is created by merging the local config file (optional) and the
remote config received from OpAMP backend (also optional). The
configuration file merging rules match the merging rules that are
already in place in the Collector codebase (key-by-key, recursively).

#### Remote Configuration

Note: this capability must be manually enabled by the user via a
AcceptsRemoteConfig setting in the supervisor config file and is
disabled by default.

The Supervisor receives [*Remote
Configuration*](https://github.com/open-telemetry/opamp-spec/blob/main/specification.md#configuration)
from the OpAMP Backend, merges it with an optional local config file and
writes it to the Collector's config file, then restarts the Collector.

If the remote configuration from the OpAMP Backend contains an empty config map,
the collector will be stopped and will not be run again until a non-empty config map
is received from the OpAMP Backend.

In the future once config file watching is implemented the Collector can
reload the config without the need for the Supervisor to restart the
Collector process.

The Supervisor will report to the OpAMP Backend the status of all these
operations via RemoteConfigStatus message.

#### Sanitizing Configuration

The Supervisor will sanitize the configuration of the components that
access the local filesystem according to the access_dirs config setting
to only allow specified directories and their subdirectories. This
applies for example to \`include\` setting of the \`file_log\` receiver
or to \`directory\` setting of the \`file_storage\` extension.

The Supervisor will locate all such entries while building the Collector
config file and will delete the ones which are prohibited by the access
control settings.

*Open Question: if after sanitizing the component's directory setting
the configuration becomes invalid what do we do?*

*The sanitizing logic is hard-coded in the Supervisor and works for
specific components only. In the future we will consider implementing a
more generic safety mechanism that does not depend on the knowledge
about specific component behavior.*

#### Bootstrapping

In order to obtain the remote configuration from the OpAMP Backend the
Supervisor must send an AgentDescription to the Backend. Initially the
Supervisor doesn't have this information. The AgentDescription becomes
available only after the Collector process is started and the
AgentDescription is sent from the opamp extension to the Supervisor.
However, it is impossible to start the Collector without a
configuration.

To overcome this problem the Supervisor starts the Collector with an
"noop" configuration that collects nothing but allows the opamp
extension to be started. The "noop" configuration is a single pipeline
with an nop receiver, a nop exporter, and the opamp extension.
The purpose of the "noop" configuration is to make sure the Collector starts
and the opamp extension communicates with the Supervisor. The Collector is stopped
after the AgentDescription is received from the Collector.

Once the initial Collector launch is successful and the remote
configuration is received by the Supervisor the Supervisor starts the
Collector with the new config. The new config is also cached by the
Supervisor in a local file, so that subsequent restarts no longer need
to start the Collector using the "noop" configuration. Caching of the
last config also allows the Supervisor to subsequently start the
Collector without waiting for the OpAMP Backend to provide the remote
config and mitigates OpAMP Backend unavailability.

#### Reverting

One of the challenges when the Supervisor updates the configuration is
knowing whether the configuration is successfully applied or not. There
may not exist a definite signal that indicates that all of the
configuration is good and applied by the Collector. One possible
approach is to set a certain period after which the Collector is
expected to be up and running in "healthy" status and if that does not
happen (i.e. the Collector crashes or "healthy" status is not seen) then
the configuration is reverted to the last one.

The reverting likely needs to be an optional feature that the user can
enable. TODO: add a Supervisor config setting for this option.

### Watchdog

The Supervisor will monitor the Collector process it started. If the
Collector process terminates unexpectedly the Supervisor will restart
the Collector (with a backoff). The Supervisor can also report restart
or crash-related metrics along with other telemetry it reports for the
Collector.

### Collector Instance UID

The Supervisor maintains a Collector instance_uid (a
[UUIDv7](https://www.rfc-editor.org/rfc/rfc9562#section-5.7)).
The instance_uid is generated by the Supervisor on the first run or
during the Supervisor installation and remains unchanged thereafter. The
instance_uid will be used in OpAMP communication.

The value is injected into the Collector config in [opamp
extension's](#collectors-opamp-extension) instance_uid setting and as
service.instance.id attribute under the service.telemetry.resource
setting.

Note: if [Make generated service.instance.id available to
extensions](https://github.com/open-telemetry/opentelemetry-collector/issues/6599)
is implemented then the instance_uid setting in the opamp extension is
no longer necessary.

### Collector's Own Telemetry

#### Own Metrics

Supervisor will configure Collector to report its own metrics to the
OTLP destination requested by the OpAMP Backend. See how it is done in
[this example
here](https://github.com/open-telemetry/opamp-go/blob/efddaa260895e7ebb2431deeefef3a3380d8d902/internal/examples/supervisor/supervisor/supervisor.go#L277).

Eventually, when the Collector's internal metrics are migrated to Otel
SDK we should be able to configure the SDK to send to this destination
without configuring a Collector pipeline.

#### Own Logs

The Supervisor will collect Collector's logs (the stdout and stderr) and
send them to the log collection endpoint offered by the OpAMP Backend.

The Supervisor will configure the Collector output logs in json format
(e.g. [like
this](https://github.com/open-telemetry/opamp-go/blob/efddaa260895e7ebb2431deeefef3a3380d8d902/internal/examples/supervisor/supervisor/supervisor.go#LL220C21-L220C21))
and will parse them, then send to the OTLP destination requested by the
OpAMP Backend. The Supervisor will enrich the logs using the attributes
it received previously in AgentDescription message from the [opamp
extension](#collectors-opamp-extension).

Note that for logs we are not using the same approach as we do for
Collector's own metrics. The reason is that collecting logs may produce
logs and that may result in catastrophic amplification of generated
logs. To safeguard from that we collect logs using the Supervisor.

The additional benefit of using Supervisor for log collection is that if
the Collector crashes the Supervisor will still be able to collect all
log output up until the process termination, which can be crucial for
understanding the cause of crash (using Collector to collect its logs
won't guarantee this).

The Supervisor will also write the Collector's log to a local log file.
The path to the Collector log files will be printed in the Supervisor
output.

*Open Question: instead of writing to a local log file do we want to
pipe Collector logs to Supervisor's log output?*

### Collector Executable Updates

Note: this capability must be manually enabled by the user via the
AcceptsPackages setting in the supervisor config file and is disabled by
default.

This capability should be only implemented after we introduce the code
signing process for the Collector and all released Collector executables
are signed, the Supervisor is capable of verifying the signature of
executables and other OpAMP security recommendations are followed.

The Supervisor will download Collector package updates when offered so
by the Backend. The Supervisor will verify the integrity of the packages
and will install them. This requires stopping the Collector, overwriting
the Collector executable file with the newly downloaded version and
starting the Collector. Before overwriting the executable the Supervisor
will save it in case it is necessary for reverting.

If after the restart the Collector does not become healthy the
Supervisor will revert the update, by stopping the Collector, reverting
the Collector executable file and starting the Collector again. The
failed update attempt will be reported to the Backend and the failed
Collector package version will be marked as "bad" to avoid trying it
again even if offered by the Backend.

Note: cached local config must be invalidated after executable updates
to make sure a fresh AgentDescription is obtained by the Supervisor on
the next Collector start (at the minimum the version number to be
included in AgentDescription is expected to change after the executable
is updated).

> **Note:** The collector executable update flow is not yet fully implemented.
> The `accepts_packages` capability (which enables both the AcceptsPackages and
> ReportsPackageStatuses OpAMP capabilities) is accepted
> in configuration but is currently disabled at runtime. See
> [#47272](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/47272)
> for implementation progress.

More detail on the specific format and end-to-end flow can
be found in the [Collector Executable Updates Flow](#collector-executable-updates-flow)
section.

### OpAMP Heartbeats

OpAMP heartbeats are enabled by default in the Supervisor. They can be
disabled by setting `capabilities.reports_heartbeat` to `false`. The
default interval is 30 seconds, but this can be changed by the OpAMP
server sending a ServerToAgent message with the appropriate field set.
This causes the Supervisor to periodically send an empty OpAMP
AgentToServer message in order to keep the connection alive.
For more information see the [OpAMP specification](https://github.com/open-telemetry/opamp-spec/blob/main/specification.md#opampconnectionsettingsheartbeat_interval_seconds).

### Addons Management

The Supervisor may manage non-executable addon packages containing data
used by the Collector, such as GeoIP databases or schema bundles. The
proposed behavior is described in [Addon Packages Flow](#addon-packages-flow).
This functionality is not yet implemented.

### Exporter Connection Settings

The Supervisor will populate the connection settings for exporters in
the Collector configuration file based on the "other_connections" named
settings it receives from the OpAMP Backend. Each named connection
setting corresponds to the exporter with the same name. The Supervisor
will populate exporter settings from OpAMP ConnectionSettings message
the following way:

| **ConnectionSettings**    | **Exporter setting** |
| ------------------------- | -------------------- |
| destination_endpoint      | endpoint             |
| headers                   | headers              |
| certificate.public_key    | tls.cert_file        |
| certificate.private_key   | tls.key_file         |
| certificate.ca_public_key | tls.ca_file          |

The received certificate will be written to local files and the paths to
the files containing the keys will be populated in the corresponding
sections under the \`tls\` setting.

## Collector's opamp Extension

The Supervisor automatically injects the opamp extension in the
Collector's configuration. The opamp extension implements an OpAMP
client with a small subset of OpAMP agent capabilities:

- ReportsStatus. The extension reports agent description and status.
    This is the first message from the client to the server in the OpAMP
    protocol that is essential for beginning OpAMP message exchange.
- ReportsEffectiveConfig. The extension reports the Collector's
    effective config on startup and any time the config changes. In
    order to do this the opamp extension needs [access to the effective
    config](https://github.com/open-telemetry/opentelemetry-collector/issues/6596).
- ReportsHealth. The extension reports Collector's health on startup
    and any time the health changes. In order to do this the opamp
    extension needs access to the health of the Collector. The very
    basic health capability can be replicated by mirroring the
    functionality of the healthcheck extension, a more advanced
    capability depends on the [component status
    reporting](https://github.com/open-telemetry/opentelemetry-collector/pull/6560).

The messages received from the opamp extension are forwarded by the
Supervisor to the destination OpAMP Backend and replies to these
messages that the Supervisor receives from the OpAMP Backend are
forwarded in the opposite direction to the opamp extension. The
Supervisor also peeks into AgentDescription and keeps it for its own use
as necessary (e.g. to use as [log attributes](#own-logs)).

The opamp extension in the Collector will accept the following
configuration:

```yaml
extensions:
  opamp:
    # OpAMP server URL. Supports WS or plain http transport,
    # based on the scheme of the URL (ws,wss,http,https).
    # Any other settings defined in ClientConfig is squashed. This
    # includes ability to specify an "auth" setting that refers
    # to an extension that implements the Authentication interface.
    endpoint:

    # UUID formatted as a 36 character string in canonical
    # representation. Auto-generated on start if missing.
    # Injected by Supervisor.
    # Note: can be deprecated after Collector issue #6599
    # is implemented.
    instance_uid:
```

The extension uses an OpAMP connection to the Supervisor when used with
the Supervisor model.

The extension's configuration cannot be overridden by the remote
configuration.

The same extension can be used to connect directly to the OpAMP Server,
without the Supervisor:

![OpAMP extension architecture diagram](extension-diagram.png)

This is the simplified operation model where only status reporting is
required. Only the 3 capabilities that the extension implements work. No
other OpAMP capabilities are available in this operation model.

When the opamp extension is used without the Supervisor it will need to
know what service.instance.id the Collector's telemetry is using. There
is an [open
issue](https://github.com/open-telemetry/opentelemetry-collector/issues/6599)
to allow this.

*Open Question: when used with Supervisor do we want the Supervisor to
actively periodically query the health of the Collector or we can rely
on opamp extension to report the health when it changes?*

## Collector Executable Updates Flow

> **Note:** The functionality described in this section is not yet fully implemented.
> It is included here for design review purposes. See
> [#47272](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/47272)
> for progress.

The Supervisor will download Collector package updates when offered to
by the OpAMP Server, if the AcceptsPackages capability is enabled.

When using the default configuration, the Supervisor expects the top-level package
in the PackagesAvailable message to contain an OpenTelemetry Contrib collector binary generated by the
[OpenTelemetry Collector Releases repository](https://github.com/open-telemetry/opentelemetry-collector-releases).
The message may also contain addon packages, as described in
[Addon Packages Flow](#addon-packages-flow).

This repository uses [Cosign](https://docs.sigstore.dev/cosign/signing/overview/) to sign the collector binaries.
Cosign is a part of the [Sigstore](https://docs.sigstore.dev/about/overview/) framework - an open source supply
chain security project. By default the Supervisor will use Cosign to verify the collector binary received
in the top-level package of the PackagesAvailable message.

### Configuration

The following parameters are used to configure the Supervisor's behavior when updating the collector.
This configuration and the upgrade behavior is only used when the `accepts_packages` capability is set.

| Parameter | Type | Default | Description |
|-----------|------|---------|-------------|
| `agent.package.agent_binary` | string | `"otelcol-contrib"` (Linux/macOS), `"otelcol-contrib.exe"` (Windows) | Name of the collector binary as it appears inside the archive the supervisor downloads. Used to locate the binary in archives that bundle multiple files. The archive format itself is detected from the download URL and Content-Type header, not configured. |
| `agent.package.verifier.type` | string | `"cosign"` | Specifies which verification type should be used. Specific verifier configuration options are defined below. |

The Supervisor configuration allows for other verification mechanisms to be added in the future. The list of
supported verification methods include:

- `cosign`: The default verification and the method used for verifying binaries generated by the OpenTelemetry Collector Releases repository.
- `none`: **NOT RECOMMENDED** The supervisor will do no verification of the binary received via OpAMP. Set the verifier type parameter to `""`. No additional configuration needed.

### Cosign Overview

This is the verification method compatible with collector binaries generated by the [OpenTelemetry Collector Releases repository](https://github.com/open-telemetry/opentelemetry-collector-releases).
It can be used with any release workflow that uses [Cosign](https://github.com/sigstore/cosign) to sign collector binaries.

![Supervisor architecture diagram](agent-upgrades-e2e.png)

1. During the release workflow, Cosign is used to sign the build artifacts.
2. Cosign gets a signed certificate from [Fulcio](https://github.com/sigstore/fulcio).
3. Cosign writes the artifact digest, computed signature, and certificate to the public
    [Rekor](https://github.com/sigstore/rekor) instance.
4. The release workflow adds the release artifacts and their Cosign
    bundles (`.sigstore.json` files) to the release.
5. An OpAMP server is made aware of the release through some mechanism
    (e.g. manually through user intervention, through polling the GitHub API,
    etc)
6. The OpAMP server sends a PackagesAvailable message with the new agent
    release specified. See the [Expected PackagesAvailable Format](#expected-packagesavailable-format)
    section for more information.
7. The supervisor, on startup, has retrieved the Sigstore trusted root (Fulcio, Rekor,
    certificate transparency log, and timestamp authority keys) from the Sigstore TUF repository.
8. The supervisor downloads the agent binary from the release using
    the URL that the OpAMP server gave it for downloading. Verifies the content hash matches
    the server provided content hash.
9. The supervisor verifies the signature, certificate, and artifact digest in the bundle using the trusted root
    downloaded in step 7. The Rekor transparency log entry and signed timestamp included in the bundle are
    verified offline against the same trusted root; no Sigstore service is contacted at update time.
10. The supervisor replaces and restarts the agent, and the new agent is now running.
    The new agent will give its new AgentDescription and will report its new version.

#### Cosign Configuration

In order to use the Cosign verification process, the `agent.package.verifier.type` parameter must be set to `cosign`.
The following table contains the available configuration options for Cosign verification.

| Parameter | Type | Default | Description |
| ----------- | ------ | --------- | ------------- |
| `agent.package.verifier.cosign.github_workflow_repository` | string | `"open-telemetry/opentelemetry-collector-releases"` | The GitHub repository that generated & signed the collector binary in a workflow. Can be set to empty string to skip verifying the repository field in the certificate. |
| `agent.package.verifier.cosign.identities` | array | See below | A list of identities to verify the signature matches against. Each identity must specify one of (`issuer` OR `issuer_regex`) AND one of (`subject` OR `subject_regex`). Only one identity needs to match for verification to pass. |
| `agent.package.verifier.cosign.identities.issuer` | string | `"https://token.actions.githubusercontent.com"` | The exact OIDC Issuer for the identity. Cannot be used with `issuer_regex`. |
| `agent.package.verifier.cosign.identities.issuer_regex` | string | N/A | A regular expression for matching the OIDC Issuer. Cannot be used with `issuer`. |
| `agent.package.verifier.cosign.identities.subject` | string | N/A | The exact OIDC Subject for the identity. Cannot be used with `subject_regex`. |
| `agent.package.verifier.cosign.identities.subject_regex` | string | `^https://github.com/open-telemetry/opentelemetry-collector-releases/.github/workflows/base-release.yaml@refs/tags/[^/]*$` | A regular expression for matching the OIDC Subject. Cannot be used with `subject`. |

#### Expected PackagesAvailable Format

The Collector executable is represented by a single top-level package.
The PackagesAvailable message may also contain addon packages as described
in [Addon Packages Flow](#addon-packages-flow). The following requirements
apply to the top-level package:

- This package MUST have an empty name.
- The type of the package MUST be top level.
- The version field SHOULD be the version of the agent. (e.g. `v0.158.0`)
- The download URL MUST point to a supported archive format, containing a file matching
    the binary name the supervisor is configured to expect. This file will be used as the agent binary.
- The content hash MUST be the sha256 sum of the artifact.
- The signature field MUST be a Sigstore bundle, as described in the
    [Signature Format](#signature-format) section.

Example:

```go
&protobufs.PackagesAvailable{
    Packages: map[string]*protobufs.PackageAvailable{
        "": {
            Type:    protobufs.PackageType_PackageType_TopLevel,
            Version: "v0.158.0",
            Hash: packageHash
            File: &protobufs.DownloadableFile{
                DownloadUrl: "https://github.com/open-telemetry/opentelemetry-collector-releases/releases/download/v0.158.0/otelcol-contrib_0.158.0_linux_amd64.tar.gz",
                ContentHash: "7623348c295ec7b00d86c30040a30730f7e3537e813b34c880c1d5abb9bbe8d5",
                // contents of otelcol-contrib_0.158.0_linux_amd64.tar.gz.sigstore.json
                Signature:   sigstoreBundle,
            },
        },
    },
    AllPackagesHash: allPackagesHash,
}
```

#### Signing

In order for an agent package to be accepted by the supervisor, the
package MUST be signed. By default, the supervisor expects the agent tarball to be signed
using [Cosign](https://github.com/sigstore/cosign) keyless signing, which produces a
[Sigstore bundle](https://docs.sigstore.dev/about/bundle/) per artifact.

The bundle is used as the file's signature in the PackagesAvailable message.

#### Signing Flow

During release, the [opentelemetry-collector-releases](https://github.com/open-telemetry/opentelemetry-collector-releases)
repository uses Cosign to sign artifacts. Cosign generates a public and private key pair, using the private key to sign
the release artifact (the agent tarball).

Cosign will use an OpenID Connect identity token to request a certificate from
[Fulcio](https://github.com/sigstore/fulcio). The identity token is issued by GitHub actions and the token identifies as
the GitHub repository action running the release.

After Fulcio verifies the token, it signs a short-lived x509 certificate for
the release workflow.

The certificate signed by Fulcio is bound to the identity token and the public key. This certificate can be used
to verify the identity of the signer and verify the artifacts have not been tampered with.

Cosign then writes the Fulcio issued certificate, artifact signature, and artifact digest to
[Rekor](https://github.com/sigstore/rekor), a public transparency log, and obtains a signed timestamp
from the Sigstore timestamp authority. Afterwards, the certificate, signature, Rekor log entry, and
timestamp are packaged into a Sigstore bundle and included in the release as a `.sigstore.json` file
for the given artifact.

As a result, the bundle alone can be used to verify the identity of the signer, verify that the
artifact that was downloaded is the same artifact that was signed, and verify the certificate/signature
was not tampered with via its inclusion in Rekor.

For more information on keyless signing and Cosign, see the
[Cosign docs](https://docs.sigstore.dev/cosign/signing/overview/).

#### Signature Format

In the PackagesAvailable message, the signature MUST be the contents of the
Sigstore bundle generated by Cosign for the artifact, unmodified. This is the
content of `.sigstore.json` file with a name matching the release artifact (e.g.
`otelcol-contrib_0.158.0_linux_amd64.tar.gz.sigstore.json`). The bundle is a
JSON document with media type `application/vnd.dev.sigstore.bundle.v0.3+json`
containing the signing certificate, the artifact signature, the Rekor
transparency log entry, and a signed timestamp.

OpenTelemetry Collector releases prior to `v0.158.0` published separate `.sig`
and `.pem` files instead of a bundle. The supervisor does not accept those files
directly. To deliver such a release, the OpAMP server can combine the artifact,
`.sig`, and `.pem` files into an equivalent bundle with
`cosign bundle create --artifact <file> --signature <file>.sig --certificate <file>.pem --rekor-url https://rekor.sigstore.dev`
and send the resulting `.sigstore.json` as the signature. The resulting bundle
carries the Rekor transparency log entry but no signed timestamp; the log entry's
integration time is used in its place during verification.

#### Signature Verification

After receiving the PackagesAvailable message, the supervisor will verify the package's integrity.

The signature on the artifact is verified using the public key bound to the Fulcio certificate to ensure
the package has not been tampered with. Additionally the identity on the certificate is verified and checked
against an expected identity. The certificate is also verified to be an authentic certificate generated by Fulcio.

The [Rekor](https://github.com/sigstore/rekor) transparency log entry and signed timestamp carried in the bundle are
also verified to ensure the given artifact signature, artifact digest, and certificate were logged while the
certificate was valid. This ensures the package matches the package that was generated at release.

This process of signature verification requires several things.

A list of configurable options include:

- A set of identities (issuer/subject pairs) to verify the signature against.
  - By default, this will be issuer/subject used to sign the agent release
        from the [opentelemetry-collector-releases](https://github.com/open-telemetry/opentelemetry-collector-releases)
        repository.
- (optional) the name of the github repository that generated the artifact.
  - By default, this is "open-telemetry/opentelemetry-collector-releases".
  - This field may be explicitly set empty to skip verifying the repository field
        in the certificate

Additionally the Sigstore trusted root is needed. It is retrieved by the supervisor at startup from the
public Sigstore TUF repository, "<https://tuf-repo-cdn.sigstore.dev>", and contains:

- The [Fulcio](https://github.com/sigstore/fulcio) root and intermediate certificates.
- The trusted [Rekor](https://github.com/sigstore/rekor) public keys.
- The trusted certificate transparency (CT) log public keys.
- The trusted timestamp authority certificates.

Verification itself is performed offline using the bundle and the trusted root; no Sigstore service
is contacted at update time.

For a more in depth explanation of how Cosign/Sigstore works, see
[Sigstore's docs](https://docs.sigstore.dev/about/overview/#how-sigstore-works).

## Addon Packages Flow

> **Note:** The functionality described in this section is not yet fully implemented.
> It is included here for design review purposes. See
> [#52727](https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/52727)
> for progress.

The Supervisor supports addon packages as typed addons. Each addon
type is implemented in Supervisor code, and the type is part of the
package name: `<type>:<name>`, for example `file:geoip`.

Addons are limited to non-executable content, such as schemas and other
data bundles read by the Collector. Managing additional agents or
executables is outside addon package scope.

### Configuration

The following parameters are used to configure the Supervisor’s addon management
behavior. This configuration and addon management behavior are only used when
`accepts_packages` is enabled.

| Parameter | Type | Default | Description |
|-----------|------|---------|-------------|
| `addons.directory` | string | `<storage.directory>/addons` | Root directory for installed addon content. Each addon is installed in a subdirectory using the addon name. See [Installation](#installation). |

For addon types that support configuration, the
Supervisor accepts addon configuration when `accepts_remote_config` is
enabled and reports effective addon configuration when
`reports_effective_config` is enabled.

### Addon Types

The server should only offer addon types supported by the Supervisor. The
built-in `file` type provides generic file artifact support. Distributions may
register custom types through `supervisor.WithAddonFactories(...)` when
constructing the Supervisor to customize how addon content is installed,
configured, removed, or whether a change requires a Collector restart.
Custom types remain limited to non-executable addons. Servers offering custom
types must know the distribution's supported types and their configuration
requirements (if applicable).

#### File

The built-in `file` type accepts a `.tar.gz`/`.tgz` archive or a single
file. It runs nothing, but restarts the Collector when the files change,
since many components read their files at startup. Archives preserve their
relative paths within the installation directory. Individual files use the
last path segment of the download URL as their filename, excluding the query
string. The `file` type does not accept addon configuration.

For example, a server can offer `file:geoip` with a download URL ending in
`geoip.mmdb`. With the installation layout described [below](#installation),
the Collector can reference:

```yaml
processors:
  geoip:
    providers:
      maxmind:
        database_path: /var/lib/otelcol/supervisor/addons/geoip/geoip.mmdb
```

### Expected Addon Package Format

The `PackagesAvailable` packages map may contain the Collector's
top-level package under the empty key and multiple addon packages.
Each addon entry MUST have:

- A key of the form `<type>:<name>`. The type
    identifies a registered factory and follows the Collector component
    type naming rules. The name is non-empty and identifies an addon
    instance. Names must be unique across addons, and addon packages
    that resolve to the same installation directory are rejected.  See
    [Installation](#installation) for name restrictions.
- The addon package type, `PackageType_Addon`.
- A version identifying the offered release, a package `hash`, and a
    `file` describing the download.
- A `file.content_hash` containing the SHA-256 digest of the downloaded
    bytes. Package and aggregate hashes remain opaque server-provided
    identifiers, distinct from this content digest.

The Supervisor verifies downloaded content against `file.content_hash`
before installation. Addon package signature verification can reuse the
mechanisms described in the [Collector Executable Updates Flow](#collector-executable-updates-flow),
but with separately configured trusted signers.

An invalid name or unsupported addon type is reported as `INSTALL_FAILED`, with an error
identifying the package.

Example:

```go
&protobufs.PackagesAvailable{
    Packages: map[string]*protobufs.PackageAvailable{
        "file:geoip": {
            Type:    protobufs.PackageType_PackageType_Addon,
            Version: "v0.1.0",
            Hash:    packageHash,
            File: &protobufs.DownloadableFile{
                DownloadUrl: "https://example.com/geoip.mmdb",
                ContentHash: fileContentHash,
            },
        },
        // Include the top-level package and other addons, if managed.
    },
    AllPackagesHash: allPackagesHash,
}
```

### Installation

Each addon is installed under: `<addons.directory>/<name>/`

`<name>` is the portion of the package name after the type prefix.
It MUST be a valid single directory name on the host platform, excluding
`.` and `..` and containing no path separators. Packages that violate
these naming requirements or resolve to the same installation directory
as another addon MUST be rejected before installation.

The content directory is stable across upgrades and Supervisor restarts.
Addon content must not escape its installation directory, and installed files
must be readable by the configured Collector user.
A failed download, verification, or installation must leave the previously
installed content available.
Once successfully installed, addon content is not reverted in response to
Collector startup or health failures.

### Addon Configuration

Addon types may support remote configuration, for example to customize
bundle contents without the need to publish a new package.

Addon configuration can be sent in `remote_config`, and no new protocol fields
are needed. Each addon's configuration is one entry in
`AgentRemoteConfig.config.config_map`, keyed by the addon's
package name and marked with `role: addon-config`. The role
keeps it out of the Collector config, and the body is opaque to
OpAMP. Each type defines its format, and `content_type` describes it.
Removing an addon configuration entry removes only its configuration,
not its package.

For example, a distribution may register a `custom_rules` type that accepts
YAML configuration with a `test_config` setting. The server sends the
following `remote_config` for `custom_rules:customPkg1`:

```go
&protobufs.AgentRemoteConfig{
    Config: &protobufs.AgentConfigMap{
        ConfigMap: map[string]*protobufs.AgentConfigObject{
            "custom_rules:customPkg1": {
                Body:        []byte("test_config: true"),
                ContentType: "text/yaml",
                Role:        "addon-config",
            },
            // Include any Collector configuration entries that should remain configured.
        },
    },
    ConfigHash: configHash,
}
```

Configuration received before its addon is installed remains pending and
is reported as `APPLYING`. Once the addon is installed, the Supervisor
applies its configuration from the most recently received remote configuration.
RemoteConfigStatus reports `FAILED` if the addon rejects
its configuration, with an error identifying the addon.
An addon rejecting new configuration retains its last successfully applied
configuration.
RemoteConfigStatus is `APPLIED` only after the Collector and all configured
addons have successfully applied their configuration.

When effective configuration reporting is enabled, the Supervisor merges
successfully applied addon configuration with the Collector's effective
configuration under the same package keys and `addon-config` role,
preserving the applied body's content type.

After the configuration is successfully applied, the Supervisor reports
the following `effective_config`:

```go
&protobufs.EffectiveConfig{
    ConfigMap: &protobufs.AgentConfigMap{
        ConfigMap: map[string]*protobufs.AgentConfigObject{
            "": { // Collector effective configuration
                Body:        effectiveCollectorConfig,
                ContentType: "text/yaml",
            },
            "custom_rules:customPkg1": { // Addon configuration
                Body:        []byte("test_config: true"),
                ContentType: "text/yaml",
                Role:        "addon-config",
            },
        },
    },
}
```

### Lifecycle

Package offers and remote configuration are independent. Omitting either
field leaves its previous state unchanged. When present, each contains
the complete desired addon set or remote configuration, respectively.
Previously managed addons omitted from the offer are uninstalled.
Package offers and remote configuration may arrive together or in either
order.

The Supervisor reconciles addons after every package sync and config
change, and at startup. Package installation failure does not block
Collector configuration changes. Collector restarts required by package
or configuration changes wait for package synchronization to finish,
with at most one such restart per message.
Custom types may avoid a restart when one is not needed.
On startup, the Supervisor restores installed addons and their
configuration before starting the Collector.

Explicit package removal status reporting depends on the changes
tracked in [opamp-spec#405](https://github.com/open-telemetry/opamp-spec/issues/405).

## Future Work

- Decide if we want to have Supervisor-less AcceptsRemoteConfig
    capability in the Collector. This currently can't be done by using
    just an extension. At the minimum it requires a config Provider.
- Consider extending the Supervisor to be able to manage multiple
    Collector instances.

## References

- OpAMP Specification:
    [https://github.com/open-telemetry/opamp-spec/blob/main/specification.md](https://github.com/open-telemetry/opamp-spec/blob/main/specification.md)
- OpAMP client and server implementation in Go:
    [https://github.com/open-telemetry/opamp-go](https://github.com/open-telemetry/opamp-go)
- Example Supervisor implementation:
    [https://github.com/open-telemetry/opamp-go/tree/main/internal/examples/supervisor](https://github.com/open-telemetry/opamp-go/tree/main/internal/examples/supervisor)
- OpAMP Milestone in the Collector:
    [https://github.com/open-telemetry/opentelemetry-collector/milestone/29](https://github.com/open-telemetry/opentelemetry-collector/milestone/29)

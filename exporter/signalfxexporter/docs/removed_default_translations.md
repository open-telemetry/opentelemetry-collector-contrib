# Migrate from removed default translations

The SignalFx exporter no longer generates the five metrics below. To export the
corresponding source metrics, configure the `hostmetrics` receiver and the
`signalfx` exporter in the same Collector metrics pipeline.

## Configure the hostmetrics receiver

Enable the scrapers for the source metrics you want to collect.

| Old metric | New metric |
| --- | --- |
| `memory.total` | `system.memory.limit` |
| `process.cpu_time_seconds` | `process.cpu.time` |
| `system.disk.operations.total` | `system.disk.operations` |
| `system.network.io.total` | `system.network.io` |
| `system.network.packets.total` | `system.network.packets` |

The `process`, `disk`, and `network` scrapers enable the listed metrics by
default. To collect `system.memory.limit`, enable it explicitly in your memory
scraper configuration:

```yaml
receivers:
  hostmetrics:
    scrapers:
      memory:
        metrics:
          system.memory.limit:
            enabled: true
```

## Configure the SignalFx exporter

The exporter [excludes `system.network.packets` by default](../internal/translation/default_metrics.yaml).
To export it from the `network` scraper, add it to the exporter's
`include_metrics` list. This overrides the default exclusion:

```yaml
exporters:
  signalfx:
    include_metrics:
      - metric_name: system.network.packets
```

`include_metrics` only controls filtering. Remove entries for the old metric
names if you added them solely to opt in to the removed translations. If a
receiver supplies metrics under those names directly, the exporter passes them
through by default. To keep dropping them, add the names to `exclude_metrics`
and remove any matching `include_metrics` entries.

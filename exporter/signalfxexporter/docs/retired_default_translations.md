# Migrate from retired default translations

Update charts that use the retired metric names to query these source metrics:

| Retired metric | Source metric | Configuration or query change |
| --- | --- | --- |
| `memory.total` | `system.memory.limit` | Enable the metric in the hostmetrics memory scraper. |
| `process.cpu_time_seconds` | `process.cpu.time` | Filter to `user` and `system` using `state` for legacy data or `cpu.mode` for stable data. Sum across that attribute. |
| `system.disk.operations.total` | `system.disk.operations` | Sum across `device` while keeping `direction`. |
| `system.network.io.total` | `system.network.io` | Sum across `device` while keeping `direction`. |
| `system.network.packets.total` | `system.network.packets` | Add the source metric to `include_metrics` and sum across `device` while keeping `direction`. |

If your process CPU datapoints carry both `state` and `cpu.mode` during migration, omit both attributes from the grouping to get one CPU total per process.

Merge these settings into your existing receiver and exporter configurations as needed:

```yaml
receivers:
  hostmetrics:
    scrapers:
      memory:
        metrics:
          system.memory.limit:
            enabled: true

exporters:
  signalfx:
    include_metrics:
      - metric_name: system.network.packets
```

The exporter passes through metrics received under these names by default. To keep dropping them, add the names to `exclude_metrics` and remove any matching `include_metrics` entries.

# yaml Source

Looks up keys from a YAML file loaded at startup. Supports both scalar values (1:1 mapping) and nested maps (1:N mapping). The file is loaded during `Start` and kept in memory; set `reload_interval` to re-read it periodically without restarting the collector.

## Configuration

| Field | Description | Default |
| ----- | ----------- | ------- |
| `path` | Path to the YAML file containing key-value mappings (required) | - |
| `reload_interval` | If `> 0`, re-read the file on this interval so changes take effect without a collector restart. `0` disables reloading. On a failed reload the previously loaded data is kept and a warning is logged. | `0` |

## Examples

### Scalar values (1:1)

YAML file:

```yaml
user001: "Alice Johnson"
user002: "Bob Smith"
```

Processor config:

```yaml
processors:
  lookup:
    source:
      type: yaml
      path: /etc/otel/mappings.yaml
    lookups:
      - key: log.attributes["user.id"]
        attributes:
          - destination: user.name
            default: "Unknown User"
```

### Nested maps (1:N)

YAML file:

```yaml
user001:
  name: "Alice Johnson"
  email: "alice@example.com"
  role: "admin"
user002:
  name: "Bob Smith"
  email: "bob@example.com"
  role: "viewer"
```

Processor config:

```yaml
processors:
  lookup:
    source:
      type: yaml
      path: /etc/otel/user-details.yaml
    lookups:
      - key: log.attributes["user.id"]
        attributes:
          - source: name
            destination: user.name
          - source: email
            destination: user.email
          - source: role
            destination: user.role
```

## Benchmarks

Run with `go test -run='^$' -bench=BenchmarkYAMLSourceLookup$ -count=10 ./internal/source/yaml/`
and summarize with [benchstat](https://pkg.go.dev/golang.org/x/perf/cmd/benchstat).

Each iteration runs a batch of lookups. Per-lookup cost (median of 10 runs ± 95% confidence
interval, GCP c4-standard-4, Intel Xeon Platinum 8581C):

| Map Size      | Batch | ns/lookup |
|---------------|-------|-----------|
| 10 entries    | 1     | 26.2 ± 1% |
| 10 entries    | 10    | 26.0 ± 1% |
| 10 entries    | 100   | 25.7 ± 1% |
| 10 entries    | 1,000 | 26.0 ± 2% |
| 100 entries   | 1     | 26.1 ± 0% |
| 100 entries   | 10    | 26.1 ± 4% |
| 100 entries   | 100   | 26.1 ± 3% |
| 100 entries   | 1,000 | 26.1 ± 3% |
| 1,000 entries | 1     | 26.1 ± 3% |
| 1,000 entries | 10    | 25.9 ± 1% |
| 1,000 entries | 100   | 26.0 ± 3% |
| 1,000 entries | 1,000 | 26.0 ± 3% |

Lookup time is constant regardless of map size and batch size, with zero allocations.

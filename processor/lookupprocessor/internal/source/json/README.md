# json Source

Looks up keys from a JSON file loaded at startup. The file must contain a single top-level JSON object whose keys are the lookup keys. Supports both scalar values (1:1 mapping) and nested objects (1:N mapping). The file is loaded during `Start` and kept in memory; set `reload_interval` to re-read it periodically without restarting the collector.

Values keep their JSON types: strings, booleans, nested objects and arrays are returned as-is, integral numbers within the int64 range become integers, and all other numbers become doubles. A `null` value is returned as an empty value.

## Configuration

| Field | Description | Default |
| ----- | ----------- | ------- |
| `path` | Path to the JSON file containing key-value mappings (required) | - |
| `reload_interval` | If `> 0`, re-read the file on this interval so changes take effect without a collector restart. `0` disables reloading. On a failed reload the previously loaded data is kept and a warning is logged. | `0` |

## Examples

### Scalar values (1:1)

JSON file:

```json
{
  "user001": "Alice Johnson",
  "user002": "Bob Smith"
}
```

Processor config:

```yaml
processors:
  lookup:
    source:
      type: json
      path: /etc/otel/mappings.json
    lookups:
      - key: log.attributes["user.id"]
        attributes:
          - destination: user.name
            default: "Unknown User"
```

### Nested objects (1:N)

JSON file:

```json
{
  "user001": {"name": "Alice Johnson", "email": "alice@example.com", "role": "admin"},
  "user002": {"name": "Bob Smith", "email": "bob@example.com", "role": "viewer"}
}
```

Processor config:

```yaml
processors:
  lookup:
    source:
      type: json
      path: /etc/otel/user-details.json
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

Run with `go test -bench=. ./internal/source/json/`

Single-lookup performance across different map sizes (12th Gen Intel Core i7-12700H, `GOMAXPROCS=4`):

| Map Size | ns/op | allocs/op |
|----------|-------|-----------|
| 10 entries | 83 | 0 |
| 100 entries | 140 | 0 |
| 1,000 entries | 99 | 0 |
| 10,000 entries | 80 | 0 |

Lookup time does not grow with map size (Go map access is O(1)), with zero allocations.

Load (parse) time for a 100,000-entry host-to-datacenter table, run with `go test -bench=BenchmarkJSONSourceLoad -benchmem ./internal/source/json/` (same hardware; the machine was under other load, so these numbers are indicative):

| Table | ms/op | MB/op | allocs/op |
|-------|-------|-------|-----------|
| 1:1 scalar values | ~90 | 36 | 400,552 |
| 1:N objects (`{"datacenter": ...}`) | ~150 | 71 | 700,554 |

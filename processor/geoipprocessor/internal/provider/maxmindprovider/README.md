# MaxMind GeoIP Provider

> Use of MaxMind and other geolocation databases are subject to applicable licenses and terms governing the databases. Consult the database provider for the latest applicable terms.

This package provides a MaxMind GeoIP provider for use with the OpenTelemetry GeoIP processor. It leverages the [geoip2-golang package](https://github.com/oschwald/geoip2-golang) to query geographical information associated with IP addresses from MaxMind databases. See recommended clients: https://dev.maxmind.com/geoip/docs/databases#api-clients

# Features

- Supports GeoIP2-City and GeoLite2-City database types.
- Retrieves and returns geographical metadata for a given IP address. The generated attributes follow the internal [Geo conventions](../../convention/attributes.go).

## Configuration

Set exactly one of the following:

- `database_path`: local file path to a GeoIP2-City or GeoLite2-City database.
- `download`: settings to download the database from a URL at startup. See [Download Database from URL](#download-database-from-url).

### Download Database from URL

> [!NOTE]
> The `download` setting is in development. Its configuration and behavior can change.
> See for details https://github.com/open-telemetry/opentelemetry-collector-contrib/issues/54264.

The provider downloads the database from a URL when the collector starts. A future enhancement will support periodic downloads to keep the database up to date.

- `url` (required): the URL to download the database from. The response can be a `tar.gz`, `tar`, `gzip`, `zip`, or raw `.mmdb` file. Basic auth credentials can be set in the URL userinfo.
- `url_resolver` (optional): the ID of an extension that receives `url` and returns the URL to download the database from.
- `on_startup_error` (default: `fail`): the behavior when the download fails at startup.
  - `fail`: the collector does not start.
  - `skip`: the collector starts. Lookups return an error, and the processor `error_mode` controls what happens to the data.
- `dir` (default: the OS temp directory): the directory for the downloaded database file. The directory must be writable. A `zip` download is also copied here until the database is extracted.
- `client_timeout` (default: `5m`): the maximum time for one download, including the `url_resolver` call. The processor start will block until the download is complete or the timeout is reached.
- `max_size` (default: `268435456`, 256 MiB): the maximum size of the download, of the decompressed archive, and of the database, in bytes.

```yaml
processors:
  geoip:
    providers:
      maxmind:
        download:
          url: https://example.com/database/GeoLite2-City.tar.gz
```

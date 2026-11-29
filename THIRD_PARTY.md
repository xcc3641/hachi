# Third-party dependencies

Licenses of the dependencies that are compiled into the binaries. All are
permissive (MIT, BSD, Apache-2.0); none is copyleft. Copied third-party code
is listed in NOTICE.

## Go modules (server `go.mod` and console `console/go.mod`)

| Module | License |
|---|---|
| `github.com/ClickHouse/ch-go@v0.75.0` | Apache-2.0 |
| `github.com/ClickHouse/clickhouse-go/v2@v2.51.0` | Apache-2.0 |
| `github.com/andybalholm/brotli@v1.3.0` | MIT |
| `github.com/cespare/xxhash/v2@v2.3.0` | MIT |
| `github.com/ebitengine/purego@v0.11.1` | Apache-2.0 |
| `github.com/egoist/mygo@v0.8.4-0.20261108101141-c8e911e32796` | MIT |
| `github.com/go-faster/city@v1.0.1` | MIT |
| `github.com/go-faster/errors@v0.8.0` | BSD-3-Clause |
| `github.com/go-text/typesetting@v0.3.5` | BSD-3-Clause |
| `github.com/google/uuid@v1.6.0` | BSD-3-Clause |
| `github.com/jackc/pgpassfile@v1.0.0` | MIT |
| `github.com/jackc/pgservicefile@v0.0.0-20240606120523-5a60cdf6a761` | MIT |
| `github.com/jackc/pgx/v5@v5.13.0` | MIT |
| `github.com/jackc/puddle/v2@v2.2.3` | MIT |
| `github.com/klauspost/compress@v1.20.5` | Apache-2.0 |
| `github.com/parquet-go/bitpack@v1.0.3` | Apache-2.0 |
| `github.com/parquet-go/jsonlite@v1.5.5` | MIT |
| `github.com/parquet-go/parquet-go@v0.32.1` | Apache-2.0 |
| `github.com/paulmach/orb@v0.14.0` | MIT |
| `github.com/pierrec/lz4/v4@v4.1.33` | BSD-3-Clause |
| `github.com/segmentio/asm@v1.2.1` | MIT |
| `github.com/shopspring/decimal@v1.6.0` | MIT |
| `github.com/twpayne/go-geom@v1.6.1` | BSD-2-Clause |
| `go.opentelemetry.io/otel/trace@v1.47.0` | Apache-2.0 |
| `go.opentelemetry.io/otel@v1.47.0` | Apache-2.0 |
| `golang.org/x/image@v0.46.0` | BSD-3-Clause |
| `golang.org/x/sync@v0.25.0` | BSD-3-Clause |
| `golang.org/x/sys@v0.49.0` | BSD-3-Clause |
| `golang.org/x/text@v0.41.0` | BSD-3-Clause |
| `golang.org/x/text@v0.43.0` | BSD-3-Clause |
| `google.golang.org/protobuf@v1.36.12` | BSD-3-Clause |

## Dart packages (`sdk/hachi_flutter`, `sdk/hachi_sentry`)

| Package | License |
|---|---|
| `device_info_plus` | BSD-3-Clause |
| `package_info_plus` | BSD-3-Clause |
| `path_provider` | BSD-3-Clause |
| `sentry_flutter` (hachi_sentry only) | MIT |

## Assets and icons (`console/`)

| Asset | Source | License |
|---|---|---|
| Console SVG icon set (navigation, toolbar, dashboards, metrics, status) | [Phosphor Icons](https://phosphoricons.com) v2.1.1 (`@phosphor-icons/core`, `phosphor-icons/core`) | MIT |
| Brand marks of the 网站 rankings (referrers, UTM sources, browsers, systems) | [Simple Icons](https://simpleicons.org) v16.39.0 (`simple-icons`); brand names and logos remain their owners' trademarks | CC0 1.0 |

Regenerate the Go list after changing `go.mod` (license read from each
module's LICENSE file in the module cache).

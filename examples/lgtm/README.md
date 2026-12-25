# Observability demo: go-kvs-client on Grafana LGTM

A cache-aside workload against the **Redis** and **DynamoDB** backends that
exports traces, metrics and logs over OTLP to
[`grafana/otel-lgtm`](https://github.com/grafana/docker-otel-lgtm): an
OpenTelemetry Collector, Prometheus, Tempo, Loki and Grafana in one container.

![Grafana dashboard of the demo](../../docs/img/lgtm-dashboard.png)

## Run it

From the repository root, with Docker running:

```shell
task demo        # start the stack, then run the workload until Ctrl-C
```

Open <http://localhost:3000/d/kvs-demo> (no login). Metrics are exported every
5 seconds, so the panels fill within a minute.

```shell
task demo:up                      # only start the stack
task demo -- -duration 5m -keys 500   # pass flags to the workload
task demo:down                    # stop the stack and delete its data
```

| Service | Port | |
|---|---|---|
| Grafana | 3000 | dashboards, Explore for Tempo / Loki / Prometheus |
| OTLP | 4317 (gRPC), 4318 (HTTP) | where the workload sends telemetry |
| Redis | 6379 | backend |
| LocalStack (DynamoDB) | 4566 | backend; the workload creates the table with TTL |

## What the workload does

Each request alternates between the backends and reads a random user ID out of
`-keys` (200):

- **Hit**: the user is cached.
- **Miss**: it is not, so the workload "loads" it and caches it for `-ttl`
  (20 s). Expiring entries keep the hit ratio from reaching 100%.
- **Error**: 1% of requests (`-corrupt`) read a value that does not decode
  into the user type.
- Every 10th request (`-bulk-every`) is a bulk read of 5 IDs, where each key
  counts on its own.

Run `go run ./lgtm -h` from `examples/` for every flag.

## What to look at

**Dashboard `go-kvs-client: cache hits, misses and backends`**

- *Hit ratio*, *Lookups / s*, *Error ratio* per container (DynamoDB table, Redis
  key prefix), from the library's `kvs.client.lookups` counter, exported to
  Prometheus as `kvs_client_lookups_total`.
- *Lookups / s by result*: hits, misses and errors stacked.
- *Redis: connection use time*: p50/p95/p99 from `redisotel`.
- *Recent traces* (Tempo) and *Logs* (Loki). Click a trace to open it.

**Traces.** Every request is a server span with the backend's spans inside it.
A DynamoDB miss shows `DynamoDB.GetItem` followed by the `DynamoDB.PutItem` that
caches the user; a Redis one shows the `get` and `set` commands. Spans carry
`kvs.backend` and `cache.hit`, so in Explore → Tempo you can search
`{span.cache.hit=false && span.kvs.backend="dynamodb"}`.

**Logs.** The workload logs through the OpenTelemetry `slog` bridge, so each log
line carries the trace and span IDs of its request. In Loki, open a
`cache lookup failed` line and follow its trace ID to Tempo.

## How it is wired

[`otel.go`](otel.go) installs global tracer, meter and logger providers with
OTLP gRPC exporters. Nothing else needs configuring:

- `kvs.NewKVSClient` records `kvs.client.lookups` with the global meter provider.
- `redis.WithTracing()` and `redis.WithMetrics()` use the global providers.
- `otelaws.AppendMiddlewares` adds DynamoDB spans to the AWS config.

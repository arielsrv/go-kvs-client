// Package kvs provides a generic, type-safe key-value store client with
// pluggable storage backends.
//
// [KVSClient] implements [Client] for any value type T. It marshals values to
// JSON and delegates storage to a [LowLevelClient], so the same code works
// against any backend:
//
//   - [github.com/arielsrv/go-kvs-client/kvs/dynamodb] stores items in an AWS
//     DynamoDB table.
//   - [github.com/arielsrv/go-kvs-client/kvs/redis] stores items in Redis
//     (standalone, Sentinel or Cluster).
//
// Both backends write the same JSON wire format, accept at most 100 keys per
// bulk read ([ErrTooManyKeys]) and de-duplicate concurrent reads of the same
// key.
//
// # Usage
//
// Build a backend and pass it to [NewKVSClient]:
//
//	lowLevelClient := redis.NewBuilder(
//		redis.WithAddresses("localhost:6379"),
//		redis.WithKeyPrefix("__kvs:users"),
//		redis.WithTTL(24*time.Hour),
//	).Build()
//	defer lowLevelClient.Close()
//
//	client := kvs.NewKVSClient[User](lowLevelClient)
//
//	err := client.SaveWithContext(ctx, "user:42", &User{Name: "Jane"}, time.Hour)
//	user, err := client.GetWithContext(ctx, "user:42")
//
// Every method has a variant without a context, which uses
// [context.Background].
//
// # Expiration
//
// Save and BulkSave accept an optional TTL as a [time.Duration] relative to
// now. When it is omitted, the backend's default TTL applies, if one was
// configured. A zero default means items do not expire.
//
// Expirations are kept in whole seconds, rounded down. Both backends keep an
// item through its expiration second, so it expires at most a second after
// its TTL, never before.
//
// # Errors
//
// Failures are reported with the sentinel errors of type [KeyValueError], such
// as [ErrKeyNotFound]. Compare them with [errors.Is]:
//
//	user, err := client.Get("user:42")
//	if errors.Is(err, kvs.ErrKeyNotFound) {
//		// cache miss
//	}
//
// Bulk reads skip keys that are not found instead of failing.
//
// # Metrics
//
// [KVSClient] counts key lookups with the OpenTelemetry counter
// kvs.client.lookups ([LookupsMetricName]), under the [MeterName] scope. Its
// attributes are:
//
//   - kvs.container: the backend's [LowLevelClient.ContainerName], such as the
//     DynamoDB table or the Redis key prefix.
//   - kvs.operation: [OperationGet] or [OperationBulkGet].
//   - kvs.result: [ResultHit], [ResultMiss] (the key does not exist) or
//     [ResultError] (the lookup failed or the value could not be decoded
//     into T).
//
// Each key counts once, so a bulk read of three keys that finds two records
// two hits and one miss. A failed bulk read counts every key as an error.
// Saves are not counted.
//
// The counter uses the global MeterProvider, which records nothing until the
// application sets one with [otel.SetMeterProvider]. Pass [WithMeterProvider]
// to use another. Latency, errors and connection pool metrics of the backend
// itself come from its own instrumentation: see the dynamodb and redis
// packages.
//
// The container name is read once, on the first lookup. Strict mocks of
// [LowLevelClient] that serve lookups must allow that call, for example with
// mockery: m.EXPECT().ContainerName().Return("users").Maybe().
//
// [otel.SetMeterProvider]: https://pkg.go.dev/go.opentelemetry.io/otel#SetMeterProvider
package kvs

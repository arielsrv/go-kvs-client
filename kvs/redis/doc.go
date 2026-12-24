// Package redis implements [kvs.LowLevelClient] on top of Redis.
//
// [Builder.Build] returns a client built on [GoRedisClient], an adapter for
// github.com/redis/go-redis/v9 that supports standalone, Sentinel and Cluster
// deployments:
//
//   - Standalone: a single address.
//   - Sentinel: the Sentinel addresses plus [WithMasterName].
//   - Cluster: several addresses without a master name.
//
// Values are stored as JSON strings under the configured key prefix, so
// "__kvs:users" and the key "42" are stored as "__kvs:users:42".
//
// # Usage
//
//	lowLevelClient := redis.NewBuilder(
//		redis.WithAddresses("localhost:6379"),
//		redis.WithKeyPrefix("__kvs:users"),
//		redis.WithTTL(24*time.Hour),
//		redis.WithTracing(),
//		redis.WithMetrics(),
//	).Build()
//	defer lowLevelClient.Close()
//
//	client := kvs.NewKVSClient[User](lowLevelClient)
//
// # Behavior
//
// The client keeps the same contract as the DynamoDB backend:
//
//   - Concurrent reads of the same key are de-duplicated.
//   - An item's own TTL takes precedence over the builder default; an item
//     whose TTL has already passed is not written.
//   - Bulk reads accept at most [MaxBulkKeys] keys and return
//     [kvs.ErrTooManyKeys] otherwise.
//
// # Testing
//
// [Builder.FakeBuild] returns a client backed by [FakeClient], an in-memory
// [Client] that honors TTLs. Use [Builder.BuildWithClient] to plug in any
// other [Client] implementation.
package redis

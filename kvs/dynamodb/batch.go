package dynamodb

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"

	"github.com/arielsrv/go-kvs-client/kvs"
)

// ErrUnprocessed is returned by bulk operations when DynamoDB still leaves
// keys or items unprocessed (throttling, response size limits) after
// [MaxBatchAttempts] requests. Nothing is silently dropped: a bulk read never
// reports an unprocessed key as missing, and a bulk save never reports an
// unwritten item as saved.
const ErrUnprocessed = kvs.KeyValueError("[kvs]: dynamodb left items unprocessed")

// MaxBatchAttempts is the number of requests a bulk operation sends, the first
// one included, before it gives up on unprocessed keys or items.
const MaxBatchAttempts = 5

// batchRetryBaseDelay is the wait before the first retry. It doubles on every
// retry, as AWS recommends for unprocessed batch items. A variable so tests
// can shorten it.
var batchRetryBaseDelay = 50 * time.Millisecond

// waitBeforeRetry sleeps for the backoff of the given retry (1 for the first
// one), or returns the context's error if it is done first.
func waitBeforeRetry(ctx context.Context, retry int) error {
	timer := time.NewTimer(batchRetryBaseDelay << (retry - 1))
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// maxBatchWriteItems is the most writes DynamoDB accepts in one
// BatchWriteItem request.
const maxBatchWriteItems = 25

// inRequestOrder returns the found items in the order of keys, once per
// occurrence of a key, as a Redis MGET does. DynamoDB returns them in no
// particular order and each key once.
func inRequestOrder(keys []string, found *kvs.Items) *kvs.Items {
	byKey := make(map[string]*kvs.Item, found.Len())
	for item := range found.All() {
		byKey[item.Key] = item
	}

	items := new(kvs.Items)
	for _, key := range keys {
		if item, ok := byKey[key]; ok {
			duplicate := *item
			items.Add(&duplicate)
		}
	}

	return items
}

// expired reports whether an item whose TTL attribute is ttl (a Unix
// timestamp, zero for none) has expired at now. DynamoDB deletes expired items
// in the background, typically within a few days, and serves them until then,
// so reads must filter them out:
// https://docs.aws.amazon.com/amazondynamodb/latest/developerguide/howitworks-ttl.html
//
// Writes truncate the expiration to whole seconds, so an item stays live
// through its expiration second: it expires at most one second late, never
// early, and a TTL under a second does not expire before it is read back.
func expired(ttl int64, now time.Time) bool {
	return ttl > 0 && ttl < now.Unix()
}

func unprocessedError(count int) error {
	return fmt.Errorf("%w: %d left after %d attempts", ErrUnprocessed, count, MaxBatchAttempts)
}

func countKeys(requestItems map[string]types.KeysAndAttributes) int {
	count := 0
	for _, keys := range requestItems {
		count += len(keys.Keys)
	}

	return count
}

func countWrites(requestItems map[string][]types.WriteRequest) int {
	count := 0
	for _, writes := range requestItems {
		count += len(writes)
	}

	return count
}

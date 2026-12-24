package kvs

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
)

// KVSClient is the backend-agnostic, generic implementation of [Client].
// It delegates storage to any [LowLevelClient] (DynamoDB, Redis, …) and adds:
//
//   - type-safe JSON (un)marshaling of values of type T,
//
//   - context-aware variants of every method,
//
//   - per-item TTLs on top of the backend's default.
//
//   - a lookups counter that tells hits from misses (see the package
//     documentation).
//
// Transport-level tracing and metrics come from the backend: see the dynamodb
// and redis packages.
type KVSClient[T any] struct {
	lowLevelClient LowLevelClient
	metrics        *lookupMetrics
}

// NewKVSClient creates a new KVSClient backed by the provided LowLevelClient.
func NewKVSClient[T any](lowLevelClient LowLevelClient, opts ...Option) *KVSClient[T] {
	options := clientOptions{meterProvider: otel.GetMeterProvider()}
	for _, opt := range opts {
		opt(&options)
	}

	return &KVSClient[T]{
		lowLevelClient: lowLevelClient,
		metrics:        newLookupMetrics(options.meterProvider, lowLevelClient.ContainerName()),
	}
}

// Get retrieves an item by its key.
// It uses a background context and delegates to GetWithContext.
// Returns a pointer to the item if found, or an error if not found or if retrieval fails.
func (r KVSClient[T]) Get(key string) (*T, error) {
	return r.GetWithContext(context.Background(), key)
}

// BulkGet retrieves multiple items by their keys.
// It uses a background context and delegates to BulkGetWithContext.
// Returns a slice of items that were found, or an error if retrieval fails.
func (r KVSClient[T]) BulkGet(key []string) ([]T, error) {
	return r.BulkGetWithContext(context.Background(), key)
}

// Save stores an item with the specified key.
// It uses a background context and delegates to SaveWithContext.
// Optional TTL (Time To Live) can be provided to automatically expire the item.
// Returns an error if the save operation fails.
func (r KVSClient[T]) Save(key string, item *T, ttl ...time.Duration) error {
	return r.SaveWithContext(context.Background(), key, item, ttl...)
}

// BulkSave stores multiple items.
// It uses a background context and delegates to BulkSaveWithContext.
// The keyMapper function is used to extract the key from each item.
// Optional TTL can be provided to automatically expire the items.
// Returns an error if the save operation fails.
func (r KVSClient[T]) BulkSave(items []T, keyMapper KeyMapperFunc[T], ttl ...time.Duration) error {
	return r.BulkSaveWithContext(context.Background(), items, keyMapper, ttl...)
}

// GetWithContext retrieves an item by its key using the provided context.
// The context can be used for cancellation and timeouts.
// Returns a pointer to the item if found, or an error if not found or if retrieval fails.
func (r KVSClient[T]) GetWithContext(ctx context.Context, key string) (*T, error) {
	value, err := r.get(ctx, key)
	r.metrics.recordGet(ctx, err)

	return value, err
}

func (r KVSClient[T]) get(ctx context.Context, key string) (*T, error) {
	item, err := r.lowLevelClient.GetWithContext(ctx, key)
	if err != nil {
		return nil, err
	}

	value := new(T)
	err = item.TryGetValueAsObjectType(&value)
	if err != nil {
		return nil, err
	}

	return value, nil
}

// BulkGetWithContext retrieves multiple items by their keys using the provided context.
// The context can be used for cancellation and timeouts.
// Returns a slice of items that were found, or an error if retrieval fails.
// Keys that are not found, and items that cannot be unmarshaled into T, are
// skipped.
func (r KVSClient[T]) BulkGetWithContext(ctx context.Context, keys []string) ([]T, error) {
	result := make([]T, 0)

	items, err := r.lowLevelClient.BulkGetWithContext(ctx, keys)
	if err != nil {
		r.metrics.record(ctx, OperationBulkGet, ResultError, len(keys))
		return nil, err
	}

	failed := 0
	for item := range items.All() {
		value := new(T)
		mErr := item.TryGetValueAsObjectType(&value)
		if mErr != nil {
			failed++
			continue
		}

		result = append(result, *value)
	}

	r.metrics.record(ctx, OperationBulkGet, ResultHit, len(result))
	r.metrics.record(ctx, OperationBulkGet, ResultError, failed)
	r.metrics.record(ctx, OperationBulkGet, ResultMiss, len(keys)-items.Len())

	return result, nil
}

// SaveWithContext stores an item with the specified key using the provided context.
// The context can be used for cancellation and timeouts.
// Optional TTL can be provided to automatically expire the item.
// Returns an error if the save operation fails.
func (r KVSClient[T]) SaveWithContext(ctx context.Context, key string, value *T, ttl ...time.Duration) error {
	item := NewItem(key, value, ttl...)
	err := r.lowLevelClient.SaveWithContext(ctx, key, item)
	if err != nil {
		return err
	}

	return nil
}

// BulkSaveWithContext stores multiple items using the provided context.
// The context can be used for cancellation and timeouts.
// The keyMapper function is used to extract the key from each item.
// Optional TTL can be provided to automatically expire the items.
// Returns an error if the save operation fails.
func (r KVSClient[T]) BulkSaveWithContext(
	ctx context.Context,
	items []T,
	keyMapper KeyMapperFunc[T],
	ttl ...time.Duration,
) error {
	kvsItems := new(Items)
	for i := range items {
		item := items[i]
		kvsItems.Add(NewItem(keyMapper(item), &item, ttl...))
	}

	err := r.lowLevelClient.BulkSaveWithContext(ctx, kvsItems)
	if err != nil {
		return err
	}

	return nil
}

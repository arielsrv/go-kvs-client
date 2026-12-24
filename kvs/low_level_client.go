package kvs

import (
	"context"
)

// LowLevelClient is the interface for low-level key-value store operations.
// It provides methods for getting and saving individual items or collections of items,
// with or without context support.
type LowLevelClient interface {
	// Get retrieves an item by its key.
	Get(key string) (*Item, error)

	// BulkGet retrieves multiple items by their keys.
	BulkGet(keys []string) (*Items, error)

	// Save stores an item with the specified key.
	Save(key string, item *Item) error

	// BulkSave stores multiple items.
	BulkSave(items *Items) error

	// GetWithContext retrieves an item by its key using the provided context.
	GetWithContext(ctx context.Context, key string) (*Item, error)

	// SaveWithContext stores an item with the specified key using the provided context.
	SaveWithContext(ctx context.Context, key string, item *Item) error

	// BulkGetWithContext retrieves multiple items by their keys using the provided context.
	BulkGetWithContext(ctx context.Context, key []string) (*Items, error)

	// BulkSaveWithContext stores multiple items using the provided context.
	BulkSaveWithContext(ctx context.Context, items *Items) error

	// ContainerName returns the name of the table, key prefix or other container
	// this client reads from and writes to. [KVSClient] uses it as the
	// kvs.container attribute of its metrics.
	ContainerName() string
}

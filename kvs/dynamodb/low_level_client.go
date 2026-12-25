package dynamodb

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"golang.org/x/sync/singleflight"

	"github.com/arielsrv/go-kvs-client/kvs"
)

// LowLevelClient is a client for interacting with AWS DynamoDB.
// It implements the kvs.LowLevelClient interface, providing methods for getting and saving items.
// The client uses a singleflight.Group to deduplicate concurrent reads for the same key.
type LowLevelClient struct {
	AWSClient // Embedded AWS DynamoDB client

	read      singleflight.Group // Group for deduplicating concurrent reads
	tableName string             // Name of the DynamoDB table
	ttl       time.Duration      // Default Time To Live for items
}

// NewLowLevelClient creates a new LowLevelClient with the provided AWS client and container name.
// The container name is used as the base for the DynamoDB table name.
// An optional TTL sets the default expiration for items that carry none.
// Returns a pointer to the new LowLevelClient.
func NewLowLevelClient(awsClient AWSClient, containerName string, ttl ...time.Duration) *LowLevelClient {
	lowLevelClient := &LowLevelClient{
		tableName: containerName,
		AWSClient: awsClient,
	}

	if len(ttl) > 0 {
		lowLevelClient.ttl = ttl[0]
	}

	return lowLevelClient
}

// TableName returns the DynamoDB table this client reads from and writes to.
// It is the container name passed to NewLowLevelClient, used as-is.
func (r *LowLevelClient) TableName() string {
	return r.tableName
}

// TTL returns the default time-to-live applied to written items.
// A zero value means items are written without an expiration attribute.
// Per-item TTLs take precedence over this default.
func (r *LowLevelClient) TTL() time.Duration {
	return r.ttl
}

// Constants for DynamoDB attribute names.
const (
	KeyName   = "key"   // Attribute name for the item's key
	ValueName = "value" // Attribute name for the item's value
	TTLName   = "ttl"   // Attribute name for the item's TTL
)

// getTableName returns the name of the DynamoDB table as configured.
// The name is used verbatim: callers pass the fully qualified table name
// (for example "__kvs-users-store") to NewLowLevelClient.
func (r *LowLevelClient) getTableName() *string {
	return aws.String(r.tableName)
}

// Get retrieves an item by its key.
// It uses a background context and delegates to GetWithContext.
// Returns the item if found, or an error if not found or if retrieval fails.
func (r *LowLevelClient) Get(key string) (*kvs.Item, error) {
	return r.GetWithContext(context.Background(), key)
}

// GetWithContext retrieves an item by its key using the provided context.
// The context can be used for cancellation and timeouts.
// This method uses a singleflight to deduplicate concurrent reads for the same key.
// Returns the item if found, or an error if not found or if retrieval fails.
// An item whose TTL has passed is reported as not found ([kvs.ErrKeyNotFound]),
// even if DynamoDB has not deleted it yet.
func (r *LowLevelClient) GetWithContext(ctx context.Context, key string) (*kvs.Item, error) {
	if strings.TrimSpace(key) == "" {
		return nil, kvs.ErrEmptyKey
	}

	result, err, _ := r.read.Do(key, func() (any, error) {
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("GetWithContext: operation cancelled or timed out: %w", ctx.Err())
		default:
			input := &dynamodb.GetItemInput{
				TableName: r.getTableName(),
				Key: map[string]types.AttributeValue{
					KeyName: &types.AttributeValueMemberS{
						Value: key,
					},
				},
			}

			getItemOutput, err := r.AWSClient.GetItem(ctx, input)
			if err != nil {
				return nil, err
			} else if getItemOutput.Item == nil {
				return nil, kvs.ErrKeyNotFound
			}

			var item Item
			err = attributevalue.UnmarshalMap(getItemOutput.Item, &item)
			if err != nil {
				return nil, err
			}
			if expired(item.TTL, time.Now()) {
				return nil, kvs.ErrKeyNotFound
			}

			return &kvs.Item{
				Key:   item.Key,
				Value: item.Value,
				TTL:   item.TTL,
			}, nil
		}
	})
	if err != nil {
		return nil, err
	}

	return result.(*kvs.Item), nil
}

// Save stores an item with the specified key.
// It uses a background context and delegates to SaveWithContext.
// Returns an error if the save operation fails.
func (r *LowLevelClient) Save(key string, kvsItem *kvs.Item) error {
	return r.SaveWithContext(context.Background(), key, kvsItem)
}

// SaveWithContext stores an item with the specified key using the provided context.
// The context can be used for cancellation and timeouts.
// If the item has no TTL and the client has a default TTL, the default TTL is
// applied to the stored copy: item is not modified, so saving it again applies
// a fresh default TTL.
// The item is marshaled to JSON and stored in DynamoDB.
// Returns an error if the key is empty, the item is nil, marshaling fails, or the save operation fails.
func (r *LowLevelClient) SaveWithContext(ctx context.Context, key string, item *kvs.Item) error {
	if strings.TrimSpace(key) == "" {
		return kvs.ErrEmptyKey
	}

	if item == nil {
		return kvs.ErrNilItem
	}

	item = r.withDefaultTTL(item)

	bytes, err := json.Marshal(item.Value)
	if err != nil {
		return err
	}

	_, err = r.AWSClient.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: r.getTableName(),
		Item:      r.newItem(item, bytes),
	})
	if err != nil {
		return err
	}

	return nil
}

// BulkGet retrieves multiple items by their keys.
// It uses a background context and delegates to BulkGetWithContext.
// Returns a collection of items that were found, or an error if retrieval fails.
func (r *LowLevelClient) BulkGet(keys []string) (*kvs.Items, error) {
	return r.BulkGetWithContext(context.Background(), keys)
}

// BulkGetWithContext retrieves multiple items by their keys using the provided context.
// The context can be used for cancellation and timeouts.
// This method has a limit of 100 keys per request.
// Returns a collection of items that were found, or an error if retrieval fails.
// If more than 100 keys are provided, ErrTooManyKeys is returned.
// Items whose TTL has passed are skipped, like missing keys.
// The items come back in the order of keys, once per occurrence of a key: a
// key may be repeated, as with Redis.
// Keys that DynamoDB leaves unprocessed are retried with exponential backoff;
// if some remain after [MaxBatchAttempts] requests, [ErrUnprocessed] is
// returned.
func (r *LowLevelClient) BulkGetWithContext(ctx context.Context, keys []string) (*kvs.Items, error) {
	if len(keys) > 100 {
		return nil, kvs.ErrTooManyKeys
	}
	if len(keys) == 0 {
		return new(kvs.Items), nil
	}

	// BatchGetItem rejects a request that repeats a key.
	seen := make(map[string]struct{}, len(keys))
	inputKeys := make([]map[string]types.AttributeValue, 0, len(keys))
	for _, key := range keys {
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		inputKeys = append(inputKeys, map[string]types.AttributeValue{
			KeyName: &types.AttributeValueMemberS{Value: key},
		})
	}

	requestItems := map[string]types.KeysAndAttributes{
		aws.ToString(r.getTableName()): {
			Keys: inputKeys,
		},
	}

	found := new(kvs.Items)

	for attempt := 1; ; attempt++ {
		batchGetItemOutput, err := r.AWSClient.BatchGetItem(ctx, &dynamodb.BatchGetItemInput{
			RequestItems: requestItems,
		})
		if err != nil {
			return nil, err
		}

		if err = addResponses(found, batchGetItemOutput.Responses); err != nil {
			return nil, err
		}

		requestItems = batchGetItemOutput.UnprocessedKeys
		unprocessed := countKeys(requestItems)
		if unprocessed == 0 {
			return inRequestOrder(keys, found), nil
		}
		if attempt == MaxBatchAttempts {
			return nil, unprocessedError(unprocessed)
		}
		if err = waitBeforeRetry(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

// addResponses adds the items of a BatchGetItem response to items.
func addResponses(items *kvs.Items, responses map[string][]map[string]types.AttributeValue) error {
	for _, value := range responses {
		var item []Item
		if err := attributevalue.UnmarshalListOfMaps(value, &item); err != nil {
			return err
		}

		now := time.Now()
		for i := range item {
			if expired(item[i].TTL, now) {
				continue
			}
			items.Add(&kvs.Item{
				Key:   item[i].Key,
				Value: item[i].Value,
				TTL:   item[i].TTL,
			})
		}
	}

	return nil
}

// BulkSave stores multiple items.
// It uses a background context and delegates to BulkSaveWithContext.
// Returns an error if the save operation fails.
func (r *LowLevelClient) BulkSave(items *kvs.Items) error {
	return r.BulkSaveWithContext(context.Background(), items)
}

// BulkSaveWithContext stores multiple items using the provided context.
// The context can be used for cancellation and timeouts.
// Each item is marshalled to JSON and stored in DynamoDB.
// Items whose value cannot be marshaled to JSON are skipped.
// Items with no TTL get the client's default TTL, as with Save.
// When several items share a key, the last one is stored.
// Any number of items is accepted: they are sent in requests of up to 25, the
// most DynamoDB accepts, and a failed request stops the save, so the items of
// earlier requests stay stored.
// Items that DynamoDB leaves unprocessed are retried with exponential backoff;
// if some remain after [MaxBatchAttempts] requests, [ErrUnprocessed] is
// returned.
// Returns an error if the batch write operation fails.
func (r *LowLevelClient) BulkSaveWithContext(ctx context.Context, kvsItems *kvs.Items) error {
	if kvsItems == nil || kvsItems.Len() == 0 {
		return nil
	}

	// BatchWriteItem rejects a request that repeats a key: the last item for a
	// key wins, as when saving them one by one.
	writes := make([]types.WriteRequest, 0, kvsItems.Len())
	position := make(map[string]int, kvsItems.Len())
	for item := range kvsItems.All() {
		bytes, err := json.Marshal(item.Value)
		if err != nil {
			continue
		}

		write := types.WriteRequest{
			PutRequest: &types.PutRequest{
				Item: r.newItem(r.withDefaultTTL(item), bytes),
			},
		}
		if i, ok := position[item.Key]; ok {
			writes[i] = write
			continue
		}
		position[item.Key] = len(writes)
		writes = append(writes, write)
	}

	for chunk := range slices.Chunk(writes, maxBatchWriteItems) {
		if err := r.batchWrite(ctx, chunk); err != nil {
			return err
		}
	}

	return nil
}

// batchWrite sends one BatchWriteItem request of at most [maxBatchWriteItems]
// writes and retries the items DynamoDB leaves unprocessed.
func (r *LowLevelClient) batchWrite(ctx context.Context, writes []types.WriteRequest) error {
	requestItems := map[string][]types.WriteRequest{
		aws.ToString(r.getTableName()): writes,
	}

	for attempt := 1; ; attempt++ {
		batchWriteItemOutput, err := r.AWSClient.BatchWriteItem(ctx, &dynamodb.BatchWriteItemInput{
			RequestItems: requestItems,
		})
		if err != nil {
			return err
		}

		requestItems = batchWriteItemOutput.UnprocessedItems
		unprocessed := countWrites(requestItems)
		if unprocessed == 0 {
			return nil
		}
		if attempt == MaxBatchAttempts {
			return unprocessedError(unprocessed)
		}
		if err = waitBeforeRetry(ctx, attempt); err != nil {
			return err
		}
	}
}

// ContainerName implements [kvs.LowLevelClient]. It returns the DynamoDB table
// name, like [LowLevelClient.TableName].
func (r *LowLevelClient) ContainerName() string {
	return r.tableName
}

// newItem creates a new DynamoDB item from a KVS item and its marshalled value.
// The item is represented as a map of attribute names to attribute values.
// The key, value, and TTL are stored as attributes.
func (r *LowLevelClient) newItem(item *kvs.Item, bytes []byte) map[string]types.AttributeValue {
	attributes := map[string]types.AttributeValue{}
	attributes[KeyName] = &types.AttributeValueMemberS{Value: item.Key}
	attributes[ValueName] = &types.AttributeValueMemberS{Value: string(bytes)}
	if item.TTL > 0 {
		attributes[TTLName] = &types.AttributeValueMemberN{Value: strconv.FormatInt(item.TTL, 10)}
	}
	return attributes
}

// withDefaultTTL returns item with the client's default TTL when it has none,
// as a copy: the caller's item is not modified.
func (r *LowLevelClient) withDefaultTTL(item *kvs.Item) *kvs.Item {
	if r.ttl <= 0 || item.TTL != 0 {
		return item
	}

	withTTL := *item
	withTTL.TTL = time.Now().Add(r.ttl).Unix()

	return &withTTL
}

package dynamodb_test

import (
	"context"
	"strconv"
	"testing"
	"time"

	awsdynamodb "github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/arielsrv/go-kvs-client/kvs"
	"github.com/arielsrv/go-kvs-client/kvs/dynamodb"
	mockdb "github.com/arielsrv/go-kvs-client/resources/mocks/kvs/dynamodb"
)

// storedItem is an item as DynamoDB returns it, with an optional TTL.
func storedItem(key string, ttl int64) map[string]types.AttributeValue {
	item := map[string]types.AttributeValue{
		dynamodb.KeyName:   &types.AttributeValueMemberS{Value: key},
		dynamodb.ValueName: &types.AttributeValueMemberS{Value: `"` + key + `"`},
	}
	if ttl != 0 {
		item[dynamodb.TTLName] = &types.AttributeValueMemberN{Value: strconv.FormatInt(ttl, 10)}
	}

	return item
}

func TestLowLevelClient_Get_Expiration(t *testing.T) {
	now := time.Now()
	tests := []struct {
		wantErr error
		name    string
		ttl     int64
	}{
		{name: "no TTL", ttl: 0},
		{name: "expires in the future", ttl: now.Add(time.Hour).Unix()},
		{name: "expired but not deleted yet", ttl: now.Add(-time.Second).Unix(), wantErr: kvs.ErrKeyNotFound},
		{name: "expired long ago", ttl: now.Add(-48 * time.Hour).Unix(), wantErr: kvs.ErrKeyNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			awsMock := mockdb.NewMockAWSClient(t)
			awsMock.EXPECT().GetItem(mock.Anything, mock.Anything).
				Return(&awsdynamodb.GetItemOutput{Item: storedItem("1", tt.ttl)}, nil).Once()

			item, err := dynamodb.NewLowLevelClient(awsMock, batchTable).Get("1")
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				require.Nil(t, item)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "1", item.Key)
			require.Equal(t, tt.ttl, item.TTL)
		})
	}
}

func TestLowLevelClient_BulkGet_SkipsExpiredItems(t *testing.T) {
	now := time.Now()
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchGetItem(mock.Anything, mock.Anything).
		Return(&awsdynamodb.BatchGetItemOutput{
			Responses: map[string][]map[string]types.AttributeValue{batchTable: {
				storedItem("live", now.Add(time.Hour).Unix()),
				storedItem("expired", now.Add(-time.Minute).Unix()),
				storedItem("forever", 0),
			}},
		}, nil).Once()

	items, err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkGet([]string{"live", "expired", "forever"})
	require.NoError(t, err)

	got := make([]string, 0, items.Len())
	for item := range items.All() {
		got = append(got, item.Key)
	}
	require.Equal(t, []string{"live", "forever"}, got)
}

func TestExpired(t *testing.T) {
	now := time.Unix(1_000, 999_000_000) // 1000.999s
	tests := []struct {
		name string
		ttl  int64
		want bool
	}{
		{name: "no TTL", ttl: 0, want: false},
		{name: "later second", ttl: 1_001, want: false},
		{name: "expiration second still live", ttl: 1_000, want: false},
		{name: "previous second", ttl: 999, want: true},
		{name: "long ago", ttl: 1, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, dynamodb.Expired(tt.ttl, now))
		})
	}
}

// Saving the same item twice must not reuse the default TTL computed for the
// first save: the caller's item is left unchanged.
func TestLowLevelClient_Save_DoesNotModifyItem(t *testing.T) {
	var stored []map[string]types.AttributeValue
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().PutItem(mock.Anything, mock.Anything).
		RunAndReturn(func(
			_ context.Context, in *awsdynamodb.PutItemInput, _ ...func(*awsdynamodb.Options),
		) (*awsdynamodb.PutItemOutput, error) {
			stored = append(stored, in.Item)
			return &awsdynamodb.PutItemOutput{}, nil
		}).Twice()

	client := dynamodb.NewLowLevelClient(awsMock, batchTable, time.Hour)
	item := kvs.NewItem("1", "one")
	require.NoError(t, client.Save("1", item))
	require.Zero(t, item.TTL, "Save must not write the default TTL into the caller's item")
	require.NoError(t, client.Save("1", item))

	require.Len(t, stored, 2)
	for _, s := range stored {
		require.Contains(t, s, dynamodb.TTLName, "the default TTL is stored")
	}
}

// End to end: an expired item reads as a cache miss, not a hit.
func TestKVSClient_DynamoDB_ExpiredItemIsAMiss(t *testing.T) {
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().GetItem(mock.Anything, mock.Anything).
		Return(&awsdynamodb.GetItemOutput{Item: storedItem("1", time.Now().Add(-time.Second).Unix())}, nil).Once()

	_, err := kvs.NewKVSClient[string](dynamodb.NewLowLevelClient(awsMock, batchTable)).Get("1")
	require.ErrorIs(t, err, kvs.ErrKeyNotFound)
}

// A TTL under a second is truncated to the current second on write; the item
// must still be readable right after it is saved.
func TestLowLevelClient_SubSecondTTL_IsReadableRightAway(t *testing.T) {
	var stored map[string]types.AttributeValue
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().PutItem(mock.Anything, mock.Anything).
		RunAndReturn(func(
			_ context.Context, in *awsdynamodb.PutItemInput, _ ...func(*awsdynamodb.Options),
		) (*awsdynamodb.PutItemOutput, error) {
			stored = in.Item
			return &awsdynamodb.PutItemOutput{}, nil
		}).Once()
	awsMock.EXPECT().GetItem(mock.Anything, mock.Anything).
		RunAndReturn(func(
			context.Context, *awsdynamodb.GetItemInput, ...func(*awsdynamodb.Options),
		) (*awsdynamodb.GetItemOutput, error) {
			return &awsdynamodb.GetItemOutput{Item: stored}, nil
		}).Once()

	client := dynamodb.NewLowLevelClient(awsMock, batchTable, 500*time.Millisecond)
	require.NoError(t, client.Save("1", kvs.NewItem("1", "one")))

	item, err := client.Get("1")
	require.NoError(t, err)
	require.Equal(t, "1", item.Key)
}

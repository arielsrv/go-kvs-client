package dynamodb_test

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	awsdynamodb "github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/arielsrv/go-kvs-client/kvs"
	"github.com/arielsrv/go-kvs-client/kvs/dynamodb"
	mockdb "github.com/arielsrv/go-kvs-client/resources/mocks/kvs/dynamodb"
)

func itemKeys(items *kvs.Items) []string {
	keys := make([]string, 0, items.Len())
	for item := range items.All() {
		keys = append(keys, item.Key)
	}

	return keys
}

// writtenKeys returns the keys of a BatchWriteItem request, in order.
func writtenKeys(in *awsdynamodb.BatchWriteItemInput) []string {
	writes := in.RequestItems[batchTable]
	keys := make([]string, 0, len(writes))
	for _, write := range writes {
		keys = append(keys, write.PutRequest.Item[dynamodb.KeyName].(*types.AttributeValueMemberS).Value)
	}

	return keys
}

// recordWrites makes the mock accept every BatchWriteItem request and returns
// the requests it received.
func recordWrites(awsMock *mockdb.MockAWSClient) *[]*awsdynamodb.BatchWriteItemInput {
	var requests []*awsdynamodb.BatchWriteItemInput
	awsMock.EXPECT().BatchWriteItem(mock.Anything, mock.Anything).
		RunAndReturn(func(
			_ context.Context, in *awsdynamodb.BatchWriteItemInput, _ ...func(*awsdynamodb.Options),
		) (*awsdynamodb.BatchWriteItemOutput, error) {
			requests = append(requests, in)
			return &awsdynamodb.BatchWriteItemOutput{}, nil
		})

	return &requests
}

func TestLowLevelClient_BulkGet_DuplicateKeys(t *testing.T) {
	awsMock := mockdb.NewMockAWSClient(t)
	// Each key is requested once; DynamoDB answers in its own order.
	awsMock.EXPECT().BatchGetItem(mock.Anything, requestFor("a", "b", "c")).
		Return(&awsdynamodb.BatchGetItemOutput{Responses: responseOf("b", "a")}, nil).Once()

	items, err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkGet([]string{"a", "b", "a", "c", "b"})
	require.NoError(t, err)
	require.Equal(t, []string{"a", "b", "a", "b"}, itemKeys(items), "request order, once per occurrence")

	all := make([]*kvs.Item, 0, items.Len())
	for item := range items.All() {
		all = append(all, item)
	}
	require.NotSame(t, all[0], all[2], "a repeated key gets its own item")
}

func TestLowLevelClient_BulkGet_NoKeys(t *testing.T) {
	client := dynamodb.NewLowLevelClient(mockdb.NewMockAWSClient(t), batchTable)

	for _, keys := range [][]string{nil, {}} {
		items, err := client.BulkGet(keys)
		require.NoError(t, err)
		require.Zero(t, items.Len())
	}
}

func TestLowLevelClient_BulkSave_DuplicateKeys_LastWins(t *testing.T) {
	awsMock := mockdb.NewMockAWSClient(t)
	requests := recordWrites(awsMock)

	items := new(kvs.Items)
	items.Add(kvs.NewItem("a", "first"))
	items.Add(kvs.NewItem("b", "b"))
	items.Add(kvs.NewItem("a", "last"))
	require.NoError(t, dynamodb.NewLowLevelClient(awsMock, batchTable).BulkSave(items))

	require.Len(t, *requests, 1)
	in := (*requests)[0]
	require.Equal(t, []string{"a", "b"}, writtenKeys(in))
	value := in.RequestItems[batchTable][0].PutRequest.Item[dynamodb.ValueName].(*types.AttributeValueMemberS).Value
	require.JSONEq(t, `"last"`, value)
}

func TestLowLevelClient_BulkSave_NoItems(t *testing.T) {
	client := dynamodb.NewLowLevelClient(mockdb.NewMockAWSClient(t), batchTable)

	require.NoError(t, client.BulkSave(nil))
	require.NoError(t, client.BulkSave(new(kvs.Items)))
}

func TestLowLevelClient_BulkSave_SplitsIntoRequestsOf25(t *testing.T) {
	awsMock := mockdb.NewMockAWSClient(t)
	requests := recordWrites(awsMock)

	keys := make([]string, 60)
	for i := range keys {
		keys[i] = strconv.Itoa(i)
	}
	require.NoError(t, dynamodb.NewLowLevelClient(awsMock, batchTable).BulkSave(newItems(keys...)))

	require.Len(t, *requests, 3)
	var sent []string
	for i, size := range []int{25, 25, 10} {
		got := writtenKeys((*requests)[i])
		require.Len(t, got, size)
		sent = append(sent, got...)
	}
	require.Equal(t, keys, sent)
}

func TestLowLevelClient_BulkSave_StopsAtFailedRequest(t *testing.T) {
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchWriteItem(mock.Anything, mock.Anything).
		Return(&awsdynamodb.BatchWriteItemOutput{}, nil).Once()
	awsMock.EXPECT().BatchWriteItem(mock.Anything, mock.Anything).
		Return(nil, errors.New("boom")).Once()

	keys := make([]string, 60)
	for i := range keys {
		keys[i] = strconv.Itoa(i)
	}
	err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkSave(newItems(keys...))
	require.EqualError(t, err, "boom")
}

func TestLowLevelClient_BulkSave_AppliesDefaultTTL(t *testing.T) {
	awsMock := mockdb.NewMockAWSClient(t)
	requests := recordWrites(awsMock)

	explicit := time.Now().Add(time.Minute).Unix()
	items := new(kvs.Items)
	items.Add(kvs.NewItem("default", "v"))
	items.Add(&kvs.Item{Key: "explicit", Value: "v", TTL: explicit})

	before := time.Now()
	require.NoError(t, dynamodb.NewLowLevelClient(awsMock, batchTable, time.Hour).BulkSave(items))

	writes := (*requests)[0].RequestItems[batchTable]
	ttlOf := func(i int) int64 {
		attr, ok := writes[i].PutRequest.Item[dynamodb.TTLName]
		require.True(t, ok, "item %d has a TTL", i)
		ttl, err := strconv.ParseInt(attr.(*types.AttributeValueMemberN).Value, 10, 64)
		require.NoError(t, err)
		return ttl
	}
	require.InDelta(t, before.Add(time.Hour).Unix(), ttlOf(0), 2, "default TTL")
	require.Equal(t, explicit, ttlOf(1), "an item's own TTL wins")

	for item := range items.All() {
		if item.Key == "default" {
			require.Zero(t, item.TTL, "the caller's item is not modified")
		}
	}
}

// Through KVSClient, a repeated key counts once per occurrence, as with Redis.
func TestKVSClient_DynamoDB_BulkGet_DuplicateKeys(t *testing.T) {
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchGetItem(mock.Anything, requestFor("a", "b")).
		Return(&awsdynamodb.BatchGetItemOutput{Responses: responseOf("a")}, nil).Once()

	reader := sdkmetric.NewManualReader()
	client := kvs.NewKVSClient[string](
		dynamodb.NewLowLevelClient(awsMock, batchTable),
		kvs.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))),
	)
	values, err := client.BulkGet([]string{"a", "b", "a"})
	require.NoError(t, err)
	require.Equal(t, []string{"a", "a"}, values)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	sum, ok := rm.ScopeMetrics[0].Metrics[0].Data.(metricdata.Sum[int64])
	require.True(t, ok)
	got := map[string]int64{}
	for _, dp := range sum.DataPoints {
		result, _ := dp.Attributes.Value("kvs.result")
		got[result.AsString()] = dp.Value
	}
	require.Equal(t, map[string]int64{kvs.ResultHit: 2, kvs.ResultMiss: 1}, got)
}

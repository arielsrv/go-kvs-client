package dynamodb_test

import (
	"context"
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

const batchTable = "users"

func fastRetries(t *testing.T) {
	t.Helper()
	t.Cleanup(dynamodb.SetBatchRetryBaseDelay(time.Millisecond))
}

func keysOf(keys ...string) map[string]types.KeysAndAttributes {
	attrs := make([]map[string]types.AttributeValue, 0, len(keys))
	for _, key := range keys {
		attrs = append(attrs, map[string]types.AttributeValue{
			dynamodb.KeyName: &types.AttributeValueMemberS{Value: key},
		})
	}

	return map[string]types.KeysAndAttributes{batchTable: {Keys: attrs}}
}

func responseOf(keys ...string) map[string][]map[string]types.AttributeValue {
	items := make([]map[string]types.AttributeValue, 0, len(keys))
	for _, key := range keys {
		items = append(items, map[string]types.AttributeValue{
			dynamodb.KeyName:   &types.AttributeValueMemberS{Value: key},
			dynamodb.ValueName: &types.AttributeValueMemberS{Value: `"` + key + `"`},
		})
	}

	return map[string][]map[string]types.AttributeValue{batchTable: items}
}

func writesOf(keys ...string) map[string][]types.WriteRequest {
	writes := make([]types.WriteRequest, 0, len(keys))
	for _, key := range keys {
		writes = append(writes, types.WriteRequest{PutRequest: &types.PutRequest{
			Item: map[string]types.AttributeValue{dynamodb.KeyName: &types.AttributeValueMemberS{Value: key}},
		}})
	}

	return map[string][]types.WriteRequest{batchTable: writes}
}

// requestFor matches a BatchGetItem request for exactly the given keys.
func requestFor(keys ...string) any {
	want := keysOf(keys...)[batchTable]
	return mock.MatchedBy(func(in *awsdynamodb.BatchGetItemInput) bool {
		got, ok := in.RequestItems[batchTable]
		if !ok || len(got.Keys) != len(want.Keys) {
			return false
		}
		for i := range got.Keys {
			if got.Keys[i][dynamodb.KeyName].(*types.AttributeValueMemberS).Value !=
				want.Keys[i][dynamodb.KeyName].(*types.AttributeValueMemberS).Value {
				return false
			}
		}
		return true
	})
}

func newItems(keys ...string) *kvs.Items {
	items := new(kvs.Items)
	for _, key := range keys {
		items.Add(kvs.NewItem(key, key))
	}

	return items
}

func TestLowLevelClient_BulkGet_RetriesUnprocessedKeys(t *testing.T) {
	fastRetries(t)
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchGetItem(mock.Anything, requestFor("1", "2", "3")).
		Return(&awsdynamodb.BatchGetItemOutput{Responses: responseOf("1"), UnprocessedKeys: keysOf("2", "3")}, nil).
		Once()
	awsMock.EXPECT().BatchGetItem(mock.Anything, requestFor("2", "3")).
		Return(&awsdynamodb.BatchGetItemOutput{Responses: responseOf("2"), UnprocessedKeys: keysOf("3")}, nil).Once()
	awsMock.EXPECT().BatchGetItem(mock.Anything, requestFor("3")).
		Return(&awsdynamodb.BatchGetItemOutput{Responses: responseOf("3")}, nil).Once()

	items, err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkGet([]string{"1", "2", "3"})
	require.NoError(t, err)

	got := make([]string, 0, items.Len())
	for item := range items.All() {
		got = append(got, item.Key)
	}
	require.Equal(t, []string{"1", "2", "3"}, got)
}

func TestLowLevelClient_BulkGet_UnprocessedKeysAfterMaxAttempts(t *testing.T) {
	fastRetries(t)
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchGetItem(mock.Anything, mock.Anything).
		Return(&awsdynamodb.BatchGetItemOutput{Responses: responseOf("1"), UnprocessedKeys: keysOf("2")}, nil).
		Times(dynamodb.MaxBatchAttempts)

	items, err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkGet([]string{"1", "2"})
	require.ErrorIs(t, err, dynamodb.ErrUnprocessed)
	require.ErrorContains(t, err, "1 left after 5 attempts")
	require.Nil(t, items, "a partial result must not report unprocessed keys as missing")
}

func TestLowLevelClient_BulkGet_RetryError_Propagates(t *testing.T) {
	fastRetries(t)
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchGetItem(mock.Anything, requestFor("1", "2")).
		Return(&awsdynamodb.BatchGetItemOutput{UnprocessedKeys: keysOf("2")}, nil).Once()
	awsMock.EXPECT().BatchGetItem(mock.Anything, requestFor("2")).Return(nil, errBoom).Once()

	_, err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkGet([]string{"1", "2"})
	require.ErrorIs(t, err, errBoom)
}

func TestLowLevelClient_BulkGet_ContextDoneWhileWaiting(t *testing.T) {
	t.Cleanup(dynamodb.SetBatchRetryBaseDelay(time.Hour))
	ctx, cancel := context.WithCancel(context.Background())
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchGetItem(mock.Anything, mock.Anything).
		RunAndReturn(func(context.Context, *awsdynamodb.BatchGetItemInput, ...func(*awsdynamodb.Options)) (*awsdynamodb.BatchGetItemOutput, error) {
			cancel()
			return &awsdynamodb.BatchGetItemOutput{UnprocessedKeys: keysOf("1")}, nil
		}).
		Once()

	_, err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkGetWithContext(ctx, []string{"1"})
	require.ErrorIs(t, err, context.Canceled)
}

func TestLowLevelClient_BulkSave_RetriesUnprocessedItems(t *testing.T) {
	fastRetries(t)
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchWriteItem(mock.Anything, mock.MatchedBy(func(in *awsdynamodb.BatchWriteItemInput) bool {
		return len(in.RequestItems[batchTable]) == 3
	})).Return(&awsdynamodb.BatchWriteItemOutput{UnprocessedItems: writesOf("2", "3")}, nil).Once()
	awsMock.EXPECT().BatchWriteItem(mock.Anything, mock.MatchedBy(func(in *awsdynamodb.BatchWriteItemInput) bool {
		writes := in.RequestItems[batchTable]
		return len(writes) == 2 &&
			writes[0].PutRequest.Item[dynamodb.KeyName].(*types.AttributeValueMemberS).Value == "2"
	})).Return(&awsdynamodb.BatchWriteItemOutput{}, nil).Once()

	require.NoError(t, dynamodb.NewLowLevelClient(awsMock, batchTable).BulkSave(newItems("1", "2", "3")))
}

func TestLowLevelClient_BulkSave_UnprocessedItemsAfterMaxAttempts(t *testing.T) {
	fastRetries(t)
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchWriteItem(mock.Anything, mock.Anything).
		Return(&awsdynamodb.BatchWriteItemOutput{UnprocessedItems: writesOf("1", "2")}, nil).
		Times(dynamodb.MaxBatchAttempts)

	err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkSave(newItems("1", "2"))
	require.ErrorIs(t, err, dynamodb.ErrUnprocessed)
	require.ErrorContains(t, err, "2 left after 5 attempts")
}

func TestLowLevelClient_BulkSave_ContextDoneWhileWaiting(t *testing.T) {
	t.Cleanup(dynamodb.SetBatchRetryBaseDelay(time.Hour))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchWriteItem(mock.Anything, mock.Anything).
		Return(&awsdynamodb.BatchWriteItemOutput{UnprocessedItems: writesOf("1")}, nil).Once()

	err := dynamodb.NewLowLevelClient(awsMock, batchTable).BulkSaveWithContext(ctx, newItems("1"))
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// End to end through KVSClient: keys DynamoDB never processes are counted as
// lookup errors, not as cache misses.
func TestKVSClient_BulkGet_UnprocessedKeysAreNotMisses(t *testing.T) {
	fastRetries(t)
	awsMock := mockdb.NewMockAWSClient(t)
	awsMock.EXPECT().BatchGetItem(mock.Anything, mock.Anything).
		Return(&awsdynamodb.BatchGetItemOutput{Responses: responseOf("1"), UnprocessedKeys: keysOf("2")}, nil).
		Times(dynamodb.MaxBatchAttempts)

	reader := sdkmetric.NewManualReader()
	client := kvs.NewKVSClient[string](
		dynamodb.NewLowLevelClient(awsMock, batchTable),
		kvs.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))),
	)
	_, err := client.BulkGet([]string{"1", "2"})
	require.ErrorIs(t, err, dynamodb.ErrUnprocessed)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	require.Len(t, rm.ScopeMetrics, 1)
	sum, ok := rm.ScopeMetrics[0].Metrics[0].Data.(metricdata.Sum[int64])
	require.True(t, ok)
	require.Len(t, sum.DataPoints, 1)
	result, _ := sum.DataPoints[0].Attributes.Value("kvs.result")
	require.Equal(t, kvs.ResultError, result.AsString())
	require.Equal(t, int64(2), sum.DataPoints[0].Value)
}

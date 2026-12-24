package kvs_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"

	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/arielsrv/go-kvs-client/kvs"
	"github.com/arielsrv/go-kvs-client/kvs/dynamodb"
	"github.com/arielsrv/go-kvs-client/kvs/model"
	"github.com/arielsrv/go-kvs-client/kvs/redis"
	mocks "github.com/arielsrv/go-kvs-client/resources/mocks/kvs"
)

var errBackend = errors.New("backend unavailable")

// lookup identifies one data point of the lookups counter.
type lookup struct {
	container string
	operation string
	result    string
}

// newMeterProvider returns a MeterProvider whose metrics can be read with
// collectLookups.
func newMeterProvider(t *testing.T) (*sdkmetric.ManualReader, metric.MeterProvider) {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })

	return reader, provider
}

// collectLookups returns the current value of every lookups data point.
func collectLookups(t *testing.T, reader *sdkmetric.ManualReader) map[lookup]int64 {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))

	got := make(map[lookup]int64)
	for _, scope := range rm.ScopeMetrics {
		if scope.Scope.Name != kvs.MeterName {
			continue
		}
		for _, m := range scope.Metrics {
			if m.Name != kvs.LookupsMetricName {
				continue
			}
			require.Equal(t, "{lookup}", m.Unit)
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok, "lookups must be an int64 sum")
			require.True(t, sum.IsMonotonic)
			for _, dp := range sum.DataPoints {
				got[lookup{
					container: attrValue(t, dp.Attributes, "kvs.container"),
					operation: attrValue(t, dp.Attributes, "kvs.operation"),
					result:    attrValue(t, dp.Attributes, "kvs.result"),
				}] = dp.Value
			}
		}
	}

	return got
}

func attrValue(t *testing.T, set attribute.Set, key attribute.Key) string {
	t.Helper()

	value, ok := set.Value(key)
	require.True(t, ok, "missing attribute %s", key)

	return value.AsString()
}

// backends returns one in-memory client per backend, with its container name.
func backends() map[string]struct {
	client    kvs.LowLevelClient
	container string
} {
	return map[string]struct {
		client    kvs.LowLevelClient
		container string
	}{
		"dynamodb": {
			client:    dynamodb.NewBuilder(dynamodb.WithContainerName("users-table")).FakeBuild(),
			container: "users-table",
		},
		"redis": {
			client:    redis.NewBuilder(redis.WithKeyPrefix("__kvs:users")).FakeBuild(),
			container: "__kvs:users",
		},
	}
}

func saveUsers(t *testing.T, client *kvs.KVSClient[model.UserDTO], ids ...int) {
	t.Helper()

	users := make([]model.UserDTO, 0, len(ids))
	for _, id := range ids {
		users = append(users, model.UserDTO{ID: id, FirstName: "user" + strconv.Itoa(id)})
	}
	require.NoError(t, client.BulkSave(users, func(u model.UserDTO) string { return strconv.Itoa(u.ID) }))
}

func TestKVSClient_Metrics_Get(t *testing.T) {
	for name, backend := range backends() {
		t.Run(name, func(t *testing.T) {
			reader, provider := newMeterProvider(t)
			client := kvs.NewKVSClient[model.UserDTO](backend.client, kvs.WithMeterProvider(provider))
			saveUsers(t, client, 1)

			_, err := client.Get("1")
			require.NoError(t, err)
			_, err = client.GetWithContext(context.Background(), "1")
			require.NoError(t, err)
			_, err = client.Get("missing")
			require.ErrorIs(t, err, kvs.ErrKeyNotFound)

			require.Equal(t, map[lookup]int64{
				{backend.container, kvs.OperationGet, kvs.ResultHit}:  2,
				{backend.container, kvs.OperationGet, kvs.ResultMiss}: 1,
			}, collectLookups(t, reader), "saves must not be counted")
		})
	}
}

func TestKVSClient_Metrics_BulkGet(t *testing.T) {
	for name, backend := range backends() {
		t.Run(name, func(t *testing.T) {
			reader, provider := newMeterProvider(t)
			client := kvs.NewKVSClient[model.UserDTO](backend.client, kvs.WithMeterProvider(provider))
			saveUsers(t, client, 1, 2)

			users, err := client.BulkGet([]string{"1", "2", "3"})
			require.NoError(t, err)
			require.Len(t, users, 2)

			_, err = client.BulkGetWithContext(context.Background(), []string{"4"})
			require.NoError(t, err)

			require.Equal(t, map[lookup]int64{
				{backend.container, kvs.OperationBulkGet, kvs.ResultHit}:  2,
				{backend.container, kvs.OperationBulkGet, kvs.ResultMiss}: 2,
			}, collectLookups(t, reader))
		})
	}
}

func TestKVSClient_Metrics_BulkGetTooManyKeys(t *testing.T) {
	for name, backend := range backends() {
		t.Run(name, func(t *testing.T) {
			reader, provider := newMeterProvider(t)
			client := kvs.NewKVSClient[model.UserDTO](backend.client, kvs.WithMeterProvider(provider))

			keys := make([]string, 101)
			for i := range keys {
				keys[i] = strconv.Itoa(i)
			}
			_, err := client.BulkGet(keys)
			require.ErrorIs(t, err, kvs.ErrTooManyKeys)

			require.Equal(t, map[lookup]int64{
				{backend.container, kvs.OperationBulkGet, kvs.ResultError}: 101,
			}, collectLookups(t, reader))
		})
	}
}

func TestKVSClient_Metrics_Errors(t *testing.T) {
	tests := []struct {
		setup   func(m *mocks.MockLowLevelClient)
		call    func(c *kvs.KVSClient[model.UserDTO]) error
		wantErr error
		want    map[lookup]int64
		name    string
	}{
		{
			name: "get backend error",
			setup: func(m *mocks.MockLowLevelClient) {
				m.EXPECT().GetWithContext(mock.Anything, "1").Return(nil, errBackend)
			},
			call: func(c *kvs.KVSClient[model.UserDTO]) error {
				_, err := c.Get("1")
				return err
			},
			wantErr: errBackend,
			want:    map[lookup]int64{{"mock", kvs.OperationGet, kvs.ResultError}: 1},
		},
		{
			name: "get value that cannot be decoded",
			setup: func(m *mocks.MockLowLevelClient) {
				m.EXPECT().GetWithContext(mock.Anything, "1").Return(&kvs.Item{Key: "1", Value: 42}, nil)
			},
			call: func(c *kvs.KVSClient[model.UserDTO]) error {
				_, err := c.Get("1")
				return err
			},
			wantErr: kvs.ErrConvert,
			want:    map[lookup]int64{{"mock", kvs.OperationGet, kvs.ResultError}: 1},
		},
		{
			name: "bulk get backend error counts every key",
			setup: func(m *mocks.MockLowLevelClient) {
				m.EXPECT().BulkGetWithContext(mock.Anything, []string{"1", "2", "3"}).Return(nil, errBackend)
			},
			call: func(c *kvs.KVSClient[model.UserDTO]) error {
				_, err := c.BulkGet([]string{"1", "2", "3"})
				return err
			},
			wantErr: errBackend,
			want:    map[lookup]int64{{"mock", kvs.OperationBulkGet, kvs.ResultError}: 3},
		},
		{
			name: "bulk get with a value that cannot be decoded",
			setup: func(m *mocks.MockLowLevelClient) {
				items := new(kvs.Items)
				items.Add(&kvs.Item{Key: "1", Value: `{"id":1}`})
				items.Add(&kvs.Item{Key: "2", Value: 42})
				m.EXPECT().BulkGetWithContext(mock.Anything, []string{"1", "2", "3"}).Return(items, nil)
			},
			call: func(c *kvs.KVSClient[model.UserDTO]) error {
				users, err := c.BulkGet([]string{"1", "2", "3"})
				if len(users) != 1 {
					return errors.New("expected exactly one decoded user")
				}
				return err
			},
			want: map[lookup]int64{
				{"mock", kvs.OperationBulkGet, kvs.ResultHit}:   1,
				{"mock", kvs.OperationBulkGet, kvs.ResultError}: 1,
				{"mock", kvs.OperationBulkGet, kvs.ResultMiss}:  1,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lowLevelClient := mocks.NewMockLowLevelClient(t)
			lowLevelClient.EXPECT().ContainerName().Return("mock")
			tt.setup(lowLevelClient)

			reader, provider := newMeterProvider(t)
			client := kvs.NewKVSClient[model.UserDTO](lowLevelClient, kvs.WithMeterProvider(provider))

			err := tt.call(client)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.want, collectLookups(t, reader))
		})
	}
}

func TestKVSClient_Metrics_SavesAreNotCounted(t *testing.T) {
	reader, provider := newMeterProvider(t)
	client := kvs.NewKVSClient[model.UserDTO](redis.NewBuilder().FakeBuild(), kvs.WithMeterProvider(provider))

	require.NoError(t, client.Save("1", model.NewUserDTO("Jane", "Doe")))
	require.NoError(t, client.SaveWithContext(context.Background(), "2", model.NewUserDTO("John", "Doe")))
	saveUsers(t, client, 3, 4)

	require.Empty(t, collectLookups(t, reader))
}

// A client that only saves never asks for the container name, so strict mocks
// do not need to expect ContainerName.
func TestKVSClient_SaveErrors_PropagateAndAreNotCounted(t *testing.T) {
	lowLevelClient := mocks.NewMockLowLevelClient(t)
	lowLevelClient.EXPECT().SaveWithContext(mock.Anything, "1", mock.Anything).Return(errBackend)
	lowLevelClient.EXPECT().BulkSaveWithContext(mock.Anything, mock.Anything).Return(errBackend)

	reader, provider := newMeterProvider(t)
	client := kvs.NewKVSClient[model.UserDTO](lowLevelClient, kvs.WithMeterProvider(provider))

	require.ErrorIs(t, client.Save("1", model.NewUserDTO("Jane", "Doe")), errBackend)
	require.ErrorIs(t, client.BulkSave(
		[]model.UserDTO{{ID: 1}},
		func(u model.UserDTO) string { return strconv.Itoa(u.ID) },
	), errBackend)

	require.Empty(t, collectLookups(t, reader))
}

func TestKVSClient_Metrics_Concurrent(t *testing.T) {
	reader, provider := newMeterProvider(t)
	client := kvs.NewKVSClient[model.UserDTO](redis.NewBuilder().FakeBuild(), kvs.WithMeterProvider(provider))
	saveUsers(t, client, 1)

	const goroutines = 50
	var wg sync.WaitGroup
	for i := range goroutines {
		wg.Go(func() {
			key := "1"
			if i%2 == 1 {
				key = "missing"
			}
			_, _ = client.Get(key)
		})
	}
	wg.Wait()

	require.Equal(t, map[lookup]int64{
		{"redis", kvs.OperationGet, kvs.ResultHit}:  goroutines / 2,
		{"redis", kvs.OperationGet, kvs.ResultMiss}: goroutines / 2,
	}, collectLookups(t, reader))
}

// Not parallel: these tests replace OpenTelemetry's global state.
func TestKVSClient_Metrics_DefaultsToGlobalMeterProvider(t *testing.T) {
	reader, provider := newMeterProvider(t)
	setGlobalMeterProvider(t, provider)

	for name, client := range map[string]*kvs.KVSClient[model.UserDTO]{
		"no option":  kvs.NewKVSClient[model.UserDTO](redis.NewBuilder().FakeBuild()),
		"nil option": kvs.NewKVSClient[model.UserDTO](redis.NewBuilder().FakeBuild(), kvs.WithMeterProvider(nil)),
	} {
		_, err := client.Get("missing")
		require.ErrorIs(t, err, kvs.ErrKeyNotFound, name)
	}

	require.Equal(t, map[lookup]int64{
		{"redis", kvs.OperationGet, kvs.ResultMiss}: 2,
	}, collectLookups(t, reader))
}

func TestNewAWSKVSClient_ForwardsOptions(t *testing.T) {
	reader, provider := newMeterProvider(t)
	client := kvs.NewAWSKVSClient[model.UserDTO](redis.NewBuilder().FakeBuild(), kvs.WithMeterProvider(provider))

	_, err := client.Get("missing")
	require.ErrorIs(t, err, kvs.ErrKeyNotFound)

	require.Equal(t, map[lookup]int64{
		{"redis", kvs.OperationGet, kvs.ResultMiss}: 1,
	}, collectLookups(t, reader))
}

// failingMeterProvider returns meters that cannot create instruments.
type failingMeterProvider struct{ noop.MeterProvider }

func (failingMeterProvider) Meter(string, ...metric.MeterOption) metric.Meter { return failingMeter{} }

type failingMeter struct{ noop.Meter }

func (failingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errBackend
}

func TestKVSClient_Metrics_InstrumentErrorFallsBackToNoop(t *testing.T) {
	var handled []error
	prev := otel.GetErrorHandler()
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { handled = append(handled, err) }))
	t.Cleanup(func() { otel.SetErrorHandler(prev) })

	client := kvs.NewKVSClient[model.UserDTO](
		redis.NewBuilder().FakeBuild(),
		kvs.WithMeterProvider(failingMeterProvider{}),
	)

	require.Equal(t, []error{errBackend}, handled, "the instrument error must be reported to OpenTelemetry")
	require.NotPanics(t, func() {
		_, _ = client.Get("missing")
		_, _ = client.BulkGet([]string{"1"})
	})
}

func setGlobalMeterProvider(t *testing.T, provider metric.MeterProvider) {
	t.Helper()

	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })
}

// panickingContainer is a backend whose ContainerName panics.
type panickingContainer struct{ kvs.LowLevelClient }

func (panickingContainer) ContainerName() string { panic("container name unavailable") }

func TestKVSClient_Metrics_ContainerNamePanicDoesNotBreakLaterLookups(t *testing.T) {
	reader, provider := newMeterProvider(t)
	client := kvs.NewKVSClient[model.UserDTO](
		panickingContainer{redis.NewBuilder().FakeBuild()},
		kvs.WithMeterProvider(provider),
	)

	require.PanicsWithValue(t, "container name unavailable", func() { _, _ = client.Get("missing") })

	_, err := client.Get("missing")
	require.ErrorIs(t, err, kvs.ErrKeyNotFound)
	require.Equal(t, map[lookup]int64{
		{"", kvs.OperationGet, kvs.ResultMiss}: 1,
	}, collectLookups(t, reader), "the lookup that panicked is not counted; later ones are")
}

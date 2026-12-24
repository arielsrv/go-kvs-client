package kvs_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/arielsrv/go-kvs-client/kvs"
	"github.com/arielsrv/go-kvs-client/kvs/model"
	"github.com/arielsrv/go-kvs-client/kvs/redis"
)

// The in-memory Redis backend lets the examples run without a server. Swap
// FakeBuild for Build, or use the dynamodb package, to talk to a real store.
func ExampleNewKVSClient() {
	ctx := context.Background()

	client := kvs.NewKVSClient[model.UserDTO](
		redis.NewBuilder(redis.WithKeyPrefix("__kvs:users")).FakeBuild(),
	)

	user := model.NewUserDTO("Jane", "Doe")
	user.ID = 42
	if err := client.SaveWithContext(ctx, "42", user, time.Hour); err != nil {
		fmt.Println(err)
		return
	}

	got, err := client.GetWithContext(ctx, "42")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(got.ID, got.FullName)
	// Output: 42 Jane Doe
}

func ExampleKVSClient_GetWithContext_notFound() {
	client := kvs.NewKVSClient[model.UserDTO](redis.NewBuilder().FakeBuild())

	_, err := client.GetWithContext(context.Background(), "missing")
	if errors.Is(err, kvs.ErrKeyNotFound) {
		fmt.Println("cache miss")
	}
	// Output: cache miss
}

func ExampleKVSClient_BulkSaveWithContext() {
	ctx := context.Background()
	client := kvs.NewKVSClient[model.UserDTO](redis.NewBuilder().FakeBuild())

	users := []model.UserDTO{
		{ID: 1, FirstName: "Jane"},
		{ID: 2, FirstName: "John"},
	}
	err := client.BulkSaveWithContext(ctx, users, func(u model.UserDTO) string {
		return strconv.Itoa(u.ID)
	})
	if err != nil {
		fmt.Println(err)
		return
	}

	// Keys that are not found are skipped.
	got, err := client.BulkGetWithContext(ctx, []string{"1", "2", "3"})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, u := range got {
		fmt.Println(u.ID, u.FirstName)
	}
	// Unordered output:
	// 1 Jane
	// 2 John
}

func ExampleWithMeterProvider() {
	ctx := context.Background()

	// In an application, use a provider with a periodic reader that exports
	// to your collector instead.
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	client := kvs.NewKVSClient[model.UserDTO](
		redis.NewBuilder(redis.WithKeyPrefix("__kvs:users")).FakeBuild(),
		kvs.WithMeterProvider(provider),
	)

	_ = client.Save("1", model.NewUserDTO("Jane", "Doe"))
	_, _ = client.Get("1")                         // hit
	_, _ = client.Get("2")                         // miss
	_, _ = client.BulkGet([]string{"1", "2", "3"}) // 1 hit, 2 misses

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(ctx, &rm); err != nil {
		fmt.Println(err)
		return
	}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		sum, ok := m.Data.(metricdata.Sum[int64])
		if !ok {
			continue
		}
		for _, dp := range sum.DataPoints {
			operation, _ := dp.Attributes.Value("kvs.operation")
			result, _ := dp.Attributes.Value("kvs.result")
			fmt.Println(m.Name, operation.AsString(), result.AsString(), dp.Value)
		}
	}
	// Unordered output:
	// kvs.client.lookups get hit 1
	// kvs.client.lookups get miss 1
	// kvs.client.lookups bulk_get hit 1
	// kvs.client.lookups bulk_get miss 2
}

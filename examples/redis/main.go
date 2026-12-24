package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/arielsrv/go-kvs-client/examples/trace/model"
	"github.com/arielsrv/go-kvs-client/kvs"
	kvsredis "github.com/arielsrv/go-kvs-client/kvs/redis"
)

const lastName = "Doe"

func main() {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))

	llClient := kvsredis.NewBuilder(
		kvsredis.WithAddresses("localhost:6379"),
		kvsredis.WithKeyPrefix("__kvs:users"),
		kvsredis.WithTTL(24*time.Hour),
		kvsredis.WithPoolSize(10),
		kvsredis.WithTimeouts(2*time.Second, time.Second, time.Second),
		// Enable OpenTelemetry tracing and metrics on the Redis driver.
		// (Configure a tracer/meter provider elsewhere in the app to actually
		// export the spans/metrics — see examples/trace for the OTLP wiring.)
		kvsredis.WithTracing(),
		kvsredis.WithMetrics(),
	).Build()
	defer func() { _ = llClient.Close() }()

	kvsClient := kvs.NewKVSClient[model.UserDTO](llClient)

	// Single item: Save (with explicit per-call TTL) and Get
	for i := 1; i <= 20; i++ {
		key := fmt.Sprintf("USER:%d:v1", i)
		user := &model.UserDTO{
			ID:        i,
			FirstName: "John",
			LastName:  lastName,
			FullName:  "John Doe",
		}
		if err := kvsClient.SaveWithContext(ctx, key, user, 10*time.Second); err != nil {
			logger.ErrorContext(ctx, "save failed", "key", key, "error", err)
			continue
		}
		got, err := kvsClient.GetWithContext(ctx, key)
		if err != nil {
			logger.ErrorContext(ctx, "get failed", "key", key, "error", err)
			continue
		}
		logger.InfoContext(ctx, "item", "key", key, "value", got)
	}

	// Bulk save + bulk get
	if err := kvsClient.BulkSaveWithContext(ctx, []model.UserDTO{
		{ID: 101, FirstName: "Jane", LastName: lastName, FullName: "Jane Doe"},
		{ID: 102, FirstName: "Bob", LastName: lastName, FullName: "Bob Doe"},
		{ID: 103, FirstName: "Alice", LastName: lastName, FullName: "Alice Doe"},
	}, func(u model.UserDTO) string {
		return strconv.Itoa(u.ID)
	}); err != nil {
		panic(err)
	}

	items, err := kvsClient.BulkGetWithContext(ctx, []string{"101", "102", "103"})
	if err != nil {
		panic(err)
	}
	for it := range slices.Values(items) {
		logger.InfoContext(ctx, "bulk item", "value", it)
	}
}

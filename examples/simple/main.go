package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/aws/aws-sdk-go-v2/config"

	"github.com/arielsrv/go-kvs-client/examples/trace/model"
	"github.com/arielsrv/go-kvs-client/kvs"
	"github.com/arielsrv/go-kvs-client/kvs/dynamodb"
)

const lastName = "Doe"

func main() {
	ctx := context.Background()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	cfg, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		panic(err)
	}

	kvsClient := kvs.NewKVSClient[model.UserDTO](
		dynamodb.NewBuilder(
			dynamodb.WithTTL(time.Duration(24)*time.Hour),
			dynamodb.WithContainerName("__kvs-users-store"),
			dynamodb.WithEndpointResolver("http://localhost:4566"),
		).Build(cfg),
	)

	// Single item: Save and Get
	for i := 1; i <= 20; i++ {
		key := fmt.Sprintf("USER:%d:v1", i)
		user := &model.UserDTO{
			ID:        i,
			FirstName: "John",
			LastName:  lastName,
			FullName:  fmt.Sprintf("%s %s", "John", lastName),
		}
		if kvsError := kvsClient.SaveWithContext(ctx, key, user, time.Duration(10)*time.Second); kvsError != nil {
			continue
		}
		value, kvsErr := kvsClient.Get(key)
		if kvsErr != nil {
			continue
		}
		logger.InfoContext(ctx, "item", "key", key, "value", value)
	}

	// Bulk save + get
	if err = kvsClient.BulkSaveWithContext(ctx, []model.UserDTO{
		{ID: 101, FirstName: "Jane", LastName: lastName, FullName: fmt.Sprintf("%s %s", "Jane", lastName)},
		{ID: 102, FirstName: "Bob", LastName: lastName, FullName: fmt.Sprintf("%s %s", "Bob", lastName)},
		{ID: 103, FirstName: "Alice", LastName: lastName, FullName: fmt.Sprintf("%s %s", "Alice", lastName)},
	}, func(userDTO model.UserDTO) string {
		return strconv.Itoa(userDTO.ID)
	}); err != nil {
		panic(err)
	}

	keys := []string{"101", "102", "103"}
	items, err := kvsClient.BulkGetWithContext(ctx, keys)
	if err != nil {
		panic(err)
	}

	for item := range slices.Values(items) {
		logger.InfoContext(ctx, "bulk item", "value", item)
	}
}

package redis_test

import (
	"fmt"

	"github.com/arielsrv/go-kvs-client/kvs"
	"github.com/arielsrv/go-kvs-client/kvs/model"
	"github.com/arielsrv/go-kvs-client/kvs/redis"
)

func ExampleBuilder_BuildWithClient() {
	fake := redis.NewFakeClient()
	client := kvs.NewKVSClient[model.UserDTO](
		redis.NewBuilder(redis.WithKeyPrefix("__kvs:users")).BuildWithClient(fake),
	)

	if err := client.Save("42", model.NewUserDTO("Jane", "Doe")); err != nil {
		fmt.Println(err)
		return
	}

	// Keys are stored under the configured prefix.
	fmt.Println(fake.Keys("__kvs:users"))
	// Output: [__kvs:users:42]
}

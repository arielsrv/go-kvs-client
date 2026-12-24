package dynamodb_test

import (
	"fmt"

	"github.com/arielsrv/go-kvs-client/kvs"
	"github.com/arielsrv/go-kvs-client/kvs/dynamodb"
	"github.com/arielsrv/go-kvs-client/kvs/model"
)

func ExampleBuilder_FakeBuild() {
	lowLevelClient := dynamodb.NewBuilder(dynamodb.WithContainerName("users")).FakeBuild()
	client := kvs.NewKVSClient[model.UserDTO](lowLevelClient)

	if err := client.Save("42", model.NewUserDTO("Jane", "Doe")); err != nil {
		fmt.Println(err)
		return
	}

	user, err := client.Get("42")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(lowLevelClient.TableName(), user.FullName)
	// Output: users Jane Doe
}

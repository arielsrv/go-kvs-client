// Package dynamodb implements [kvs.LowLevelClient] on top of AWS DynamoDB.
//
// Each item is stored in a single table as three attributes: the key
// ([KeyName]), the JSON-encoded value ([ValueName]) and, when set, the
// expiration as a Unix timestamp ([TTLName]). Reads treat an item whose
// expiration has passed as missing. DynamoDB keeps such items until its Time
// to Live process deletes them, which can take days, so enable Time to Live on
// the [TTLName] attribute for storage to be reclaimed.
//
// # Usage
//
// Configure a [Builder] and build it with an [aws.Config]:
//
//	cfg, err := config.LoadDefaultConfig(ctx)
//	if err != nil {
//		return err
//	}
//
//	client := kvs.NewKVSClient[User](
//		dynamodb.NewBuilder(
//			dynamodb.WithContainerName("users"),
//			dynamodb.WithTTL(24*time.Hour),
//		).Build(cfg),
//	)
//
// [WithContainerName] sets the table name, used as is. [WithEndpointResolver]
// points the client at another endpoint, such as LocalStack.
//
// # Tracing
//
// The package does not instrument requests itself. To trace them, add the
// OpenTelemetry middlewares to the AWS config before building:
//
//	otelaws.AppendMiddlewares(&cfg.APIOptions)
//
// # Testing
//
// [Builder.FakeBuild] returns a client backed by [AWSFakeClient], an in-memory
// implementation of [AWSClient] that needs no DynamoDB instance.
//
// [aws.Config]: https://pkg.go.dev/github.com/aws/aws-sdk-go-v2/aws#Config
package dynamodb

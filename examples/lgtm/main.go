// Command lgtm runs a cache-aside workload against the Redis and DynamoDB
// backends and exports its traces, metrics and logs over OTLP to a
// grafana/otel-lgtm container, where a provisioned dashboard shows the
// kvs.client.lookups hit ratio next to the backends' own telemetry.
//
// Start the stack and the workload from the repository root:
//
//	task demo
//
// then open http://localhost:3000/d/kvs-demo.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awsdynamodb "github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/github.com/aws/aws-sdk-go-v2/otelaws"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/arielsrv/go-kvs-client/examples/trace/model"
	"github.com/arielsrv/go-kvs-client/kvs"
	kvsdynamodb "github.com/arielsrv/go-kvs-client/kvs/dynamodb"
	kvsredis "github.com/arielsrv/go-kvs-client/kvs/redis"
)

const (
	serviceName = "kvs-demo"
	tableName   = "__kvs-users-store"
	keyPrefix   = "__kvs:users"
	// corruptKey holds a value that does not decode into model.UserDTO, so
	// reading it is counted as a lookup error.
	corruptKey = "corrupt"
)

type settings struct {
	otlpEndpoint  string
	redisAddress  string
	dynamoDBURL   string
	duration      time.Duration
	interval      time.Duration
	cacheTTL      time.Duration
	keySpace      int
	bulkEvery     int
	corruptPerMil int
}

// validate rejects flag values the workload cannot run with.
func (s settings) validate() error {
	switch {
	case s.duration < 0:
		return errors.New("-duration must not be negative")
	case s.interval <= 0:
		return errors.New("-interval must be positive")
	case s.cacheTTL < 0 || (s.cacheTTL > 0 && s.cacheTTL < time.Second):
		// Item TTLs are whole Unix seconds: a shorter one can expire as it is saved.
		return errors.New("-ttl must be 0 (no expiry) or at least 1s")
	case s.keySpace <= 0:
		return errors.New("-keys must be positive")
	case s.bulkEvery < 0 || s.bulkEvery == 1:
		// Only single reads cache users: -bulk-every 1 would never cache any.
		return errors.New("-bulk-every must be 0 (no bulk reads) or at least 2")
	case s.corruptPerMil < 0 || s.corruptPerMil > 1000:
		return errors.New("-corrupt must be between 0 and 1000")
	}

	return nil
}

func main() {
	os.Exit(runMain())
}

// runMain parses the flags and runs the demo, returning the exit code. It is
// separate from main so its deferred calls run before os.Exit.
func runMain() int {
	var s settings
	flag.StringVar(&s.otlpEndpoint, "otlp", "localhost:4317", "OTLP gRPC endpoint")
	flag.StringVar(&s.redisAddress, "redis", "localhost:6379", "Redis address")
	flag.StringVar(&s.dynamoDBURL, "dynamodb", "http://localhost:4566", "DynamoDB (LocalStack) endpoint")
	flag.DurationVar(&s.duration, "duration", 0, "how long to run (0: until interrupted)")
	flag.DurationVar(&s.interval, "interval", 20*time.Millisecond, "pause between requests")
	flag.DurationVar(&s.cacheTTL, "ttl", 20*time.Second, "TTL of the entries the workload caches")
	flag.IntVar(&s.keySpace, "keys", 200, "number of distinct user IDs requested")
	flag.IntVar(&s.bulkEvery, "bulk-every", 10, "send a bulk read every N requests")
	flag.IntVar(&s.corruptPerMil, "corrupt", 10, "requests per thousand that read an undecodable value")
	flag.Parse()

	if err := s.validate(); err != nil {
		fmt.Fprintln(flag.CommandLine.Output(), err)
		flag.Usage()
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if s.duration > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.duration)
		defer cancel()
	}

	if err := run(ctx, s); err != nil {
		slog.New(slog.NewTextHandler(os.Stderr, nil)).Error("demo failed", "error", err)
		return 1
	}

	return 0
}

func run(ctx context.Context, s settings) error {
	shutdown, err := setupOpenTelemetry(ctx, s.otlpEndpoint)
	if err != nil {
		return err
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = shutdown(shutdownCtx)
	}()

	// Logs go to stdout and, through the OpenTelemetry bridge, to Loki with
	// the trace and span IDs of the request that wrote them.
	logger := slog.New(slog.NewMultiHandler(
		slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}),
		otelslog.NewHandler(serviceName),
	))

	redisClient := kvsredis.NewBuilder(
		kvsredis.WithAddresses(s.redisAddress),
		kvsredis.WithKeyPrefix(keyPrefix),
		kvsredis.WithTracing(),
		kvsredis.WithMetrics(),
	).Build()
	defer func() { _ = redisClient.Close() }()

	awsConfig, err := localStackConfig(ctx)
	if err != nil {
		return err
	}
	if err = ensureTable(ctx, awsConfig, s.dynamoDBURL); err != nil {
		return err
	}
	otelaws.AppendMiddlewares(&awsConfig.APIOptions)
	dynamoDBClient := kvsdynamodb.NewBuilder(
		kvsdynamodb.WithContainerName(tableName),
		kvsdynamodb.WithEndpointResolver(s.dynamoDBURL),
	).Build(awsConfig)

	backends := []backend{
		{name: "redis", lowLevel: redisClient, client: kvs.NewKVSClient[model.UserDTO](redisClient)},
		{name: "dynamodb", lowLevel: dynamoDBClient, client: kvs.NewKVSClient[model.UserDTO](dynamoDBClient)},
	}
	for _, b := range backends {
		if err = b.lowLevel.Save(corruptKey, kvs.NewItem(corruptKey, "not a user")); err != nil {
			return fmt.Errorf("seed %s: %w", b.name, err)
		}
	}

	logger.InfoContext(ctx, "workload started", "keys", s.keySpace, "interval", s.interval, "ttl", s.cacheTTL)

	w := workload{settings: s, logger: logger, tracer: otel.Tracer(serviceName)}
	requests := w.loop(ctx, backends)

	logger.InfoContext(context.WithoutCancel(ctx), "workload stopped", "requests", requests)

	return nil
}

type backend struct {
	lowLevel kvs.LowLevelClient
	client   *kvs.KVSClient[model.UserDTO]
	name     string
}

type workload struct {
	logger   *slog.Logger
	tracer   trace.Tracer
	settings settings
}

func (w workload) loop(ctx context.Context, backends []backend) int {
	ticker := time.NewTicker(w.settings.interval)
	defer ticker.Stop()

	singles := 0
	for requests := 0; ; requests++ {
		select {
		case <-ctx.Done():
			return requests
		case <-ticker.C:
		}

		if w.settings.bulkEvery > 0 && requests%w.settings.bulkEvery == 0 {
			// Alternate backends per bulk read, independently of the single
			// reads below, so both get bulk traffic.
			w.listUsers(ctx, backends[(requests/w.settings.bulkEvery)%len(backends)])
			continue
		}
		b := backends[singles%len(backends)]
		singles++

		key := randomUserID(w.settings.keySpace)
		if randomInt(1000) < w.settings.corruptPerMil {
			key = corruptKey
		}
		w.getUser(ctx, b, key)
	}
}

// getUser serves one user with the cache-aside pattern: read the cache and,
// on a miss, "load" the user and cache it for a while.
func (w workload) getUser(ctx context.Context, b backend, key string) {
	ctx, span := w.tracer.Start(ctx, "GET /users/{id}",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("user.id", key), attribute.String("kvs.backend", b.name)),
	)
	defer span.End()

	_, err := b.client.GetWithContext(ctx, key)
	switch {
	case err == nil:
		span.SetAttributes(attribute.Bool("cache.hit", true))
	case errors.Is(err, kvs.ErrKeyNotFound):
		span.SetAttributes(attribute.Bool("cache.hit", false))
		w.logger.DebugContext(ctx, "cache miss", "backend", b.name, "user.id", key)
		w.populate(ctx, b, key)
	default:
		span.RecordError(err)
		span.SetStatus(codes.Error, "cache lookup failed")
		w.logger.WarnContext(ctx, "cache lookup failed", "backend", b.name, "user.id", key, "error", err)
	}
}

func (w workload) populate(ctx context.Context, b backend, key string) {
	id, err := strconv.Atoi(key)
	if err != nil {
		return
	}
	user := model.UserDTO{ID: id, FirstName: "user", LastName: key, FullName: "user " + key}
	if err = b.client.SaveWithContext(ctx, key, &user, w.settings.cacheTTL); err != nil {
		w.logger.ErrorContext(ctx, "cache populate failed", "backend", b.name, "user.id", key, "error", err)
	}
}

func (w workload) listUsers(ctx context.Context, b backend) {
	keys := make([]string, 5)
	for i := range keys {
		keys[i] = randomUserID(w.settings.keySpace)
	}

	ctx, span := w.tracer.Start(ctx, "GET /users",
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.StringSlice("user.ids", keys), attribute.String("kvs.backend", b.name)),
	)
	defer span.End()

	users, err := b.client.BulkGetWithContext(ctx, keys)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, "bulk lookup failed")
		w.logger.WarnContext(ctx, "bulk lookup failed", "backend", b.name, "error", err)
		return
	}
	span.SetAttributes(attribute.Int("cache.hits", len(users)))
}

// randomUserID returns a user ID between 1 and keySpace.
func randomUserID(keySpace int) string {
	return strconv.Itoa(1 + randomInt(keySpace))
}

// randomInt returns a number in [0, n). It shapes demo traffic only, so it
// does not need a cryptographic source.
func randomInt(n int) int {
	return rand.IntN(n) //nolint:gosec // demo traffic, not security sensitive
}

func localStackConfig(ctx context.Context) (aws.Config, error) {
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion("us-east-1"),
		config.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("test", "test", "")),
	)
	if err != nil {
		return aws.Config{}, fmt.Errorf("load AWS config: %w", err)
	}

	return cfg, nil
}

// ensureTable creates the DynamoDB table with TTL enabled if it does not exist.
func ensureTable(ctx context.Context, cfg aws.Config, endpoint string) error {
	client := awsdynamodb.NewFromConfig(cfg, func(o *awsdynamodb.Options) {
		o.BaseEndpoint = aws.String(endpoint)
	})

	_, err := client.DescribeTable(ctx, &awsdynamodb.DescribeTableInput{TableName: aws.String(tableName)})
	if err == nil {
		return nil
	}
	if _, notFound := errors.AsType[*types.ResourceNotFoundException](err); !notFound {
		return fmt.Errorf("describe table: %w", err)
	}

	if _, err = client.CreateTable(ctx, &awsdynamodb.CreateTableInput{
		TableName:   aws.String(tableName),
		BillingMode: types.BillingModePayPerRequest,
		AttributeDefinitions: []types.AttributeDefinition{
			{AttributeName: aws.String(kvsdynamodb.KeyName), AttributeType: types.ScalarAttributeTypeS},
		},
		KeySchema: []types.KeySchemaElement{
			{AttributeName: aws.String(kvsdynamodb.KeyName), KeyType: types.KeyTypeHash},
		},
	}); err != nil {
		return fmt.Errorf("create table: %w", err)
	}

	if err = awsdynamodb.NewTableExistsWaiter(client).Wait(ctx,
		&awsdynamodb.DescribeTableInput{TableName: aws.String(tableName)}, time.Minute); err != nil {
		return fmt.Errorf("wait for table: %w", err)
	}

	if _, err = client.UpdateTimeToLive(ctx, &awsdynamodb.UpdateTimeToLiveInput{
		TableName: aws.String(tableName),
		TimeToLiveSpecification: &types.TimeToLiveSpecification{
			AttributeName: aws.String(kvsdynamodb.TTLName),
			Enabled:       aws.Bool(true),
		},
	}); err != nil {
		return fmt.Errorf("enable TTL: %w", err)
	}

	return nil
}

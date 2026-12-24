package kvs

import (
	"context"
	"errors"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

const (
	// MeterName is the OpenTelemetry instrumentation scope of the metrics
	// recorded by [KVSClient].
	MeterName = "github.com/arielsrv/go-kvs-client/kvs"

	// LookupsMetricName is the name of the counter of key lookups recorded by
	// [KVSClient]. See the package documentation for its attributes.
	LookupsMetricName = "kvs.client.lookups"

	// Attribute keys of the lookups counter.
	attrContainer = attribute.Key("kvs.container")
	attrOperation = attribute.Key("kvs.operation")
	attrResult    = attribute.Key("kvs.result")
)

// Values of the kvs.operation attribute.
const (
	OperationGet     = "get"
	OperationBulkGet = "bulk_get"
)

// Values of the kvs.result attribute.
const (
	ResultHit   = "hit"
	ResultMiss  = "miss"
	ResultError = "error"
)

// Option configures a [KVSClient].
type Option func(*clientOptions)

type clientOptions struct {
	meterProvider metric.MeterProvider
}

// WithMeterProvider sets the OpenTelemetry MeterProvider used to record the
// lookups counter. Without it, the global provider from [otel.GetMeterProvider]
// is used, which records nothing until the application configures one.
func WithMeterProvider(provider metric.MeterProvider) Option {
	return func(o *clientOptions) {
		if provider != nil {
			o.meterProvider = provider
		}
	}
}

// lookupMetrics counts key lookups by operation and result for one container.
type lookupMetrics struct {
	counter metric.Int64Counter
	// containerName is resolved on the first lookup, not at construction, so
	// a client that only saves never calls it (strict mocks stay unaffected).
	containerName func() string
	// attrs holds the precomputed attribute set for each operation and result.
	attrs map[string]map[string]metric.AddOption
	once  sync.Once
}

func newLookupMetrics(provider metric.MeterProvider, containerName func() string) *lookupMetrics {
	counter, err := provider.Meter(MeterName).Int64Counter(
		LookupsMetricName,
		metric.WithDescription("Number of keys looked up, by operation and result (hit, miss or error)."),
		metric.WithUnit("{lookup}"),
	)
	if err != nil {
		otel.Handle(err)
		counter = noop.Int64Counter{}
	}

	return &lookupMetrics{counter: counter, containerName: containerName}
}

// initAttrs resolves the container name and precomputes the attribute set of
// every operation and result. If ContainerName panics, the panic propagates
// but the attributes are still built, with an empty container name, so later
// lookups keep working instead of failing on a half-initialized state.
func (r *lookupMetrics) initAttrs() {
	container := ""
	defer func() { r.attrs = newAttrs(container) }()

	container = r.containerName()
}

func newAttrs(container string) map[string]map[string]metric.AddOption {
	attrs := make(map[string]map[string]metric.AddOption, 2)
	for _, operation := range []string{OperationGet, OperationBulkGet} {
		attrs[operation] = make(map[string]metric.AddOption, 3)
		for _, result := range []string{ResultHit, ResultMiss, ResultError} {
			attrs[operation][result] = metric.WithAttributeSet(attribute.NewSet(
				attrContainer.String(container),
				attrOperation.String(operation),
				attrResult.String(result),
			))
		}
	}

	return attrs
}

// record adds n lookups with the given operation and result. It is a no-op
// when n is not positive.
func (r *lookupMetrics) record(ctx context.Context, operation, result string, n int) {
	if n <= 0 {
		return
	}

	r.once.Do(r.initAttrs)
	r.counter.Add(ctx, int64(n), r.attrs[operation][result])
}

// recordGet records the outcome of a single-key lookup.
func (r *lookupMetrics) recordGet(ctx context.Context, err error) {
	switch {
	case err == nil:
		r.record(ctx, OperationGet, ResultHit, 1)
	case errors.Is(err, ErrKeyNotFound):
		r.record(ctx, OperationGet, ResultMiss, 1)
	default:
		r.record(ctx, OperationGet, ResultError, 1)
	}
}

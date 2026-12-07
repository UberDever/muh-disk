package engine

import "context"

type traceKey struct{}

// WithTrace attaches an operation-scoped diagnostic sink. It is never persisted.
func WithTrace(ctx context.Context, write func(string)) context.Context {
	return context.WithValue(ctx, traceKey{}, write)
}
func TraceSink(ctx context.Context) func(string) {
	write, _ := ctx.Value(traceKey{}).(func(string))
	return write
}

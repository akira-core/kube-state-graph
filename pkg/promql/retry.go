package promql

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
)

const (
	retryWaitBase = time.Second
	retryWaitMax  = 4 * time.Second
)

// RetryMetrics is the OPTIONAL upgrade interface a Metrics implementation may
// satisfy to count the queries sent again after the store rejected them.
// Separate from LimiterMetrics because that interface is exported.
type RetryMetrics interface {
	// IncUpstreamRetry counts one query sent again to backend.
	IncUpstreamRetry(backend string)
}

func retryMetricsOf(m Metrics) RetryMetrics {
	if rm, ok := m.(RetryMetrics); ok && rm != nil {
		return rm
	}
	return noopRetryMetrics{}
}

type noopRetryMetrics struct{}

func (noopRetryMetrics) IncUpstreamRetry(string) {}

// WithMaxRetries bounds how often one query is sent again after its store
// answered 429 Too Many Requests. n <= 0 disables the retries. A retry is
// only sent while the caller's context leaves more time than the rejected
// attempt took plus the pause before the retry. See OptionalRead for a query
// its caller can do without.
func WithMaxRetries(n int) RouterOption {
	return func(c *guardConfig) { c.maxRetries = max(0, n) }
}

// tooManyRequests is the message client_golang gives a 429. Its error type
// carries no status code.
var tooManyRequests = fmt.Sprintf("client error: %d", http.StatusTooManyRequests)

// IsTooManyRequests reports whether err is the store's 429 Too Many Requests,
// through any number of %w wraps. The store has then not started the query:
// VictoriaMetrics answers it when a query found no free
// -search.maxConcurrentRequests slot within -search.maxQueueDuration.
func IsTooManyRequests(err error) bool {
	var apiErr *v1.Error
	return errors.As(err, &apiErr) && apiErr.Type == v1.ErrClient && apiErr.Msg == tooManyRequests
}

// rejection is a store's 429 with what a caller needs to decide on a retry.
// Every caller of one coalesced query is handed the same rejection, so callers
// that retry it pause equally long and share the next attempt too.
type rejection struct {
	error
	retry  int           // of the rejected attempt; 0 for a first one
	took   time.Duration // the attempt, slot wait included
	spread float64       // random, in [0, 1)
}

func (r *rejection) Unwrap() error { return r.error }

// pause is the wait before the next attempt: a point in the upper half of a
// bound that doubles up to retryWaitMax, so that queries rejected together are
// not all sent again together.
//
// The store's Retry-After is not followed. VictoriaMetrics always sends 10
// seconds, usually after the query has already waited that long.
func (r *rejection) pause() time.Duration {
	bound := retryWaitBase
	for i := 0; i < r.retry && bound < retryWaitMax; i++ {
		bound *= 2
	}
	return bound/2 + time.Duration(r.spread*float64(bound/2))
}

type optionalReadKey struct{}

// OptionalRead returns a context for a query whose failure its caller
// survives. The retries of such a query take at most a third of the time left
// when it was first rejected; the caller then gets the rejection, while there
// is still time to go on without the answer.
func OptionalRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, optionalReadKey{}, true)
}

const optionalRetryShare = 3

// retryContext bounds how long a caller waits for the retries of one query.
func retryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	deadline, bounded := ctx.Deadline()
	if optional, _ := ctx.Value(optionalReadKey{}).(bool); !optional || !bounded {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, time.Until(deadline)/optionalRetryShare)
}

// withRetries runs send, and runs it again while the store rejects it with a
// 429, up to g.maxRetries times. It runs once per CALLER, above the coalescing,
// so that each caller's own deadline decides whether it waits for a retry. The
// store's slot is free during a pause.
//
// send gets the caller's context and one that also ends with the time its
// retries may take. An attempt other callers can join must run under the first:
// the store's evaluation timeout follows from it and cannot be raised later.
//
// Only a 429 is retried. After any other failure the store may have evaluated
// the query, and sending it again would add to the load that failed it.
func withRetries[T any](ctx context.Context, g *guard, op, name string, send func(ctx, wait context.Context, retry int) (T, error)) (T, error) {
	out, err := send(ctx, ctx, 0)
	var rej *rejection
	if g.maxRetries == 0 || !errors.As(err, &rej) {
		return out, err
	}
	retryCtx, cancel := retryContext(ctx)
	defer cancel()
	for retry := 1; retry <= g.maxRetries && errors.As(err, &rej); retry++ {
		pause := rej.pause()
		if deadline, bounded := retryCtx.Deadline(); bounded && time.Until(deadline) <= rej.took+pause {
			break
		}
		if serr := sleep(ctx, pause); serr != nil {
			return out, fmt.Errorf("%s %s: waiting to retry: %w", op, name, serr)
		}
		next, nextErr := send(ctx, retryCtx, retry)
		if nextErr != nil && retryCtx.Err() != nil && ctx.Err() == nil {
			break // the retries' share of the time is used up: report the rejection
		}
		out, err = next, nextErr
	}
	return out, err
}

// attempt sends one query under the store's slot and marks a 429.
func attempt[T any](ctx context.Context, g *guard, backend, op, name string, retry int, send func(ctx context.Context) (T, error)) (T, error) {
	start := time.Now()
	ctx, release, err := g.acquire(ctx, backend, op, name)
	if err != nil {
		var none T
		return none, err
	}
	defer release()
	if retry > 0 {
		g.retries.IncUpstreamRetry(backend)
		slog.WarnContext(ctx, "sending a query again that the upstream store rejected with 429",
			"query_name", name,
			"backend", backend,
			"retry", retry,
			"max_retries", g.maxRetries,
		)
	}
	out, err := send(ctx)
	if IsTooManyRequests(err) {
		err = &rejection{error: err, retry: retry, took: time.Since(start), spread: rand.Float64()} //nolint:gosec // spreads retries; nothing secret depends on it
	}
	return out, err
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

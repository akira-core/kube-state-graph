package promql

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	v1 "github.com/prometheus/client_golang/api/prometheus/v1"
	"github.com/prometheus/common/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// errRejected is what client_golang returns for a 429, wrapped as Client does.
var errRejected = fmt.Errorf("prom query x: %w", &v1.Error{Type: v1.ErrClient, Msg: "client error: 429"})

// scriptedStore answers call i after delay with errs[i], and with a one-row
// result once the script has run out.
type scriptedStore struct {
	delay time.Duration
	errs  []error
	calls atomic.Int64
}

func (s *scriptedStore) next(ctx context.Context) error {
	n := int(s.calls.Add(1))
	select {
	case <-time.After(s.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	if n <= len(s.errs) {
		return s.errs[n-1]
	}
	return nil
}

func (s *scriptedStore) Instant(ctx context.Context, _, _ string, _ time.Time) (model.Vector, error) {
	if err := s.next(ctx); err != nil {
		return nil, err
	}
	return vecN(1), nil
}

func (s *scriptedStore) QueryRange(ctx context.Context, _, _ string, _ Range) (model.Matrix, error) {
	if err := s.next(ctx); err != nil {
		return nil, err
	}
	return model.Matrix{}, nil
}

func rejections(n int) []error {
	errs := make([]error, n)
	for i := range errs {
		errs[i] = errRejected
	}
	return errs
}

func TestIsTooManyRequests(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"429, wrapped":           {errRejected, true},
		"429, wrapped twice":     {fmt.Errorf("backend a: %w", errRejected), true},
		"another client error":   {&v1.Error{Type: v1.ErrClient, Msg: "client error: 404"}, false},
		"server error":           {&v1.Error{Type: v1.ErrServer, Msg: "server error: 503"}, false},
		"429 only in the detail": {&v1.Error{Type: v1.ErrBadData, Msg: "bad", Detail: "client error: 429"}, false},
		"plain text":             {errors.New("client error: 429"), false},
		"deadline":               {context.DeadlineExceeded, false},
		"nil":                    {nil, false},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, tc.want, IsTooManyRequests(tc.err)) })
	}
}

// The status reaches the caller only as client_golang's message, so the real
// client pins what IsTooManyRequests looks for.
func TestIsTooManyRequests_ThroughTheClient(t *testing.T) {
	for status, want := range map[int]bool{
		http.StatusTooManyRequests:     true,
		http.StatusBadRequest:          false,
		http.StatusUnprocessableEntity: false,
		http.StatusBadGateway:          false,
		http.StatusServiceUnavailable:  false,
		http.StatusGatewayTimeout:      false,
	} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, "couldn't start executing the request in 10.000 seconds", status)
			}))
			defer srv.Close()
			c, err := New(srv.URL, nil)
			require.NoError(t, err)

			_, err = c.Instant(t.Context(), "up", "up", ts0)
			require.Error(t, err)
			assert.Equal(t, want, IsTooManyRequests(err))

			_, err = c.QueryRange(t.Context(), "up", "up", Range{Start: ts0, End: ts0.Add(time.Minute), Step: time.Minute})
			require.Error(t, err)
			assert.Equal(t, want, IsTooManyRequests(err))
		})
	}
}

func TestGuard_RetriesRejectedQuery(t *testing.T) {
	unavailable := &v1.Error{Type: v1.ErrServer, Msg: "server error: 503"}
	for name, tc := range map[string]struct {
		errs    []error
		opts    []RouterOption
		calls   int64
		retries int
		wantErr error
	}{
		"accepted at first":                {nil, nil, 1, 0, nil},
		"accepted on the first retry":      {rejections(1), nil, 2, 1, nil},
		"accepted on the last retry":       {rejections(2), nil, 3, 2, nil},
		"rejected every time":              {rejections(9), nil, 3, 2, errRejected},
		"more retries allowed":             {rejections(4), []RouterOption{WithMaxRetries(4)}, 5, 4, nil},
		"retries off":                      {rejections(1), []RouterOption{WithMaxRetries(0)}, 1, 0, errRejected},
		"negative is off":                  {rejections(1), []RouterOption{WithMaxRetries(-1)}, 1, 0, errRejected},
		"another error is not retried":     {[]error{unavailable}, nil, 1, 0, unavailable},
		"another error ends the retrying":  {[]error{errRejected, unavailable}, nil, 2, 1, unavailable},
		"a timed-out query is not retried": {[]error{context.DeadlineExceeded}, nil, 1, 0, context.DeadlineExceeded},
	} {
		for _, cached := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/cache=%t", name, cached), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					m := newRecordingMetrics()
					store := &scriptedStore{delay: 10 * time.Second, errs: tc.errs}
					opts := append([]RouterOption{WithGuardMetrics(m)}, tc.opts...)
					if !cached {
						opts = append(opts, WithQueryCache(0, 0))
					}
					v, err := Guard(&observingBackend{inner: store, m: m}, opts...).Instant(t.Context(), string(QPodInfo), "q", ts0)
					failures := int(tc.calls)
					if tc.wantErr != nil {
						require.ErrorIs(t, err, tc.wantErr)
					} else {
						require.NoError(t, err)
						assert.Len(t, v, 1)
						failures--
					}
					assert.Equal(t, tc.calls, store.calls.Load())
					assert.Equal(t, int(tc.calls), m.durations, "every attempt is observed")
					assert.Equal(t, failures, m.failures)
					assert.Equal(t, tc.retries, m.retries[""])
				})
			})
		}
	}
}

func TestGuard_RetriesRejectedRangeQuery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &scriptedStore{delay: 10 * time.Second, errs: rejections(2)}
		m := newRecordingMetrics()
		g := Guard(store, WithGuardMetrics(m)).(*guard)
		_, err := g.queryRange(t.Context(), "zone-a", string(QPodInfo), "q", Range{Start: ts0, End: ts0, Step: time.Minute})
		require.NoError(t, err)
		assert.EqualValues(t, 3, store.calls.Load())
		assert.Equal(t, 2, m.retries["zone-a"])
	})
}

// A retry is sent only when the time left exceeds what the rejected attempt
// took: a store that queues for 10 s before it rejects would do so again.
func TestGuard_RetryNeedsAsMuchTimeAsTheRejectionTook(t *testing.T) {
	for name, tc := range map[string]struct {
		budget, rejectedAfter time.Duration
		calls                 int64
	}{
		"server default, queued 10s":   {15 * time.Second, 10 * time.Second, 1},
		"server default, at once":      {15 * time.Second, 10 * time.Millisecond, 3},
		"60s, queued 10s":              {time.Minute, 10 * time.Second, 3},
		"25s, queued 10s: one retry":   {25 * time.Second, 10 * time.Second, 2},
		"no time for the pause":        {20300 * time.Millisecond, 10 * time.Second, 1},
		"20s, queued 10s: no retry":    {20 * time.Second, 10 * time.Second, 1},
		"two seconds, rejected in 1.5": {2 * time.Second, 1500 * time.Millisecond, 1},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &scriptedStore{delay: tc.rejectedAfter, errs: rejections(9)}
				ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
				defer cancel()
				_, err := Guard(store).Instant(ctx, string(QPodInfo), "q", ts0)
				require.ErrorIs(t, err, errRejected, "the rejection is reported, not a timeout")
				require.NoError(t, ctx.Err(), "no time is spent on a retry that cannot succeed")
				assert.Equal(t, tc.calls, store.calls.Load())
			})
		})
	}
}

func TestRejection_PauseGrowsWithinBounds(t *testing.T) {
	for retry, bound := range map[int]time.Duration{0: time.Second, 1: 2 * time.Second, 2: 4 * time.Second, 3: 4 * time.Second, 99: 4 * time.Second} {
		assert.Equal(t, bound/2, (&rejection{retry: retry, spread: 0}).pause())
		assert.Equal(t, bound*3/4, (&rejection{retry: retry, spread: 0.5}).pause())
		assert.Less(t, (&rejection{retry: retry, spread: 0.999}).pause(), bound)
	}
}

func TestGuard_RejectionsAreSpread(t *testing.T) {
	g := Guard(&scriptedStore{errs: rejections(20)}, WithMaxRetries(0)).(*guard)
	spreads := map[float64]bool{}
	for i := range 20 {
		_, err := g.instantOnce(t.Context(), t.Context(), "", string(QPodInfo), fmt.Sprint(i), ts0, i)
		var rej *rejection
		require.ErrorAs(t, err, &rej)
		assert.Equal(t, i, rej.retry)
		spreads[rej.spread] = true
	}
	assert.Greater(t, len(spreads), 1)
}

// Another query uses the slot while a rejected one pauses.
func TestGuard_RetryFreesItsSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &scriptedStore{errs: rejections(1)}
		q := Guard(store, WithMaxConcurrency(1))
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() { _, errs[i] = q.Instant(t.Context(), string(QPodInfo), fmt.Sprint("q", i), ts0) })
		}
		synctest.Wait()
		assert.EqualValues(t, 2, store.calls.Load(), "no time has passed, so the pause is not over")
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		assert.EqualValues(t, 3, store.calls.Load())
	})
}

// Each caller of a shared query decides on its own deadline: the earlier one
// is told of the rejection at once, and the later one still retries.
func TestGuard_SharedRejectionIsDecidedPerCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &scriptedStore{delay: 10 * time.Second, errs: rejections(1)}
		q := Guard(store)
		start := time.Now()
		call := func(budget time.Duration) (time.Duration, error) {
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()
			_, err := q.Instant(ctx, string(QPodInfo), "q", ts0)
			return time.Since(start), err
		}
		var wg sync.WaitGroup
		var earlyAt time.Duration
		var early, late error
		wg.Go(func() { earlyAt, early = call(15 * time.Second) })
		time.Sleep(8 * time.Second)
		wg.Go(func() { _, late = call(time.Minute) })
		wg.Wait()
		require.ErrorIs(t, early, errRejected)
		assert.Equal(t, 10*time.Second, earlyAt)
		require.NoError(t, late)
		assert.EqualValues(t, 2, store.calls.Load())
	})
}

// slowAfterRejection rejects the first call after rejectedAfter and answers
// every later one after slow.
type slowAfterRejection struct {
	rejectedAfter, slow time.Duration
	calls               atomic.Int64
}

func (s *slowAfterRejection) Instant(ctx context.Context, _, _ string, _ time.Time) (model.Vector, error) {
	if s.calls.Add(1) == 1 {
		time.Sleep(s.rejectedAfter)
		return nil, errRejected
	}
	return vecN(1), sleep(ctx, s.slow)
}

// The retries of an optional read get a third of the time left at its first
// rejection, and the caller then gets that rejection.
func TestGuard_OptionalReadRetriesWithinItsShare(t *testing.T) {
	for name, tc := range map[string]struct {
		budget, rejectedAfter, slow time.Duration
		optional                    bool
		calls                       int64
		at                          time.Duration // when a failing call returns
	}{
		"accepted within the share":        {time.Minute, 10 * time.Second, 5 * time.Second, true, 2, 0},
		"accepted, slower than the share":  {15 * time.Second, 0, 20 * time.Second, true, 2, 5 * time.Second},
		"the share is too small to retry":  {15 * time.Second, 5 * time.Second, 0, true, 1, 5 * time.Second},
		"a required read has all the time": {15 * time.Second, 5 * time.Second, time.Second, false, 2, 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				store := &slowAfterRejection{rejectedAfter: tc.rejectedAfter, slow: tc.slow}
				ctx, cancel := context.WithTimeout(t.Context(), tc.budget)
				defer cancel()
				start := time.Now()
				if tc.optional {
					ctx = OptionalRead(ctx)
				}
				_, err := Guard(store).Instant(ctx, string(QPodInfo), "q", ts0)
				assert.Equal(t, tc.calls, store.calls.Load())
				if tc.at == 0 {
					require.NoError(t, err)
					return
				}
				require.ErrorIs(t, err, errRejected)
				require.NoError(t, ctx.Err(), "the caller has time left to go on without the answer")
				assert.Equal(t, tc.at, time.Since(start))
			})
		})
	}
}

// timeoutStore rejects the first query at once and needs a time for every later
// one. Like the real client and store, it fixes the evaluation timeout from the
// deadline the query is sent under.
type timeoutStore struct {
	needs time.Duration
	calls atomic.Int64
}

func (s *timeoutStore) Instant(ctx context.Context, _, _ string, _ time.Time) (model.Vector, error) {
	if s.calls.Add(1) == 1 {
		return nil, errRejected
	}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < s.needs {
		time.Sleep(time.Until(deadline))
		return nil, errors.New("server error: 503")
	}
	return vecN(1), sleep(ctx, s.needs)
}

// A caller that joins the retry of an optional read is not held to the time
// that read's retries may take.
func TestGuard_JoinerOfAnOptionalRetryHasItsOwnTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &timeoutStore{needs: 7 * time.Second}
		q := Guard(store)
		call := func() error {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			_, err := q.Instant(OptionalRead(ctx), string(QPodInfo), "q", ts0)
			return err
		}
		var wg sync.WaitGroup
		var first, second error
		wg.Go(func() { first = call() })
		time.Sleep(1500 * time.Millisecond) // the retry has been sent
		wg.Go(func() { second = call() })
		wg.Wait()
		require.ErrorIs(t, first, errRejected)
		require.NoError(t, second)
		assert.EqualValues(t, 2, store.calls.Load())
	})
}

// A caller whose own context ends during a retry reports that, not the
// rejection before it.
func TestGuard_CallerLeavesDuringARetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, mark := range []func(context.Context) context.Context{
			OptionalRead,
			func(ctx context.Context) context.Context { return ctx },
		} {
			store := &slowAfterRejection{slow: time.Hour}
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(2*time.Second, cancel)
			_, err := Guard(store).Instant(mark(ctx), string(QPodInfo), "q", ts0)
			require.ErrorIs(t, err, context.Canceled)
			assert.EqualValues(t, 2, store.calls.Load())
		}
	})
}

// Two callers that share a rejection share the next attempt, also when it is
// the second retry of one and the first of the other.
func TestGuard_LaterCallerSharesTheNextRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &scriptedStore{delay: 5 * time.Second, errs: rejections(2)}
		q := Guard(store)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i := range errs {
			wg.Go(func() { _, errs[i] = q.Instant(t.Context(), string(QPodInfo), "q", ts0) })
			time.Sleep(7 * time.Second) // the first caller's retry is running
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		assert.EqualValues(t, 3, store.calls.Load())
	})
}

func TestGuard_AroundAGuardDoesNotRetryAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &scriptedStore{errs: rejections(99)}
		_, err := Guard(Guard(store)).Instant(t.Context(), string(QPodInfo), "q", ts0)
		require.ErrorIs(t, err, errRejected)
		assert.EqualValues(t, 1+DefaultMaxRetries, store.calls.Load())
	})
}

func TestGuard_RetryIsLogged(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	synctest.Test(t, func(t *testing.T) {
		g := Guard(&scriptedStore{errs: rejections(1)}).(*guard)
		_, err := g.instant(t.Context(), "zone-a", string(QPodInfo), "kube_pod_info{secret}", ts0)
		require.NoError(t, err)
	})
	assert.Equal(t, 1, strings.Count(buf.String(), "level=WARN"))
	assert.Contains(t, buf.String(), "query_name=kube_pod_info backend=zone-a retry=1")
	assert.NotContains(t, buf.String(), "secret")
}

func TestGuard_CoalescedCallersShareOneRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newRecordingMetrics()
		store := &scriptedStore{delay: 10 * time.Second, errs: rejections(1)}
		q := Guard(store, WithGuardMetrics(m))
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				v, err := q.Instant(t.Context(), string(QPodInfo), "q", ts0)
				if assert.NoError(t, err) { //nolint:testifylint // require must not run outside the test goroutine
					assert.Len(t, v, 1)
				}
			})
		}
		wg.Wait()
		assert.EqualValues(t, 2, store.calls.Load())
		assert.Equal(t, 1, m.retries[""])
	})
}

func TestGuard_CallerLeavesDuringRetryWait(t *testing.T) {
	for _, cached := range []bool{true, false} {
		t.Run(fmt.Sprintf("cache=%t", cached), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				m := newRecordingMetrics()
				store := &scriptedStore{errs: rejections(9)}
				opts := []RouterOption{WithGuardMetrics(m)}
				if !cached {
					opts = append(opts, WithQueryCache(0, 0))
				}
				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(100*time.Millisecond, cancel)
				start := time.Now()
				_, err := Guard(store, opts...).Instant(ctx, string(QPodInfo), "q", ts0)
				require.ErrorIs(t, err, context.Canceled)
				assert.Equal(t, 100*time.Millisecond, time.Since(start))
				synctest.Wait()
				assert.EqualValues(t, 1, store.calls.Load())
				assert.Zero(t, m.retries[""], "a retry that was never sent is not counted")
				assert.Zero(t, m.inflight[""])
			})
		})
	}
}

func TestGuard_ProbeIsNotRetried(t *testing.T) {
	store := &scriptedStore{errs: rejections(1)}
	_, err := Guard(store).Instant(t.Context(), string(QUpProbe), "count(up)", ts0)
	require.ErrorIs(t, err, errRejected)
	assert.EqualValues(t, 1, store.calls.Load())
}

func TestRouter_RetriesPerBackend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := newRecordingMetrics()
		stores := map[string]*scriptedStore{
			"zone-a": {errs: rejections(1)},
			"zone-b": {},
		}
		table, err := NewTable([]Backend{
			be("zone-a", "http://vm-a:8428", Families),
			be("zone-b", "http://vm-b:8428", Families),
		})
		require.NoError(t, err)
		r, err := NewRouter(table, m, func(b Backend) (Querier, error) { return stores[b.Name()], nil })
		require.NoError(t, err)

		_, err = r.Instant(t.Context(), string(QPodInfo), "q", ts0)
		require.NoError(t, err)
		assert.EqualValues(t, 2, stores["zone-a"].calls.Load())
		assert.EqualValues(t, 1, stores["zone-b"].calls.Load())
		assert.Equal(t, map[string]int{"zone-a": 1}, m.retries)
	})
}

package controller

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestTTLQueryCacheFreshAndSingleflightCoalesce(t *testing.T) {
	cache := newTTLQueryCache[string](8)
	var calls atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})

	var wg sync.WaitGroup
	results := make([]string, 6)
	errs := make([]error, 6)
	for i := range results {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx], errs[idx] = cache.GetOrLoad(context.Background(), "k1", time.Minute, time.Minute, nil, func(context.Context) (string, error) {
				if calls.Add(1) == 1 {
					close(started)
				}
				<-release
				return "payload-v1", nil
			})
		}(i)
	}
	<-started
	close(release)
	wg.Wait()

	require.Equal(t, int32(1), calls.Load(), "concurrent cold misses must coalesce via singleflight")
	for i := range results {
		require.NoError(t, errs[i])
		require.Equal(t, "payload-v1", results[i])
	}

	// Subsequent hit within freshTTL does not invoke loader.
	val, err := cache.GetOrLoad(context.Background(), "k1", time.Minute, time.Minute, nil, func(context.Context) (string, error) {
		calls.Add(1)
		return "payload-v2", nil
	})
	require.NoError(t, err)
	require.Equal(t, "payload-v1", val)
	require.Equal(t, int32(1), calls.Load())
}

func TestTTLQueryCacheStaleWhileRevalidateAndGateShedding(t *testing.T) {
	now := time.Now()
	var nowMu sync.Mutex
	cache := newTTLQueryCache[string](8)
	cache.nowFn = func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	gate := newHeavyQuerySemaphore(1, 0, 50*time.Millisecond)
	val, err := cache.GetOrLoad(context.Background(), "swr", 10*time.Second, 30*time.Second, gate, func(context.Context) (string, error) {
		return "v1", nil
	})
	require.NoError(t, err)
	require.Equal(t, "v1", val)

	// Move into stale window while gate is occupied: SWR serves stale immediately and skips refresh.
	advance(15 * time.Second)
	releaseBusy, ok := gate.TryAcquire()
	require.True(t, ok)
	var skippedCalls atomic.Int32
	val, err = cache.GetOrLoad(context.Background(), "swr", 10*time.Second, 30*time.Second, gate, func(context.Context) (string, error) {
		skippedCalls.Add(1)
		return "should-not-run", nil
	})
	require.NoError(t, err)
	require.Equal(t, "v1", val)
	require.Equal(t, int32(0), skippedCalls.Load())
	releaseBusy()

	// With gate free, SWR still returns stale immediately and refreshes asynchronously.
	refreshedDone := make(chan struct{})
	val, err = cache.GetOrLoad(context.Background(), "swr", 10*time.Second, 30*time.Second, gate, func(context.Context) (string, error) {
		defer close(refreshedDone)
		return "v2", nil
	})
	require.NoError(t, err)
	require.Equal(t, "v1", val)
	select {
	case <-refreshedDone:
	case <-time.After(2 * time.Second):
		t.Fatal("background SWR refresh did not complete")
	}

	// Wait briefly for store after loader returns.
	require.Eventually(t, func() bool {
		got, gErr := cache.GetOrLoad(context.Background(), "swr", 10*time.Second, 30*time.Second, gate, func(context.Context) (string, error) {
			return "v3", nil
		})
		return gErr == nil && got == "v2"
	}, time.Second, 10*time.Millisecond)
}

func TestTTLQueryCacheBoundedEviction(t *testing.T) {
	cache := newTTLQueryCache[int](3)
	for i := 1; i <= 5; i++ {
		v, err := cache.GetOrLoad(context.Background(), string(rune('a'+i)), time.Minute, time.Minute, nil, func(context.Context) (int, error) {
			return i, nil
		})
		require.NoError(t, err)
		require.Equal(t, i, v)
	}
	cache.mu.RLock()
	size := len(cache.entries)
	cache.mu.RUnlock()
	require.LessOrEqual(t, size, 3)
}

func TestHeavyQuerySemaphoreCapsConcurrencyAndReturns429(t *testing.T) {
	gate := newHeavyQuerySemaphore(1, 1, 80*time.Millisecond)

	release1, err := gate.Acquire(context.Background())
	require.NoError(t, err)
	defer release1()

	// Occupy the single queue slot.
	queuedErr := make(chan error, 1)
	go func() {
		_, err := gate.Acquire(context.Background())
		queuedErr <- err
	}()
	require.Eventually(t, func() bool { return gate.waiting.Load() == 1 }, time.Second, 5*time.Millisecond)

	// Next caller hits queue cap and fails fast with *busyError.
	start := time.Now()
	_, fastErr := gate.Acquire(context.Background())
	require.Error(t, fastErr)
	var bErr *busyError
	require.True(t, errors.As(fastErr, &bErr))
	require.Less(t, time.Since(start), 40*time.Millisecond)

	// Queued caller times out cleanly with *busyError.
	err = <-queuedErr
	require.True(t, errors.As(err, &bErr))

	// Verify commonHandler turns *busyError into HTTP 429 + Retry-After header.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/busy", commonHandler(func(_ *gin.Context) (any, error) {
		return nil, &busyError{msg: "服务器当前查询繁忙，请稍后再试", retryAfterSec: 2}
	}))
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/busy", nil)
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusTooManyRequests, w.Code)
	require.Equal(t, "2", w.Header().Get("Retry-After"))
	require.Contains(t, w.Body.String(), "服务器当前查询繁忙")
}

package controller

import (
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"log"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"golang.org/x/sync/singleflight"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/pkg/tsdb"
	"github.com/nezhahq/nezha/service/singleton"
)

const (
	defaultHeavyQueryConcurrency = 3
	defaultHeavyQueryMaxQueued   = 12
	defaultHeavyQueryMaxWait     = 5 * time.Second
	defaultHeavyQueryLoadTimeout = 15 * time.Second
	defaultHeavyQueryRetryAfter  = 2
)

type busyError struct {
	msg           string
	retryAfterSec int
}

func (e *busyError) Error() string {
	return e.msg
}

// heavyQuerySemaphore caps simultaneous TSDB / heavy SQLite aggregate queries
// across the whole process so multi-IP floods or rapid tab bursts cannot starve
// a 1-vCPU host and drop agent heartbeats.
type heavyQuerySemaphore struct {
	sem           chan struct{}
	maxQueued     int64
	maxWait       time.Duration
	retryAfterSec int
	waiting       atomic.Int64
}

func newHeavyQuerySemaphore(concurrency, maxQueued int, maxWait time.Duration) *heavyQuerySemaphore {
	if concurrency < 1 {
		concurrency = 1
	}
	if maxQueued < 0 {
		maxQueued = 0
	}
	if maxWait <= 0 {
		maxWait = defaultHeavyQueryMaxWait
	}
	return &heavyQuerySemaphore{
		sem:           make(chan struct{}, concurrency),
		maxQueued:     int64(maxQueued),
		maxWait:       maxWait,
		retryAfterSec: defaultHeavyQueryRetryAfter,
	}
}

func (s *heavyQuerySemaphore) TryAcquire() (func(), bool) {
	if s == nil {
		return func() {}, true
	}
	select {
	case s.sem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-s.sem })
		}, true
	default:
		return nil, false
	}
}

func (s *heavyQuerySemaphore) Acquire(ctx context.Context) (func(), error) {
	if s == nil {
		return func() {}, nil
	}
	if release, ok := s.TryAcquire(); ok {
		return release, nil
	}
	if s.waiting.Add(1) > s.maxQueued {
		s.waiting.Add(-1)
		return nil, &busyError{
			msg:           "服务器当前查询繁忙，请稍后再试",
			retryAfterSec: s.retryAfterSec,
		}
	}
	defer s.waiting.Add(-1)

	timer := time.NewTimer(s.maxWait)
	defer timer.Stop()

	select {
	case s.sem <- struct{}{}:
		var once sync.Once
		return func() {
			once.Do(func() { <-s.sem })
		}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, &busyError{
			msg:           "服务器当前查询繁忙，请稍后再试",
			retryAfterSec: s.retryAfterSec,
		}
	}
}

type ttlCacheEntry[T any] struct {
	value      T
	freshUntil time.Time
	staleUntil time.Time
}

// ttlQueryCache provides bounded in-memory TTL + Stale-While-Revalidate caching
// with singleflight cold-miss coalescing and optional global concurrency gating.
type ttlQueryCache[T any] struct {
	mu         sync.RWMutex
	entries    map[string]ttlCacheEntry[T]
	maxEntries int
	sf         singleflight.Group
	refreshing sync.Map
	nowFn      func() time.Time
}

func newTTLQueryCache[T any](maxEntries int) *ttlQueryCache[T] {
	if maxEntries < 1 {
		maxEntries = 16
	}
	return &ttlQueryCache[T]{
		entries:    make(map[string]ttlCacheEntry[T], min(maxEntries, 64)),
		maxEntries: maxEntries,
		nowFn:      time.Now,
	}
}

func (c *ttlQueryCache[T]) now() time.Time {
	if c.nowFn != nil {
		return c.nowFn()
	}
	return time.Now()
}

func (c *ttlQueryCache[T]) Reset() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

func (c *ttlQueryCache[T]) store(key string, val T, freshTTL, staleTTL time.Duration) {
	now := c.now()
	entry := ttlCacheEntry[T]{
		value:      val,
		freshUntil: now.Add(freshTTL),
		staleUntil: now.Add(freshTTL + staleTTL),
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if _, exists := c.entries[key]; !exists && len(c.entries) >= c.maxEntries {
		for k, e := range c.entries {
			if !now.Before(e.staleUntil) {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= c.maxEntries {
			var oldestKey string
			var oldestFresh time.Time
			first := true
			for k, e := range c.entries {
				if first || e.freshUntil.Before(oldestFresh) {
					oldestKey = k
					oldestFresh = e.freshUntil
					first = false
				}
			}
			if !first {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[key] = entry
}

// GetOrLoad returns a fresh cached value immediately, serves a stale entry while
// triggering at most one non-blocking background refresh when the heavy query
// gate has spare capacity, or coalesces cold misses behind singleflight + gate.
// Callers MUST NOT capture request-scoped *gin.Context inside loader.
func (c *ttlQueryCache[T]) GetOrLoad(
	ctx context.Context,
	key string,
	freshTTL, staleTTL time.Duration,
	gate *heavyQuerySemaphore,
	loader func(context.Context) (T, error),
) (T, error) {
	now := c.now()

	c.mu.RLock()
	entry, ok := c.entries[key]
	c.mu.RUnlock()

	if ok && now.Before(entry.freshUntil) {
		return entry.value, nil
	}

	if ok && staleTTL > 0 && now.Before(entry.staleUntil) {
		if _, already := c.refreshing.LoadOrStore(key, struct{}{}); !already {
			if release, acquired := gate.TryAcquire(); acquired {
				go func() {
					defer c.refreshing.Delete(key)
					defer release()
					bgCtx, cancel := context.WithTimeout(context.Background(), defaultHeavyQueryLoadTimeout)
					defer cancel()
					// No request goroutine recovers for this one: a panic here
					// would take the whole dashboard down.
					defer func() {
						if r := recover(); r != nil {
							log.Printf("NEZHA>> background query refresh panicked: %v", r)
						}
					}()
					if refreshed, err := loader(bgCtx); err == nil {
						c.store(key, refreshed, freshTTL, staleTTL)
					}
				}()
			} else {
				c.refreshing.Delete(key)
			}
		}
		return entry.value, nil
	}

	v, err, _ := c.sf.Do(key, func() (any, error) {
		nowInner := c.now()
		c.mu.RLock()
		if cached, found := c.entries[key]; found && nowInner.Before(cached.freshUntil) {
			c.mu.RUnlock()
			return cached.value, nil
		}
		c.mu.RUnlock()

		// The result is shared: the first caller leaving must not fail the others.
		// Acquire bounds the wait on its own.
		release, acqErr := gate.Acquire(context.WithoutCancel(ctx))
		if acqErr != nil {
			var zero T
			return zero, acqErr
		}
		defer release()

		loadCtx, cancel := context.WithTimeout(context.Background(), defaultHeavyQueryLoadTimeout)
		defer cancel()
		loaded, loadErr := loader(loadCtx)
		if loadErr != nil {
			var zero T
			return zero, loadErr
		}
		c.store(key, loaded, freshTTL, staleTTL)
		return loaded, nil
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return v.(T), nil
}

// requestContext tolerates handler tests that build a gin.Context without a request.
func requestContext(c *gin.Context) context.Context {
	if c == nil || c.Request == nil {
		return context.Background()
	}
	return c.Request.Context()
}

// visibilityKey fingerprints what the viewer may see right now. Without it, a
// server or service that was just hidden would stay readable to guests until the
// cached entry goes stale, up to 15 minutes later.
func visibilityKey(idSets ...[]uint64) string {
	h := fnv.New128a()
	var buf [8]byte
	for _, ids := range idSets {
		ids = slices.Clone(ids)
		slices.Sort(ids)
		binary.BigEndian.PutUint64(buf[:], uint64(len(ids)))
		h.Write(buf[:])
		for _, id := range ids {
			binary.BigEndian.PutUint64(buf[:], id)
			h.Write(buf[:])
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func mapIDs[V any](m map[uint64]V) []uint64 {
	ids := make([]uint64, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	return ids
}

func tsdbPeriodCacheTTLs(period tsdb.QueryPeriod) (freshTTL, staleTTL time.Duration) {
	switch period {
	case tsdb.Period30Days:
		return 300 * time.Second, 600 * time.Second
	case tsdb.Period7Days:
		return 120 * time.Second, 300 * time.Second
	default:
		return 30 * time.Second, 90 * time.Second
	}
}

// dbStorageIdentity namespaces caches by active singleton pointers so unit tests
// swapping DB / TSDBShared / ServerShared never observe cross-test stale entries.
func dbStorageIdentity() string {
	return fmt.Sprintf("%p:%p:%p", singleton.DB, singleton.TSDBShared, singleton.ServerShared)
}

var (
	heavyQueryGate = newHeavyQuerySemaphore(
		defaultHeavyQueryConcurrency,
		defaultHeavyQueryMaxQueued,
		defaultHeavyQueryMaxWait,
	)
	metricsQueryCache         = newTTLQueryCache[*model.ServerMetricsResponse](256)
	serverServiceQueryCache   = newTTLQueryCache[[]*model.ServiceInfos](128)
	serviceHistoryQueryCache  = newTTLQueryCache[*model.ServiceHistoryResponse](128)
	showServiceQueryCache     = newTTLQueryCache[*model.ServiceResponse](32)
	onlineSummaryQueryCache   = newTTLQueryCache[*model.OnlineSummaryResponse](32)
	onlineHistoryQueryCache   = newTTLQueryCache[*model.OnlineHistoryResponse](128)
	latencyOverviewQueryCache = newTTLQueryCache[*model.LatencyOverviewResponse](64)
	inspectionsSummaryCache   = newTTLQueryCache[map[uint64]*model.InspectionSummary](32)
)

func resetQueryCachesForTest() {
	metricsQueryCache.Reset()
	serverServiceQueryCache.Reset()
	serviceHistoryQueryCache.Reset()
	showServiceQueryCache.Reset()
	onlineSummaryQueryCache.Reset()
	onlineHistoryQueryCache.Reset()
	latencyOverviewQueryCache.Reset()
	inspectionsSummaryCache.Reset()
}

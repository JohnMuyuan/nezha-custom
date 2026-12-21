package controller

import (
	"math"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/nezhahq/nezha/model"
)

const (
	rateLimitMaxBuckets    = 4096
	rateLimitStaleTTL      = 10 * time.Minute
	rateLimitSweepInterval = 2 * time.Minute
)

type tokenBucket struct {
	tokens   float64
	lastRef  time.Time
	lastSeen time.Time
}

// ipRateLimiter is a zero-dependency, memory-bounded per-IP token-bucket
// middleware that protects expensive endpoints and WebSocket upgrades from
// runaway polling scripts or request floods without tripping permanent WAF bans.
type ipRateLimiter struct {
	name       string
	ratePerSec float64
	burst      float64
	maxBuckets int
	staleTTL   time.Duration
	nowFn      func() time.Time

	mu        sync.Mutex
	buckets   map[string]*tokenBucket
	lastSweep time.Time
}

func newIPRateLimiter(name string, ratePerSec float64, burst int) *ipRateLimiter {
	if ratePerSec <= 0 {
		ratePerSec = 1
	}
	if burst < 1 {
		burst = 1
	}
	now := time.Now()
	return &ipRateLimiter{
		name:       name,
		ratePerSec: ratePerSec,
		burst:      float64(burst),
		maxBuckets: rateLimitMaxBuckets,
		staleTTL:   rateLimitStaleTTL,
		nowFn:      time.Now,
		buckets:    make(map[string]*tokenBucket, 64),
		lastSweep:  now,
	}
}

func rateLimitClientIP(c *gin.Context) string {
	ip := strings.TrimSpace(c.GetString(model.CtxKeyRealIPStr))
	if ip == "" {
		ip = strings.TrimSpace(c.ClientIP())
	}
	if addr, err := netip.ParseAddr(ip); err == nil {
		addr = addr.Unmap()
		if addr.Is6() && !addr.IsLoopback() {
			return netip.PrefixFrom(addr, 64).Masked().String()
		}
		return addr.String()
	}
	return ip
}

func (l *ipRateLimiter) allow(key string) (allowed bool, retryAfterSec int) {
	if key == "" {
		key = "unknown"
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.nowFn()
	if now.Sub(l.lastSweep) >= rateLimitSweepInterval || len(l.buckets) >= l.maxBuckets {
		for k, b := range l.buckets {
			if now.Sub(b.lastSeen) >= l.staleTTL {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}

	b, exists := l.buckets[key]
	if !exists {
		if len(l.buckets) >= l.maxBuckets {
			var oldestKey string
			var oldestTime time.Time
			for k, candidate := range l.buckets {
				if oldestKey == "" || candidate.lastSeen.Before(oldestTime) {
					oldestKey = k
					oldestTime = candidate.lastSeen
				}
			}
			if oldestKey != "" {
				delete(l.buckets, oldestKey)
			}
		}
		b = &tokenBucket{
			tokens:   l.burst,
			lastRef:  now,
			lastSeen: now,
		}
		l.buckets[key] = b
	} else {
		elapsed := now.Sub(b.lastRef).Seconds()
		if elapsed > 0 {
			b.tokens = math.Min(l.burst, b.tokens+elapsed*l.ratePerSec)
			b.lastRef = now
		}
		b.lastSeen = now
	}

	if b.tokens >= 1.0 {
		b.tokens -= 1.0
		return true, 0
	}

	deficit := 1.0 - b.tokens
	waitSec := int(math.Ceil(deficit / l.ratePerSec))
	if waitSec < 1 {
		waitSec = 1
	}
	return false, waitSec
}

func (l *ipRateLimiter) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		allowed, retryAfter := l.allow(rateLimitClientIP(c))
		if !allowed {
			c.Header("Retry-After", strconv.Itoa(retryAfter))
			c.AbortWithStatusJSON(http.StatusTooManyRequests, model.CommonResponse[any]{
				Success: false,
				Error:   "请求过于频繁，请稍后再试",
			})
			return
		}
		c.Next()
	}
}

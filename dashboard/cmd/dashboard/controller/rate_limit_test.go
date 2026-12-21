package controller

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

func TestIPRateLimiterBurstRefillAndIsolation(t *testing.T) {
	gin.SetMode(gin.TestMode)

	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	rl := newIPRateLimiter("test-api", 0.5, 3)
	rl.nowFn = func() time.Time { return now }

	r := gin.New()
	r.Use(func(c *gin.Context) {
		if ip := c.GetHeader("X-Test-Real-IP"); ip != "" {
			c.Set(model.CtxKeyRealIPStr, ip)
		}
		c.Next()
	})
	r.GET("/ping", rl.Middleware(), func(c *gin.Context) {
		c.JSON(http.StatusOK, model.CommonResponse[string]{Success: true, Data: "pong"})
	})

	doReq := func(ip string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/ping", nil)
		req.Header.Set("X-Test-Real-IP", ip)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	// Burst of 3 succeeds for IP A.
	for i := 0; i < 3; i++ {
		w := doReq("36.249.57.1")
		assert.Equal(t, http.StatusOK, w.Code)
	}

	// 4th immediate request for IP A is rate-limited with HTTP 429 and Retry-After.
	w4 := doReq("36.249.57.1")
	assert.Equal(t, http.StatusTooManyRequests, w4.Code)
	assert.Equal(t, "2", w4.Header().Get("Retry-After"))
	var body model.CommonResponse[any]
	require.NoError(t, json.Unmarshal(w4.Body.Bytes(), &body))
	assert.False(t, body.Success)
	assert.NotEmpty(t, body.Error)

	// IPv4-mapped IPv6 address resolves to the exact same IPv4 bucket.
	wMapped := doReq("::ffff:36.249.57.1")
	assert.Equal(t, http.StatusTooManyRequests, wMapped.Code)

	// Distinct IP B is completely unaffected.
	assert.Equal(t, http.StatusOK, doReq("23.147.56.205").Code)

	// IPv6 clients inside the same /64 prefix share a bucket.
	for i := 0; i < 3; i++ {
		assert.Equal(t, http.StatusOK, doReq("2401:b60:5:3234::1").Code)
	}
	assert.Equal(t, http.StatusTooManyRequests, doReq("2401:b60:5:3234:dead:beef::99").Code)

	// After 2 seconds at 0.5 req/s, 1 token has refilled for IP A.
	now = now.Add(2 * time.Second)
	assert.Equal(t, http.StatusOK, doReq("36.249.57.1").Code)
	assert.Equal(t, http.StatusTooManyRequests, doReq("36.249.57.1").Code)
}

func TestIPRateLimiterBoundedBuckets(t *testing.T) {
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	rl := newIPRateLimiter("bounded", 1.0, 2)
	rl.maxBuckets = 3
	rl.nowFn = func() time.Time { return now }

	for i, ip := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3", "4.4.4.4"} {
		now = now.Add(time.Duration(i+1) * time.Second)
		ok, _ := rl.allow(ip)
		assert.True(t, ok)
	}

	assert.LessOrEqual(t, len(rl.buckets), 3)
	_, hasOldest := rl.buckets["1.1.1.1"]
	assert.False(t, hasOldest, "oldest bucket should be evicted when maxBuckets is reached")
}

func TestOnlineUserAddWithLimitEvictionAndGlobalCap(t *testing.T) {
	singleton.OnlineUserMapLock.Lock()
	origMap := singleton.OnlineUserMap
	singleton.OnlineUserMap = make(map[string]*model.OnlineUser)
	singleton.OnlineUserMapLock.Unlock()
	t.Cleanup(func() {
		singleton.OnlineUserMapLock.Lock()
		singleton.OnlineUserMap = origMap
		singleton.OnlineUserMapLock.Unlock()
	})

	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)

	evicted, rejected := singleton.AddOnlineUserWithLimit("c1", &model.OnlineUser{IP: "36.249.57.1", ConnectedAt: base}, 2, 3)
	assert.Equal(t, 0, evicted)
	assert.False(t, rejected)

	evicted, rejected = singleton.AddOnlineUserWithLimit("c2", &model.OnlineUser{IP: "36.249.57.1", ConnectedAt: base.Add(time.Second)}, 2, 3)
	assert.Equal(t, 0, evicted)
	assert.False(t, rejected)

	// 3rd connection from the same IP evicts oldest ("c1") while keeping total at 2.
	evicted, rejected = singleton.AddOnlineUserWithLimit("c3", &model.OnlineUser{IP: "36.249.57.1", ConnectedAt: base.Add(2 * time.Second)}, 2, 3)
	assert.Equal(t, 1, evicted)
	assert.False(t, rejected)
	assert.Equal(t, 2, singleton.GetOnlineUserCount())
	assert.Equal(t, 2, singleton.CountOnlineUsersByIP("36.249.57.1"))

	singleton.OnlineUserMapLock.Lock()
	_, hasC1 := singleton.OnlineUserMap["c1"]
	_, hasC2 := singleton.OnlineUserMap["c2"]
	_, hasC3 := singleton.OnlineUserMap["c3"]
	singleton.OnlineUserMapLock.Unlock()
	assert.False(t, hasC1)
	assert.True(t, hasC2)
	assert.True(t, hasC3)

	// Fill global cap (3) with a second IP.
	evicted, rejected = singleton.AddOnlineUserWithLimit("c4", &model.OnlineUser{IP: "23.147.56.205", ConnectedAt: base.Add(3 * time.Second)}, 2, 3)
	assert.Equal(t, 0, evicted)
	assert.False(t, rejected)
	assert.Equal(t, 3, singleton.GetOnlineUserCount())

	// New IP exceeding global cap is rejected cleanly without evicting anyone.
	evicted, rejected = singleton.AddOnlineUserWithLimit("c5", &model.OnlineUser{IP: "8.8.8.8", ConnectedAt: base.Add(4 * time.Second)}, 2, 3)
	assert.Equal(t, 0, evicted)
	assert.True(t, rejected)
	assert.Equal(t, 3, singleton.GetOnlineUserCount())

	// Existing IP already at per-IP cap can still replace its oldest connection even at global cap.
	evicted, rejected = singleton.AddOnlineUserWithLimit("c6", &model.OnlineUser{IP: "36.249.57.1", ConnectedAt: base.Add(5 * time.Second)}, 2, 3)
	assert.Equal(t, 1, evicted)
	assert.False(t, rejected)
	assert.Equal(t, 3, singleton.GetOnlineUserCount())
}

func TestOnlineUserEvictionClosesRealWebSocket(t *testing.T) {
	singleton.OnlineUserMapLock.Lock()
	origMap := singleton.OnlineUserMap
	singleton.OnlineUserMap = make(map[string]*model.OnlineUser)
	singleton.OnlineUserMapLock.Unlock()
	t.Cleanup(func() {
		singleton.OnlineUserMapLock.Lock()
		for _, u := range singleton.OnlineUserMap {
			if u != nil && u.Conn != nil {
				_ = u.Conn.Close()
			}
		}
		singleton.OnlineUserMap = origMap
		singleton.OnlineUserMapLock.Unlock()
	})

	wsUpgrader := websocket.Upgrader{CheckOrigin: func(r *http.Request) bool { return true }}
	registered := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		conn, err := wsUpgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		singleton.AddOnlineUserWithLimit(id, &model.OnlineUser{
			IP:          "36.249.57.1",
			ConnectedAt: time.Now(),
			Conn:        conn,
		}, 1, 10)
		registered <- id
	}))
	defer srv.Close()

	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http")

	c1, _, err := websocket.DefaultDialer.Dial(wsURL+"?id=first", nil)
	require.NoError(t, err)
	defer c1.Close()
	require.Equal(t, "first", <-registered)

	// Opening a 2nd connection with maxPerIP=1 evicts and closes c1.
	c2, _, err := websocket.DefaultDialer.Dial(wsURL+"?id=second", nil)
	require.NoError(t, err)
	defer c2.Close()
	require.Equal(t, "second", <-registered)

	_ = c1.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _, readErr := c1.ReadMessage()
	assert.Error(t, readErr, "evicted oldest WebSocket should be closed immediately")
	assert.Equal(t, 1, singleton.GetOnlineUserCount())
}

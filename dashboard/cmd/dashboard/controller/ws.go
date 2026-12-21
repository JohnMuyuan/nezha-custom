package controller

import (
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/goccy/go-json"
	"github.com/gorilla/websocket"
	"github.com/hashicorp/go-uuid"
	"golang.org/x/sync/singleflight"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/pkg/utils"
	"github.com/nezhahq/nezha/service/singleton"
)

const (
	wsMaxConnsPerIP     = 8
	wsMaxGlobalConns    = 120
	wsWriteTimeout      = 8 * time.Second
	wsPongWait          = 60 * time.Second
	wsPushInterval      = 2 * time.Second
	wsPingEveryTicks    = 4
	wsStatCacheTTL      = 1 * time.Second
	wsStatCacheMaxItems = 64
)

var upgrader *websocket.Upgrader

func InitUpgrader() {
	// Use checkSameOrigin instead of gorilla's built-in exact host:port check,
	// so WebSocket accepts exactly the origins the password login accepts;
	// otherwise a Host carrying the default port could log in while every
	// live-data, terminal and file-manager connection got 403.
	checkOrigin := checkSameOrigin

	// Allow CORS from loopback addresses in debug mode
	if singleton.Conf.Debug {
		checkOrigin = func(r *http.Request) bool {
			if checkSameOrigin(r) {
				return true
			}
			hostAddr := r.Host
			host, _, err := net.SplitHostPort(hostAddr)
			if err != nil {
				return false
			}
			if ip := net.ParseIP(host); ip != nil {
				if ip.IsLoopback() {
					return true
				}
			} else {
				// Handle domains like "localhost"
				ip, err := net.LookupHost(host)
				if err != nil || len(ip) == 0 {
					return false
				}
				if netIP := net.ParseIP(ip[0]); netIP != nil && netIP.IsLoopback() {
					return true
				}
			}
			return false
		}
	}

	upgrader = &websocket.Upgrader{
		ReadBufferSize:  32768,
		WriteBufferSize: 32768,
		CheckOrigin:     checkOrigin,
	}
}

func equalASCIIFold(s, t string) bool {
	for s != "" && t != "" {
		sr, size := utf8.DecodeRuneInString(s)
		s = s[size:]
		tr, size := utf8.DecodeRuneInString(t)
		t = t[size:]
		if sr == tr {
			continue
		}
		if 'A' <= sr && sr <= 'Z' {
			sr = sr + 'a' - 'A'
		}
		if 'A' <= tr && tr <= 'Z' {
			tr = tr + 'a' - 'A'
		}
		if sr != tr {
			return false
		}
	}
	return s == t
}

// hostWithoutDefaultPort drops the port from host when it is the default port
// of scheme, so "example.com:443" and "example.com" compare equal for https.
// The scheme always comes from the Origin, so this never matches a different
// scheme or a non-default port.
func hostWithoutDefaultPort(scheme, host string) string {
	var defaultPort string
	switch strings.ToLower(scheme) {
	case "https":
		defaultPort = "443"
	case "http":
		defaultPort = "80"
	default:
		return host
	}
	h, port, err := net.SplitHostPort(host)
	if err != nil || port != defaultPort {
		return host
	}
	if strings.Contains(h, ":") {
		return "[" + h + "]"
	}
	return h
}

// checkSameOrigin guards both the password login and the WebSocket upgrade.
// It treats the default port of the Origin's scheme as absent on both sides,
// so Host "example.com:443" matches Origin "https://example.com".
func checkSameOrigin(r *http.Request) bool {
	origin := r.Header["Origin"]
	if len(origin) == 0 {
		return true
	}
	u, err := url.Parse(origin[0])
	if err != nil {
		return false
	}
	return equalASCIIFold(hostWithoutDefaultPort(u.Scheme, u.Host), hostWithoutDefaultPort(u.Scheme, r.Host))
}

// Websocket server stream
// @Summary Websocket server stream
// @tags common
// @Schemes
// @Description Websocket server stream
// @security BearerAuth
// @Produce json
// @Success 200 {object} model.StreamServerData
// @Router /ws/server [get]
func serverStream(c *gin.Context) (any, error) {
	connId, err := uuid.GenerateUUID()
	if err != nil {
		return nil, newWsError("%v", err)
	}

	userIp := rateLimitClientIP(c)
	if userIp == "" {
		userIp = c.RemoteIP()
	}

	// Reject before WebSocket upgrade when the global pool is full and this IP
	// would not free a slot via per-IP oldest eviction.
	if singleton.GetOnlineUserCount() >= wsMaxGlobalConns && singleton.CountOnlineUsersByIP(userIp) < wsMaxConnsPerIP {
		c.Header("Retry-After", "5")
		c.AbortWithStatusJSON(http.StatusTooManyRequests, model.CommonResponse[any]{
			Success: false,
			Error:   "当前实时连接数已达上限，请稍后再试",
		})
		return nil, errNoop
	}

	conn, err := upgrader.Upgrade(c.Writer, c.Request, nil)
	if err != nil {
		return nil, newWsError("%v", err)
	}
	defer conn.Close()

	deregisterPAT := registerPATConnection(c, func() { _ = conn.Close() })
	defer deregisterPAT()

	u, isMember := c.Get(model.CtxKeyAuthorizedUser)
	var (
		userId  uint64
		isAdmin bool
	)
	if isMember {
		user := u.(*model.User)
		userId = user.ID
		isAdmin = user.Role.IsAdmin()
	}
	patAccessor, patCacheKey := patStreamContext(c)

	_, rejected := singleton.AddOnlineUserWithLimit(connId, &model.OnlineUser{
		UserID:      userId,
		IP:          userIp,
		ConnectedAt: time.Now(),
		Conn:        conn,
	}, wsMaxConnsPerIP, wsMaxGlobalConns)
	if rejected {
		_ = conn.WriteControl(
			websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseTryAgainLater, "too many connections"),
			time.Now().Add(time.Second),
		)
		return nil, newWsError("")
	}
	defer singleton.RemoveOnlineUser(connId)

	// Drain client control/close/pong frames so half-open or leaked sockets are
	// reaped promptly instead of spinning the push loop forever.
	readDone := make(chan struct{})
	conn.SetReadLimit(1024)
	_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(wsPongWait))
	})
	go func() {
		defer close(readDone)
		for {
			if _, _, readErr := conn.ReadMessage(); readErr != nil {
				return
			}
			_ = conn.SetReadDeadline(time.Now().Add(wsPongWait))
		}
	}()

	ticker := time.NewTicker(wsPushInterval)
	defer ticker.Stop()

	count := 0
	for {
		stat, err := getServerStat(count == 0, userId, isAdmin, patAccessor, patCacheKey)
		if err != nil {
			// A malformed sample must not spin a core per connected viewer.
			if conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout)) != nil {
				break
			}
		} else {
			_ = conn.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
			if err := conn.WriteMessage(websocket.TextMessage, stat); err != nil {
				break
			}
			count += 1
			if count%wsPingEveryTicks == 0 {
				if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout)); err != nil {
					break
				}
			}
		}

		select {
		case <-readDone:
			return nil, newWsError("")
		case <-ticker.C:
		}
	}
	return nil, newWsError("")
}

var requestGroup singleflight.Group

type wsStatCacheEntry struct {
	payload   []byte
	expiresAt time.Time
}

var (
	wsStatCacheMu sync.RWMutex
	wsStatCache   = make(map[string]wsStatCacheEntry)
)

// getServerStat returns the websocket frame the viewer is allowed to see.
// The cache key must include the viewer's identity because the projection
// depends on per-server ownership: prior to GHSA-hvv7-hfrh-7gxj this function
// used a single isMember flag and leaked HideForGuest servers plus full Host
// (PlatformVersion, agent Version, GPU) to every authenticated user.
//
// patCacheKey distinguishes PATs with disjoint server_ids whitelists so two
// limited tokens for the same user do not share a singleflight projection.
func getServerStat(withPublicNote bool, viewerUserID uint64, viewerIsAdmin bool, pat model.APITokenAccessor, patCacheKey string) ([]byte, error) {
	cacheKey := fmt.Sprintf("serverStats::%t::%t::%d::%s", withPublicNote, viewerIsAdmin, viewerUserID, patCacheKey)

	// Reuse steady-state frames for 1s across staggered viewer tickers so many
	// concurrent viewers do not repeatedly marshal identical JSON on a 1-vCPU host.
	if !withPublicNote {
		now := time.Now()
		wsStatCacheMu.RLock()
		entry, ok := wsStatCache[cacheKey]
		wsStatCacheMu.RUnlock()
		if ok && now.Before(entry.expiresAt) {
			return entry.payload, nil
		}
	}

	v, err, _ := requestGroup.Do(cacheKey, func() (any, error) {
		servers := filterServersForViewer(
			singleton.ServerShared.GetSortedList(),
			viewerUserID, viewerIsAdmin, withPublicNote, pat,
		)
		payload, marshalErr := json.Marshal(model.StreamServerData{
			Now:     time.Now().Unix() * 1000,
			Online:  singleton.GetOnlineUserCount(),
			Servers: servers,
		})
		if marshalErr == nil && !withPublicNote {
			now := time.Now()
			wsStatCacheMu.Lock()
			if len(wsStatCache) >= wsStatCacheMaxItems {
				for k, e := range wsStatCache {
					if !now.Before(e.expiresAt) {
						delete(wsStatCache, k)
					}
				}
				if len(wsStatCache) >= wsStatCacheMaxItems {
					clear(wsStatCache)
				}
			}
			wsStatCache[cacheKey] = wsStatCacheEntry{
				payload:   payload,
				expiresAt: now.Add(wsStatCacheTTL),
			}
			wsStatCacheMu.Unlock()
		}
		return payload, marshalErr
	})

	return v.([]byte), err
}

// patStreamContext extracts the PAT accessor + a deterministic cache key
// fragment for the singleflight projection. Returns (nil, "jwt") for JWT
// requests so two callers from the same user collapse onto one frame.
func patStreamContext(c *gin.Context) (model.APITokenAccessor, string) {
	tok := APITokenFromContext(c)
	if tok == nil {
		return nil, "jwt"
	}
	ids := tok.ServerIDs()
	slices.Sort(ids)
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatUint(id, 10))
	}
	return tok, fmt.Sprintf("pat:%d:%s", tok.ID, strings.Join(parts, ","))
}

// filterServersForViewer projects the global server list down to what a single
// viewer is allowed to see. The rules are:
//   - HideForGuest servers are visible only to their owner and to admins.
//   - Non-owner / non-admin viewers (including authenticated members) get
//     Host.Filter() output, which drops PlatformVersion and agent Version.
//   - Admins are unconstrained.
//   - A non-nil pat whitelist narrows visibility further; servers outside its
//     allow-list are dropped even from admins/owners (a PAT scoped to a
//     subset must never widen via its caller's role).
//
// viewerUserID == 0 represents an unauthenticated guest.
func filterServersForViewer(servers []*model.Server, viewerUserID uint64, viewerIsAdmin bool, withPublicNote bool, pat model.APITokenAccessor) []model.StreamServer {
	now := time.Now()
	out := make([]model.StreamServer, 0, len(servers))
	for _, server := range servers {
		if pat != nil && !pat.CanAccessServer(server.ID) {
			continue
		}
		isOwnerOrAdmin := viewerIsAdmin || (viewerUserID != 0 && server.GetUserID() == viewerUserID)
		if server.HideForGuest && !isOwnerOrAdmin {
			continue
		}
		// Snapshot only what the viewer is allowed to see.
		runtime := server.RuntimeSnapshot()
		var countryCode string
		if server.GeoIP != nil {
			countryCode = server.GeoIP.CountryCode
		}
		publicHost := runtime.Host
		if publicHost != nil && !isOwnerOrAdmin {
			publicHost = publicHost.Filter()
		}
		out = append(out, model.StreamServer{
			ID:           server.ID,
			Name:         server.Name,
			PublicNote:   utils.IfOr(withPublicNote, server.PublicNote, ""),
			DisplayIndex: server.DisplayIndex,
			Host:         publicHost,
			State:        runtime.State,
			CountryCode:  countryCode,
			LastActive:   runtime.EffectiveLastActive(now),
		})
	}
	return out
}

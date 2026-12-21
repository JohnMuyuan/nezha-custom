package singleton

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nezhahq/nezha/model"
)

const (
	haDefaultSelfCheckInterval    = 15 * time.Second
	haDefaultSelfCheckDialTimeout = 4 * time.Second
	haDefaultBaselineTTL          = 2 * time.Minute
	haDefaultDropWindow           = 45 * time.Second
	haDefaultMinOfflineCount      = 4
	haDefaultMinOfflinePercent    = 35
	haDefaultRecoveryGraceSec     = 60
	haNotifyMinGap                = 2 * time.Minute
)

var (
	HAGuardShared *HAGuard

	haDefaultSelfCheckTargets = []string{
		"1.1.1.1:443",
		"8.8.8.8:443",
		"223.5.5.5:443",
	}
)

type haDropRecord struct {
	at      time.Time
	country string
}

// HAGuard runs primary outbound self-health checks and a correlated
// mass-disconnect storm circuit breaker to prevent master network outages from
// triggering alert storms or polluting 30d/90d server uptime histories.
type HAGuard struct {
	mu sync.RWMutex

	// Outbound self-health state
	outboundHealthy       bool
	outboundPassed        int
	outboundTotal         int
	outboundFailStreak    int
	outboundLastCheckAt   *time.Time
	outboundFailureReason string

	// Fleet correlation state
	onlineBaseline      map[uint64]time.Time
	recentDrops         map[uint64]haDropRecord
	lastOnlineCount     int
	lastTotalCount      int
	lastDropCount       int
	lastDropCountries   int

	// Breaker state machine: closed -> open -> grace -> closed
	breakerState    string
	breakerReason   string
	breakerSince    *time.Time
	graceUntil      *time.Time
	lastOpenNotifAt time.Time
	pendingOpenMsg  string

	// Injectable hooks for tests
	dialFn   func(network, addr string, timeout time.Duration) (net.Conn, error)
	notifyFn func(text string) bool
	nowFn    func() time.Time
}

func NewHAGuard() *HAGuard {
	return &HAGuard{
		outboundHealthy: true,
		onlineBaseline:  make(map[uint64]time.Time),
		recentDrops:     make(map[uint64]haDropRecord),
		breakerState:    model.HABreakerStateClosed,
		dialFn:          net.DialTimeout,
		notifyFn:        sendHATelegramText,
		nowFn:           time.Now,
	}
}

func IsStandbyMode() bool {
	return Conf != nil && Conf.Config != nil && Conf.HA.StandbyMode
}

func effectiveSelfCheckTargets() []string {
	if Conf != nil && len(Conf.HA.SelfCheckTargets) > 0 {
		out := make([]string, 0, len(Conf.HA.SelfCheckTargets))
		for _, t := range Conf.HA.SelfCheckTargets {
			if s := strings.TrimSpace(t); s != "" {
				out = append(out, s)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return append([]string(nil), haDefaultSelfCheckTargets...)
}

func effectiveStormThresholds() (minCount, minPct int, grace time.Duration) {
	minCount = haDefaultMinOfflineCount
	minPct = haDefaultMinOfflinePercent
	graceSec := haDefaultRecoveryGraceSec
	if Conf != nil {
		if Conf.HA.StormMinOfflineCount >= 2 {
			minCount = Conf.HA.StormMinOfflineCount
		}
		if Conf.HA.StormMinOfflinePercent >= 10 && Conf.HA.StormMinOfflinePercent <= 100 {
			minPct = Conf.HA.StormMinOfflinePercent
		}
		if Conf.HA.StormRecoveryGraceSec >= 10 && Conf.HA.StormRecoveryGraceSec <= 600 {
			graceSec = Conf.HA.StormRecoveryGraceSec
		}
	}
	return minCount, minPct, time.Duration(graceSec) * time.Second
}

// Start launches the periodic outbound self-check loop on primary nodes.
func (g *HAGuard) Start(ctx context.Context) {
	if g == nil || IsStandbyMode() {
		return
	}
	go func() {
		// Short warm-up so startup completes before probing.
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Second):
		}
		g.RunSelfCheckOnce()
		ticker := time.NewTicker(haDefaultSelfCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				g.RunSelfCheckOnce()
			}
		}
	}()
}

// RunSelfCheckOnce probes all configured outbound TCP targets concurrently.
func (g *HAGuard) RunSelfCheckOnce() {
	if g == nil || IsStandbyMode() {
		return
	}
	if Conf != nil && Conf.HA.DisableSelfCheck {
		g.mu.Lock()
		g.outboundHealthy = true
		g.outboundFailStreak = 0
		g.outboundFailureReason = ""
		g.mu.Unlock()
		return
	}
	targets := effectiveSelfCheckTargets()
	total := len(targets)
	if total == 0 {
		return
	}
	dial := g.dialFn
	if dial == nil {
		dial = net.DialTimeout
	}

	var wg sync.WaitGroup
	results := make([]bool, total)
	for i, target := range targets {
		wg.Add(1)
		go func(idx int, addr string) {
			defer wg.Done()
			conn, err := dial("tcp", addr, haDefaultSelfCheckDialTimeout)
			if err == nil {
				_ = conn.Close()
				results[idx] = true
			}
		}(i, target)
	}
	wg.Wait()

	passed := 0
	for _, ok := range results {
		if ok {
			passed++
		}
	}
	now := g.now()
	var pendingToFlush string
	var notifyOpenMsg string

	g.mu.Lock()
	g.outboundPassed = passed
	g.outboundTotal = total
	g.outboundLastCheckAt = &now

	switch {
	case passed == 0:
		g.outboundFailStreak++
		g.outboundHealthy = false
		g.outboundFailureReason = fmt.Sprintf("母鸡公网出口探测全部失败 (%d/%d)", passed, total)
		notifyOpenMsg = g.tripBreakerLocked(g.outboundFailureReason, now)
	case passed*2 < total:
		g.outboundFailStreak++
		if g.outboundFailStreak >= 2 {
			g.outboundHealthy = false
			g.outboundFailureReason = fmt.Sprintf("母鸡国际互联出口严重异常 (%d/%d 可达)", passed, total)
			notifyOpenMsg = g.tripBreakerLocked(g.outboundFailureReason, now)
		}
	default:
		g.outboundFailStreak = 0
		g.outboundHealthy = true
		g.outboundFailureReason = ""
		if g.pendingOpenMsg != "" {
			pendingToFlush = g.pendingOpenMsg
			g.pendingOpenMsg = ""
		}
	}
	g.mu.Unlock()

	if notifyOpenMsg != "" {
		g.dispatchNotification(notifyOpenMsg, true)
	} else if pendingToFlush != "" {
		g.dispatchNotification(pendingToFlush, false)
	}
}

// RecordServerDisconnect records a single agent stream disconnection immediately
// so correlated mass disconnects trip the breaker before RecordOffline runs.
func (g *HAGuard) RecordServerDisconnect(serverID uint64, countryCode string, now time.Time) {
	if g == nil || IsStandbyMode() || serverID == 0 {
		return
	}
	if now.IsZero() {
		now = g.now()
	}
	cc := strings.ToUpper(strings.TrimSpace(countryCode))
	if cc == "" {
		cc = "UNKNOWN"
	}

	var notifyOpenMsg string
	g.mu.Lock()
	g.pruneLocked(now)
	// Ensure a server that was actively connected counts toward the baseline even
	// if it disconnected before the very first alert tick.
	if _, seen := g.onlineBaseline[serverID]; !seen {
		g.onlineBaseline[serverID] = now
	}
	g.recentDrops[serverID] = haDropRecord{at: now, country: cc}
	notifyOpenMsg = g.evaluateStormLocked(now)
	g.mu.Unlock()

	if notifyOpenMsg != "" {
		g.dispatchNotification(notifyOpenMsg, true)
	}
}

// ObserveFleetTick updates the rolling online baseline and advances the
// circuit breaker state machine (called every 3s from alertsentinel).
func (g *HAGuard) ObserveFleetTick(servers map[uint64]*model.Server, now time.Time) {
	if g == nil || IsStandbyMode() {
		return
	}
	if now.IsZero() {
		now = g.now()
	}

	onlineCount := 0
	totalCount := len(servers)
	onlineNow := make(map[uint64]bool, len(servers))
	for _, srv := range servers {
		if srv == nil {
			continue
		}
		snap := srv.RuntimeSnapshot()
		if !snap.LastActive.IsZero() && now.Sub(snap.LastActive) <= model.OnlineActiveWindow {
			onlineCount++
			onlineNow[srv.ID] = true
		}
	}

	var notifyOpenMsg string
	var notifyRecoveredMsg string

	g.mu.Lock()
	g.pruneLocked(now)
	g.lastOnlineCount = onlineCount
	g.lastTotalCount = totalCount

	for _, srv := range servers {
		if srv == nil {
			continue
		}
		if onlineNow[srv.ID] {
			g.onlineBaseline[srv.ID] = now
			delete(g.recentDrops, srv.ID)
		} else if _, wasOnline := g.onlineBaseline[srv.ID]; wasOnline {
			if _, already := g.recentDrops[srv.ID]; !already {
				cc := ""
				if srv.GeoIP != nil {
					cc = strings.ToUpper(strings.TrimSpace(srv.GeoIP.CountryCode))
				}
				if cc == "" {
					cc = "UNKNOWN"
				}
				g.recentDrops[srv.ID] = haDropRecord{at: now, country: cc}
			}
		}
	}

	if !g.outboundHealthy {
		reason := g.outboundFailureReason
		if reason == "" {
			reason = "母鸡公网出口探测异常"
		}
		notifyOpenMsg = g.tripBreakerLocked(reason, now)
	} else {
		notifyOpenMsg = g.evaluateStormLocked(now)
	}

	// State progression: open -> grace -> closed
	_, _, graceDur := effectiveStormThresholds()
	switch g.breakerState {
	case model.HABreakerStateOpen:
		baseline := len(g.onlineBaseline)
		reconnectedEnough := baseline == 0 || onlineCount*100 >= baseline*60
		openLongEnough := g.breakerSince != nil && now.Sub(*g.breakerSince) >= graceDur
		if g.outboundHealthy && (reconnectedEnough || openLongEnough) {
			until := now.Add(graceDur)
			g.breakerState = model.HABreakerStateGrace
			g.graceUntil = &until
			log.Printf("NEZHA>> HA storm breaker entering recovery grace until %s (online=%d/%d)", until.Format(time.RFC3339), onlineCount, totalCount)
		}
	case model.HABreakerStateGrace:
		if !g.outboundHealthy {
			g.breakerState = model.HABreakerStateOpen
			g.graceUntil = nil
		} else if g.graceUntil == nil || !now.Before(*g.graceUntil) {
			g.breakerState = model.HABreakerStateClosed
			g.breakerReason = ""
			g.breakerSince = nil
			g.graceUntil = nil
			clear(g.recentDrops)
			g.lastDropCount = 0
			g.lastDropCountries = 0
			log.Printf("NEZHA>> HA storm breaker CLOSED (online=%d/%d)", onlineCount, totalCount)
			notifyRecoveredMsg = fmt.Sprintf(
				"✅ [母鸡网络已恢复]\n熔断保护已解除，当前在线 %d/%d 台。\n若有真实离线节点，系统将在下一轮检查后精准推送告警。",
				onlineCount, totalCount,
			)
		}
	}
	g.mu.Unlock()

	if notifyOpenMsg != "" {
		g.dispatchNotification(notifyOpenMsg, true)
	}
	if notifyRecoveredMsg != "" {
		g.dispatchNotification(notifyRecoveredMsg, false)
	}
}

func (g *HAGuard) pruneLocked(now time.Time) {
	for id, seenAt := range g.onlineBaseline {
		if now.Sub(seenAt) > haDefaultBaselineTTL {
			delete(g.onlineBaseline, id)
		}
	}
	for id, drop := range g.recentDrops {
		if now.Sub(drop.at) > haDefaultDropWindow {
			delete(g.recentDrops, id)
		}
	}
}

func (g *HAGuard) evaluateStormLocked(now time.Time) string {
	minCount, minPct, _ := effectiveStormThresholds()
	dropCount := len(g.recentDrops)
	countries := make(map[string]struct{}, dropCount)
	for _, d := range g.recentDrops {
		countries[d.country] = struct{}{}
	}
	distinctCountries := len(countries)
	g.lastDropCount = dropCount
	g.lastDropCountries = distinctCountries

	baseline := len(g.onlineBaseline)
	if dropCount < minCount || baseline == 0 {
		return ""
	}
	pct := dropCount * 100 / baseline
	// Either >= minPct across >= 2 distinct regions/countries, OR >= 50% of the whole fleet
	if (pct >= minPct && distinctCountries >= 2) || pct >= 50 {
		reason := fmt.Sprintf("%ds 内跨 %d 个地区同时失联 %d/%d 台（%d%%）",
			int(haDefaultDropWindow.Seconds()), distinctCountries, dropCount, baseline, pct)
		return g.tripBreakerLocked(reason, now)
	}
	return ""
}

func (g *HAGuard) tripBreakerLocked(reason string, now time.Time) string {
	wasClosed := g.breakerState == model.HABreakerStateClosed
	g.breakerState = model.HABreakerStateOpen
	g.breakerReason = reason
	g.graceUntil = nil
	if g.breakerSince == nil {
		t := now
		g.breakerSince = &t
	}
	if !wasClosed {
		return ""
	}
	log.Printf("NEZHA>> HA storm breaker OPEN: %s", reason)
	cancelRecentOfflineAlertDeliveries(30 * time.Second)
	if now.Sub(g.lastOpenNotifAt) < haNotifyMinGap {
		return ""
	}
	g.lastOpenNotifAt = now
	return fmt.Sprintf(
		"⚠️ [探针母鸡网络保护熔断]\n原因：%s\n已自动暂停单机离线告警并冻结 30/90 天在线率扣减，待网络恢复并过宽限期后将自动复核。",
		reason,
	)
}

func (g *HAGuard) dispatchNotification(msg string, saveOnFail bool) {
	fn := g.notifyFn
	if fn == nil || strings.TrimSpace(msg) == "" {
		return
	}
	go func() {
		if ok := fn(msg); !ok && saveOnFail {
			g.mu.Lock()
			g.pendingOpenMsg = msg
			g.mu.Unlock()
		}
	}()
}

// SuppressesOfflineAlerts returns true while the circuit breaker is open or in
// post-recovery grace period so individual servers do not fire false offline alerts.
func (g *HAGuard) SuppressesOfflineAlerts() (bool, string) {
	if g == nil {
		return false, ""
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	if g.breakerState == model.HABreakerStateOpen || g.breakerState == model.HABreakerStateGrace {
		return true, g.breakerReason
	}
	return false, ""
}

// ProtectsOnlineHistory returns true while the master's own network is abnormal
// or recovering so transient master-side disconnects do not stain uptime bars.
func (g *HAGuard) ProtectsOnlineHistory() bool {
	if g == nil {
		return false
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.breakerState == model.HABreakerStateOpen || g.breakerState == model.HABreakerStateGrace
}

func (g *HAGuard) Snapshot() (
	outboundHealthy bool,
	outboundPassed, outboundTotal int,
	outboundLastCheckAt *time.Time,
	breakerState, breakerReason string,
	breakerSince, graceUntil *time.Time,
	onlineCount, totalCount, baselineCount, dropCount, dropCountries int,
) {
	if g == nil {
		return true, 0, 0, nil, model.HABreakerStateClosed, "", nil, nil, 0, 0, 0, 0, 0
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.outboundHealthy,
		g.outboundPassed,
		g.outboundTotal,
		copyTimePtr(g.outboundLastCheckAt),
		g.breakerState,
		g.breakerReason,
		copyTimePtr(g.breakerSince),
		copyTimePtr(g.graceUntil),
		g.lastOnlineCount,
		g.lastTotalCount,
		len(g.onlineBaseline),
		g.lastDropCount,
		g.lastDropCountries
}

func (g *HAGuard) now() time.Time {
	if g != nil && g.nowFn != nil {
		return g.nowFn()
	}
	return time.Now()
}

func copyTimePtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	v := *t
	return &v
}

// sendHATelegramText sends a plain-text alert using the already configured
// Telegram bot (AI Ops or Backup config, or Standby's synced Telegram creds).
func sendHATelegramText(text string) bool {
	endpoint, token, chatIDs := resolveHATelegramCreds()
	if token == "" || len(chatIDs) == 0 {
		return false
	}
	client := &http.Client{Timeout: 10 * time.Second}
	anyOK := false
	for _, chatID := range chatIDs {
		body, _ := json.Marshal(map[string]any{
			"chat_id":                  chatID,
			"text":                     text,
			"disable_web_page_preview": true,
		})
		url := fmt.Sprintf("%s/bot%s/sendMessage", strings.TrimRight(endpoint, "/"), token)
		resp, err := client.Post(url, "application/json", bytes.NewReader(body))
		if err != nil {
			log.Printf("NEZHA>> HA Telegram notify failed: %v", err)
			continue
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			anyOK = true
		}
	}
	return anyOK
}

func resolveHATelegramCreds() (endpoint, token string, chatIDs []int64) {
	if HAStandbyShared != nil {
		if ep, tok, ids := HAStandbyShared.getSyncedTelegram(); tok != "" && len(ids) > 0 {
			return ep, tok, ids
		}
	}
	if BackupShared != nil {
		if ep, tok, ids, err := BackupShared.resolveEffectiveTelegram(BackupShared.GetConfigSnapshot()); err == nil && tok != "" && len(ids) > 0 {
			return ep, tok, ids
		}
	}
	if AIOpsShared != nil {
		aiCfg := AIOpsShared.GetConfigSnapshot()
		tok := strings.TrimSpace(aiCfg.TelegramBotToken)
		if tok != "" {
			ep := strings.TrimRight(strings.TrimSpace(aiCfg.TelegramEndpoint), "/")
			if ep == "" {
				ep = "https://api.telegram.org"
			}
			for id := range parseAllowedTelegramIDs(aiCfg.TelegramAllowedChatIDs) {
				chatIDs = append(chatIDs, id)
			}
			if len(chatIDs) > 0 {
				return ep, tok, chatIDs
			}
		}
	}
	return "", "", nil
}

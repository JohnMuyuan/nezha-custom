package singleton

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nezhahq/nezha/model"
	pb "github.com/nezhahq/nezha/proto"
)

const (
	// High-bit mask distinct from aiOpsTaskIDMask (1<<60) and service monitor IDs.
	haWitnessTaskIDMask uint64 = 1 << 61

	haWitnessDefaultMinReachable = 1
	haWitnessDefaultMaxProbers   = 3
	haWitnessDefaultTimeoutSec   = 8
	haWitnessReprobeInterval     = 60 * time.Second
	haWitnessProtectionTTL       = 80 * time.Second
	haWitnessNotifyDelay         = 25 * time.Second
	haWitnessNotifyCooldown      = 30 * time.Minute
	haWitnessConfirmedRetain     = 10 * time.Minute
)

var HAWitnessShared *HAWitnessClass

type pendingWitnessProbe struct {
	witnessID uint64
	ch        chan *pb.TaskResult
}

type witnessServerState struct {
	generation     uint64
	serverID       uint64
	serverName     string
	targetIP       string
	targetCountry  string
	status         string // probing | alive_protected | confirmed_offline
	disconnectedAt time.Time
	verifiedAt     *time.Time
	validUntil     time.Time
	nextProbeAt    time.Time
	reprobing      bool
	reachableCount int
	totalProbers   int
	summary        string
	details        []model.HAWitnessProbeDetail
	notifiedAlive  bool
}

// HAWitnessClass coordinates multi-peer cross-witness ICMP probing whenever a
// single server disconnects from the dashboard. If independent online peers
// across other regions still reach the server's public IP, the host is provably
// alive (only the Nezha agent/route failed), so its 30d/90d Uptime green bar is
// protected and false "server down" alerts are suppressed in favor of an
// accurate "agent channel lost, host alive" notice.
type HAWitnessClass struct {
	mu           sync.RWMutex
	states       map[uint64]*witnessServerState
	lastKnownIP  map[uint64]string
	lastNotified map[uint64]time.Time
	genSeq       atomic.Uint64

	pendingMu sync.Mutex
	pending   map[uint64]*pendingWitnessProbe
	taskSeq   atomic.Uint64

	// Injectable hooks for tests
	probeFn  func(ctx context.Context, witness *model.Server, targetIP string) (reachable bool, delayMS float64, errMsg string)
	notifyFn func(text string) bool
	nowFn    func() time.Time
}

func NewHAWitnessClass() *HAWitnessClass {
	w := &HAWitnessClass{
		states:       make(map[uint64]*witnessServerState),
		lastKnownIP:  make(map[uint64]string),
		lastNotified: make(map[uint64]time.Time),
		pending:      make(map[uint64]*pendingWitnessProbe),
		notifyFn:     sendHATelegramText,
		nowFn:        time.Now,
	}
	w.probeFn = w.dispatchNativeICMPProbe
	return w
}

func (w *HAWitnessClass) IsEnabled() bool {
	if w == nil || IsStandbyMode() {
		return false
	}
	if Conf != nil && Conf.Config != nil && Conf.HA.DisableCrossWitness {
		return false
	}
	return true
}

func effectiveWitnessSettings() (minReachable, maxProbers int, timeout time.Duration, pinnedIDs []uint64) {
	minReachable = haWitnessDefaultMinReachable
	maxProbers = haWitnessDefaultMaxProbers
	timeoutSec := haWitnessDefaultTimeoutSec
	if Conf != nil && Conf.Config != nil {
		if Conf.HA.WitnessMinReachable >= 1 && Conf.HA.WitnessMinReachable <= 5 {
			minReachable = Conf.HA.WitnessMinReachable
		}
		if Conf.HA.WitnessMaxProbers >= 1 && Conf.HA.WitnessMaxProbers <= 6 {
			maxProbers = Conf.HA.WitnessMaxProbers
		}
		if Conf.HA.WitnessProbeTimeoutSec >= 3 && Conf.HA.WitnessProbeTimeoutSec <= 20 {
			timeoutSec = Conf.HA.WitnessProbeTimeoutSec
		}
		if len(Conf.HA.WitnessServerIDs) > 0 {
			pinnedIDs = slices.Clone(Conf.HA.WitnessServerIDs)
		}
	}
	if minReachable > maxProbers {
		minReachable = maxProbers
	}
	return minReachable, maxProbers, time.Duration(timeoutSec) * time.Second, pinnedIDs
}

func extractGlobalPublicIP(srv *model.Server) string {
	if srv == nil || srv.GeoIP == nil {
		return ""
	}
	for _, raw := range []string{srv.GeoIP.IP.IPv4Addr, srv.GeoIP.IP.IPv6Addr} {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		addr, err := netip.ParseAddr(s)
		if err != nil {
			continue
		}
		addr = addr.Unmap()
		if addr.IsGlobalUnicast() && !addr.IsPrivate() && !addr.IsLoopback() && !addr.IsLinkLocalUnicast() {
			return addr.String()
		}
	}
	return ""
}

// HandleProbeResult intercepts native ICMP/TCP probe results belonging to
// HAWitnessClass before they reach ServiceSentinelShared.
func (w *HAWitnessClass) HandleProbeResult(clientID uint64, result *pb.TaskResult) bool {
	if w == nil || result == nil {
		return false
	}
	taskID := result.GetId()
	if taskID&haWitnessTaskIDMask == 0 {
		return false
	}
	w.pendingMu.Lock()
	entry, ok := w.pending[taskID]
	if ok && entry.witnessID != clientID {
		w.pendingMu.Unlock()
		log.Printf("NEZHA>> HA witness result rejected: clientID=%d spoofed taskID=%d owned by server %d", clientID, taskID, entry.witnessID)
		return true
	}
	if ok {
		delete(w.pending, taskID)
	}
	w.pendingMu.Unlock()
	if ok {
		select {
		case entry.ch <- result:
		default:
		}
	}
	return true
}

func (w *HAWitnessClass) dispatchNativeICMPProbe(ctx context.Context, witness *model.Server, targetIP string) (bool, float64, string) {
	if witness == nil || witness.GetTaskStream() == nil {
		return false, 0, "见证节点离线"
	}
	taskID := haWitnessTaskIDMask | (w.taskSeq.Add(1) & ((uint64(1) << 59) - 1))
	ch := make(chan *pb.TaskResult, 1)

	w.pendingMu.Lock()
	w.pending[taskID] = &pendingWitnessProbe{witnessID: witness.ID, ch: ch}
	w.pendingMu.Unlock()
	defer func() {
		w.pendingMu.Lock()
		delete(w.pending, taskID)
		w.pendingMu.Unlock()
	}()

	if err := witness.SendTask(&pb.Task{
		Id:   taskID,
		Type: model.TaskTypeICMPPing,
		Data: targetIP,
	}); err != nil {
		return false, 0, err.Error()
	}

	select {
	case res := <-ch:
		if res == nil {
			return false, 0, "空响应"
		}
		if res.GetSuccessful() {
			delay := math.Round(float64(res.GetDelay())*10) / 10
			return true, delay, ""
		}
		msg := strings.TrimSpace(res.GetData())
		if msg == "" {
			msg = "ICMP 不可达"
		}
		return false, 0, msg
	case <-ctx.Done():
		return false, 0, "探测超时"
	}
}

// RecordServerAlive refreshes the server's cached public IP and clears any
// active arbitration state once its agent reconnects cleanly.
func (w *HAWitnessClass) RecordServerAlive(srv *model.Server) {
	if w == nil || srv == nil || IsStandbyMode() {
		return
	}
	ip := extractGlobalPublicIP(srv)

	w.mu.RLock()
	_, hasState := w.states[srv.ID]
	prevIP := w.lastKnownIP[srv.ID]
	w.mu.RUnlock()

	if !hasState && (ip == "" || ip == prevIP) {
		return
	}

	w.mu.Lock()
	if ip != "" {
		w.lastKnownIP[srv.ID] = ip
	}
	delete(w.states, srv.ID)
	w.mu.Unlock()
}

func (w *HAWitnessClass) resolveTargetIP(srv *model.Server) string {
	if ip := extractGlobalPublicIP(srv); ip != "" {
		w.mu.Lock()
		w.lastKnownIP[srv.ID] = ip
		w.mu.Unlock()
		return ip
	}
	w.mu.RLock()
	cached := w.lastKnownIP[srv.ID]
	w.mu.RUnlock()
	return cached
}

// selectWitnesses chooses up to maxProbers online peer servers across diverse
// countries (preferring regions distinct from targetCountry and preferring
// active relay nodes / stable peers).
func (w *HAWitnessClass) selectWitnesses(targetID uint64, targetCountry string, now time.Time) []*model.Server {
	if ServerShared == nil {
		return nil
	}
	_, maxProbers, _, pinnedIDs := effectiveWitnessSettings()
	list := ServerShared.GetList()

	isEligible := func(s *model.Server) bool {
		if s == nil || s.ID == targetID || s.GetTaskStream() == nil {
			return false
		}
		eff := s.RuntimeSnapshot().EffectiveLastActive(now)
		return !eff.IsZero() && now.Sub(eff) <= model.OnlineActiveWindow
	}

	// If operator pinned specific witness IDs, use eligible ones first.
	if len(pinnedIDs) > 0 {
		out := make([]*model.Server, 0, maxProbers)
		for _, id := range pinnedIDs {
			if s, ok := list[id]; ok && isEligible(s) {
				out = append(out, s)
				if len(out) >= maxProbers {
					return out
				}
			}
		}
		if len(out) > 0 {
			return out
		}
	}

	candidates := make([]*model.Server, 0, len(list))
	for _, s := range list {
		if isEligible(s) {
			candidates = append(candidates, s)
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	// Prefer active relay nodes first, then longest uptime / deterministic ID.
	relaySet := map[uint64]bool{}
	if DB != nil {
		var rIDs []uint64
		_ = DB.Model(&model.AgentRelayNode{}).Where("enabled = ? AND status = ?", true, model.RelayNodeStatusActive).Pluck("server_id", &rIDs).Error
		for _, sid := range rIDs {
			relaySet[sid] = true
		}
	}
	targetCC := strings.ToUpper(strings.TrimSpace(targetCountry))
	serverCC := func(s *model.Server) string {
		if s != nil && s.GeoIP != nil {
			return strings.ToUpper(strings.TrimSpace(s.GeoIP.CountryCode))
		}
		return ""
	}
	slices.SortFunc(candidates, func(a, b *model.Server) int {
		aDiff := serverCC(a) != "" && serverCC(a) != targetCC
		bDiff := serverCC(b) != "" && serverCC(b) != targetCC
		if aDiff != bDiff {
			if aDiff {
				return -1
			}
			return 1
		}
		if relaySet[a.ID] != relaySet[b.ID] {
			if relaySet[a.ID] {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})

	selected := make([]*model.Server, 0, maxProbers)
	usedCountry := make(map[string]bool, maxProbers)
	usedID := make(map[uint64]bool, maxProbers)

	// Pass 1: one witness per distinct country
	for _, s := range candidates {
		cc := serverCC(s)
		if cc != "" && usedCountry[cc] {
			continue
		}
		selected = append(selected, s)
		usedID[s.ID] = true
		if cc != "" {
			usedCountry[cc] = true
		}
		if len(selected) >= maxProbers {
			return selected
		}
	}
	// Pass 2: fill remaining slots if fewer than maxProbers distinct countries exist
	for _, s := range candidates {
		if usedID[s.ID] {
			continue
		}
		selected = append(selected, s)
		if len(selected) >= maxProbers {
			break
		}
	}
	return selected
}

// BeginArbitration starts an asynchronous multi-peer probe when a server loses
// its agent connection. Returns true if arbitration was accepted (so the caller
// should defer closing the server's OnlineSession until witnesses reply).
func (w *HAWitnessClass) BeginArbitration(srv *model.Server, disconnectAt time.Time) bool {
	if !w.IsEnabled() || srv == nil {
		return false
	}
	if HAGuardShared != nil && HAGuardShared.ProtectsOnlineHistory() {
		// Global storm breaker already protects the entire fleet.
		return false
	}
	targetIP := w.resolveTargetIP(srv)
	if targetIP == "" {
		return false
	}
	now := w.now()
	if disconnectAt.IsZero() {
		disconnectAt = now
	}
	cc := ""
	if srv.GeoIP != nil {
		cc = strings.ToUpper(strings.TrimSpace(srv.GeoIP.CountryCode))
	}
	witnesses := w.selectWitnesses(srv.ID, cc, now)
	if len(witnesses) == 0 {
		return false
	}

	w.mu.Lock()
	if existing, ok := w.states[srv.ID]; ok {
		if existing.status == model.HAWitnessStatusProbing || existing.status == model.HAWitnessStatusAliveProtected {
			w.mu.Unlock()
			return true
		}
	}
	gen := w.genSeq.Add(1)
	st := &witnessServerState{
		generation:     gen,
		serverID:       srv.ID,
		serverName:     srv.Name,
		targetIP:       targetIP,
		targetCountry:  cc,
		status:         model.HAWitnessStatusProbing,
		disconnectedAt: disconnectAt,
		validUntil:     now.Add(20 * time.Second),
	}
	w.states[srv.ID] = st
	w.mu.Unlock()

	go w.runProbeRound(srv.ID, gen, srv.Name, targetIP, witnesses, false)
	return true
}

func (w *HAWitnessClass) runProbeRound(serverID, gen uint64, serverName, targetIP string, witnesses []*model.Server, isReprobe bool) {
	minReachable, _, timeout, _ := effectiveWitnessSettings()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	details := make([]model.HAWitnessProbeDetail, len(witnesses))
	var wg sync.WaitGroup
	for i, wit := range witnesses {
		wg.Add(1)
		go func(idx int, peer *model.Server) {
			defer wg.Done()
			cc := ""
			if peer.GeoIP != nil {
				cc = strings.ToUpper(strings.TrimSpace(peer.GeoIP.CountryCode))
			}
			ok, delayMS, errMsg := w.probeFn(ctx, peer, targetIP)
			details[idx] = model.HAWitnessProbeDetail{
				WitnessID:      peer.ID,
				WitnessName:    peer.Name,
				WitnessCountry: cc,
				Reachable:      ok,
				DelayMS:        delayMS,
				Error:          errMsg,
			}
		}(i, wit)
	}
	wg.Wait()

	reachable := 0
	okParts := make([]string, 0, len(details))
	for _, d := range details {
		if d.Reachable {
			reachable++
			loc := d.WitnessCountry
			if loc == "" {
				loc = d.WitnessName
			}
			okParts = append(okParts, fmt.Sprintf("%s %.0fms", loc, d.DelayMS))
		}
	}

	now := w.now()
	var closeSessionAt *time.Time
	var keepAliveNow bool
	var notifyText string

	w.mu.Lock()
	cur, ok := w.states[serverID]
	if !ok || cur.generation != gen {
		// Server already reconnected cleanly during probing!
		w.mu.Unlock()
		return
	}
	cur.reprobing = false
	cur.verifiedAt = &now
	cur.reachableCount = reachable
	cur.totalProbers = len(details)
	cur.details = details

	if reachable >= minReachable {
		cur.status = model.HAWitnessStatusAliveProtected
		cur.validUntil = now.Add(haWitnessProtectionTTL)
		cur.nextProbeAt = now.Add(haWitnessReprobeInterval)
		cur.summary = fmt.Sprintf("经 %d/%d 见证节点确认存活（%s）", reachable, len(details), strings.Join(okParts, " / "))
		keepAliveNow = true
		log.Printf("NEZHA>> HA witness protected server=%d (%s %s): %s", serverID, serverName, targetIP, cur.summary)

		// Send one helpful Telegram notice only if disconnection persists >= 25s (avoids noisy brief restarts)
		if !cur.notifiedAlive && now.Sub(cur.disconnectedAt) >= haWitnessNotifyDelay {
			if last, ok := w.lastNotified[serverID]; !ok || now.Sub(last) >= haWitnessNotifyCooldown {
				cur.notifiedAlive = true
				w.lastNotified[serverID] = now
				notifyText = fmt.Sprintf(
					"⚠️ [仅探针通道失联 · 主机存活]\n服务器：%s (#%d · %s)\n%s\n已自动保护其 30/90 天在线率不被误记为宕机，请按需排查该机到探针的网络或 nezha-agent 进程。",
					serverName, serverID, targetIP, cur.summary,
				)
			}
		}
	} else {
		cur.status = model.HAWitnessStatusConfirmedOffline
		cur.validUntil = time.Time{}
		cur.nextProbeAt = time.Time{}
		cur.summary = fmt.Sprintf("经 %d/%d 见证节点交叉探测均不可达，确认为真实离线", reachable, len(details))
		endAt := cur.disconnectedAt
		if isReprobe {
			endAt = now
		}
		closeSessionAt = &endAt
		log.Printf("NEZHA>> HA witness confirmed offline server=%d (%s %s): %s", serverID, serverName, targetIP, cur.summary)
	}
	w.mu.Unlock()

	if keepAliveNow && OnlineHistoryShared != nil {
		OnlineHistoryShared.KeepAliveByWitness(serverID, now)
	}
	if closeSessionAt != nil && OnlineHistoryShared != nil {
		OnlineHistoryShared.RecordOfflineConfirmed(serverID, *closeSessionAt)
	}
	if notifyText != "" && w.notifyFn != nil {
		go w.notifyFn(notifyText)
	}
}

// ObserveFleetTick runs on every 3s alertsentinel tick to:
//  1. Cache live server IPs & clear states for reconnected servers
//  2. Trigger arbitration for silently-stalled servers before alerts fire
//  3. Re-verify alive_protected servers every 60s and emit delayed alive notice
//  4. Prune old confirmed_offline records
func (w *HAWitnessClass) ObserveFleetTick(servers map[uint64]*model.Server, now time.Time) {
	if w == nil || IsStandbyMode() {
		return
	}
	if now.IsZero() {
		now = w.now()
	}

	type reprobeJob struct {
		serverID   uint64
		gen        uint64
		serverName string
		targetIP   string
		country    string
	}
	var toReprobe []reprobeJob
	var pendingNotifs []string
	var startNew []*model.Server

	for _, srv := range servers {
		if srv == nil {
			continue
		}
		snap := srv.RuntimeSnapshot()
		isOnline := (!snap.LastActive.IsZero() && now.Sub(snap.LastActive) <= 6*time.Second) || snap.IsUDPAlive(now)
		if isOnline {
			w.RecordServerAlive(srv)
			continue
		}
		// If server recently went quiet (within last 2 min) and we haven't arbitrated yet, start now.
		if w.IsEnabled() && !snap.LastActive.IsZero() && now.Sub(snap.LastActive) > 6*time.Second && now.Sub(snap.LastActive) <= 2*time.Minute {
			w.mu.RLock()
			_, exists := w.states[srv.ID]
			w.mu.RUnlock()
			if !exists {
				startNew = append(startNew, srv)
			}
		}
	}

	for _, srv := range startNew {
		snap := srv.RuntimeSnapshot()
		w.BeginArbitration(srv, snap.LastActive)
	}

	w.mu.Lock()
	for id, st := range w.states {
		switch st.status {
		case model.HAWitnessStatusAliveProtected:
			if !st.notifiedAlive && now.Sub(st.disconnectedAt) >= haWitnessNotifyDelay {
				if last, ok := w.lastNotified[id]; !ok || now.Sub(last) >= haWitnessNotifyCooldown {
					st.notifiedAlive = true
					w.lastNotified[id] = now
					pendingNotifs = append(pendingNotifs, fmt.Sprintf(
						"⚠️ [仅探针通道失联 · 主机存活]\n服务器：%s (#%d · %s)\n%s\n已自动保护其 30/90 天在线率不被误记为宕机，请按需排查该机到探针的网络或 nezha-agent 进程。",
						st.serverName, st.serverID, st.targetIP, st.summary,
					))
				}
			}
			if !st.reprobing && !st.nextProbeAt.IsZero() && !now.Before(st.nextProbeAt) {
				st.reprobing = true
				toReprobe = append(toReprobe, reprobeJob{
					serverID:   st.serverID,
					gen:        st.generation,
					serverName: st.serverName,
					targetIP:   st.targetIP,
					country:    st.targetCountry,
				})
			}
		case model.HAWitnessStatusConfirmedOffline:
			if st.verifiedAt != nil && now.Sub(*st.verifiedAt) > haWitnessConfirmedRetain {
				delete(w.states, id)
			}
		case model.HAWitnessStatusProbing:
			// Guard against any stuck probe beyond 30s
			if now.Sub(st.disconnectedAt) > 30*time.Second {
				delete(w.states, id)
			}
		}
	}
	w.mu.Unlock()

	for _, job := range toReprobe {
		witnesses := w.selectWitnesses(job.serverID, job.country, now)
		if len(witnesses) == 0 {
			w.mu.Lock()
			if cur, ok := w.states[job.serverID]; ok && cur.generation == job.gen {
				cur.reprobing = false
			}
			w.mu.Unlock()
			continue
		}
		go w.runProbeRound(job.serverID, job.gen, job.serverName, job.targetIP, witnesses, true)
	}
	for _, msg := range pendingNotifs {
		if w.notifyFn != nil {
			go w.notifyFn(msg)
		}
	}
}

// ProtectsOnlineHistory returns true while a server is either mid-arbitration
// or confirmed alive by independent witnesses so its Uptime stays green.
func (w *HAWitnessClass) ProtectsOnlineHistory(serverID uint64) bool {
	if !w.IsEnabled() || serverID == 0 {
		return false
	}
	now := w.now()
	w.mu.RLock()
	st := w.states[serverID]
	ok := st != nil &&
		(st.status == model.HAWitnessStatusProbing || st.status == model.HAWitnessStatusAliveProtected) &&
		now.Before(st.validUntil)
	w.mu.RUnlock()
	return ok
}

// SuppressesOfflineAlert returns true while witnesses are probing or have
// confirmed the server host is alive despite losing its Nezha connection.
func (w *HAWitnessClass) SuppressesOfflineAlert(serverID uint64) (bool, string) {
	if !w.IsEnabled() || serverID == 0 {
		return false, ""
	}
	now := w.now()
	w.mu.RLock()
	st := w.states[serverID]
	if st != nil &&
		(st.status == model.HAWitnessStatusProbing || st.status == model.HAWitnessStatusAliveProtected) &&
		now.Before(st.validUntil) {
		summary := st.summary
		w.mu.RUnlock()
		return true, summary
	}
	w.mu.RUnlock()
	return false, ""
}

// TestServerNow performs a synchronous on-demand cross-witness probe for any
// server so the operator can verify witness reachability & latency in the UI.
func (w *HAWitnessClass) TestServerNow(ctx context.Context, serverID uint64) (model.HAWitnessRecordView, error) {
	if w == nil || ServerShared == nil {
		return model.HAWitnessRecordView{}, errors.New("交叉见证服务尚未初始化")
	}
	srv, ok := ServerShared.Get(serverID)
	if !ok || srv == nil {
		return model.HAWitnessRecordView{}, errors.New("目标服务器不存在")
	}
	targetIP := w.resolveTargetIP(srv)
	if targetIP == "" {
		return model.HAWitnessRecordView{}, errors.New("该服务器暂无公网 IP 记录（内网/NAT 机无法公网交叉探测）")
	}
	cc := ""
	if srv.GeoIP != nil {
		cc = strings.ToUpper(strings.TrimSpace(srv.GeoIP.CountryCode))
	}
	now := w.now()
	witnesses := w.selectWitnesses(serverID, cc, now)
	if len(witnesses) == 0 {
		return model.HAWitnessRecordView{}, errors.New("当前没有可用的在线见证节点")
	}

	minReachable, _, timeout, _ := effectiveWitnessSettings()
	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	details := make([]model.HAWitnessProbeDetail, len(witnesses))
	var wg sync.WaitGroup
	for i, wit := range witnesses {
		wg.Add(1)
		go func(idx int, peer *model.Server) {
			defer wg.Done()
			pcc := ""
			if peer.GeoIP != nil {
				pcc = strings.ToUpper(strings.TrimSpace(peer.GeoIP.CountryCode))
			}
			ok, delayMS, errMsg := w.probeFn(probeCtx, peer, targetIP)
			details[idx] = model.HAWitnessProbeDetail{
				WitnessID:      peer.ID,
				WitnessName:    peer.Name,
				WitnessCountry: pcc,
				Reachable:      ok,
				DelayMS:        delayMS,
				Error:          errMsg,
			}
		}(i, wit)
	}
	wg.Wait()

	reachable := 0
	okParts := make([]string, 0, len(details))
	for _, d := range details {
		if d.Reachable {
			reachable++
			loc := d.WitnessCountry
			if loc == "" {
				loc = d.WitnessName
			}
			okParts = append(okParts, fmt.Sprintf("%s %.0fms", loc, d.DelayMS))
		}
	}
	doneAt := w.now()
	status := model.HAWitnessStatusConfirmedOffline
	summary := fmt.Sprintf("0/%d 见证节点可达（可能禁 Ping 或目标离线）", len(details))
	if reachable >= minReachable {
		status = model.HAWitnessStatusAliveProtected
		summary = fmt.Sprintf("经 %d/%d 见证节点探测可达（%s）", reachable, len(details), strings.Join(okParts, " / "))
	}

	return model.HAWitnessRecordView{
		ServerID:       srv.ID,
		ServerName:     srv.Name,
		TargetIP:       targetIP,
		Status:         status,
		ReachableCount: reachable,
		TotalProbers:   len(details),
		Summary:        summary,
		DisconnectedAt: now,
		VerifiedAt:     &doneAt,
		Details:        details,
	}, nil
}

func (w *HAWitnessClass) SnapshotRecords() (enabled bool, protectedCount int, records []model.HAWitnessRecordView) {
	if w == nil {
		return false, 0, nil
	}
	enabled = w.IsEnabled()
	w.mu.RLock()
	defer w.mu.RUnlock()
	if len(w.states) == 0 {
		return enabled, 0, nil
	}
	records = make([]model.HAWitnessRecordView, 0, len(w.states))
	for _, st := range w.states {
		if st.status == model.HAWitnessStatusAliveProtected || st.status == model.HAWitnessStatusProbing {
			protectedCount++
		}
		records = append(records, model.HAWitnessRecordView{
			ServerID:       st.serverID,
			ServerName:     st.serverName,
			TargetIP:       st.targetIP,
			Status:         st.status,
			ReachableCount: st.reachableCount,
			TotalProbers:   st.totalProbers,
			Summary:        st.summary,
			DisconnectedAt: st.disconnectedAt,
			VerifiedAt:     copyTimePtr(st.verifiedAt),
			Details:        slices.Clone(st.details),
		})
	}
	slices.SortFunc(records, func(a, b model.HAWitnessRecordView) int {
		return cmp.Compare(a.ServerID, b.ServerID)
	})
	return enabled, protectedCount, records
}

func (w *HAWitnessClass) now() time.Time {
	if w != nil && w.nowFn != nil {
		return w.nowFn()
	}
	return time.Now()
}

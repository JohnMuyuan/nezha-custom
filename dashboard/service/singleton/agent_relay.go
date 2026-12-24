package singleton

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/nezhahq/nezha/model"
)

const (
	relayCmdTimeout          = 25 * time.Second
	relaySwitchVerifyTimeout = 48 * time.Second
	relayAutoRetryMinGap     = 60 * time.Second
	relayAckTimeout          = 10 * time.Second
	relayWatchdogSeconds     = 45
)

var (
	AgentRelayShared *AgentRelayClass

	relayHostnameRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)
	relayPinRE      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	relayNonceRE    = regexp.MustCompile(`^[0-9a-f]{32}$`)
	relaySemverRE   = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-custom\.(\d+))?`)
)

type relayConnEntry struct {
	token uint64
	ip    string
}

type relayInflightSwitch struct {
	nonce            string
	wantDirect       bool
	expectedIPs      map[string]struct{}
	previousRelayIPs map[string]struct{}
	ackCh            chan string
}

// AgentRelayClass manages relay nodes, desired per-server routes, live
// connecting-IP tracking, and commit-confirmed agent switchovers.
type AgentRelayClass struct {
	connMu    sync.RWMutex
	connSeq   atomic.Uint64
	connBySrv map[uint64]relayConnEntry

	stateMu         sync.Mutex
	inflight        map[uint64]*relayInflightSwitch
	autoRetryAt     map[uint64]time.Time
	hasPendingRoute atomic.Bool
	pendingGen      atomic.Uint64
}

func NewAgentRelayClass() *AgentRelayClass {
	ar := &AgentRelayClass{
		connBySrv:   make(map[uint64]relayConnEntry),
		inflight:    make(map[uint64]*relayInflightSwitch),
		autoRetryAt: make(map[uint64]time.Time),
	}
	ar.hasPendingRoute.Store(true)
	return ar
}

// MarkPendingRoutesDirty re-enables DB checks for pending relay routes on agent
// reconnects after any route transitions into pending state.
func (ar *AgentRelayClass) MarkPendingRoutesDirty() {
	if ar == nil {
		return
	}
	ar.stateMu.Lock()
	ar.pendingGen.Add(1)
	ar.hasPendingRoute.Store(true)
	ar.stateMu.Unlock()
}

func normalizeRelayIP(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap().String()
	}
	return ""
}

func validateRelayHost(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimSuffix(s, "]"), "[")
	if s == "" || len(s) > 253 {
		return "", errors.New("主机地址不能为空且长度不能超过 253")
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		if addr.Zone() != "" {
			return "", errors.New("主机 IP 不能包含网卡区域后缀")
		}
		return addr.Unmap().String(), nil
	}
	if !relayHostnameRE.MatchString(s) {
		return "", errors.New("主机地址必须是合法的域名或 IP")
	}
	return strings.ToLower(s), nil
}

func validateRelayHostPort(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "https://")
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimRight(s, "/")
	host, portStr, err := net.SplitHostPort(s)
	if err != nil {
		return "", errors.New("地址格式必须为 主机:端口（例如 154.16.27.244:20070）")
	}
	cleanHost, err := validateRelayHost(host)
	if err != nil {
		return "", err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return "", errors.New("端口必须在 1 到 65535 之间")
	}
	return net.JoinHostPort(cleanHost, strconv.Itoa(port)), nil
}

func normalizeRelayMode(raw string) (string, error) {
	m := strings.ToLower(strings.TrimSpace(raw))
	if m == "" {
		return model.RelayModeTCPUDP, nil
	}
	if m != model.RelayModeTCPUDP && m != model.RelayModeTLS {
		return "", errors.New("转发模式仅支持 tcp+udp 或 tls")
	}
	return m, nil
}

// SupportsRelayAgentVersion reports whether an agent version includes the
// built-in relay subcommand and fallback_server support (>= 2.12.0-custom.2,
// or any higher upstream semver such as 2.12.1 / 2.13.0).
func SupportsRelayAgentVersion(ver string) bool {
	m := relaySemverRE.FindStringSubmatch(strings.TrimSpace(ver))
	if len(m) < 4 {
		return false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	pat, _ := strconv.Atoi(m[3])
	if maj != 2 {
		return maj > 2
	}
	if min != 12 {
		return min > 12
	}
	if pat > 0 {
		return true
	}
	if m[4] == "" {
		return false
	}
	custom, _ := strconv.Atoi(m[4])
	return custom >= 2
}

func defaultDirectEndpoint() (string, bool) {
	var raw string
	listenPort := uint16(20070)
	if Conf != nil {
		raw = strings.TrimSpace(Conf.InstallHost)
		if Conf.ListenPort > 0 {
			listenPort = Conf.ListenPort
		}
	}
	if raw == "" {
		return fmt.Sprintf("127.0.0.1:%d", listenPort), false
	}
	useTLS := strings.HasPrefix(strings.ToLower(raw), "https://")
	trimmed := strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
	trimmed = strings.TrimRight(trimmed, "/")
	if _, portStr, err := net.SplitHostPort(trimmed); err == nil {
		if portStr == "443" {
			useTLS = true
		}
		return trimmed, useTLS
	}
	port := strconv.FormatUint(uint64(listenPort), 10)
	if useTLS {
		port = "443"
	}
	return net.JoinHostPort(strings.TrimPrefix(strings.TrimSuffix(trimmed, "]"), "["), port), useTLS
}

// checkedDirectEndpoint is defaultDirectEndpoint for use in scripts. install_host
// is free text in the settings, and these scripts run as root on every server.
func checkedDirectEndpoint() (string, bool, error) {
	raw, useTLS := defaultDirectEndpoint()
	clean, err := validateRelayHostPort(raw)
	if err != nil {
		return "", false, fmt.Errorf("系统设置中的「Agent 对接地址」无效，已拒绝下发：%w", err)
	}
	return clean, useTLS, nil
}

// IsRelayIP reports whether ip belongs to a configured relay node. Every agent
// behind a relay shares that address, so blocking it for one bad login would let
// a stranger who dials the relay cut all of them off.
func (ar *AgentRelayClass) IsRelayIP(ip string) bool {
	ip = normalizeRelayIP(ip)
	if ar == nil || ip == "" || DB == nil {
		return false
	}
	var nodes []model.AgentRelayNode
	if DB.Select("server_id", "public_host").Where("enabled = ?", true).Find(&nodes).Error != nil {
		return false
	}
	for _, n := range nodes {
		if normalizeRelayIP(n.PublicHost) == ip || ar.GetConnectingIP(n.ServerID) == ip {
			return true
		}
		if ServerShared != nil {
			if srv, ok := ServerShared.Get(n.ServerID); ok && srv != nil && srv.GeoIP != nil &&
				(normalizeRelayIP(srv.GeoIP.IP.IPv4Addr) == ip || normalizeRelayIP(srv.GeoIP.IP.IPv6Addr) == ip) {
				return true
			}
		}
	}
	return false
}

func randomRelayNonce() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (ar *AgentRelayClass) RecordConnectingIP(serverID uint64, rawIP string) uint64 {
	if ar == nil || serverID == 0 {
		return 0
	}
	ip := normalizeRelayIP(rawIP)
	tok := ar.connSeq.Add(1)
	ar.connMu.Lock()
	ar.connBySrv[serverID] = relayConnEntry{token: tok, ip: ip}
	ar.connMu.Unlock()
	return tok
}

func (ar *AgentRelayClass) ClearConnectingIP(serverID, token uint64) {
	if ar == nil || serverID == 0 || token == 0 {
		return
	}
	ar.connMu.Lock()
	if cur, ok := ar.connBySrv[serverID]; ok && cur.token == token {
		delete(ar.connBySrv, serverID)
	}
	ar.connMu.Unlock()
}

func (ar *AgentRelayClass) GetConnectingIP(serverID uint64) string {
	if ar == nil || serverID == 0 {
		return ""
	}
	ar.connMu.RLock()
	ip := ar.connBySrv[serverID].ip
	ar.connMu.RUnlock()
	return ip
}

func (ar *AgentRelayClass) knownRelayIPs(node *model.AgentRelayNode) map[string]struct{} {
	out := make(map[string]struct{})
	if node == nil {
		return out
	}
	add := func(raw string) {
		if ip := normalizeRelayIP(raw); ip != "" {
			out[ip] = struct{}{}
		}
	}
	add(node.PublicHost)
	add(ar.GetConnectingIP(node.ServerID))
	if ServerShared != nil {
		if srv, ok := ServerShared.Get(node.ServerID); ok && srv != nil && srv.GeoIP != nil {
			add(srv.GeoIP.IP.IPv4Addr)
			add(srv.GeoIP.IP.IPv6Addr)
		}
	}
	if _, err := netip.ParseAddr(strings.TrimPrefix(strings.TrimSuffix(node.PublicHost, "]"), "[")); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		addrs, err := net.DefaultResolver.LookupHost(ctx, node.PublicHost)
		cancel()
		if err == nil {
			for _, a := range addrs {
				add(a)
			}
		}
	}
	return out
}

func matchesExpectedRelaySource(sw *relayInflightSwitch, connectingIP string) bool {
	if sw == nil {
		return false
	}
	ip := normalizeRelayIP(connectingIP)
	if sw.wantDirect {
		if len(sw.previousRelayIPs) == 0 {
			return true
		}
		if ip == "" {
			return false
		}
		_, stillOldRelay := sw.previousRelayIPs[ip]
		return !stillOldRelay
	}
	if len(sw.expectedIPs) == 0 {
		return true
	}
	if ip == "" {
		return false
	}
	_, matched := sw.expectedIPs[ip]
	return matched
}

// OnAgentReconnect is invoked by the gRPC RequestTask handler after attaching a
// new stream. It confirms any matching in-flight commit-confirmed switch and
// triggers a queued offline route switch (throttled) when applicable.
func (ar *AgentRelayClass) OnAgentReconnect(serverID uint64, rawIP string) {
	if ar == nil || serverID == 0 || DB == nil {
		return
	}
	ip := normalizeRelayIP(rawIP)

	ar.stateMu.Lock()
	sw := ar.inflight[serverID]
	ar.stateMu.Unlock()

	if sw != nil && matchesExpectedRelaySource(sw, ip) {
		go ar.sendSwitchAck(serverID, sw, ip)
		return
	}
	if sw != nil {
		// Reconnected from a different IP (e.g. watchdog rolled back or old route);
		// leave the waiter alive so it can report rollback on timeout.
		return
	}

	go ar.checkPendingRouteOnReconnect(serverID, ip)
}

func (ar *AgentRelayClass) checkPendingRouteOnReconnect(serverID uint64, ip string) {
	if !ar.hasPendingRoute.Load() {
		return
	}
	gen := ar.pendingGen.Load()
	var route model.AgentRelayRoute
	if res := DB.Where("server_id = ? AND status = ?", serverID, model.RelayRouteStatusPending).Limit(1).Find(&route); res.Error != nil {
		return
	} else if res.RowsAffected == 0 {
		var pendingCount int64
		if err := DB.Model(&model.AgentRelayRoute{}).Where("status = ?", model.RelayRouteStatusPending).Count(&pendingCount).Error; err == nil && pendingCount == 0 {
			ar.stateMu.Lock()
			if ar.pendingGen.Load() == gen {
				ar.hasPendingRoute.Store(false)
			}
			ar.stateMu.Unlock()
		}
		return
	}

	// If the server already reconnected via the desired relay (e.g. operator
	// ran the manual SSH script while it was queued), promote directly instead
	// of triggering a redundant restart.
	if route.RelayNodeID != nil && ip != "" {
		if node, err := ar.getNode(*route.RelayNodeID); err == nil {
			if _, ok := ar.knownRelayIPs(node)[ip]; ok {
				now := time.Now()
				_ = DB.Model(&model.AgentRelayRoute{}).
					Where("id = ? AND status = ?", route.ID, model.RelayRouteStatusPending).
					Updates(map[string]any{
						"status":          model.RelayRouteStatusActive,
						"pending_nonce":   "",
						"last_applied_at": &now,
						"last_message":    fmt.Sprintf("已检测到通过 %s 接入（入站 IP：%s）", serverDisplayName(node.ServerID), ip),
					}).Error
				return
			}
		}
	}

	now := time.Now()
	ar.stateMu.Lock()
	if prev, ok := ar.autoRetryAt[serverID]; ok && now.Sub(prev) < relayAutoRetryMinGap {
		ar.stateMu.Unlock()
		return
	}
	ar.autoRetryAt[serverID] = now
	ar.stateMu.Unlock()

	time.Sleep(2 * time.Second)
	if _, err := ar.ApplyRoute(context.Background(), serverID, route.RelayNodeID); err != nil {
		log.Printf("NEZHA>> agent-relay auto-apply server=%d failed: %v", serverID, err)
	}
}

func (ar *AgentRelayClass) sendSwitchAck(serverID uint64, sw *relayInflightSwitch, confirmedIP string) {
	if ServerShared == nil || AIOpsShared == nil || !relayNonceRE.MatchString(sw.nonce) {
		return
	}
	cmd := fmt.Sprintf("touch '/tmp/.nezha-relay-ack.%s' && echo RELAY_ACK_OK", sw.nonce)
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			time.Sleep(2 * time.Second)
		}
		srv, ok := ServerShared.Get(serverID)
		if !ok || srv == nil || srv.GetTaskStream() == nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), relayAckTimeout)
		out, okExec, err := AIOpsShared.DispatchAgentCommand(ctx, srv, wrapCommandForAgent(srv, cmd))
		cancel()
		if err == nil && okExec && strings.Contains(out, "RELAY_ACK_OK") {
			select {
			case sw.ackCh <- confirmedIP:
			default:
			}
			return
		}
	}
}

func (ar *AgentRelayClass) BuildOverview() (model.AgentRelayOverview, error) {
	defUp, directTLS := defaultDirectEndpoint()
	overview := model.AgentRelayOverview{
		DefaultUpstream:      defUp,
		DirectTLS:            directTLS,
		MinRelayAgentVersion: model.MinRelayAgentVersion,
		Nodes:                []model.AgentRelayNodeView{},
		Routes:               []model.AgentRelayRouteView{},
	}
	if DB == nil || ServerShared == nil {
		return overview, nil
	}

	var nodes []model.AgentRelayNode
	if err := DB.Order("id ASC").Find(&nodes).Error; err != nil {
		return overview, err
	}
	var routes []model.AgentRelayRoute
	if err := DB.Find(&routes).Error; err != nil {
		return overview, err
	}

	nodeByID := make(map[uint64]*model.AgentRelayNode, len(nodes))
	nodeByServerID := make(map[uint64]*model.AgentRelayNode, len(nodes))
	ipToNodes := make(map[string][]*model.AgentRelayNode)
	clientCounts := make(map[uint64]int)

	for i := range nodes {
		n := &nodes[i]
		nodeByID[n.ID] = n
		nodeByServerID[n.ServerID] = n
		for ip := range ar.knownRelayIPs(n) {
			ipToNodes[ip] = append(ipToNodes[ip], n)
		}
	}

	routeByServerID := make(map[uint64]*model.AgentRelayRoute, len(routes))
	for i := range routes {
		r := &routes[i]
		routeByServerID[r.ServerID] = r
		if r.RelayNodeID != nil {
			clientCounts[*r.RelayNodeID]++
		}
	}

	now := time.Now()
	for i := range nodes {
		n := &nodes[i]
		view := ar.buildNodeView(n, clientCounts[n.ID])
		overview.Nodes = append(overview.Nodes, view)
	}

	servers := slices.Clone(ServerShared.GetSortedList())
	slices.SortFunc(servers, func(a, b *model.Server) int {
		if c := cmp.Compare(b.DisplayIndex, a.DisplayIndex); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})

	for _, srv := range servers {
		if srv == nil {
			continue
		}
		snap := srv.RuntimeSnapshot()
		streamAlive := srv.GetTaskStream() != nil
		tcpAlive := snap.Reporting || streamAlive
		udpAlive := !tcpAlive && snap.IsUDPAlive(now)
		rv := model.AgentRelayRouteView{
			ServerID:    srv.ID,
			ServerName:  srv.Name,
			CountryCode: strings.ToUpper(snap.CountryCode),
			Online:      tcpAlive || udpAlive,
			UDPOnly:     udpAlive,
			IsRelayNode: nodeByServerID[srv.ID] != nil,
			Status:      model.RelayRouteStatusDirect,
		}
		if snap.Host != nil {
			rv.Platform = snap.Host.Platform
			rv.AgentVersion = snap.Host.Version
			rv.SupportsFallback = SupportsRelayAgentVersion(snap.Host.Version)
		}
		if srv.GeoIP != nil {
			rv.PublicIPv4 = srv.GeoIP.IP.IPv4Addr
			rv.PublicIPv6 = srv.GeoIP.IP.IPv6Addr
		}
		if r, ok := routeByServerID[srv.ID]; ok {
			rv.RelayNodeID = r.RelayNodeID
			rv.Status = r.Status
			rv.LastMessage = r.LastMessage
			rv.LastAppliedAt = r.LastAppliedAt
			if r.RelayNodeID != nil {
				if rn, ok := nodeByID[*r.RelayNodeID]; ok {
					rv.RelayNodeName = serverDisplayName(rn.ServerID)
				}
			}
		}
		connIP := ar.GetConnectingIP(srv.ID)
		rv.ConnectingIP = connIP
		switch {
		case !tcpAlive:
			rv.ActualSource = "offline"
		case connIP == "":
			rv.ActualSource = "unknown"
		default:
			matched := matchRelayNodeForIP(ipToNodes[connIP], srv.ID, rv.RelayNodeID)
			if matched != nil {
				id := matched.ID
				rv.ActualSource = "relay"
				rv.ActualRelayID = &id
				rv.ActualRelayName = serverDisplayName(matched.ServerID)
			} else {
				rv.ActualSource = "direct"
			}
		}
		overview.Routes = append(overview.Routes, rv)
	}
	return overview, nil
}

func matchRelayNodeForIP(candidates []*model.AgentRelayNode, selfServerID uint64, preferredNodeID *uint64) *model.AgentRelayNode {
	var first *model.AgentRelayNode
	for _, n := range candidates {
		if n.ServerID == selfServerID {
			continue
		}
		if preferredNodeID != nil && n.ID == *preferredNodeID {
			return n
		}
		if first == nil {
			first = n
		}
	}
	return first
}

func serverDisplayName(serverID uint64) string {
	if ServerShared != nil {
		if srv, ok := ServerShared.Get(serverID); ok && srv != nil {
			return srv.Name
		}
	}
	return fmt.Sprintf("#%d", serverID)
}

func (ar *AgentRelayClass) buildNodeView(n *model.AgentRelayNode, clientCount int) model.AgentRelayNodeView {
	v := model.AgentRelayNodeView{
		ID:            n.ID,
		ServerID:      n.ServerID,
		ServerName:    serverDisplayName(n.ServerID),
		ListenPort:    n.ListenPort,
		PublicHost:    n.PublicHost,
		Endpoint:      net.JoinHostPort(n.PublicHost, strconv.Itoa(n.ListenPort)),
		Mode:          n.Mode,
		UpstreamAddr:  n.UpstreamAddr,
		Enabled:       n.Enabled,
		Status:        n.Status,
		LastMessage:   n.LastMessage,
		LastCheckedAt: n.LastCheckedAt,
		ClientCount:   clientCount,
	}
	if ServerShared != nil {
		if srv, ok := ServerShared.Get(n.ServerID); ok && srv != nil {
			snap := srv.RuntimeSnapshot()
			v.CountryCode = strings.ToUpper(snap.CountryCode)
			v.Online = snap.Reporting || srv.GetTaskStream() != nil
			if snap.Host != nil {
				v.AgentVersion = snap.Host.Version
				v.VersionOK = SupportsRelayAgentVersion(snap.Host.Version)
			}
		}
	}
	return v
}

func (ar *AgentRelayClass) countRelayClients(nodeID uint64) int {
	var cnt int64
	if DB != nil {
		DB.Model(&model.AgentRelayRoute{}).Where("relay_node_id = ?", nodeID).Count(&cnt)
	}
	return int(cnt)
}

func (ar *AgentRelayClass) UpsertNode(ctx context.Context, form model.AgentRelayNodeForm) (model.AgentRelayNodeView, error) {
	if DB == nil || ServerShared == nil {
		return model.AgentRelayNodeView{}, errors.New("服务端未就绪")
	}
	if form.ServerID == 0 {
		return model.AgentRelayNodeView{}, errors.New("请选择一台服务器作为中转节点")
	}
	srv, ok := ServerShared.Get(form.ServerID)
	if !ok || srv == nil {
		return model.AgentRelayNodeView{}, errors.New("所选服务器不存在")
	}
	snap := srv.RuntimeSnapshot()
	if snap.Host != nil && strings.Contains(strings.ToLower(snap.Host.Platform), "windows") {
		return model.AgentRelayNodeView{}, errors.New("暂仅支持 Linux 服务器作为中转节点")
	}

	// Prevent chained relay loops: a node routed through another relay cannot become a relay.
	var existingRoute model.AgentRelayRoute
	if err := DB.Where("server_id = ? AND relay_node_id IS NOT NULL", form.ServerID).First(&existingRoute).Error; err == nil {
		return model.AgentRelayNodeView{}, errors.New("该节点当前正通过其他中转机连接，请先将其切回直连后再设为中转节点")
	}

	port := form.ListenPort
	if port == 0 {
		port = 20070
	}
	if port < 1 || port > 65535 {
		return model.AgentRelayNodeView{}, errors.New("监听端口必须在 1 到 65535 之间")
	}
	rawHost := strings.TrimSpace(form.PublicHost)
	if rawHost == "" && srv.GeoIP != nil {
		if srv.GeoIP.IP.IPv4Addr != "" {
			rawHost = srv.GeoIP.IP.IPv4Addr
		} else {
			rawHost = srv.GeoIP.IP.IPv6Addr
		}
	}
	cleanHost, err := validateRelayHost(rawHost)
	if err != nil {
		return model.AgentRelayNodeView{}, fmt.Errorf("对外连接地址无效：%w", err)
	}
	mode, err := normalizeRelayMode(form.Mode)
	if err != nil {
		return model.AgentRelayNodeView{}, err
	}
	rawUp := strings.TrimSpace(form.UpstreamAddr)
	if rawUp == "" {
		rawUp, _ = defaultDirectEndpoint()
	}
	cleanUp, err := validateRelayHostPort(rawUp)
	if err != nil {
		return model.AgentRelayNodeView{}, fmt.Errorf("上游母鸡地址无效：%w", err)
	}

	var node model.AgentRelayNode
	err = DB.Where("server_id = ?", form.ServerID).First(&node).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		node = model.AgentRelayNode{
			ServerID: form.ServerID,
			Status:   model.RelayNodeStatusIdle,
			Enabled:  true,
		}
	} else if err != nil {
		return model.AgentRelayNodeView{}, err
	}

	node.ListenPort = port
	node.PublicHost = cleanHost
	node.Mode = mode
	node.UpstreamAddr = cleanUp
	node.Enabled = true

	if err := DB.Save(&node).Error; err != nil {
		return model.AgentRelayNodeView{}, err
	}

	shouldDeploy := form.Deploy == nil || *form.Deploy
	if shouldDeploy {
		return ar.DeployNode(ctx, node.ID)
	}
	return ar.buildNodeView(&node, ar.countRelayClients(node.ID)), nil
}

func (ar *AgentRelayClass) getNode(nodeID uint64) (*model.AgentRelayNode, error) {
	if DB == nil {
		return nil, errors.New("数据库未就绪")
	}
	var node model.AgentRelayNode
	if err := DB.First(&node, nodeID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.New("中转节点不存在")
		}
		return nil, err
	}
	return &node, nil
}

func (ar *AgentRelayClass) DeployNode(ctx context.Context, nodeID uint64) (model.AgentRelayNodeView, error) {
	node, err := ar.getNode(nodeID)
	if err != nil {
		return model.AgentRelayNodeView{}, err
	}
	if ServerShared == nil || AIOpsShared == nil {
		return model.AgentRelayNodeView{}, errors.New("服务端未就绪")
	}
	srv, ok := ServerShared.Get(node.ServerID)
	if !ok || srv == nil {
		return model.AgentRelayNodeView{}, errors.New("中转节点对应的服务器不存在")
	}
	if srv.GetTaskStream() == nil {
		return model.AgentRelayNodeView{}, errors.New("中转节点当前离线，无法下发部署指令")
	}
	snap := srv.RuntimeSnapshot()
	if snap.Host != nil && !SupportsRelayAgentVersion(snap.Host.Version) {
		msg := fmt.Sprintf("该节点 Agent 版本为 %s，需先在服务器列表一键升级到 %s 及以上", snap.Host.Version, model.MinRelayAgentVersion)
		now := time.Now()
		node.Status = model.RelayNodeStatusError
		node.LastMessage = msg
		node.LastCheckedAt = &now
		_ = DB.Save(node).Error
		return ar.buildNodeView(node, ar.countRelayClients(node.ID)), errors.New(msg)
	}

	script := buildRelayNodeDeployScript(node.ListenPort, node.UpstreamAddr, node.Mode)
	AIOpsShared.RecordPanelAdminActivity(srv.ID, "中转路由面板", fmt.Sprintf("部署中转服务 :%d (%s) -> %s", node.ListenPort, node.Mode, node.UpstreamAddr))

	cmdCtx, cancel := context.WithTimeout(ctx, relayCmdTimeout)
	out, okExec, cmdErr := AIOpsShared.DispatchAgentCommand(cmdCtx, srv, wrapCommandForAgent(srv, script))
	cancel()

	now := time.Now()
	node.LastCheckedAt = &now
	if cmdErr != nil || !okExec || !strings.Contains(out, "RELAY_OK|") {
		msg := strings.TrimSpace(out)
		if cmdErr != nil {
			msg = cmdErr.Error()
		}
		if msg == "" {
			msg = "中转服务部署失败"
		}
		if len(msg) > 400 {
			msg = msg[:400] + "..."
		}
		node.Status = model.RelayNodeStatusError
		node.LastMessage = msg
		_ = DB.Save(node).Error
		return ar.buildNodeView(node, ar.countRelayClients(node.ID)), errors.New(msg)
	}

	fwNote := "未检测到 ufw/firewalld"
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "RELAY_OK|") {
			for _, part := range strings.Split(strings.TrimSpace(line), "|") {
				if strings.HasPrefix(part, "fw=") {
					fwNote = strings.TrimPrefix(part, "fw=")
				}
				if pin, ok := strings.CutPrefix(part, "pin="); ok && (pin == "" || relayPinRE.MatchString(pin)) {
					node.CertPin = pin
				}
			}
		}
	}
	node.Enabled = true
	node.Status = model.RelayNodeStatusActive
	node.LastMessage = fmt.Sprintf("运行中，监听 :%d (%s) -> %s（防火墙：%s；若云厂商有安全组请同步放行）", node.ListenPort, node.Mode, node.UpstreamAddr, fwNote)
	_ = DB.Save(node).Error
	return ar.buildNodeView(node, ar.countRelayClients(node.ID)), nil
}

func (ar *AgentRelayClass) CheckNode(ctx context.Context, nodeID uint64) (model.AgentRelayNodeView, error) {
	node, err := ar.getNode(nodeID)
	if err != nil {
		return model.AgentRelayNodeView{}, err
	}
	if ServerShared == nil || AIOpsShared == nil {
		return model.AgentRelayNodeView{}, errors.New("服务端未就绪")
	}
	srv, ok := ServerShared.Get(node.ServerID)
	if !ok || srv == nil || srv.GetTaskStream() == nil {
		return ar.buildNodeView(node, ar.countRelayClients(node.ID)), errors.New("中转节点当前离线，无法检测")
	}
	script := buildRelayNodeCheckScript(node.ListenPort)
	cmdCtx, cancel := context.WithTimeout(ctx, relayCmdTimeout)
	out, okExec, cmdErr := AIOpsShared.DispatchAgentCommand(cmdCtx, srv, wrapCommandForAgent(srv, script))
	cancel()

	now := time.Now()
	node.LastCheckedAt = &now
	if cmdErr != nil {
		node.Status = model.RelayNodeStatusError
		node.LastMessage = "检测超时或失败：" + cmdErr.Error()
	} else if okExec && strings.Contains(out, "RELAY_CHECK_OK") {
		node.Status = model.RelayNodeStatusActive
		node.LastMessage = fmt.Sprintf("检测正常，nezha-relay 正在监听 :%d", node.ListenPort)
	} else {
		detail := strings.TrimSpace(out)
		if len(detail) > 260 {
			detail = detail[:260] + "..."
		}
		if detail == "" {
			detail = "nezha-relay 未运行"
		}
		if !node.Enabled {
			node.Status = model.RelayNodeStatusStopped
		} else {
			node.Status = model.RelayNodeStatusError
		}
		node.LastMessage = detail
	}
	_ = DB.Save(node).Error
	return ar.buildNodeView(node, ar.countRelayClients(node.ID)), nil
}

func (ar *AgentRelayClass) StopNode(ctx context.Context, nodeID uint64, remove, force bool) (model.AgentRelayNodeView, error) {
	node, err := ar.getNode(nodeID)
	if err != nil {
		return model.AgentRelayNodeView{}, err
	}
	if cnt := ar.countRelayClients(node.ID); cnt > 0 && !force {
		return ar.buildNodeView(node, cnt), fmt.Errorf("仍有 %d 台服务器挂载在该中转节点上，请先切回直连（或使用强制操作）", cnt)
	}
	if ServerShared != nil && AIOpsShared != nil {
		if srv, ok := ServerShared.Get(node.ServerID); ok && srv != nil && srv.GetTaskStream() != nil {
			action := "停止中转服务"
			if remove {
				action = "卸载并清理中转服务"
			}
			AIOpsShared.RecordPanelAdminActivity(srv.ID, "中转路由面板", action)
			cmdCtx, cancel := context.WithTimeout(ctx, relayCmdTimeout)
			_, _, _ = AIOpsShared.DispatchAgentCommand(cmdCtx, srv, wrapCommandForAgent(srv, buildRelayNodeStopScript(remove)))
			cancel()
		}
	}
	if remove {
		if err := DB.Model(&model.AgentRelayRoute{}).Where("relay_node_id = ?", node.ID).Updates(map[string]any{
			"relay_node_id": nil,
			"status":        model.RelayRouteStatusPending,
			"last_message":  "原中转节点已被强制移除，请重新分配或待上线切回直连",
		}).Error; err != nil {
			return model.AgentRelayNodeView{}, err
		}
		ar.MarkPendingRoutesDirty()
		if err := DB.Delete(node).Error; err != nil {
			return model.AgentRelayNodeView{}, err
		}
		return model.AgentRelayNodeView{ID: node.ID, ServerID: node.ServerID}, nil
	}
	now := time.Now()
	node.Enabled = false
	node.Status = model.RelayNodeStatusStopped
	node.LastMessage = "已停止 nezha-relay 服务"
	node.LastCheckedAt = &now
	_ = DB.Save(node).Error
	return ar.buildNodeView(node, ar.countRelayClients(node.ID)), nil
}

type haFallbackSpec struct {
	Server      string
	TLS         bool
	InsecureTLS bool
	Standby     bool
	CertPin     string
}

type clientTargetParams struct {
	server           string
	tls              bool
	insecureTLS      bool
	disableUDP       bool
	fallbackServer   string
	fallbackTLS      bool
	fallbackInsecure bool
	certPin          string
	fallbackPin      string
	fallbackServers  []haFallbackSpec
	wantDirect       bool
	relayNode        *model.AgentRelayNode
	summary          string
}

// BuildFailoverPoolForServer constructs the ordered multi-relay + standby
// failover list for a given server, excluding its own primary endpoint and
// excluding the server itself if it is a relay node.
func (ar *AgentRelayClass) BuildFailoverPoolForServer(serverID uint64, primaryEndpoint string) []haFallbackSpec {
	directAddr, directTLS := defaultDirectEndpoint()
	seen := map[string]struct{}{}
	if p := strings.ToLower(strings.TrimSpace(primaryEndpoint)); p != "" {
		seen[p] = struct{}{}
	}
	out := make([]haFallbackSpec, 0, 4)
	add := func(spec haFallbackSpec) {
		clean, err := validateRelayHostPort(spec.Server)
		if err != nil {
			return
		}
		spec.Server = clean
		key := strings.ToLower(spec.Server)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, spec)
	}

	// Append all enabled & active relay nodes FIRST (excluding this server itself)
	// so relay-routed nodes (e.g. Mainland China servers whose direct route to Primary
	// is lossy/blackholed) try other healthy relays before falling back to direct master.
	if DB != nil {
		var nodes []model.AgentRelayNode
		if err := DB.Where("enabled = ? AND status = ?", true, model.RelayNodeStatusActive).Order("id ASC").Find(&nodes).Error; err == nil {
			for _, n := range nodes {
				if n.ServerID == serverID {
					continue
				}
				ep := net.JoinHostPort(n.PublicHost, strconv.Itoa(n.ListenPort))
				useTLS := n.Mode == model.RelayModeTLS
				add(haFallbackSpec{
					Server:      ep,
					TLS:         useTLS,
					InsecureTLS: useTLS,
					Standby:     false,
					CertPin:     n.CertPin,
				})
			}
		}
	}

	// If primary is a relay (not direct), keep direct master as secondary fallback after other relays
	if !strings.EqualFold(strings.TrimSpace(primaryEndpoint), strings.TrimSpace(directAddr)) {
		add(haFallbackSpec{Server: directAddr, TLS: directTLS})
	}

	// Append Standby emergency dashboard last so relays are tried before failing over to Standby
	if Conf != nil && strings.TrimSpace(Conf.HA.StandbyAgentEndpoint) != "" {
		add(haFallbackSpec{
			Server:      strings.TrimSpace(Conf.HA.StandbyAgentEndpoint),
			TLS:         Conf.HA.StandbyAgentTLS,
			InsecureTLS: Conf.HA.StandbyAgentInsecure,
			Standby:     true,
		})
	}
	return out
}

func formatFallbackServersYAML(specs []haFallbackSpec) string {
	if len(specs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("fallback_servers:\n")
	for _, s := range specs {
		fmt.Fprintf(&b, "  - server: %q\n", s.Server)
		if s.TLS {
			b.WriteString("    tls: true\n")
		}
		if s.InsecureTLS {
			b.WriteString("    insecure_tls: true\n")
		}
		if s.Standby {
			b.WriteString("    standby: true\n")
		}
		if relayPinRE.MatchString(s.CertPin) {
			fmt.Fprintf(&b, "    cert_pin: %q\n", s.CertPin)
		}
	}
	return b.String()
}

func (ar *AgentRelayClass) resolveClientTarget(serverID uint64, relayNodeID *uint64) (clientTargetParams, error) {
	directAddr, directTLS, err := checkedDirectEndpoint()
	if err != nil {
		return clientTargetParams{}, err
	}
	if relayNodeID == nil || *relayNodeID == 0 {
		pool := ar.BuildFailoverPoolForServer(serverID, directAddr)
		p := clientTargetParams{
			server:          directAddr,
			tls:             directTLS,
			fallbackServers: pool,
			wantDirect:      true,
			summary:         fmt.Sprintf("直连母鸡 %s", directAddr),
		}
		if len(pool) > 0 {
			p.fallbackServer = pool[0].Server
			p.fallbackTLS = pool[0].TLS
			p.fallbackInsecure = pool[0].InsecureTLS
			p.fallbackPin = pool[0].CertPin
		}
		return p, nil
	}
	node, err := ar.getNode(*relayNodeID)
	if err != nil {
		return clientTargetParams{}, err
	}
	if node.ServerID == serverID {
		return clientTargetParams{}, errors.New("不能把服务器自身设为自己的中转节点")
	}
	var selfRelay model.AgentRelayNode
	if err := DB.Where("server_id = ?", serverID).First(&selfRelay).Error; err == nil {
		return clientTargetParams{}, errors.New("该服务器本身已是中转节点，为防止环路与链式雪崩请保持其直连母鸡")
	}
	endpoint := net.JoinHostPort(node.PublicHost, strconv.Itoa(node.ListenPort))
	p := clientTargetParams{
		server:          endpoint,
		fallbackServer:  directAddr,
		fallbackTLS:     directTLS,
		fallbackServers: ar.BuildFailoverPoolForServer(serverID, endpoint),
		wantDirect:      false,
		relayNode:       node,
	}
	if node.Mode == model.RelayModeTLS {
		p.tls = true
		p.insecureTLS = true
		p.disableUDP = true
		p.certPin = node.CertPin
		p.summary = fmt.Sprintf("经由 %s (%s · TLS 加密)", serverDisplayName(node.ServerID), endpoint)
	} else {
		p.tls = false
		p.insecureTLS = false
		p.disableUDP = false
		p.summary = fmt.Sprintf("经由 %s (%s · TCP+UDP)", serverDisplayName(node.ServerID), endpoint)
	}
	return p, nil
}

func (ar *AgentRelayClass) ApplyRoute(ctx context.Context, serverID uint64, relayNodeID *uint64) (model.AgentRelayRoute, error) {
	if DB == nil || ServerShared == nil || AIOpsShared == nil {
		return model.AgentRelayRoute{}, errors.New("服务端未就绪")
	}
	srv, ok := ServerShared.Get(serverID)
	if !ok || srv == nil {
		return model.AgentRelayRoute{}, errors.New("目标服务器不存在")
	}
	snap := srv.RuntimeSnapshot()
	if snap.Host != nil && strings.Contains(strings.ToLower(snap.Host.Platform), "windows") {
		return model.AgentRelayRoute{}, errors.New("暂仅支持 Linux 被控机自动切换中转")
	}
	target, err := ar.resolveClientTarget(serverID, relayNodeID)
	if err != nil {
		return model.AgentRelayRoute{}, err
	}
	if !target.wantDirect && (!target.relayNode.Enabled || target.relayNode.Status != model.RelayNodeStatusActive) {
		return model.AgentRelayRoute{}, errors.New("所选中转节点尚未启动或状态异常，请先部署并确认其运行中")
	}

	var route model.AgentRelayRoute
	err = DB.Where("server_id = ?", serverID).First(&route).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		route = model.AgentRelayRoute{ServerID: serverID}
	} else if err != nil {
		return model.AgentRelayRoute{}, err
	}

	var prevRelayIPs map[string]struct{}
	if route.RelayNodeID != nil {
		if prevNode, getErr := ar.getNode(*route.RelayNodeID); getErr == nil {
			prevRelayIPs = ar.knownRelayIPs(prevNode)
		}
	}

	if target.wantDirect {
		route.RelayNodeID = nil
	} else {
		id := target.relayNode.ID
		route.RelayNodeID = &id
	}

	if srv.GetTaskStream() == nil {
		route.Status = model.RelayRouteStatusPending
		route.PendingNonce = ""
		route.LastMessage = fmt.Sprintf("目标当前离线，已排队（%s），下次连上 TCP 控制通道时将自动下发；也可点击「复制手动命令」在 SSH 里立即切换", target.summary)
		_ = DB.Save(&route).Error
		ar.MarkPendingRoutesDirty()
		return route, nil
	}

	ar.stateMu.Lock()
	if _, busy := ar.inflight[serverID]; busy {
		ar.stateMu.Unlock()
		return route, errors.New("该服务器正在执行一次路线切换，请稍候")
	}
	nonce, err := randomRelayNonce()
	if err != nil {
		ar.stateMu.Unlock()
		return route, err
	}
	var expectedIPs map[string]struct{}
	if !target.wantDirect {
		expectedIPs = ar.knownRelayIPs(target.relayNode)
	}
	sw := &relayInflightSwitch{
		nonce:            nonce,
		wantDirect:       target.wantDirect,
		expectedIPs:      expectedIPs,
		previousRelayIPs: prevRelayIPs,
		ackCh:            make(chan string, 1),
	}
	ar.inflight[serverID] = sw
	ar.stateMu.Unlock()

	clearInflight := func() {
		ar.stateMu.Lock()
		if cur, ok := ar.inflight[serverID]; ok && cur == sw {
			delete(ar.inflight, serverID)
		}
		ar.stateMu.Unlock()
	}

	script := buildClientRouteSwitchScript(target, nonce, false)
	AIOpsShared.RecordPanelAdminActivity(srv.ID, "中转路由面板", fmt.Sprintf("切换线路 -> %s", target.summary))

	cmdCtx, cancel := context.WithTimeout(ctx, relayCmdTimeout)
	out, okExec, cmdErr := AIOpsShared.DispatchAgentCommand(cmdCtx, srv, wrapCommandForAgent(srv, script))
	cancel()

	if cmdErr != nil || !okExec || !strings.Contains(out, "ROUTE_SWITCH_DISPATCHED|") {
		clearInflight()
		msg := strings.TrimSpace(out)
		if cmdErr != nil {
			msg = cmdErr.Error()
		}
		if idx := strings.Index(msg, "ROUTE_PREFLIGHT_FAIL="); idx >= 0 {
			msg = strings.TrimSpace(msg[idx+len("ROUTE_PREFLIGHT_FAIL="):])
		} else if idx := strings.Index(msg, "ROUTE_ERR="); idx >= 0 {
			msg = strings.TrimSpace(msg[idx+len("ROUTE_ERR="):])
		}
		if len(msg) > 360 {
			msg = msg[:360] + "..."
		}
		if msg == "" {
			msg = "下发切换脚本失败（未修改原配置）"
		}
		route.Status = model.RelayRouteStatusError
		route.PendingNonce = ""
		route.LastMessage = msg
		_ = DB.Save(&route).Error
		return route, errors.New(msg)
	}

	route.Status = model.RelayRouteStatusSwitching
	route.PendingNonce = nonce
	route.LastMessage = fmt.Sprintf("已通过预检并触发重启（%s），等待 %d 秒内从新路线重连确认...", target.summary, relayWatchdogSeconds)
	_ = DB.Save(&route).Error

	go ar.waitForSwitchConfirm(serverID, sw, target.summary)
	return route, nil
}

func (ar *AgentRelayClass) waitForSwitchConfirm(serverID uint64, sw *relayInflightSwitch, summary string) {
	defer func() {
		ar.stateMu.Lock()
		if cur, ok := ar.inflight[serverID]; ok && cur == sw {
			delete(ar.inflight, serverID)
		}
		ar.stateMu.Unlock()
	}()

	select {
	case confirmedIP := <-sw.ackCh:
		now := time.Now()
		status := model.RelayRouteStatusActive
		if sw.wantDirect {
			status = model.RelayRouteStatusDirect
		}
		_ = DB.Model(&model.AgentRelayRoute{}).
			Where("server_id = ? AND pending_nonce = ?", serverID, sw.nonce).
			Updates(map[string]any{
				"status":          status,
				"pending_nonce":   "",
				"last_applied_at": &now,
				"last_message":    fmt.Sprintf("已确认生效：%s（入站 IP：%s）", summary, confirmedIP),
			}).Error
		log.Printf("NEZHA>> agent-relay server=%d confirmed (%s) via %s", serverID, summary, confirmedIP)
	case <-time.After(relaySwitchVerifyTimeout):
		_ = DB.Model(&model.AgentRelayRoute{}).
			Where("server_id = ? AND pending_nonce = ?", serverID, sw.nonce).
			Updates(map[string]any{
				"status":        model.RelayRouteStatusRolledBack,
				"pending_nonce": "",
				"last_message":  fmt.Sprintf("超过 %d 秒未收到新路线（%s）重连确认，被控机看门狗已自动回滚到原配置", relayWatchdogSeconds, summary),
			}).Error
		log.Printf("NEZHA>> agent-relay server=%d rolled back (%s): timeout", serverID, summary)
	}
}

func (ar *AgentRelayClass) ClearRouteRecord(serverID uint64) error {
	if DB == nil {
		return errors.New("数据库未就绪")
	}
	return DB.Where("server_id = ?", serverID).Delete(&model.AgentRelayRoute{}).Error
}

func (ar *AgentRelayClass) BuildManualScript(serverID uint64, relayNodeID *uint64) (model.AgentRelayManualScript, error) {
	if DB == nil || ServerShared == nil {
		return model.AgentRelayManualScript{}, errors.New("服务端未就绪")
	}
	if _, ok := ServerShared.Get(serverID); !ok {
		return model.AgentRelayManualScript{}, errors.New("目标服务器不存在")
	}
	target, err := ar.resolveClientTarget(serverID, relayNodeID)
	if err != nil {
		return model.AgentRelayManualScript{}, err
	}
	raw := buildClientRouteSwitchScript(target, "", true)
	wrapped := "bash -euo pipefail <<'EOF'\n" + strings.TrimSpace(raw) + "\nEOF"
	return model.AgentRelayManualScript{
		ServerID: serverID,
		Summary:  target.summary,
		Endpoint: target.server,
		Script:   wrapped,
	}, nil
}

func buildRelayNodeDeployScript(port int, upstream, mode string) string {
	udpRule := ""
	if mode == model.RelayModeTCPUDP {
		udpRule = "yes"
	}
	return fmt.Sprintf(`set -eu
PORT='%d'
UPSTREAM='%s'
MODE='%s'
UDP_RULE='%s'
CERT_DIR='/opt/nezha/relay'

PID="$(pidof nezha-agent 2>/dev/null | awk '{print $1}' || true)"
BIN=""
if [ -n "$PID" ] && [ -r "/proc/$PID/exe" ]; then
  BIN="$(readlink -f "/proc/$PID/exe" 2>/dev/null || true)"
fi
case "$BIN" in
  *" (deleted)") BIN="${BIN%% (deleted)}" ;;
esac
if [ -z "$BIN" ] || [ ! -x "$BIN" ]; then
  BIN="/opt/nezha/agent/nezha-agent"
fi
if [ ! -x "$BIN" ]; then
  echo "RELAY_ERR=未找到 nezha-agent 可执行文件"
  exit 1
fi
if ! "$BIN" relay --help >/dev/null 2>&1; then
  echo "RELAY_ERR=当前 Agent 不支持 relay 子命令，请先在服务器列表一键升级到 2.12.0-custom.2 及以上"
  exit 1
fi
mkdir -p "$CERT_DIR"
chmod 0700 "$CERT_DIR"

if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  cat > /etc/systemd/system/nezha-relay.service <<UNIT
[Unit]
Description=Nezha Agent Relay Forwarder
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
ExecStart=${BIN} relay --listen :${PORT} --upstream ${UPSTREAM} --mode ${MODE} --cert-dir ${CERT_DIR}
Restart=always
RestartSec=3
LimitNOFILE=65535

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload
  systemctl enable nezha-relay >/dev/null 2>&1 || true
  systemctl restart nezha-relay
  i=0
  while [ "$i" -lt 10 ]; do
    if systemctl is-active --quiet nezha-relay; then
      break
    fi
    sleep 0.3 2>/dev/null || sleep 1
    i=$((i + 1))
  done
  if ! systemctl is-active --quiet nezha-relay; then
    echo "RELAY_ERR=nezha-relay 启动失败：$(journalctl -u nezha-relay -n 6 --no-pager -o cat 2>/dev/null | tr '\n' ' ')"
    exit 1
  fi
elif command -v rc-service >/dev/null 2>&1 && [ -d /etc/init.d ]; then
  cat > /etc/init.d/nezha-relay <<INIT
#!/sbin/openrc-run
name="nezha-relay"
description="Nezha Agent Relay Forwarder"
command="${BIN}"
command_args="relay --listen :${PORT} --upstream ${UPSTREAM} --mode ${MODE} --cert-dir ${CERT_DIR}"
command_background=true
pidfile="/run/nezha-relay.pid"
depend() {
  need net
}
INIT
  chmod 0755 /etc/init.d/nezha-relay
  rc-update add nezha-relay default >/dev/null 2>&1 || true
  rc-service nezha-relay restart
  sleep 1
  if ! rc-service nezha-relay status >/dev/null 2>&1; then
    echo "RELAY_ERR=OpenRC nezha-relay 启动失败"
    exit 1
  fi
else
  echo "RELAY_ERR=未检测到 systemd 或 OpenRC，无法自动托管 nezha-relay 服务"
  exit 1
fi

FW_NOTE="未检测到已启用的 ufw/firewalld"
if command -v ufw >/dev/null 2>&1 && ufw status 2>/dev/null | grep -qi 'Status: active'; then
  ufw allow "${PORT}/tcp" >/dev/null 2>&1 || true
  [ -n "$UDP_RULE" ] && ufw allow "${PORT}/udp" >/dev/null 2>&1 || true
  FW_NOTE="已通过 ufw 放行 ${PORT}"
elif command -v firewall-cmd >/dev/null 2>&1 && firewall-cmd --state >/dev/null 2>&1; then
  firewall-cmd --permanent --add-port="${PORT}/tcp" >/dev/null 2>&1 || true
  [ -n "$UDP_RULE" ] && firewall-cmd --permanent --add-port="${PORT}/udp" >/dev/null 2>&1 || true
  firewall-cmd --reload >/dev/null 2>&1 || true
  FW_NOTE="已通过 firewalld 放行 ${PORT}"
fi

if command -v ss >/dev/null 2>&1; then
  if ! ss -tln 2>/dev/null | grep -qE "[:.]${PORT}[[:space:]]"; then
    echo "RELAY_ERR=服务已启动但未检测到 TCP :${PORT} 监听"
    exit 1
  fi
fi

PIN=""
if [ "$MODE" = "tls" ]; then
  i=0
  while [ ! -s "$CERT_DIR/cert.sha256" ] && [ "$i" -lt 3 ]; do sleep 1; i=$((i + 1)); done
fi
if [ "$MODE" = "tls" ] && [ -r "$CERT_DIR/cert.sha256" ]; then
  PIN="$(tr -cd '0-9a-f' < "$CERT_DIR/cert.sha256" | head -c 64)"
fi
echo "RELAY_OK|listen=:${PORT}|mode=${MODE}|pin=${PIN}|fw=${FW_NOTE}"
`, port, upstream, mode, udpRule)
}

func buildRelayNodeCheckScript(port int) string {
	return fmt.Sprintf(`set -u
PORT='%d'
ACTIVE=0
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  if systemctl is-active --quiet nezha-relay; then ACTIVE=1; fi
elif command -v rc-service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-relay ]; then
  if rc-service nezha-relay status >/dev/null 2>&1; then ACTIVE=1; fi
fi
if [ "$ACTIVE" -ne 1 ]; then
  echo "RELAY_CHECK_DOWN: nezha-relay 服务未运行"
  exit 1
fi
if command -v ss >/dev/null 2>&1 && ! ss -tln 2>/dev/null | grep -qE "[:.]${PORT}[[:space:]]"; then
  echo "RELAY_CHECK_DOWN: 服务运行中但未监听 TCP :${PORT}"
  exit 1
fi
echo "RELAY_CHECK_OK|port=${PORT}"
`, port)
}

func buildRelayNodeStopScript(remove bool) string {
	rmBlock := ""
	if remove {
		rmBlock = "rm -f /etc/systemd/system/nezha-relay.service /etc/init.d/nezha-relay\nrm -rf /opt/nezha/relay\n"
	}
	return fmt.Sprintf(`set -u
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl stop nezha-relay >/dev/null 2>&1 || true
  systemctl disable nezha-relay >/dev/null 2>&1 || true
fi
if command -v rc-service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-relay ]; then
  rc-service nezha-relay stop >/dev/null 2>&1 || true
  rc-update del nezha-relay default >/dev/null 2>&1 || true
fi
%sif command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl daemon-reload >/dev/null 2>&1 || true
fi
echo "RELAY_STOP_OK"
`, rmBlock)
}

func buildClientRouteSwitchScript(p clientTargetParams, nonce string, manual bool) string {
	targetHost, targetPort, _ := net.SplitHostPort(p.server)
	boolStr := func(b bool) string {
		if b {
			return "true"
		}
		return "false"
	}

	var tail string
	if manual {
		tail = `cp -af "$CFG" "${CFG}.relay.bak" 2>/dev/null || cp -f "$CFG" "${CFG}.relay.bak"
chmod 0600 "${CFG}.relay.bak" 2>/dev/null || true
write_cfg "$CFG"
if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemctl restart nezha-agent
elif command -v rc-service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-agent ]; then
  rc-service nezha-agent restart
elif command -v service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-agent ]; then
  service nezha-agent restart
else
  echo "ROUTE_ERR=未检测到 systemd/OpenRC，请手动重启 nezha-agent"
  exit 1
fi
echo "ROUTE_MANUAL_OK -> $NEW_SERVER (tls=$NEW_TLS, fallback=${FB_SERVER:-none})"
`
	} else {
		tail = fmt.Sprintf(`NONCE='%s'
BAK="${CFG}.relay.bak.${NONCE}"
WD="/tmp/.nezha-relay-wd.${NONCE}.sh"
READY="/tmp/.nezha-relay-ready.${NONCE}"
ACK="/tmp/.nezha-relay-ack.${NONCE}"
cp -af "$CFG" "$BAK" 2>/dev/null || cp -f "$CFG" "$BAK"
chmod 0600 "$BAK" 2>/dev/null || true
rm -f "$READY" "$ACK" "$WD"
write_cfg "$CFG"
cat > "$WD" <<'WATCHDOG'
#!/bin/sh
NONCE="$1"
CFG="$2"
BAK="$3"
READY="$4"
WAIT_SEC="$5"
ACK="/tmp/.nezha-relay-ack.${NONCE}"
trap "" HUP
touch "$READY"
sleep 1
do_restart() {
  if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
    systemctl restart nezha-agent >/dev/null 2>&1 && return 0
  fi
  if command -v rc-service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-agent ]; then
    rc-service nezha-agent restart >/dev/null 2>&1 && return 0
  fi
  if command -v service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-agent ]; then
    service nezha-agent restart >/dev/null 2>&1 && return 0
  fi
  return 1
}
rollback() {
  if [ -f "$BAK" ]; then
    cp -af "$BAK" "$CFG" 2>/dev/null || cp -f "$BAK" "$CFG"
    chmod 0600 "$CFG" 2>/dev/null || true
  fi
  do_restart || true
  rm -f "$BAK" "$ACK" "$0"
}
if ! do_restart; then
  rollback
  exit 1
fi
i=0
while [ "$i" -lt "$WAIT_SEC" ]; do
  if [ -f "$ACK" ]; then
    rm -f "$ACK" "$BAK" "$0"
    exit 0
  fi
  sleep 1
  i=$((i + 1))
done
rollback
WATCHDOG
chmod 0700 "$WD"
if command -v systemd-run >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemd-run --unit="nezha-relay-sw-${NONCE}" --description="Nezha relay commit-confirmed switch" --collect --no-block /bin/sh "$WD" "$NONCE" "$CFG" "$BAK" "$READY" '%d' >/dev/null 2>&1
elif command -v setsid >/dev/null 2>&1; then
  setsid /bin/sh "$WD" "$NONCE" "$CFG" "$BAK" "$READY" '%d' >/dev/null 2>&1 </dev/null &
else
  nohup /bin/sh "$WD" "$NONCE" "$CFG" "$BAK" "$READY" '%d' >/dev/null 2>&1 </dev/null &
fi
i=0
while [ ! -f "$READY" ] && [ "$i" -lt 40 ]; do
  sleep 0.05 2>/dev/null || sleep 1
  i=$((i + 1))
done
rm -f "$READY"
echo "ROUTE_SWITCH_DISPATCHED|${NONCE}"
`, nonce, relayWatchdogSeconds, relayWatchdogSeconds, relayWatchdogSeconds)
	}

	fallbackBlock := formatFallbackServersYAML(p.fallbackServers)
	return fmt.Sprintf(`set -eu
NEW_SERVER='%s'
PROBE_HOST='%s'
PROBE_PORT='%s'
NEW_TLS='%s'
NEW_INSECURE='%s'
NEW_DISABLE_UDP='%s'
NEW_PIN='%s'
FB_SERVER='%s'
FB_TLS='%s'
FB_INSECURE='%s'
FB_PIN='%s'
umask 077
FB_LIST_FILE="$(mktemp)"
cat > "$FB_LIST_FILE" <<'FBLIST'
%sFBLIST
trap 'rm -f "$FB_LIST_FILE"' EXIT

CFG=""
if command -v systemctl >/dev/null 2>&1; then
  CFG="$(systemctl cat nezha-agent 2>/dev/null | grep -E 'ExecStart=' | grep -oE -- '-c[ =]+"?[^"[:space:]]+' | head -n1 | sed -E 's/^-c[ =]+"?//' || true)"
fi
if [ -z "$CFG" ] || [ ! -f "$CFG" ]; then
  for p in /opt/nezha/agent/config.yml /etc/nezha-agent/config.yml /opt/nezha/agent/config.yaml; do
    if [ -f "$p" ]; then CFG="$p"; break; fi
  done
fi
if [ -z "$CFG" ] || [ ! -f "$CFG" ]; then
  echo "ROUTE_ERR=未找到 nezha-agent 配置文件"
  exit 1
fi

preflight_ok() {
  if command -v python3 >/dev/null 2>&1; then
    python3 -c 'import socket,sys; s=socket.create_connection((sys.argv[1],int(sys.argv[2])),timeout=3); s.close()' "$PROBE_HOST" "$PROBE_PORT" >/dev/null 2>&1
    return $?
  fi
  if command -v nc >/dev/null 2>&1; then
    nc -z -w 3 "$PROBE_HOST" "$PROBE_PORT" >/dev/null 2>&1
    return $?
  fi
  if command -v timeout >/dev/null 2>&1 && command -v bash >/dev/null 2>&1; then
    timeout 3 bash -c 'exec 3<>"/dev/tcp/$1/$2"; exec 3>&-' _ "$PROBE_HOST" "$PROBE_PORT" >/dev/null 2>&1
    return $?
  fi
  return 0
}
if ! preflight_ok; then
  echo "ROUTE_PREFLIGHT_FAIL=预检失败：被控机无法 TCP 连通 ${NEW_SERVER}（请检查中转机云安全组/防火墙端口），原配置未改动"
  exit 1
fi

write_cfg() {
  target="$1"
  tmp="${target}.relay.tmp.$$"
  awk \
    -v srv="$NEW_SERVER" \
    -v tls="$NEW_TLS" \
    -v ins="$NEW_INSECURE" \
    -v dudp="$NEW_DISABLE_UDP" \
    -v fbs="$FB_SERVER" \
    -v fbt="$FB_TLS" \
    -v fbi="$FB_INSECURE" \
    -v pin="$NEW_PIN" \
    -v fbp="$FB_PIN" \
    '
    function setk(k, v) { print k ": " v; seen[k]=1 }
    function q(v) { return "\"" v "\"" }
    in_fblist {
      if ($0 ~ /^[[:space:]]+-/ || $0 ~ /^[[:space:]]+[a-z_]+:/) next
      in_fblist = 0
    }
    /^[[:space:]]*fallback_servers[[:space:]]*:/ { in_fblist = 1; next }
    /^[[:space:]]*server[[:space:]]*:/ { setk("server", q(srv)); next }
    /^[[:space:]]*tls[[:space:]]*:/ { setk("tls", tls); next }
    /^[[:space:]]*insecure_tls[[:space:]]*:/ { setk("insecure_tls", ins); next }
    /^[[:space:]]*disable_udp_heartbeat[[:space:]]*:/ { setk("disable_udp_heartbeat", dudp); next }
    /^[[:space:]]*fallback_server[[:space:]]*:/ { next }
    /^[[:space:]]*fallback_tls[[:space:]]*:/ { next }
    /^[[:space:]]*fallback_insecure_tls[[:space:]]*:/ { next }
    /^[[:space:]]*(fallback_)?cert_pin[[:space:]]*:/ { next }
    { print }
    END {
      if (pin != "") print "cert_pin: " q(pin)
      if (!seen["server"]) print "server: " q(srv)
      if (!seen["tls"]) print "tls: " tls
      if (!seen["insecure_tls"]) print "insecure_tls: " ins
      if (!seen["disable_udp_heartbeat"]) print "disable_udp_heartbeat: " dudp
      if (fbs != "") {
        print "fallback_server: " q(fbs)
        print "fallback_tls: " fbt
        print "fallback_insecure_tls: " fbi
        if (fbp != "") print "fallback_cert_pin: " q(fbp)
      }
    }
    ' "$target" > "$tmp"
  if [ -s "$FB_LIST_FILE" ]; then
    cat "$FB_LIST_FILE" >> "$tmp"
  fi
  chmod 0600 "$tmp"
  mv -f "$tmp" "$target"
}
%s`, p.server, targetHost, targetPort, boolStr(p.tls), boolStr(p.insecureTLS), boolStr(p.disableUDP), p.certPin, p.fallbackServer, boolStr(p.fallbackTLS), boolStr(p.fallbackInsecure), p.fallbackPin, fallbackBlock, tail)
}

func buildFallbackPoolOnlyUpdateScript(specs []haFallbackSpec) string {
	fbBlock := formatFallbackServersYAML(specs)
	firstServer, firstTLS, firstInsecure, firstPin := "", "false", "false", ""
	if len(specs) > 0 {
		firstServer = specs[0].Server
		firstPin = specs[0].CertPin
		if specs[0].TLS {
			firstTLS = "true"
		}
		if specs[0].InsecureTLS {
			firstInsecure = "true"
		}
	}
	return fmt.Sprintf(`set -eu
FB_SERVER='%s'
FB_TLS='%s'
FB_INSECURE='%s'
FB_PIN='%s'
umask 077
FB_LIST_FILE="$(mktemp)"
cat > "$FB_LIST_FILE" <<'FBLIST'
%sFBLIST
trap 'rm -f "$FB_LIST_FILE"' EXIT

CFG=""
if command -v systemctl >/dev/null 2>&1; then
  CFG="$(systemctl cat nezha-agent 2>/dev/null | grep -E 'ExecStart=' | grep -oE -- '-c[ =]+"?[^"[:space:]]+' | head -n1 | sed -E 's/^-c[ =]+"?//' || true)"
fi
if [ -z "$CFG" ] || [ ! -f "$CFG" ]; then
  for p in /opt/nezha/agent/config.yml /etc/nezha-agent/config.yml /opt/nezha/agent/config.yaml; do
    if [ -f "$p" ]; then CFG="$p"; break; fi
  done
fi
if [ -z "$CFG" ] || [ ! -f "$CFG" ]; then
  echo "HA_FB_ERR=未找到 nezha-agent 配置文件"
  exit 1
fi
cp -af "$CFG" "${CFG}.ha.bak" 2>/dev/null || cp -f "$CFG" "${CFG}.ha.bak"
chmod 0600 "${CFG}.ha.bak" 2>/dev/null || true

TMP="${CFG}.ha.tmp.$$"
awk \
  -v fbs="$FB_SERVER" \
  -v fbt="$FB_TLS" \
  -v fbi="$FB_INSECURE" \
  -v fbp="$FB_PIN" \
  '
  function q(v) { return "\"" v "\"" }
  in_fblist {
    if ($0 ~ /^[[:space:]]+-/ || $0 ~ /^[[:space:]]+[a-z_]+:/) next
    in_fblist = 0
  }
  /^[[:space:]]*fallback_servers[[:space:]]*:/ { in_fblist = 1; next }
  /^[[:space:]]*fallback_server[[:space:]]*:/ { next }
  /^[[:space:]]*fallback_tls[[:space:]]*:/ { next }
  /^[[:space:]]*fallback_insecure_tls[[:space:]]*:/ { next }
  /^[[:space:]]*fallback_cert_pin[[:space:]]*:/ { next }
  { print }
  END {
    if (fbs != "") {
      print "fallback_server: " q(fbs)
      print "fallback_tls: " fbt
      print "fallback_insecure_tls: " fbi
      if (fbp != "") print "fallback_cert_pin: " q(fbp)
    }
  }
  ' "$CFG" > "$TMP"
if [ -s "$FB_LIST_FILE" ]; then
  cat "$FB_LIST_FILE" >> "$TMP"
fi
chmod 0600 "$TMP"
mv -f "$TMP" "$CFG"

# 延迟 1 秒在后台重启 agent，确保本条 RPC 回执先安全返回面板
RESTART_CMD='sleep 1; if command -v systemctl >/dev/null 2>&1 && [ -d /run/systemd/system ]; then systemctl restart nezha-agent; elif command -v rc-service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-agent ]; then rc-service nezha-agent restart; elif command -v service >/dev/null 2>&1 && [ -x /etc/init.d/nezha-agent ]; then service nezha-agent restart; fi'
if command -v systemd-run >/dev/null 2>&1 && [ -d /run/systemd/system ]; then
  systemd-run --collect --no-block /bin/sh -c "$RESTART_CMD" >/dev/null 2>&1 || true
elif command -v setsid >/dev/null 2>&1; then
  setsid /bin/sh -c "$RESTART_CMD" >/dev/null 2>&1 </dev/null &
else
  nohup /bin/sh -c "$RESTART_CMD" >/dev/null 2>&1 </dev/null &
fi
echo "HA_FB_OK"
`, firstServer, firstTLS, firstInsecure, firstPin, fbBlock)
}

// PushFailoverPoolToAll atomically updates fallback_servers on selected (or all
// online Linux) servers without modifying their primary server endpoint.
func (ar *AgentRelayClass) PushFailoverPoolToAll(ctx context.Context, serverIDs []uint64) (model.HAFallbackPushResult, error) {
	if DB == nil || ServerShared == nil || AIOpsShared == nil {
		return model.HAFallbackPushResult{}, errors.New("服务端未就绪")
	}

	var activeNodes []model.AgentRelayNode
	_ = DB.Where("enabled = ? AND status = ?", true, model.RelayNodeStatusActive).Order("id ASC").Find(&activeNodes).Error
	nodeByID := make(map[uint64]model.AgentRelayNode, len(activeNodes))
	relayAddrs := make([]string, 0, len(activeNodes))
	for _, n := range activeNodes {
		nodeByID[n.ID] = n
		relayAddrs = append(relayAddrs, net.JoinHostPort(n.PublicHost, strconv.Itoa(n.ListenPort)))
	}
	standbyAddr := ""
	if Conf != nil {
		standbyAddr = strings.TrimSpace(Conf.HA.StandbyAgentEndpoint)
	}
	if len(relayAddrs) == 0 && standbyAddr == "" {
		return model.HAFallbackPushResult{}, errors.New("尚未配置活跃的中转节点或应急备胎接入地址，无需下发")
	}

	var routes []model.AgentRelayRoute
	_ = DB.Find(&routes).Error
	routeByServer := make(map[uint64]*uint64, len(routes))
	for _, r := range routes {
		if r.RelayNodeID != nil {
			id := *r.RelayNodeID
			routeByServer[r.ServerID] = &id
		}
	}

	directAddr, _, err := checkedDirectEndpoint()
	if err != nil {
		return model.HAFallbackPushResult{}, err
	}
	var targets []*model.Server
	if len(serverIDs) > 0 {
		for _, id := range serverIDs {
			if srv, ok := ServerShared.Get(id); ok && srv != nil {
				targets = append(targets, srv)
			}
		}
	} else {
		list := ServerShared.GetList()
		targets = make([]*model.Server, 0, len(list))
		for _, srv := range list {
			if srv != nil {
				targets = append(targets, srv)
			}
		}
		slices.SortFunc(targets, func(a, b *model.Server) int {
			return cmp.Compare(a.ID, b.ID)
		})
	}

	result := model.HAFallbackPushResult{
		Total:       len(targets),
		StandbyAddr: standbyAddr,
		RelayAddrs:  relayAddrs,
		Items:       make([]model.HAFallbackPushItem, len(targets)),
	}

	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for idx, srv := range targets {
		wg.Add(1)
		go func(i int, s *model.Server) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			item := model.HAFallbackPushItem{
				ServerID:   s.ID,
				ServerName: s.Name,
			}
			snap := s.RuntimeSnapshot()
			if snap.Host != nil && strings.Contains(strings.ToLower(snap.Host.Platform), "windows") {
				item.Skipped = true
				item.Message = "Windows 节点已跳过"
				result.Items[i] = item
				return
			}
			if s.GetTaskStream() == nil {
				item.Skipped = true
				item.Message = "当前离线，未下发"
				result.Items[i] = item
				return
			}

			primaryEndpoint := directAddr
			if rid := routeByServer[s.ID]; rid != nil {
				if rn, ok := nodeByID[*rid]; ok {
					primaryEndpoint = net.JoinHostPort(rn.PublicHost, strconv.Itoa(rn.ListenPort))
				}
			}
			pool := ar.BuildFailoverPoolForServer(s.ID, primaryEndpoint)
			if len(pool) == 0 {
				item.Skipped = true
				item.Message = "无额外备用地址可下发"
				result.Items[i] = item
				return
			}
			for _, ep := range pool {
				label := ep.Server
				if ep.Standby {
					label += " [备胎]"
				}
				item.Endpoints = append(item.Endpoints, label)
			}

			AIOpsShared.RecordPanelAdminActivity(s.ID, "高可用容灾面板", fmt.Sprintf("下发多路备用池（%d 个候选）", len(pool)))
			script := buildFallbackPoolOnlyUpdateScript(pool)
			cmdCtx, cancel := context.WithTimeout(ctx, relayCmdTimeout)
			out, okExec, cmdErr := AIOpsShared.DispatchAgentCommand(cmdCtx, s, wrapCommandForAgent(s, script))
			cancel()

			if cmdErr != nil || !okExec || !strings.Contains(out, "HA_FB_OK") {
				msg := strings.TrimSpace(out)
				if cmdErr != nil {
					msg = cmdErr.Error()
				}
				if msg == "" {
					msg = "下发失败"
				}
				if len(msg) > 220 {
					msg = msg[:220] + "..."
				}
				item.Message = msg
			} else {
				item.Success = true
				item.Message = fmt.Sprintf("已写入 %d 个备用/备胎地址并平滑重载", len(pool))
			}
			result.Items[i] = item
		}(idx, srv)
	}
	wg.Wait()

	for _, it := range result.Items {
		switch {
		case it.Success:
			result.Succeeded++
		case it.Skipped:
			result.Skipped++
		default:
			result.Failed++
		}
	}
	return result, nil
}

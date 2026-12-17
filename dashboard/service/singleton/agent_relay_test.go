package singleton

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/nezhahq/nezha/model"
)

func TestRelayValidatorsAndVersion(t *testing.T) {
	require.True(t, SupportsRelayAgentVersion("2.12.0-custom.2"))
	require.True(t, SupportsRelayAgentVersion("v2.12.0-custom.10"))
	require.True(t, SupportsRelayAgentVersion("2.12.1"))
	require.True(t, SupportsRelayAgentVersion("2.13.0-custom.1"))
	require.False(t, SupportsRelayAgentVersion("2.12.0-custom.1"))
	require.False(t, SupportsRelayAgentVersion("2.12.0"))
	require.False(t, SupportsRelayAgentVersion("2.5.2-custom.1"))
	require.False(t, SupportsRelayAgentVersion(""))

	h, err := validateRelayHost("relay.example.com")
	require.NoError(t, err)
	require.Equal(t, "relay.example.com", h)

	h, err = validateRelayHost("[::ffff:1.2.3.4]")
	require.NoError(t, err)
	require.Equal(t, "1.2.3.4", h)

	for _, bad := range []string{"", "1.2.3.4;rm -rf /", "a'b", "bad host", "http://x.com", "fe80::1%eth0"} {
		_, err := validateRelayHost(bad)
		require.Error(t, err, "host=%q", bad)
	}

	hp, err := validateRelayHostPort("https://nzzz.yp.fyi:20070/")
	require.NoError(t, err)
	require.Equal(t, "nzzz.yp.fyi:20070", hp)

	_, err = validateRelayHostPort("nzzz.yp.fyi:99999")
	require.Error(t, err)

	require.Equal(t, "45.125.45.242", normalizeRelayIP("[::ffff:45.125.45.242]:52592"))
}

func TestRelayConnectingIPTokenAndSourceMatch(t *testing.T) {
	ar := NewAgentRelayClass()
	t1 := ar.RecordConnectingIP(37, "::ffff:1.2.3.4")
	require.Equal(t, "1.2.3.4", ar.GetConnectingIP(37))
	t2 := ar.RecordConnectingIP(37, "5.6.7.8")
	// Stale stream clear must not erase newer stream's IP.
	ar.ClearConnectingIP(37, t1)
	require.Equal(t, "5.6.7.8", ar.GetConnectingIP(37))
	ar.ClearConnectingIP(37, t2)
	require.Empty(t, ar.GetConnectingIP(37))

	swRelay := &relayInflightSwitch{
		wantDirect:  false,
		expectedIPs: map[string]struct{}{"5.6.7.8": {}},
	}
	require.True(t, matchesExpectedRelaySource(swRelay, "::ffff:5.6.7.8"))
	require.False(t, matchesExpectedRelaySource(swRelay, "1.2.3.4"))

	swDirect := &relayInflightSwitch{
		wantDirect:       true,
		previousRelayIPs: map[string]struct{}{"5.6.7.8": {}},
	}
	require.False(t, matchesExpectedRelaySource(swDirect, "5.6.7.8"))
	require.True(t, matchesExpectedRelaySource(swDirect, "45.125.45.242"))
}

func TestRelayScriptGeneration(t *testing.T) {
	deploy := buildRelayNodeDeployScript(20070, "154.16.27.244:20070", model.RelayModeTLS)
	require.Contains(t, deploy, "--listen :${PORT}")
	require.Contains(t, deploy, "MODE='tls'")
	require.Contains(t, deploy, "UDP_RULE=''")
	require.Contains(t, deploy, "systemd")
	require.Contains(t, deploy, "openrc-run")

	nonce := strings.Repeat("a", 32)
	auto := buildClientRouteSwitchScript(clientTargetParams{
		server:         "[2001:db8::1]:20443",
		tls:            true,
		insecureTLS:    true,
		disableUDP:     true,
		fallbackServer: "nzzz.yp.fyi:20070",
	}, nonce, false)
	require.Contains(t, auto, "NEW_SERVER='[2001:db8::1]:20443'")
	require.Contains(t, auto, "PROBE_HOST='2001:db8::1'")
	require.Contains(t, auto, "PROBE_PORT='20443'")
	require.Contains(t, auto, "systemd-run --unit=\"nezha-relay-sw-${NONCE}\"")
	require.Contains(t, auto, "ROUTE_SWITCH_DISPATCHED|${NONCE}")
	require.Contains(t, auto, "|| true")

	manual := buildClientRouteSwitchScript(clientTargetParams{
		server:         "10.0.0.2:20070",
		fallbackServer: "nzzz.yp.fyi:20070",
	}, "", true)
	require.Contains(t, manual, "ROUTE_MANUAL_OK")
	require.NotContains(t, manual, "systemd-run")
}

func TestRelayLoopPreventionAndPendingPromotion(t *testing.T) {
	db, err := gorm.Open(openSQLiteDialector(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&model.AgentRelayNode{}, &model.AgentRelayRoute{}))

	origDB, origSrv, origConf, origAI := DB, ServerShared, Conf, AIOpsShared
	t.Cleanup(func() {
		DB, ServerShared, Conf, AIOpsShared = origDB, origSrv, origConf, origAI
	})
	DB = db
	Conf = &ConfigClass{Config: &model.Config{}}
	Conf.InstallHost = "nzzz.yp.fyi:20070"
	Conf.ListenPort = 20070
	AIOpsShared = &AIOpsClass{}

	sRelay := &model.Server{Common: model.Common{ID: 26}, Name: "Relay26", UUID: "00000000-0000-0000-0000-000000000026"}
	sRelay.GeoIP = &model.GeoIP{IP: model.IP{IPv4Addr: "198.51.100.26"}}
	sClient := &model.Server{Common: model.Common{ID: 37}, Name: "Client37", UUID: "00000000-0000-0000-0000-000000000037"}
	sClient.GeoIP = &model.GeoIP{IP: model.IP{IPv4Addr: "203.0.113.37"}}
	sRelay2 := &model.Server{Common: model.Common{ID: 22}, Name: "Relay22", UUID: "00000000-0000-0000-0000-000000000022"}
	sRelay2.GeoIP = &model.GeoIP{IP: model.IP{IPv4Addr: "198.51.100.22"}}
	model.InitServer(sRelay)
	model.InitServer(sClient)
	model.InitServer(sRelay2)
	ServerShared = &ServerClass{
		class: class[uint64, *model.Server]{
			list: map[uint64]*model.Server{26: sRelay, 37: sClient, 22: sRelay2},
		},
		uuidToID: map[string]uint64{sRelay.UUID: 26, sClient.UUID: 37, sRelay2.UUID: 22},
	}

	ar := NewAgentRelayClass()
	noDeploy := false
	n26, err := ar.UpsertNode(context.Background(), model.AgentRelayNodeForm{
		ServerID: 26, ListenPort: 20070, PublicHost: "198.51.100.26", Mode: "tcp+udp", Deploy: &noDeploy,
	})
	require.NoError(t, err)
	require.Equal(t, "198.51.100.26:20070", n26.Endpoint)

	_, err = ar.UpsertNode(context.Background(), model.AgentRelayNodeForm{
		ServerID: 22, ListenPort: 20070, PublicHost: "198.51.100.22", Mode: "tls", Deploy: &noDeploy,
	})
	require.NoError(t, err)

	// Mark node 26 active in DB for route tests.
	require.NoError(t, db.Model(&model.AgentRelayNode{}).Where("id = ?", n26.ID).Update("status", model.RelayNodeStatusActive).Error)

	// Self-relay rejected.
	_, err = ar.ApplyRoute(context.Background(), 26, &n26.ID)
	require.Error(t, err)
	require.Contains(t, err.Error(), "自身")

	// Chained relay (relay2 -> relay1) rejected.
	_, err = ar.ApplyRoute(context.Background(), 22, &n26.ID)
	require.Error(t, err)
	require.Contains(t, err.Error(), "已是中转节点")

	// Offline client queues as pending.
	rt, err := ar.ApplyRoute(context.Background(), 37, &n26.ID)
	require.NoError(t, err)
	require.Equal(t, model.RelayRouteStatusPending, rt.Status)

	// Cannot delete relay node with active dependent route without force.
	_, err = ar.StopNode(context.Background(), n26.ID, true, false)
	require.Error(t, err)
	require.Contains(t, err.Error(), "仍有 1 台")

	// Cannot promote routed client to relay node.
	_, err = ar.UpsertNode(context.Background(), model.AgentRelayNodeForm{
		ServerID: 37, ListenPort: 20070, Deploy: &noDeploy,
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "先将其切回直连")

	// Reconnecting from the relay IP promotes pending route directly to active.
	ar.checkPendingRouteOnReconnect(37, "198.51.100.26")
	var updated model.AgentRelayRoute
	require.NoError(t, db.Where("server_id = ?", 37).First(&updated).Error)
	require.Equal(t, model.RelayRouteStatusActive, updated.Status)
}

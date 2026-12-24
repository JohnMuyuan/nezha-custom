package controller

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/nezhahq/nezha/cmd/dashboard/controller/waf"
	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

// The dashboard port is reachable without the proxy because agents use it too. A
// direct client must get neither a fresh bucket per forged header nor the
// identity of someone else.
func TestForgedClientAddressDoesNotEscapeRateLimit(t *testing.T) {
	previous := singleton.Conf
	t.Cleanup(func() { singleton.Conf = previous })
	for _, tc := range []struct {
		name, setting, header, peer string
		trusted                     []string
		wantLimited                 bool
	}{
		{"no header configured, direct client", "", "X-Forwarded-For", "198.51.100.7:4000", nil, true},
		{"no header configured, local proxy", "", "X-Forwarded-For", "172.18.0.1:4000", nil, false},
		{"CF header, direct client", "CF-Connecting-IP", "CF-Connecting-IP", "198.51.100.7:4000", nil, true},
		{"CF header, local proxy", "CF-Connecting-IP", "CF-Connecting-IP", "127.0.0.1:4000", nil, false},
		{"CF header, Cloudflare edge", "CF-Connecting-IP", "CF-Connecting-IP", "162.158.1.1:4000", nil, false},
		{"other header, Cloudflare edge", "X-Real-IP", "X-Real-IP", "162.158.1.1:4000", nil, true},
		{"X-Real-IP, configured remote proxy", "X-Real-IP", "X-Real-IP", "203.0.113.9:4000", []string{"203.0.113.0/24"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conf := &model.Config{TrustedProxies: tc.trusted}
			conf.WebRealIPHeader = tc.setting
			singleton.Conf = &singleton.ConfigClass{Config: conf}
			r := gin.New()
			require.NoError(t, r.SetTrustedProxies(singleton.LocalProxyRanges))
			r.Use(waf.RealIp)
			r.GET("/", newIPRateLimiter("t", 0.001, 2).Middleware(), func(c *gin.Context) { c.Status(http.StatusOK) })
			limited := false
			for _, forged := range []string{"8.8.4.1", "8.8.4.2", "8.8.4.3", "8.8.4.4"} {
				req := httptest.NewRequest(http.MethodGet, "/", nil)
				req.RemoteAddr = tc.peer
				req.Header.Set(tc.header, forged)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				limited = limited || w.Code == http.StatusTooManyRequests
			}
			require.Equal(t, tc.wantLimited, limited)
		})
	}
}

func TestPublicInspectionHidesServerLocation(t *testing.T) {
	stored := &model.ServerInspectionPayload{
		ServerID:  1,
		LastError: "dial tcp 203.0.113.5: refused",
		IPQuality: &model.IPQualityReport{IP: "203.0.113.5", IPType: "datacenter"},
		Backhaul: &model.BackhaulReport{Routes: []model.BackhaulRouteItem{{
			ISP: "ct", RouteType: "CN2 GIA", Hops: []string{"10.0.0.1", "203.0.113.1", "203.0.113.2", "59.43.12.7"},
		}}},
	}
	public, err := json.Marshal(publicInspection(stored))
	require.NoError(t, err)
	for _, secret := range []string{"203.0.113.", "10.0.0.1", "59.43.12", "refused"} {
		require.NotContains(t, string(public), secret)
	}
	require.Contains(t, string(public), "CN2 GIA")
	require.Contains(t, string(public), "datacenter")
	require.Contains(t, string(public), "59.43.*.*")
	require.Equal(t, "203.0.113.5", stored.IPQuality.IP, "the shared cache entry must stay intact")
	require.Equal(t, "10.0.0.1", stored.Backhaul.Routes[0].Hops[0])
}

func TestVisibilityKeyFollowsWhatTheViewerMaySee(t *testing.T) {
	require.Equal(t, visibilityKey([]uint64{1, 2}), visibilityKey([]uint64{2, 1}))
	require.NotEqual(t, visibilityKey([]uint64{1, 2}), visibilityKey([]uint64{1}), "hiding a server must leave the cached answer behind")
	require.NotEqual(t, visibilityKey([]uint64{1}, []uint64{2}), visibilityKey([]uint64{1, 2}, nil))
}

func TestQueryCacheSurvivesLeavingCallerAndPanickingRefresh(t *testing.T) {
	gate := newHeavyQuerySemaphore(1, 4, time.Second)
	release, ok := gate.TryAcquire()
	require.True(t, ok)
	cache := newTTLQueryCache[int](4)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	time.AfterFunc(20*time.Millisecond, release)
	got, err := cache.GetOrLoad(gone, "k", time.Minute, 0, gate, func(context.Context) (int, error) { return 7, nil })
	require.NoError(t, err, "callers sharing the load must not inherit the first caller's cancellation")
	require.Equal(t, 7, got)

	now := time.Now()
	cache.nowFn = func() time.Time { return now }
	cache.store("stale", 1, time.Second, time.Hour)
	now = now.Add(time.Minute)
	got, err = cache.GetOrLoad(context.Background(), "stale", time.Second, time.Hour, gate, func(context.Context) (int, error) { panic("query bug") })
	require.NoError(t, err)
	require.Equal(t, 1, got)
	require.Eventually(t, func() bool {
		_, refreshing := cache.refreshing.Load("stale")
		release, free := gate.TryAcquire()
		if free {
			release()
		}
		return !refreshing && free
	}, 5*time.Second, 5*time.Millisecond, "a panicking refresh must return its slot")
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAgentUpgradeChecksumNeverComesFromMirror(t *testing.T) {
	previous := agentUpgradeHTTP
	t.Cleanup(func() { agentUpgradeHTTP = previous; clear(agentUpgradeRelCache) })
	genuine, forged := strings.Repeat("a", 64), strings.Repeat("e", 64)
	for _, withDigest := range []bool{true, false} {
		clear(agentUpgradeRelCache)
		digest := ""
		if withDigest {
			digest = "sha256:" + genuine
		}
		agentUpgradeHTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			body := ""
			switch {
			case r.URL.Host == "mirror.example":
				body = forged + "  nezha-agent_linux_amd64\n"
			case r.URL.Host == "api.github.com":
				body = `{"tag_name":"agent-v2.12.3-custom.1","assets":[
					{"name":"nezha-agent_linux_amd64","browser_download_url":"https://github.com/x/nezha-agent_linux_amd64","digest":"` + digest + `"},
					{"name":"SHA256SUMS.txt","browser_download_url":"https://github.com/x/SHA256SUMS.txt"}]}`
			case r.URL.Host == "github.com":
				body = genuine + "  nezha-agent_linux_amd64\n"
			default:
				return nil, errors.New("unexpected host " + r.URL.Host)
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
		})}
		release, err := fetchAgentUpgradeRelease(context.Background(), "agent-v2.12.3-custom.1", "https://mirror.example/", true)
		require.NoError(t, err)
		require.Equal(t, genuine, release.Assets["amd64"].SHA256)
	}
}

func writeStub(t *testing.T, dir, name, body string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755))
}

// The helper runs detached on the server; run it here against stub commands.
func TestAgentUpgradeHelperRollsBackCrashingBinary(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no POSIX shell")
	}
	script, err := buildAgentUpgradeScript("https://example.com/agent", strings.Repeat("a", 64))
	require.NoError(t, err)
	check := exec.Command(sh, "-n")
	check.Stdin = strings.NewReader(script)
	out, err := check.CombinedOutput()
	require.NoError(t, err, string(out))
	helper := script[strings.Index(script, "RESTART_SH='")+len("RESTART_SH='"):]
	helper = helper[:strings.Index(helper, "\n'\n")]
	// systemd-run expands ${VAR} and $$ in arguments before the shell sees them.
	require.NotContains(t, helper, "${")
	require.NotContains(t, helper, "$$")

	for _, tc := range []struct {
		name, pidof, swapped, want string
	}{
		{"stable", `echo 4242`, "yes", "new"},
		{"never starts", `exit 1`, "yes", "old"},
		{"crash loop", `n=$(cat "$STUB_STATE" 2>/dev/null || echo 1000); n=$((n + 1)); echo $n > "$STUB_STATE"; echo $n`, "yes", "old"},
		{"nothing was replaced", `exit 1`, "no", "new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			bin := filepath.ToSlash(filepath.Join(dir, "nezha-agent"))
			require.NoError(t, os.WriteFile(bin, []byte("new"), 0o755))
			require.NoError(t, os.WriteFile(bin+".bak", []byte("old"), 0o755))
			stubs := t.TempDir()
			writeStub(t, stubs, "sleep", "exit 0")
			writeStub(t, stubs, "pidof", tc.pidof)
			writeStub(t, stubs, "systemctl", `[ "$1" = list-unit-files ] && echo nezha-agent.service; exit 0`)
			cmd := exec.Command(sh, "-c", helper, "_", bin+".ready", bin, "111111", tc.swapped)
			cmd.Env = append(os.Environ(), "PATH="+stubs+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB_STATE="+filepath.ToSlash(filepath.Join(stubs, "state")))
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, string(out))
			got, err := os.ReadFile(bin)
			require.NoError(t, err)
			require.Equal(t, tc.want, string(got))
		})
	}
}

func TestTOTPGuessesAreBoundedPerAccount(t *testing.T) {
	guard := &totpFailureGuard{failures: make(map[uint64][]time.Time)}
	now := time.Now()
	for range totpMaxFailures {
		require.True(t, guard.allow(1, now))
		guard.record(1, false, now)
	}
	require.False(t, guard.allow(1, now), "another source address must not give more guesses")
	require.True(t, guard.allow(2, now))
	require.True(t, guard.allow(1, now.Add(totpFailureWindow)))
	guard.record(1, true, now.Add(totpFailureWindow))
	require.True(t, guard.allow(1, now.Add(totpFailureWindow)))
}

func TestTrustedDeviceNeedsUserVerificationToSkipTOTP(t *testing.T) {
	user := &model.User{TOTPEnabled: true, TOTPSecret: "x"}
	require.False(t, passkeyLoginNeedsTOTP(user, true, true))
	require.True(t, passkeyLoginNeedsTOTP(user, true, false))
	require.True(t, passkeyLoginNeedsTOTP(user, false, true))
	require.False(t, passkeyLoginNeedsTOTP(&model.User{}, false, false))

	var assertion protocol.ParsedCredentialAssertionData
	assertion.Response.AuthenticatorData.Flags = protocol.FlagUserPresent
	require.False(t, assertionVerifiedUser(&assertion))
	assertion.Response.AuthenticatorData.Flags |= protocol.FlagUserVerified
	require.True(t, assertionVerifiedUser(&assertion))
}

func TestStolenSessionCannotEnrolPasskey(t *testing.T) {
	admin := setupPasskeyTestEnv(t)
	require.NoError(t, singleton.DB.Create(&model.JWTSession{KeyID: "fresh", UserID: admin.ID, CreatedAt: time.Now()}).Error)
	require.NoError(t, singleton.DB.Create(&model.JWTSession{KeyID: "old", UserID: admin.ID, CreatedAt: time.Now().Add(-time.Hour)}).Error)
	begin := func(keyID string) error {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "https://nzzz.yp.fyi/api/v1/profile/passkey/register/begin", nil)
		c.Set(model.CtxKeyAuthorizedUser, admin)
		if keyID != "" {
			c.Set(jwtClaimKeyID, keyID)
		}
		_, err := passkeyRegisterBegin(c)
		return err
	}
	require.NoError(t, begin("fresh"))
	require.ErrorContains(t, begin("old"), "15 分钟")
	require.ErrorContains(t, begin(""), "15 分钟")
}

func TestPasswordLoginStaysClosedWhenPasskeyLookupFails(t *testing.T) {
	previous := singleton.DB
	t.Cleanup(func() { singleton.DB = previous })
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	singleton.DB = db // no tables: every query fails
	require.True(t, isPasskeyOnlyActive())
}

func TestPublicHealthTellsNothingAboutTheFleet(t *testing.T) {
	previous := singleton.HAStandbyShared
	t.Cleanup(func() { singleton.HAStandbyShared = previous })
	for _, shared := range []*singleton.HAStandbyClass{nil, singleton.NewHAStandbyClass()} {
		singleton.HAStandbyShared = shared
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		getHAHealth(c)
		require.JSONEq(t, `{"status":"ok","mode":"primary"}`, w.Body.String())
	}
}

func TestOAuth2LoginIsDisabled(t *testing.T) {
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	_, err := oauth2redirect(c)
	require.ErrorContains(t, err, "已关闭")
	_, err = oauth2callback(nil)(c)
	require.ErrorContains(t, err, "已关闭")
}

func TestGinTrustedProxiesFollowsConfiguredTrustedProxies(t *testing.T) {
	previous := singleton.Conf
	t.Cleanup(func() { singleton.Conf = previous })
	singleton.Conf = &singleton.ConfigClass{Config: &model.Config{
		TrustedProxies: []string{"203.0.113.10", "198.51.100.0/24", "not-an-ip"},
	}}
	r := gin.New()
	require.NoError(t, r.SetTrustedProxies(singleton.GinTrustedProxies()))
	var got string
	r.GET("/", func(c *gin.Context) {
		got = c.ClientIP()
		c.Status(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "203.0.113.10:44321"
	req.Header.Set("X-Forwarded-For", "198.18.0.55")
	r.ServeHTTP(httptest.NewRecorder(), req)
	require.Equal(t, "198.18.0.55", got)

	reqUntrusted := httptest.NewRequest(http.MethodGet, "/", nil)
	reqUntrusted.RemoteAddr = "203.0.113.99:44321"
	reqUntrusted.Header.Set("X-Forwarded-For", "198.18.0.55")
	r.ServeHTTP(httptest.NewRecorder(), reqUntrusted)
	require.Equal(t, "203.0.113.99", got)
}

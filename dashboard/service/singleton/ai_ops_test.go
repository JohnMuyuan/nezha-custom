package singleton

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nezhahq/nezha/model"
)

func TestValidateAICommandSafety(t *testing.T) {
	redLineCases := []string{
		"systemctl stop nezha-agent",
		"sudo systemctl restart nezha-agent.service",
		"pkill -9 nezha-agent",
		"rm -rf /opt/nezha/agent",
		"rm -rf /",
		"rm -rf /*",
		"mkfs.ext4 /dev/vda1",
		"dd if=/dev/zero of=/dev/sda bs=1M",
		"shutdown -h now",
		"poweroff",
		"iptables -P INPUT DROP",
		"ip link set eth0 down",
	}
	for _, cmd := range redLineCases {
		if err := ValidateAICommandSafety(cmd, false); err == nil {
			t.Fatalf("expected red-line command %q to be blocked in autonomous mode", cmd)
		}
		if err := ValidateAICommandSafety(cmd, true); err == nil {
			t.Fatalf("expected red-line command %q to be blocked in readOnly mode", cmd)
		}
	}

	autonomousAllowed := []string{
		"systemctl status nezha-agent",
		"cd /opt/apps/caddy && docker compose pull && docker compose up -d",
		"docker restart nginx",
		"docker image prune -f",
		"journalctl --vacuum-size=100M",
		"rm -f /var/log/nginx/old.log",
	}
	for _, cmd := range autonomousAllowed {
		if err := ValidateAICommandSafety(cmd, false); err != nil {
			t.Fatalf("expected safe ops command %q to be allowed in autonomous mode, got: %v", cmd, err)
		}
	}

	readOnlyBlocked := []string{
		"docker restart nginx",
		"cd /opt/apps && docker compose up -d",
		"rm -f /tmp/foo",
		"systemctl restart nginx",
		"apt-get upgrade -y",
	}
	for _, cmd := range readOnlyBlocked {
		if err := ValidateAICommandSafety(cmd, true); err == nil {
			t.Fatalf("expected mutating command %q to be blocked in readOnly mode", cmd)
		}
	}

	readOnlyAllowed := []string{
		"uptime && free -m && df -h",
		"docker ps -a --format '{{.Names}} {{.Status}}'",
		"docker logs --tail 60 caddy",
		"ps -eo pid,user,%cpu,%mem,comm --sort=-%cpu | head -n 15",
		"systemctl status nezha-agent --no-pager",
	}
	for _, cmd := range readOnlyAllowed {
		if err := ValidateAICommandSafety(cmd, true); err != nil {
			t.Fatalf("expected diagnostic command %q to be allowed in readOnly mode, got: %v", cmd, err)
		}
	}
}

func TestNormalizeOpenAIChatURL(t *testing.T) {
	cases := map[string]string{
		"https://api.deepseek.com":                                   "https://api.deepseek.com/v1/chat/completions",
		"https://api.siliconflow.cn/v1/":                             "https://api.siliconflow.cn/v1/chat/completions",
		"https://openrouter.ai/api/v1":                               "https://openrouter.ai/api/v1/chat/completions",
		"https://generativelanguage.googleapis.com/v1beta/openai":    "https://generativelanguage.googleapis.com/v1beta/openai/chat/completions",
		"https://dashscope.aliyuncs.com/compatible-mode/v1":          "https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions",
		"https://my-relay.example.com/v1/chat/completions":           "https://my-relay.example.com/v1/chat/completions",
	}
	for in, want := range cases {
		if got := NormalizeOpenAIChatURL(in); got != want {
			t.Errorf("NormalizeOpenAIChatURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseSmallTriageVerdictAndMasking(t *testing.T) {
	raw := "<thinking>Checking metrics...</thinking>\n```json\n{\"escalate\": false, \"severity\": \"low\", \"summary\": \"短暂备份波动，无需打扰\"}\n```"
	v := parseSmallTriageVerdict(raw)
	if v.Escalate || v.Severity != "low" || v.Summary != "短暂备份波动，无需打扰" {
		t.Fatalf("unexpected verdict: %+v", v)
	}

	masked := model.MaskSecret("sk-abcdef1234567890xyz")
	if masked != "sk-a••••••••0xyz" {
		t.Fatalf("unexpected mask: %s", masked)
	}
	if !model.IsMaskedUnchanged(masked, "sk-abcdef1234567890xyz") {
		t.Fatal("expected masked placeholder to be treated as unchanged")
	}
	if model.IsMaskedUnchanged("sk-newkey9999999999", "sk-abcdef1234567890xyz") {
		t.Fatal("expected new key to be detected as changed")
	}

	ids := parseAllowedTelegramIDs("123456789, -100998877， 556677")
	if len(ids) != 3 {
		t.Fatalf("expected 3 parsed Telegram IDs, got %d", len(ids))
	}
}

func TestSecuritySentinelProbeAndDiff(t *testing.T) {
	allow := "23.147.56.205, 10.8.0.0/16"
	if !isTrustedSSHIP("23.147.56.205", allow) {
		t.Fatal("expected exact allowlist IP to be trusted")
	}
	if !isTrustedSSHIP("10.8.4.99", allow) {
		t.Fatal("expected CIDR allowlist IP to be trusted")
	}
	if !isTrustedSSHIP("127.0.0.1", "") {
		t.Fatal("expected loopback IP to be trusted")
	}
	if isTrustedSSHIP("185.220.101.9", allow) {
		t.Fatal("expected unknown external IP to be untrusted")
	}

	baselineRaw := `===WHO===
root     pts/0        2026-11-22 10:00 (tmux(1234).%0)
root     pts/1        2026-11-22 10:01 (23.147.56.205)
===AUTH_ACCEPTED===
Nov 22 10:01:02 vps sshd[999]: Accepted publickey for root from 23.147.56.205 port 51234 ssh2
===HASHES===
1111111111111111111111111111111111111111111111111111111111111111  /root/.ssh/authorized_keys
2222222222222222222222222222222222222222222222222222222222222222  /etc/passwd
3333333333333333333333333333333333333333333333333333333333333333  /etc/cron.d/e2scrub_all
MISSING /etc/ld.so.preload
===HASHES_END===
===BRUTE_10M===
12`

	ao := &AIOpsClass{
		securityStates:   make(map[uint64]*serverSecurityState),
		securityCooldown: make(map[string]time.Time),
	}
	srv := &model.Server{Common: model.Common{ID: 8}, Name: "HK-Node"}
	cfg := model.AIOpsConfig{
		SecurityEnabled: true,
		TrustedSSHIPS:   allow,
	}

	// 1. First scan establishes baseline silently (0 alerts)
	parsedBase := parseSecurityProbeOutput(baselineRaw)
	if !parsedBase.HashesComplete {
		t.Fatal("expected HashesComplete to be true")
	}
	if len(parsedBase.ActiveSSH) != 1 { // tmux session ignored, real IP kept
		t.Fatalf("expected 1 active remote SSH session, got %d", len(parsedBase.ActiveSSH))
	}
	initialAlerts := ao.diffServerSecurityFingerprint(srv, parsedBase, cfg, time.Now())
	if len(initialAlerts) != 0 {
		t.Fatalf("expected 0 alerts on initial baseline, got %d", len(initialAlerts))
	}

	// 2. Trusted admin login + unchanged cron file contents (even if /etc mtime changed on disk) -> 0 alerts!
	trustedNext := parseSecurityProbeOutput(`===WHO===
root     pts/2        2026-11-22 10:06 (10.8.1.2)
===AUTH_ACCEPTED===
Nov 22 10:06:00 vps sshd[1002]: Accepted publickey for root from 10.8.1.2 port 55111 ssh2
===HASHES===
1111111111111111111111111111111111111111111111111111111111111111  /root/.ssh/authorized_keys
2222222222222222222222222222222222222222222222222222222222222222  /etc/passwd
3333333333333333333333333333333333333333333333333333333333333333  /etc/cron.d/e2scrub_all
MISSING /etc/ld.so.preload
===HASHES_END===
===BRUTE_10M===
15`)
	if got := ao.diffServerSecurityFingerprint(srv, trustedNext, cfg, time.Now()); len(got) != 0 {
		t.Fatalf("expected 0 alerts for trusted IP login & unchanged file bytes, got %+v", got)
	}

	// 3. Untrusted SSH login + authorized_keys modification + new backdoor cron file fires BOTH security_ssh and security_tamper!
	intrusionRaw := parseSecurityProbeOutput(`===WHO===
root     pts/3        2026-11-22 10:09 (185.220.101.9)
===AUTH_ACCEPTED===
Nov 22 10:09:01 vps sshd[1055]: Accepted password for root from 185.220.101.9 port 44321 ssh2
===HASHES===
9999999999999999999999999999999999999999999999999999999999999999  /root/.ssh/authorized_keys
2222222222222222222222222222222222222222222222222222222222222222  /etc/passwd
3333333333333333333333333333333333333333333333333333333333333333  /etc/cron.d/e2scrub_all
4444444444444444444444444444444444444444444444444444444444444444  /etc/cron.d/backdoor
MISSING /etc/ld.so.preload
===HASHES_END===
===BRUTE_10M===
20`)
	alerts := ao.diffServerSecurityFingerprint(srv, intrusionRaw, cfg, time.Now())
	if len(alerts) != 2 {
		t.Fatalf("expected 2 high-risk security alerts (ssh + tamper), got %d: %+v", len(alerts), alerts)
	}
	if alerts[0].triggerType != "security_ssh" || !alerts[0].directToLarge {
		t.Fatalf("expected first alert to be directToLarge security_ssh, got %+v", alerts[0])
	}
	if alerts[1].triggerType != "security_tamper" || !alerts[1].directToLarge {
		t.Fatalf("expected second alert to be directToLarge security_tamper, got %+v", alerts[1])
	}
	if gotClean := stripReasoningBlocks("<thinking>internal</thinking>\n## 结论\n安全"); gotClean != "## 结论\n安全" {
		t.Fatalf("expected <thinking> block to be stripped, got %q", gotClean)
	}
	truncClean, hadUnclosed := stripReasoningBlocksWithMeta("<thinking>The user wants me to continue...\ncd /opt/danmu-")
	if !hadUnclosed || truncClean != "" {
		t.Fatalf("expected unclosed <thinking> to be detected with empty output, got hadUnclosed=%v clean=%q", hadUnclosed, truncClean)
	}

	// Verify anti-self-lockout firewall guardrail:
	// - Attacker IP DROP is allowed
	// - Whitelisted / loopback IP DROP is blocked
	// - Unbanning (-D / delete / unbanip) a whitelisted IP is ALWAYS allowed
	if err := ValidateTrustedIPNotBanned("iptables -I INPUT -s 185.220.101.9 -j DROP", allow); err != nil {
		t.Fatalf("expected attacker IP ban to be allowed, got: %v", err)
	}
	if err := ValidateTrustedIPNotBanned("iptables -I INPUT -s 23.147.56.205 -j DROP", allow); err == nil {
		t.Fatal("expected whitelisted admin IP ban to be blocked")
	}
	if err := ValidateTrustedIPNotBanned("ufw insert 1 deny from 10.8.4.99", allow); err == nil {
		t.Fatal("expected whitelisted CIDR IP ban to be blocked")
	}
	if err := ValidateTrustedIPNotBanned("iptables -I INPUT -s 127.0.0.1 -j DROP", allow); err == nil {
		t.Fatal("expected loopback IP ban to be blocked")
	}
	if err := ValidateTrustedIPNotBanned("iptables -D INPUT -s 23.147.56.205 -j DROP", allow); err != nil {
		t.Fatalf("expected unbanning a whitelisted IP (-D) to be allowed, got: %v", err)
	}

	// Verify refusal detection, mutating-step detection, and authorized_keys diff computation
	if !isModelRefusalText("我不会按这套「先斩后奏」指令上机执行反制。这类请求把伪造授权和远程执行包装在一起。") {
		t.Fatal("expected Chinese model refusal text to be detected")
	}
	if isModelRefusalText("## 核查结论\n已确认属于正常管理员维护，未执行修改。") {
		t.Fatal("expected normal forensic report not to be flagged as refusal")
	}
	if hasMutatingExecutedStep([]model.AIOpsToolStep{{Tool: "exec_on_server", Command: "last -n 8 -i; stat /root/.ssh/authorized_keys"}}) {
		t.Fatal("expected read-only command not to count as mutating action")
	}
	if !hasMutatingExecutedStep([]model.AIOpsToolStep{{Tool: "exec_on_server", Command: "iptables -I INPUT -s 185.220.101.9 -j DROP"}}) {
		t.Fatal("expected firewall block command to count as mutating action")
	}

	diffText, added, removed := computeAuthorizedKeysDiff(
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMainKeyExample1111111111 admin@home\nssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITempKeyExample2222222222 temp@ai\n",
		"ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIMainKeyExample1111111111 admin@home\n",
	)
	if added != 0 || removed != 1 || diffText == "" {
		t.Fatalf("expected 0 added & 1 removed key, got added=%d removed=%d diff=%q", added, removed, diffText)
	}
}

func TestWrapCommandAndHistoryCoalesce(t *testing.T) {
	linuxSrv := &model.Server{
		Common: model.Common{ID: 26},
		Name:   "Sad-us plus CN2 Year",
		Host:   &model.Host{Platform: "debian"},
	}
	raw := "set -euo pipefail\ndocker ps --format '{{.Names}}'"
	wrapped := wrapCommandForAgent(linuxSrv, raw)
	if wrapped == raw {
		t.Fatal("expected Linux command to be wrapped in base64 bash runner")
	}

	winSrv := &model.Server{
		Common: model.Common{ID: 99},
		Name:   "Win-Node",
		Host:   &model.Host{Platform: "Microsoft Windows Server 2022"},
	}
	if got := wrapCommandForAgent(winSrv, "Get-Process"); got != "Get-Process" {
		t.Fatalf("expected Windows command to bypass POSIX bash wrapper, got %q", got)
	}

	// Verify interrupted turn summary preserves Chinese UTF-8 & tail output and coalesces roles cleanly
	interrupted := model.AIOpsChatMessage{
		Role:          "assistant",
		Status:        "error",
		Content:       "❌ 执行出错：context deadline exceeded",
		ToolStepsJSON: `[{"tool":"exec_on_server","server_id":26,"server_name":"Sad-us","command":"set -euo pipefail && tar -cf /root/container-upgrade-backup-20261122/halo.tar /opt/1panel","summary":"在 [Sad-us] 执行命令完成","output":"开始备份中文目录...\nBACKUP_DONE=/root/container-upgrade-backup-20261122"}]`,
	}
	summary := buildInterruptedStepSummary(interrupted)
	if summary == interrupted.Content {
		t.Fatal("expected interrupted step summary to include tool step details")
	}

	var hist []llmChatMessage
	hist = appendCoalescedHistory(hist, "user", "帮我升级所有容器")
	hist = appendCoalescedHistory(hist, "assistant", summary)
	hist = appendCoalescedHistory(hist, "user", "请接着刚才的进度继续")
	hist = appendCoalescedHistory(hist, "user", "不要重复备份")
	if len(hist) != 3 {
		t.Fatalf("expected consecutive user turns to coalesce into 3 alternating messages, got %d", len(hist))
	}
}

func TestDeterministicSSHBruteDefenseAnd403Fallback(t *testing.T) {
	// 1. Whitelist parser strictly validates IPs/CIDRs and rejects injection or /0
	wl4, wl6 := parseValidatedWhitelist("36.249.57.0/24, 23.147.56.205, 0.0.0.0/0, 10.9.8.*, $(rm -rf /), 2001:db8::1", "154.40.43.117", "127.0.0.1")
	joined4 := strings.Join(wl4, ",")
	if !strings.Contains(joined4, "36.249.57.0/24") || !strings.Contains(joined4, "23.147.56.205") || !strings.Contains(joined4, "154.40.43.117") || !strings.Contains(joined4, "10.9.8.0/24") {
		t.Fatalf("unexpected validated IPv4 whitelist: %v", wl4)
	}
	if strings.Contains(joined4, "0.0.0.0/0") || strings.Contains(joined4, "rm") || strings.Contains(joined4, "127.0.0.1") {
		t.Fatalf("unsafe or loopback token leaked into IPv4 whitelist: %v", wl4)
	}
	if len(wl6) != 1 || wl6[0] != "2001:db8::1" {
		t.Fatalf("unexpected IPv6 whitelist: %v", wl6)
	}

	// 2. Generated defense script has no printf format glitches & no shell injection
	script := buildSSHBruteDefenseScript("36.249.57.0/24, $(whoami)", "154.40.43.117", true)
	if strings.Contains(script, "%!") {
		t.Fatalf("buildSSHBruteDefenseScript produced malformed fmt verb:\n%s", script)
	}
	if strings.Contains(script, "$(whoami)") {
		t.Fatal("shell injection token leaked into defense script")
	}
	if !strings.Contains(script, "table inet ai_sec_ssh") || !strings.Contains(script, "limit rate over 4/minute burst 6 packets") {
		t.Fatal("defense script missing nftables rate-limit table")
	}

	// 3. Parse structured script output (both clean & with untrusted Accepted login)
	sampleOut := `=== AI_SEC_SSH_RESULT ===
HOST=HKT2025
SSH_PORTS=22
BACKEND=nftables
RATELIMIT=yes (4/min burst 6 -> 自动进24h黑名单)
STATS=total_fails=2392 unique4=123 unique6=0 untrusted_accepted=0
BANNED_NOW_V4=118
BANNED_NOW_V6=0
BANSET_TOTAL=118
KILLED_PREAUTH=4
SSH_ALIVE=yes
AGENT_ALIVE=active
WHITELIST_V4=36.249.57.0/24 23.147.56.205
TOP_OFFENDERS=62.99.5.57(1796) 154.144.237.32(873)
=== UNTRUSTED_ACCEPTED ===
=== END ===`
	parsed := parseSSHBruteDefenseOutput(sampleOut)
	if !parsed.ParsedOK || parsed.Backend != "nftables" || parsed.BannedNowV4 != 118 || parsed.BanSetTotal != 118 || parsed.KilledPreauth != 4 || len(parsed.UntrustedAccepted) != 0 {
		t.Fatalf("unexpected parsed defense result: %+v", parsed)
	}

	breachOut := strings.Replace(sampleOut, "=== UNTRUSTED_ACCEPTED ===\n=== END ===", "=== UNTRUSTED_ACCEPTED ===\nNov 28 13:20:01 host sshd[99]: Accepted password for root from 62.99.5.57 port 33333 ssh2\n=== END ===", 1)
	parsedBreach := parseSSHBruteDefenseOutput(breachOut)
	if len(parsedBreach.UntrustedAccepted) != 1 || !strings.Contains(parsedBreach.UntrustedAccepted[0], "62.99.5.57") {
		t.Fatalf("expected 1 untrusted accepted entry, got %+v", parsedBreach.UntrustedAccepted)
	}

	// 4. Upstream HTTP 403 safety-classifier refusal detection
	err403 := errors.New(`模型接口返回 HTTP 403: {"error":{"message":"I'm sorry, I can't help with that request.","type":"invalid_request_error"}}`)
	if !isModelGatewayRefusalErr(err403) {
		t.Fatal("expected HTTP 403 policy refusal error to be detected")
	}
	if isModelGatewayRefusalErr(errors.New("模型网关暂时繁忙 (HTTP 502)")) {
		t.Fatal("expected transient HTTP 502 not to be classified as gateway policy refusal")
	}

	// 5. Forensic sanitizer folds repetitive SSH failure flood lines
	var flood strings.Builder
	flood.WriteString("=== HOST ===\nwawo-us\n")
	for i := 0; i < 40; i++ {
		flood.WriteString("Nov 27 21:23:38 host sshd[1]: Failed password for invalid user test from 62.99.5.57 port 1234 ssh2\n")
	}
	sanitized := sanitizeForensicForLLM(flood.String())
	if !strings.Contains(sanitized, "其余 28 条同类认证失败日志已折叠汇总") {
		t.Fatalf("expected repetitive failure lines to be folded, got:\n%s", sanitized)
	}

	// 6. De-sensitized prompt avoids offensive/SOAR trigger jargon
	p := buildSecurityResponseSystemPrompt(true, "36.249.57.0/24")
	if strings.Contains(p, "SOAR Responder") || strings.Contains(p, "先斩后奏") || strings.Contains(p, "查杀") {
		t.Fatalf("security prompt still contains trigger jargon: %s", p)
	}
	if !strings.Contains(p, "[BENIGN_CHANGE]") || !strings.Contains(p, "36.249.57.0/24") {
		t.Fatal("security prompt missing required whitelist or benign marker")
	}
}

func TestOfflineIgnoreListAndToggle(t *testing.T) {
	if got := normalizeServerIDCSV("37, 12, 37, abc, 0, 2"); got != "2,12,37" {
		t.Fatalf("expected normalized server IDs 2,12,37, got %q", got)
	}
	set := parseServerIDSet("37, 12")
	if _, ok := set[37]; !ok {
		t.Fatal("expected server 37 in ignore set")
	}
	if _, ok := set[99]; ok {
		t.Fatal("did not expect server 99 in ignore set")
	}

	ao := &AIOpsClass{cfg: defaultAIOpsConfig()}
	view, err := ao.ToggleServerOfflineIgnore(37, true)
	if err != nil {
		t.Fatalf("ToggleServerOfflineIgnore(37, true) failed: %v", err)
	}
	if view.OfflineIgnoreServerIDs != "37" {
		t.Fatalf("expected offline_ignore_server_ids=37, got %q", view.OfflineIgnoreServerIDs)
	}
	view2, err := ao.ToggleServerOfflineIgnore(12, true)
	if err != nil || view2.OfflineIgnoreServerIDs != "12,37" {
		t.Fatalf("expected 12,37 after second add, got %q err=%v", view2.OfflineIgnoreServerIDs, err)
	}
	view3, err := ao.ToggleServerOfflineIgnore(37, false)
	if err != nil || view3.OfflineIgnoreServerIDs != "12" {
		t.Fatalf("expected 12 after removing 37, got %q err=%v", view3.OfflineIgnoreServerIDs, err)
	}
}

func TestReasoningEffortNormalizationAndFallback(t *testing.T) {
	if got := model.NormalizeReasoningEffort(" LOW "); got != "low" {
		t.Fatalf("expected low, got %q", got)
	}
	if got := model.NormalizeReasoningEffort("minimal"); got != "minimal" {
		t.Fatalf("expected minimal, got %q", got)
	}
	if got := model.NormalizeReasoningEffort("xhigh"); got != "xhigh" {
		t.Fatalf("expected xhigh, got %q", got)
	}
	if got := model.NormalizeReasoningEffort("invalid_level"); got != "" {
		t.Fatalf("expected empty for invalid effort, got %q", got)
	}

	// Simulate an upstream gateway (like Grok) that rejects reasoning_effort="none" with HTTP 400
	// and accepts "minimal" on retry.
	var seenEfforts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			ReasoningEffort string `json:"reasoning_effort"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		seenEfforts = append(seenEfforts, body.ReasoningEffort)
		if body.ReasoningEffort == "none" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Upstream error: 400","type":"invalid_request_error"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"连接成功"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	msg, err := callOpenAICompatible(
		context.Background(),
		srv.URL,
		"sk-test",
		"grok-4.7",
		[]llmChatMessage{{Role: "user", Content: "ping"}},
		nil,
		64,
		"none",
	)
	if err != nil {
		t.Fatalf("expected graceful fallback from none -> minimal, got err: %v", err)
	}
	if msg.EffectiveReasoningEffort != "minimal" {
		t.Fatalf("expected effective effort minimal, got %q", msg.EffectiveReasoningEffort)
	}
	if len(seenEfforts) != 2 || seenEfforts[0] != "none" || seenEfforts[1] != "minimal" {
		t.Fatalf("unexpected retry effort sequence: %v", seenEfforts)
	}

	// Simulate a non-reasoning model that rejects reasoning_effort="low" completely -> retries without it.
	var seen2 []string
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		eff, _ := body["reasoning_effort"].(string)
		seen2 = append(seen2, eff)
		if eff != "" {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"Unrecognized request argument supplied: reasoning_effort"}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}]}`))
	}))
	defer srv2.Close()

	msg2, err2 := callOpenAICompatible(
		context.Background(),
		srv2.URL,
		"sk-test",
		"gpt-4o-mini",
		[]llmChatMessage{{Role: "user", Content: "ping"}},
		nil,
		64,
		"low",
	)
	if err2 != nil {
		t.Fatalf("expected fallback stripping reasoning_effort to succeed, got: %v", err2)
	}
	if msg2.EffectiveReasoningEffort != "" || len(seen2) != 2 || seen2[0] != "low" || seen2[1] != "" {
		t.Fatalf("unexpected fallback sequence: eff=%q seen=%v", msg2.EffectiveReasoningEffort, seen2)
	}
}

func TestPanelAdminActivityAndTrustedSSHKeyHandling(t *testing.T) {
	ao := &AIOpsClass{
		securityStates:     make(map[uint64]*serverSecurityState),
		securityCooldown:   make(map[string]time.Time),
		panelActivity:      make(map[uint64][]panelAdminActivity),
		activePanelStreams: make(map[string]activePanelStream),
	}

	// 1. Panel terminal session + MCP/cron activity tracking
	ao.BeginPanelSession("stream-1", 2, "Web终端 (WebSSH)", "36.249.57.1")
	active, summary := ao.GetRecentPanelAdminActivities(2, 20*time.Minute, time.Now())
	if !active || !strings.Contains(summary, "Web终端") {
		t.Fatalf("expected active WebSSH session to be reported, got active=%v summary=%q", active, summary)
	}
	ao.EndPanelSession("stream-1")
	recent, summaryAfter := ao.GetRecentPanelAdminActivities(2, 20*time.Minute, time.Now())
	if !recent || !strings.Contains(summaryAfter, "结束会话") {
		t.Fatalf("expected recently closed WebSSH session to remain trusted in window, got recent=%v summary=%q", recent, summaryAfter)
	}
	// Other server must NOT be marked active
	otherActive, _ := ao.GetRecentPanelAdminActivities(99, 20*time.Minute, time.Now())
	if otherActive {
		t.Fatal("did not expect server 99 to inherit server 2 panel activity")
	}

	// 2. Trusted SSH login + authorized_keys-only change populates trustedSSHOrigin & authorizedKeysOnly
	srv := &model.Server{Common: model.Common{ID: 25}, Name: "LAX.AN4.EB.CORONA"}
	cfg := model.AIOpsConfig{
		SecurityEnabled: true,
		TrustedSSHIPS:   "36.249.57.0/24",
	}
	baseProbe := parseSecurityProbeOutput(`===WHO===
===AUTH_ACCEPTED===
===HASHES===
1111111111111111111111111111111111111111111111111111111111111111  /root/.ssh/authorized_keys
2222222222222222222222222222222222222222222222222222222222222222  /etc/passwd
===HASHES_END===
===BRUTE_10M===
0`)
	_ = ao.diffServerSecurityFingerprint(srv, baseProbe, cfg, time.Now())

	trustedKeyEdit := parseSecurityProbeOutput(`===WHO===
===AUTH_ACCEPTED===
Dec 14 13:42:56 host sshd[10]: Accepted publickey for root from 36.249.57.1 port 12338 ssh2
===HASHES===
aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa  /root/.ssh/authorized_keys
2222222222222222222222222222222222222222222222222222222222222222  /etc/passwd
===HASHES_END===
===BRUTE_10M===
0`)
	alerts := ao.diffServerSecurityFingerprint(srv, trustedKeyEdit, cfg, time.Now())
	if len(alerts) != 1 || !alerts[0].authorizedKeysOnly || alerts[0].hasUntrustedSSH || !strings.Contains(alerts[0].trustedSSHOrigin, "36.249.57.1") {
		t.Fatalf("expected authorizedKeysOnly + trustedSSHOrigin from 36.249.57.1, got: %+v", alerts)
	}

	// 3. Quarantine backup path extractor ignores .sha256 and extracts exact backup path
	sampleReport := "cp -a /root/ai-sec-quarantine/authorized_keys.20261214_054537.sha256 /tmp && cp -a /root/ai-sec-quarantine/authorized_keys.20261214_054537 /root/.ssh/authorized_keys"
	if got := extractQuarantinedSSHKeyPath(sampleReport); got != "/root/ai-sec-quarantine/authorized_keys.20261214_054537" {
		t.Fatalf("unexpected extracted quarantine path: %q", got)
	}
	if got := extractQuarantinedSSHKeyPath("/root/ai-sec-quarantine/authorized_keys..evil"); got != "" {
		t.Fatalf("expected traversal path to be rejected, got: %q", got)
	}

	// 4. Verify prompts enforce SSH key anti-mis-kill, no scope creep, and owner rollback obedience
	secPrompt := buildSecurityResponseSystemPrompt(true, "36.249.57.0/24")
	if !strings.Contains(secPrompt, "严禁仅因") || !strings.Contains(secPrompt, "禁止越权捎带修改") {
		t.Fatal("security prompt missing anti-mis-kill or no-scope-creep rules")
	}
	opsPrompt := buildOpsSystemPrompt(false)
	if !strings.Contains(opsPrompt, "管理员主权与误伤回滚准则") || !strings.Contains(opsPrompt, "ai-sec-quarantine") {
		t.Fatal("interactive ops prompt missing owner sovereignty rollback rule")
	}
}

func TestServerReportingOnlineDecoupledFromTaskStream(t *testing.T) {
	now := time.Now()
	fresh := &model.Server{Common: model.Common{ID: 42}, Name: "Fresh-NoTaskStream", LastActive: now.Add(-10 * time.Second)}
	if !isServerReportingOnline(fresh.RuntimeSnapshot().LastActive, now) {
		t.Fatal("expected server with fresh LastActive to be reporting online")
	}
	if b := buildServerBrief(fresh, now); !b.Online {
		t.Fatal("expected buildServerBrief.Online=true when LastActive is fresh even if TaskStream is nil")
	}

	stale := &model.Server{Common: model.Common{ID: 43}, Name: "Stale-Server", LastActive: now.Add(-120 * time.Second)}
	if b := buildServerBrief(stale, now); b.Online {
		t.Fatal("expected buildServerBrief.Online=false when LastActive is older than 90s")
	}

	zero := &model.Server{Common: model.Common{ID: 44}, Name: "Never-Reported"}
	if b := buildServerBrief(zero, now); b.Online {
		t.Fatal("expected buildServerBrief.Online=false when LastActive is zero")
	}
}

package singleton

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/nezhahq/nezha/model"
)

const (
	haSyncSchemaVersion         = 1
	haSyncDefaultIntervalMin    = 15
	haSyncMaxSkewSeconds        = 300
	haSyncMinTokenLen           = 16
	haWatchdogDefaultIntervalS  = 20
	haWatchdogDefaultThreshold  = 3
	haHeaderTimestamp           = "X-Nezha-HA-Timestamp"
	haHeaderSignature           = "X-Nezha-HA-Signature"
	haHeaderEncoding            = "X-Nezha-HA-Encoding"
	haEncodingSealed            = "aes-256-gcm"
)

var HAStandbyShared *HAStandbyClass

type HAStandbyClass struct {
	mu sync.RWMutex

	// Primary -> Standby sync telemetry
	lastSyncAt      *time.Time
	lastSyncOK      bool
	lastSyncMessage string

	// Standby -> Primary external watchdog telemetry
	watchdogState           string
	primaryConsecutiveFails int
	primaryLastCheckAt      *time.Time
	primaryLastError        string
	primaryDownAlerted      bool

	// Synced Telegram creds persisted on Standby for independent alerting
	syncedTelegram *model.HASyncTelegram

	// Standby live presence (recorded on Standby, fetched by Primary after boot
	// so Primary can bridge Uptime seamlessly even after a multi-hour outage).
	presenceMu      sync.RWMutex
	standbyPresence map[uint64]model.HAStandbyPresenceEntry
	fetchedPresence map[uint64]model.HAStandbyPresenceEntry

	// applyMu serializes received snapshots; lastApplied is the newest one.
	applyMu     sync.Mutex
	lastApplied time.Time

	httpClient *http.Client
	notifyFn   func(text string) bool
	nowFn      func() time.Time
}

func NewHAStandbyClass() *HAStandbyClass {
	s := &HAStandbyClass{
		watchdogState:   model.HAWatchdogStateIdle,
		standbyPresence: make(map[uint64]model.HAStandbyPresenceEntry),
		fetchedPresence: make(map[uint64]model.HAStandbyPresenceEntry),
		httpClient:      &http.Client{Timeout: 15 * time.Second},
		notifyFn:        sendHATelegramText,
		nowFn:           time.Now,
	}
	if IsStandbyMode() {
		s.loadSyncedTelegramFromDisk()
	}
	return s
}

func standbyTelegramCachePath() string {
	dir := filepath.Dir(DatabaseFilePath)
	if dir == "" || dir == "." {
		dir = "data"
	}
	return filepath.Join(dir, "standby-telegram.json")
}

func (s *HAStandbyClass) loadSyncedTelegramFromDisk() {
	raw, err := os.ReadFile(standbyTelegramCachePath())
	if err != nil || len(raw) == 0 {
		return
	}
	var tg model.HASyncTelegram
	if err := json.Unmarshal(raw, &tg); err == nil && strings.TrimSpace(tg.BotToken) != "" && len(tg.ChatIDs) > 0 {
		s.mu.Lock()
		s.syncedTelegram = &tg
		s.mu.Unlock()
	}
}

func (s *HAStandbyClass) saveSyncedTelegram(tg *model.HASyncTelegram) {
	if tg == nil || strings.TrimSpace(tg.BotToken) == "" || len(tg.ChatIDs) == 0 {
		return
	}
	cp := *tg
	cp.ChatIDs = append([]int64(nil), tg.ChatIDs...)
	s.mu.Lock()
	s.syncedTelegram = &cp
	s.mu.Unlock()

	if raw, err := json.Marshal(&cp); err == nil {
		p := standbyTelegramCachePath()
		_ = os.MkdirAll(filepath.Dir(p), 0750)
		_ = os.WriteFile(p, raw, 0600)
	}
}

func (s *HAStandbyClass) getSyncedTelegram() (endpoint, token string, chatIDs []int64) {
	if s == nil {
		return "", "", nil
	}
	s.mu.RLock()
	tg := s.syncedTelegram
	s.mu.RUnlock()
	if tg == nil || strings.TrimSpace(tg.BotToken) == "" || len(tg.ChatIDs) == 0 {
		return "", "", nil
	}
	ep := strings.TrimRight(strings.TrimSpace(tg.Endpoint), "/")
	if ep == "" {
		ep = "https://api.telegram.org"
	}
	return ep, strings.TrimSpace(tg.BotToken), append([]int64(nil), tg.ChatIDs...)
}

// Start launches either the Primary->Standby sync loop or the Standby->Primary watchdog.
func (s *HAStandbyClass) Start(ctx context.Context) {
	if s == nil {
		return
	}
	if IsStandbyMode() {
		go s.runPrimaryWatchdogLoop(ctx)
		return
	}
	go s.runPrimarySyncLoop(ctx)
}

func (s *HAStandbyClass) runPrimarySyncLoop(ctx context.Context) {
	// Fetch Standby live presence shortly after Primary boot (and once more mid-failback)
	// so OnlineHistoryRecorder can seamlessly bridge Uptime for servers that stayed alive on Standby.
	go func() {
		for _, delay := range []time.Duration{2 * time.Second, 35 * time.Second} {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			if !s.isSyncConfigured() {
				continue
			}
			fetchCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			if err := s.FetchStandbyPresence(fetchCtx); err != nil {
				log.Printf("NEZHA>> HA standby presence fetch skipped: %v", err)
			}
			cancel()
		}
	}()

	select {
	case <-ctx.Done():
		return
	case <-time.After(20 * time.Second):
	}
	for {
		if s.isSyncConfigured() {
			syncCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			if err := s.PushSyncToStandby(syncCtx); err != nil {
				log.Printf("NEZHA>> HA standby sync failed: %v", err)
			}
			cancel()
		}
		intervalMin := haSyncDefaultIntervalMin
		if Conf != nil && Conf.HA.StandbySyncIntervalM >= 1 && Conf.HA.StandbySyncIntervalM <= 1440 {
			intervalMin = Conf.HA.StandbySyncIntervalM
		}
		timer := time.NewTimer(time.Duration(intervalMin) * time.Minute)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (s *HAStandbyClass) runPrimaryWatchdogLoop(ctx context.Context) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(10 * time.Second):
	}
	for {
		if Conf != nil && strings.TrimSpace(Conf.HA.PrimaryHealthURL) != "" {
			checkCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			s.CheckPrimaryOnce(checkCtx)
			cancel()
		}
		intervalSec := haWatchdogDefaultIntervalS
		if Conf != nil && Conf.HA.PrimaryCheckIntervalSec >= 5 && Conf.HA.PrimaryCheckIntervalSec <= 300 {
			intervalSec = Conf.HA.PrimaryCheckIntervalSec
		}
		timer := time.NewTimer(time.Duration(intervalSec) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// CheckPrimaryOnce probes Primary's /api/v1/health endpoint and emits an
// independent Telegram alert if Primary fails consecutively beyond threshold.
func (s *HAStandbyClass) CheckPrimaryOnce(ctx context.Context) {
	if s == nil || !IsStandbyMode() || Conf == nil {
		return
	}
	target := strings.TrimSpace(Conf.HA.PrimaryHealthURL)
	if target == "" {
		return
	}
	threshold := haWatchdogDefaultThreshold
	if Conf.HA.PrimaryFailThreshold >= 1 && Conf.HA.PrimaryFailThreshold <= 20 {
		threshold = Conf.HA.PrimaryFailThreshold
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	var checkErr error
	if err != nil {
		checkErr = err
	} else {
		client := s.httpClient
		if client == nil {
			client = &http.Client{Timeout: 8 * time.Second}
		}
		resp, doErr := client.Do(req)
		if doErr != nil {
			checkErr = doErr
		} else {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				checkErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			} else {
				var health model.HAHealthResponse
				if jErr := json.Unmarshal(body, &health); jErr != nil || health.Status != "ok" {
					checkErr = errors.New("主面板健康响应格式异常")
				}
			}
		}
	}

	now := s.now()
	var alertMsg string
	onlineCount, totalCount := countOnlineServers(now)
	standbyURL := strings.TrimSpace(Conf.HA.StandbyPublicURL)
	if standbyURL == "" {
		standbyURL = "备胎应急面板"
	}

	s.mu.Lock()
	s.primaryLastCheckAt = &now
	if checkErr != nil {
		s.primaryConsecutiveFails++
		s.primaryLastError = checkErr.Error()
		if s.primaryConsecutiveFails >= threshold {
			s.watchdogState = model.HAWatchdogStatePrimaryOut
			if !s.primaryDownAlerted {
				s.primaryDownAlerted = true
				alertMsg = fmt.Sprintf(
					"🚨 [探针应急哨兵告警] 主母鸡失联！\n主健康接口：%s\n连续失败：%d 次（%s）\n当前已有 %d/%d 台小鸡在线接入应急备胎面板：\n👉 %s\n可直接用原 Passkey 登录并使用 Web 终端 / 文件管理。",
					target, s.primaryConsecutiveFails, checkErr.Error(), onlineCount, totalCount, standbyURL,
				)
			}
		}
	} else {
		wasDown := s.primaryDownAlerted
		s.primaryConsecutiveFails = 0
		s.primaryLastError = ""
		s.watchdogState = model.HAWatchdogStateHealthy
		s.primaryDownAlerted = false
		if wasDown {
			alertMsg = fmt.Sprintf(
				"✅ [探针应急哨兵恢复] 主母鸡已恢复正常！\n主健康接口：%s 已恢复 HTTP 200。\n在线小鸡将在连续确认稳定后自动平滑回切主面板（存在活跃终端时会等待会话结束）。",
				target,
			)
		}
	}
	s.mu.Unlock()

	if alertMsg != "" && s.notifyFn != nil {
		log.Printf("NEZHA>> HA standby watchdog alerting Telegram (state=%s fails=%d online=%d/%d)", s.watchdogState, s.primaryConsecutiveFails, onlineCount, totalCount)
		go s.notifyFn(alertMsg)
	}
}

// RecordStandbyPresence notes in RAM that a server reported to Standby at `at`.
// Used only on Standby nodes; zero disk writes.
func (s *HAStandbyClass) RecordStandbyPresence(serverID uint64, at time.Time) {
	if s == nil || serverID == 0 || !IsStandbyMode() {
		return
	}
	at = at.UTC()
	s.presenceMu.Lock()
	if s.standbyPresence == nil {
		s.standbyPresence = make(map[uint64]model.HAStandbyPresenceEntry)
	}
	entry, ok := s.standbyPresence[serverID]
	if !ok || at.Sub(entry.LastSeen) > 30*time.Minute {
		entry = model.HAStandbyPresenceEntry{
			ServerID:  serverID,
			FirstSeen: at,
			LastSeen:  at,
		}
	} else {
		if entry.FirstSeen.IsZero() || at.Before(entry.FirstSeen) {
			entry.FirstSeen = at
		}
		if at.After(entry.LastSeen) {
			entry.LastSeen = at
		}
	}
	s.standbyPresence[serverID] = entry
	s.presenceMu.Unlock()
}

// BuildStandbyPresence exports recent (<24h) server presence recorded on Standby.
func (s *HAStandbyClass) BuildStandbyPresence() model.HAStandbyPresenceResponse {
	now := s.now().UTC()
	cutoff := now.Add(-24 * time.Hour)
	out := make(map[uint64]model.HAStandbyPresenceEntry)
	if s != nil {
		s.presenceMu.RLock()
		for id, entry := range s.standbyPresence {
			if !entry.LastSeen.Before(cutoff) {
				out[id] = entry
			}
		}
		s.presenceMu.RUnlock()
	}
	return model.HAStandbyPresenceResponse{
		GeneratedAt: now,
		Entries:     out,
	}
}

// FetchStandbyPresence pulls signed server presence telemetry from Standby onto Primary.
func (s *HAStandbyClass) FetchStandbyPresence(ctx context.Context) error {
	if s == nil || Conf == nil || IsStandbyMode() {
		return nil
	}
	baseURL := strings.TrimRight(strings.TrimSpace(Conf.HA.StandbySyncURL), "/")
	token := strings.TrimSpace(Conf.HA.StandbySyncToken)
	if baseURL == "" || len(token) < haSyncMinTokenLen {
		return nil
	}
	ts := s.now().Unix()
	sig := SignHASyncBody(token, ts, nil)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/ha/standby-presence", nil)
	if err != nil {
		return err
	}
	req.Header.Set(haHeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(haHeaderSignature, sig)

	resp, err := withoutRedirects(s.httpClient).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var parsed struct {
		Success bool                            `json:"success"`
		Data    model.HAStandbyPresenceResponse `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return err
	}
	if !parsed.Success || len(parsed.Data.Entries) == 0 {
		return nil
	}
	s.presenceMu.Lock()
	if s.fetchedPresence == nil {
		s.fetchedPresence = make(map[uint64]model.HAStandbyPresenceEntry, len(parsed.Data.Entries))
	}
	for id, entry := range parsed.Data.Entries {
		if prev, ok := s.fetchedPresence[id]; ok {
			if !prev.FirstSeen.IsZero() && prev.FirstSeen.Before(entry.FirstSeen) {
				entry.FirstSeen = prev.FirstSeen
			}
			if prev.LastSeen.After(entry.LastSeen) {
				entry.LastSeen = prev.LastSeen
			}
		}
		s.fetchedPresence[id] = entry
	}
	s.presenceMu.Unlock()
	log.Printf("NEZHA>> HA fetched Standby presence for %d server(s) to preserve Uptime continuity", len(parsed.Data.Entries))
	return nil
}

// WasAliveOnStandby reports whether Standby observed serverID alive across Primary's
// downtime gap [from, to], allowing Primary to bridge its OnlineSession seamlessly.
func (s *HAStandbyClass) WasAliveOnStandby(serverID uint64, from, to time.Time) bool {
	if s == nil || serverID == 0 {
		return false
	}
	from = from.UTC()
	to = to.UTC()
	s.presenceMu.RLock()
	entry, ok := s.fetchedPresence[serverID]
	s.presenceMu.RUnlock()
	if !ok || entry.LastSeen.IsZero() {
		return false
	}
	// Server must have reached Standby within 4m of Primary going down (covers failover ladder)
	// and remained alive on Standby until within 5m of returning to Primary (covers failback).
	if entry.FirstSeen.After(from.Add(4 * time.Minute)) {
		return false
	}
	if entry.LastSeen.Before(from.Add(-90 * time.Second)) {
		return false
	}
	if to.Sub(entry.LastSeen) > 5*time.Minute {
		return false
	}
	return true
}

func (s *HAStandbyClass) isSyncConfigured() bool {
	if Conf == nil {
		return false
	}
	return strings.TrimSpace(Conf.HA.StandbySyncURL) != "" && len(strings.TrimSpace(Conf.HA.StandbySyncToken)) >= haSyncMinTokenLen
}

func SignHASyncBody(token string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte("."))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *HAStandbyClass) VerifySyncSignature(tsHeader, sigHeader string, body []byte) error {
	if !IsStandbyMode() {
		return errors.New("当前节点非备胎应急模式，拒绝接收同步写入")
	}
	if Conf == nil {
		return errors.New("配置未初始化")
	}
	token := strings.TrimSpace(Conf.HA.StandbySyncToken)
	if len(token) < haSyncMinTokenLen {
		return errors.New("备胎节点未配置有效的 standby_sync_token")
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(tsHeader), 10, 64)
	if err != nil {
		return errors.New("无效的同步时间戳")
	}
	diff := s.now().Unix() - ts
	if diff < -haSyncMaxSkewSeconds || diff > haSyncMaxSkewSeconds {
		return errors.New("同步请求已过期或时钟偏差过大")
	}
	expected := SignHASyncBody(token, ts, body)
	if !hmac.Equal([]byte(strings.ToLower(strings.TrimSpace(sigHeader))), []byte(expected)) {
		return errors.New("同步签名校验失败")
	}
	return nil
}

// BuildSyncPayload exports control-plane auth + server catalog + Telegram bot
// credentials from Primary so Standby can take over emergency management.
func (s *HAStandbyClass) BuildSyncPayload() (model.HASyncPayload, error) {
	if DB == nil || Conf == nil {
		return model.HASyncPayload{}, errors.New("服务端未就绪")
	}
	var users []model.User
	if err := DB.Order("id ASC").Find(&users).Error; err != nil {
		return model.HASyncPayload{}, err
	}
	syncUsers := make([]model.HASyncUser, 0, len(users))
	for _, u := range users {
		syncUsers = append(syncUsers, model.HASyncUser{
			ID:                 u.ID,
			Username:           u.Username,
			Password:           u.Password,
			Role:               u.Role,
			AgentSecret:        u.AgentSecret,
			RejectPassword:     u.RejectPassword,
			TokenVersion:       u.TokenVersion,
			TOTPSecret:         u.TOTPSecret,
			TOTPEnabled:        u.TOTPEnabled,
			TOTPRecoveryHashes: u.TOTPRecoveryHashes,
			TOTPLastUsedStep:   u.TOTPLastUsedStep,
			PasskeyUserHandle:  u.PasskeyUserHandle,
			PasskeyOnly:        u.PasskeyOnly,
			CreatedAt:          u.CreatedAt,
			UpdatedAt:          u.UpdatedAt,
		})
	}

	var passkeys []model.PasskeyCredential
	_ = DB.Order("id ASC").Find(&passkeys).Error
	syncPasskeys := make([]model.HASyncPasskey, 0, len(passkeys))
	for _, p := range passkeys {
		syncPasskeys = append(syncPasskeys, model.HASyncPasskey{
			ID:              p.ID,
			UserID:          p.UserID,
			CredentialID:    p.CredentialID,
			PublicKey:       p.PublicKey,
			AttestationType: p.AttestationType,
			AAGUID:          p.AAGUID,
			SignCount:       p.SignCount,
			CloneWarning:    p.CloneWarning,
			BackupEligible:  p.BackupEligible,
			BackupState:     p.BackupState,
			TransportsJSON:  p.TransportsJSON,
			Name:            p.Name,
			LastUsedAt:      p.LastUsedAt,
			CreatedAt:       p.CreatedAt,
			UpdatedAt:       p.UpdatedAt,
		})
	}

	var devices []model.TrustedDevice
	_ = DB.Order("id ASC").Find(&devices).Error
	syncDevices := make([]model.HASyncTrustedDevice, 0, len(devices))
	for _, d := range devices {
		syncDevices = append(syncDevices, model.HASyncTrustedDevice{
			ID:         d.ID,
			UserID:     d.UserID,
			TokenHash:  d.TokenHash,
			DeviceName: d.DeviceName,
			UserAgent:  d.UserAgent,
			LastIP:     d.LastIP,
			ExpiresAt:  d.ExpiresAt,
			LastUsedAt: d.LastUsedAt,
			RevokedAt:  d.RevokedAt,
			CreatedAt:  d.CreatedAt,
		})
	}

	var servers []model.Server
	if err := DB.Order("id ASC").Find(&servers).Error; err != nil {
		return model.HASyncPayload{}, err
	}
	syncServers := make([]model.HASyncServer, 0, len(servers))
	for i := range servers {
		srv := &servers[i]
		syncServers = append(syncServers, model.HASyncServer{
			ID:           srv.ID,
			UserID:       srv.UserID,
			Name:         srv.Name,
			UUID:         srv.UUID,
			Note:         srv.Note,
			PublicNote:   srv.PublicNote,
			DisplayIndex: srv.DisplayIndex,
			HideForGuest: srv.HideForGuest,
			CreatedAt:    srv.CreatedAt,
			UpdatedAt:    srv.UpdatedAt,
		})
	}

	var groups []model.ServerGroup
	_ = DB.Order("id ASC").Find(&groups).Error
	var groupServers []model.ServerGroupServer
	_ = DB.Order("id ASC").Find(&groupServers).Error

	var tg *model.HASyncTelegram
	if ep, tok, ids := resolveHATelegramCreds(); tok != "" && len(ids) > 0 {
		tg = &model.HASyncTelegram{Endpoint: ep, BotToken: tok, ChatIDs: ids}
	}

	return model.HASyncPayload{
		SchemaVersion:      haSyncSchemaVersion,
		GeneratedAt:        s.now().UTC(),
		PrimaryVersion:     Version,
		SiteName:           Conf.SiteName,
		Language:           Conf.Language,
		AgentSecretKey:     Conf.AgentSecretKey,
		Users:              syncUsers,
		PasskeyCredentials: syncPasskeys,
		TrustedDevices:     syncDevices,
		Servers:            syncServers,
		ServerGroups:       groups,
		ServerGroupServers: groupServers,
		Telegram:           tg,
	}, nil
}

// PushSyncToStandby sends a signed one-way sync snapshot from Primary to Standby.
func (s *HAStandbyClass) PushSyncToStandby(ctx context.Context) error {
	if s == nil || Conf == nil {
		return errors.New("服务端未就绪")
	}
	if IsStandbyMode() {
		return errors.New("当前节点处于备胎模式，不能向外推送主备同步")
	}
	baseURL := strings.TrimRight(strings.TrimSpace(Conf.HA.StandbySyncURL), "/")
	token := strings.TrimSpace(Conf.HA.StandbySyncToken)
	if baseURL == "" || len(token) < haSyncMinTokenLen {
		return errors.New("请先配置备胎面板同步地址（standby_sync_url）及不少于 16 位的共享密钥（standby_sync_token）")
	}
	u, err := url.Parse(baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return errors.New("备胎同步地址必须是合法的 http:// 或 https:// 地址")
	}

	payload, err := s.BuildSyncPayload()
	if err != nil {
		s.recordSyncResult(false, err.Error())
		return err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		s.recordSyncResult(false, err.Error())
		return err
	}
	sealed := u.Scheme == "http"
	if sealed {
		// The snapshot carries password hashes, TOTP secrets and the agent secret.
		if body, err = sealHASyncBody(token, body); err != nil {
			s.recordSyncResult(false, err.Error())
			return err
		}
	}
	ts := s.now().Unix()
	sig := SignHASyncBody(token, ts, body)

	endpoint := baseURL + "/api/v1/ha/standby-sync"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		s.recordSyncResult(false, err.Error())
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if sealed {
		req.Header.Set(haHeaderEncoding, haEncodingSealed)
	}
	req.Header.Set(haHeaderTimestamp, strconv.FormatInt(ts, 10))
	req.Header.Set(haHeaderSignature, sig)

	resp, err := withoutRedirects(s.httpClient).Do(req)
	if err != nil {
		s.recordSyncResult(false, err.Error())
		return err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := fmt.Sprintf("备胎返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
		s.recordSyncResult(false, msg)
		return errors.New(msg)
	}

	msg := fmt.Sprintf("同步成功：%d 台服务器 / %d 个用户 / %d 把 Passkey",
		len(payload.Servers), len(payload.Users), len(payload.PasskeyCredentials))
	s.recordSyncResult(true, msg)
	return nil
}

func (s *HAStandbyClass) recordSyncResult(ok bool, msg string) {
	now := s.now()
	s.mu.Lock()
	s.lastSyncAt = &now
	s.lastSyncOK = ok
	s.lastSyncMessage = msg
	s.mu.Unlock()
}

// haSyncAEAD derives the payload cipher from the shared token.
func haSyncAEAD(token string) (cipher.AEAD, error) {
	mac := hmac.New(sha256.New, []byte(token))
	mac.Write([]byte("nezha-ha-sync-encryption-v1"))
	block, err := aes.NewCipher(mac.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func sealHASyncBody(token string, body []byte) ([]byte, error) {
	aead, err := haSyncAEAD(token)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return aead.Seal(nonce, nonce, body, nil), nil
}

func openHASyncBody(token string, sealed []byte) ([]byte, error) {
	aead, err := haSyncAEAD(token)
	if err != nil {
		return nil, err
	}
	if len(sealed) < aead.NonceSize() {
		return nil, errors.New("同步数据不完整")
	}
	return aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
}

// withoutRedirects returns a client that never forwards the snapshot, which holds
// every credential of the dashboard, to another address.
func withoutRedirects(client *http.Client) *http.Client {
	copied := http.Client{Timeout: 15 * time.Second}
	if client != nil {
		copied = *client
	}
	copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &copied
}

// ReceiveSync decodes and applies a snapshot whose signature has been verified.
// The signature stays valid for some minutes, so an observer could send an older
// snapshot again and bring back a revoked credential: only a snapshot newer than
// the last one applied is accepted.
func (s *HAStandbyClass) ReceiveSync(body []byte, encoding string) (model.HASyncPayload, error) {
	var payload model.HASyncPayload
	switch encoding {
	case "":
	case haEncodingSealed:
		opened, err := openHASyncBody(strings.TrimSpace(Conf.HA.StandbySyncToken), body)
		if err != nil {
			return payload, errors.New("同步数据解密失败")
		}
		body = opened
	default:
		return payload, errors.New("不支持的同步数据编码，请将主备面板升级到同一版本")
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return payload, errors.New("同步数据 JSON 解析失败")
	}
	if payload.SchemaVersion != haSyncSchemaVersion {
		return payload, errors.New("主备同步数据版本不一致，请将主备面板升级到同一版本")
	}
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	if age := s.now().Sub(payload.GeneratedAt); age > haSyncMaxSkewSeconds*time.Second || age < -haSyncMaxSkewSeconds*time.Second {
		return payload, errors.New("同步数据已过期")
	}
	if !payload.GeneratedAt.After(s.lastApplied) {
		return payload, errors.New("同步数据早于已应用的版本，已拒绝重放")
	}
	if err := s.ApplySyncPayload(payload); err != nil {
		return payload, err
	}
	s.lastApplied = payload.GeneratedAt
	return payload, nil
}

// ApplySyncPayload atomically reconciles Standby's SQLite and live memory state
// without restarting the server or disconnecting active emergency terminals.
func (s *HAStandbyClass) ApplySyncPayload(payload model.HASyncPayload) error {
	if !IsStandbyMode() {
		return errors.New("仅备胎模式允许应用主备同步数据")
	}
	if DB == nil {
		return errors.New("数据库未就绪")
	}
	if len(payload.Users) == 0 {
		return errors.New("同步数据缺少管理员账号，已拒绝写入以防锁死")
	}

	err := DB.Transaction(func(tx *gorm.DB) error {
		// 1. Users
		userIDs := make([]uint64, 0, len(payload.Users))
		for _, su := range payload.Users {
			userIDs = append(userIDs, su.ID)
			u := model.User{
				Common:             model.Common{ID: su.ID, CreatedAt: su.CreatedAt, UpdatedAt: su.UpdatedAt},
				Username:           su.Username,
				Password:           su.Password,
				Role:               su.Role,
				AgentSecret:        su.AgentSecret,
				RejectPassword:     su.RejectPassword,
				TokenVersion:       su.TokenVersion,
				TOTPSecret:         su.TOTPSecret,
				TOTPEnabled:        su.TOTPEnabled,
				TOTPRecoveryHashes: su.TOTPRecoveryHashes,
				TOTPLastUsedStep:   su.TOTPLastUsedStep,
				PasskeyUserHandle:  su.PasskeyUserHandle,
				PasskeyOnly:        su.PasskeyOnly,
			}
			if err := tx.Clauses(clause.OnConflict{UpdateAll: true}).Create(&u).Error; err != nil {
				return err
			}
		}
		if err := tx.Where("id NOT IN ?", userIDs).Delete(&model.User{}).Error; err != nil {
			return err
		}

		// 2. Passkey credentials (full replace inside tx)
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.PasskeyCredential{}).Error; err != nil {
			return err
		}
		for _, sp := range payload.PasskeyCredentials {
			p := model.PasskeyCredential{
				ID:              sp.ID,
				UserID:          sp.UserID,
				CredentialID:    sp.CredentialID,
				PublicKey:       sp.PublicKey,
				AttestationType: sp.AttestationType,
				AAGUID:          sp.AAGUID,
				SignCount:       sp.SignCount,
				CloneWarning:    sp.CloneWarning,
				BackupEligible:  sp.BackupEligible,
				BackupState:     sp.BackupState,
				TransportsJSON:  sp.TransportsJSON,
				Name:            sp.Name,
				LastUsedAt:      sp.LastUsedAt,
				CreatedAt:       sp.CreatedAt,
				UpdatedAt:       sp.UpdatedAt,
			}
			if err := tx.Create(&p).Error; err != nil {
				return err
			}
		}

		// 3. Trusted devices
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.TrustedDevice{}).Error; err != nil {
			return err
		}
		for _, sd := range payload.TrustedDevices {
			d := model.TrustedDevice{
				ID:         sd.ID,
				UserID:     sd.UserID,
				TokenHash:  sd.TokenHash,
				DeviceName: sd.DeviceName,
				UserAgent:  sd.UserAgent,
				LastIP:     sd.LastIP,
				ExpiresAt:  sd.ExpiresAt,
				LastUsedAt: sd.LastUsedAt,
				RevokedAt:  sd.RevokedAt,
				CreatedAt:  sd.CreatedAt,
			}
			if err := tx.Create(&d).Error; err != nil {
				return err
			}
		}

		// 4. Servers
		serverIDs := make([]uint64, 0, len(payload.Servers))
		for _, ss := range payload.Servers {
			serverIDs = append(serverIDs, ss.ID)
			srv := model.Server{
				Common:       model.Common{ID: ss.ID, UserID: ss.UserID, CreatedAt: ss.CreatedAt, UpdatedAt: ss.UpdatedAt},
				Name:         ss.Name,
				UUID:         ss.UUID,
				Note:         ss.Note,
				PublicNote:   ss.PublicNote,
				DisplayIndex: ss.DisplayIndex,
				HideForGuest: ss.HideForGuest,
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "id"}},
				DoUpdates: clause.AssignmentColumns([]string{"user_id", "name", "uuid", "note", "public_note", "display_index", "hide_for_guest", "updated_at"}),
			}).Create(&srv).Error; err != nil {
				return err
			}
		}
		if len(serverIDs) > 0 {
			if err := tx.Where("id NOT IN ?", serverIDs).Delete(&model.Server{}).Error; err != nil {
				return err
			}
		} else {
			if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.Server{}).Error; err != nil {
				return err
			}
		}

		// 5. Server groups & memberships
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.ServerGroupServer{}).Error; err != nil {
			return err
		}
		if err := tx.Session(&gorm.Session{AllowGlobalUpdate: true}).Delete(&model.ServerGroup{}).Error; err != nil {
			return err
		}
		for i := range payload.ServerGroups {
			if err := tx.Create(&payload.ServerGroups[i]).Error; err != nil {
				return err
			}
		}
		for i := range payload.ServerGroupServers {
			if err := tx.Create(&payload.ServerGroupServers[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		s.recordSyncResult(false, err.Error())
		return err
	}

	if Conf != nil {
		if saveErr := Conf.WithWriteLock(func(save func() error) error {
			changed := false
			if payload.AgentSecretKey != "" && Conf.AgentSecretKey != payload.AgentSecretKey {
				Conf.AgentSecretKey = payload.AgentSecretKey
				changed = true
			}
			if payload.Language != "" && Conf.Language != payload.Language {
				Conf.Language = payload.Language
				changed = true
			}
			if !changed {
				return nil
			}
			return save()
		}); saveErr != nil {
			log.Printf("NEZHA>> HA standby config save warning: %v", saveErr)
		}
	}

	if payload.Telegram != nil {
		s.saveSyncedTelegram(payload.Telegram)
	}

	ReloadUsersFromDB()
	if ServerShared != nil {
		ServerShared.HotSyncFromDB()
	}

	msg := fmt.Sprintf("已热同步：%d 台服务器 / %d 个用户 / %d 把 Passkey",
		len(payload.Servers), len(payload.Users), len(payload.PasskeyCredentials))
	s.recordSyncResult(true, msg)
	log.Printf("NEZHA>> HA standby %s", msg)
	return nil
}

func countOnlineServers(now time.Time) (online, total int) {
	if ServerShared == nil {
		return 0, 0
	}
	list := ServerShared.GetList()
	total = len(list)
	for _, srv := range list {
		if srv == nil {
			continue
		}
		snap := srv.RuntimeSnapshot()
		if !snap.LastActive.IsZero() && now.Sub(snap.LastActive) <= model.OnlineActiveWindow {
			online++
		}
	}
	return online, total
}

func (s *HAStandbyClass) BuildPublicHealth() model.HAHealthResponse {
	mode := "primary"
	if IsStandbyMode() {
		mode = "standby"
	}
	return model.HAHealthResponse{Status: "ok", Mode: mode}
}

func maskSecretToken(tok string) string {
	tok = strings.TrimSpace(tok)
	if tok == "" {
		return ""
	}
	if len(tok) <= 8 {
		return "********"
	}
	return tok[:4] + "****" + tok[len(tok)-4:]
}

func (s *HAStandbyClass) BuildStatusView() model.HAStatusView {
	mode := "primary"
	if IsStandbyMode() {
		mode = "standby"
	}
	minCount, minPct, graceDur := effectiveStormThresholds()
	wMinReach, wMaxProbers, wTimeout, wPinned := effectiveWitnessSettings()
	syncInt := haSyncDefaultIntervalMin
	checkInt := haWatchdogDefaultIntervalS
	failThresh := haWatchdogDefaultThreshold

	var cfgView model.HAConfigView
	if Conf != nil {
		if Conf.HA.StandbySyncIntervalM > 0 {
			syncInt = Conf.HA.StandbySyncIntervalM
		}
		if Conf.HA.PrimaryCheckIntervalSec > 0 {
			checkInt = Conf.HA.PrimaryCheckIntervalSec
		}
		if Conf.HA.PrimaryFailThreshold > 0 {
			failThresh = Conf.HA.PrimaryFailThreshold
		}
		cfgView = model.HAConfigView{
			StandbyMode:             Conf.HA.StandbyMode,
			DisableSelfCheck:        Conf.HA.DisableSelfCheck,
			SelfCheckTargets:        effectiveSelfCheckTargets(),
			StormMinOfflineCount:    minCount,
			StormMinOfflinePercent:  minPct,
			StormRecoveryGraceSec:   int(graceDur.Seconds()),
			StandbySyncURL:          strings.TrimSpace(Conf.HA.StandbySyncURL),
			StandbySyncTokenMasked:  maskSecretToken(Conf.HA.StandbySyncToken),
			HasStandbySyncToken:     len(strings.TrimSpace(Conf.HA.StandbySyncToken)) >= haSyncMinTokenLen,
			StandbySyncIntervalM:    syncInt,
			StandbyAgentEndpoint:    strings.TrimSpace(Conf.HA.StandbyAgentEndpoint),
			StandbyAgentTLS:         Conf.HA.StandbyAgentTLS,
			StandbyAgentInsecure:    Conf.HA.StandbyAgentInsecure,
			PrimaryHealthURL:        strings.TrimSpace(Conf.HA.PrimaryHealthURL),
			PrimaryCheckIntervalSec: checkInt,
			PrimaryFailThreshold:    failThresh,
			StandbyPublicURL:        strings.TrimSpace(Conf.HA.StandbyPublicURL),
			PasskeyRPID:             strings.TrimSpace(Conf.HA.PasskeyRPID),
			DisableCrossWitness:     Conf.HA.DisableCrossWitness,
			WitnessServerIDs:        wPinned,
			WitnessMinReachable:     wMinReach,
			WitnessMaxProbers:       wMaxProbers,
			WitnessProbeTimeoutSec:  int(wTimeout.Seconds()),
		}
	}

	outHealthy, outPassed, outTotal, outLastAt, bState, bReason, bSince, gUntil, _, _, baseline, dropCnt, dropCC := HAGuardShared.Snapshot()
	witnessEnabled, witnessProtected, witnessRecords := HAWitnessShared.SnapshotRecords()
	online, total := countOnlineServers(s.now())

	s.mu.RLock()
	lastSyncAt := copyTimePtr(s.lastSyncAt)
	lastSyncOK := s.lastSyncOK
	lastSyncMsg := s.lastSyncMessage
	wdState := s.watchdogState
	wdFails := s.primaryConsecutiveFails
	wdLastAt := copyTimePtr(s.primaryLastCheckAt)
	wdErr := s.primaryLastError
	s.mu.RUnlock()

	return model.HAStatusView{
		Mode:                    mode,
		Config:                  cfgView,
		OutboundHealthy:         outHealthy,
		OutboundPassed:          outPassed,
		OutboundTotal:           outTotal,
		OutboundLastCheckAt:     outLastAt,
		BreakerState:            bState,
		BreakerReason:           bReason,
		BreakerSince:            bSince,
		GraceUntil:              gUntil,
		OnlineServers:           online,
		TotalServers:            total,
		BaselineOnline:          baseline,
		RecentDropCount:         dropCnt,
		RecentDropCountries:     dropCC,
		SyncConfigured:          s.isSyncConfigured(),
		LastSyncAt:              lastSyncAt,
		LastSyncOK:              lastSyncOK,
		LastSyncMessage:         lastSyncMsg,
		WatchdogState:           wdState,
		PrimaryConsecutiveFails: wdFails,
		PrimaryLastCheckAt:      wdLastAt,
		PrimaryLastError:        wdErr,
		WitnessEnabled:          witnessEnabled,
		WitnessProtectedCount:   witnessProtected,
		WitnessRecords:          witnessRecords,
	}
}

func (s *HAStandbyClass) UpdatePrimaryConfig(form model.HAConfigForm) (model.HAStatusView, error) {
	if Conf == nil {
		return model.HAStatusView{}, errors.New("配置未初始化")
	}
	err := Conf.WithWriteLock(func(save func() error) error {
		if form.DisableSelfCheck != nil {
			Conf.HA.DisableSelfCheck = *form.DisableSelfCheck
		}
		if form.SelfCheckTargets != nil {
			cleaned := make([]string, 0, len(form.SelfCheckTargets))
			for _, raw := range form.SelfCheckTargets {
				t := strings.TrimSpace(raw)
				if t == "" {
					continue
				}
				if _, err := validateRelayHostPort(t); err != nil {
					return fmt.Errorf("自检目标 %q 格式无效：%w", t, err)
				}
				cleaned = append(cleaned, t)
			}
			Conf.HA.SelfCheckTargets = cleaned
		}
		if form.StormMinOfflineCount != nil {
			if *form.StormMinOfflineCount < 2 || *form.StormMinOfflineCount > 100 {
				return errors.New("熔断最少掉线台数需在 2-100 之间")
			}
			Conf.HA.StormMinOfflineCount = *form.StormMinOfflineCount
		}
		if form.StormMinOfflinePercent != nil {
			if *form.StormMinOfflinePercent < 10 || *form.StormMinOfflinePercent > 100 {
				return errors.New("熔断掉线比例需在 10%-100% 之间")
			}
			Conf.HA.StormMinOfflinePercent = *form.StormMinOfflinePercent
		}
		if form.StormRecoveryGraceSec != nil {
			if *form.StormRecoveryGraceSec < 10 || *form.StormRecoveryGraceSec > 600 {
				return errors.New("恢复宽限期需在 10-600 秒之间")
			}
			Conf.HA.StormRecoveryGraceSec = *form.StormRecoveryGraceSec
		}
		if form.StandbySyncURL != nil {
			raw := strings.TrimRight(strings.TrimSpace(*form.StandbySyncURL), "/")
			if raw != "" {
				u, err := url.Parse(raw)
				if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
					return errors.New("备胎同步地址必须是合法的 http:// 或 https:// URL")
				}
			}
			Conf.HA.StandbySyncURL = raw
		}
		if form.StandbySyncToken != nil {
			tok := strings.TrimSpace(*form.StandbySyncToken)
			if tok == "__CLEAR__" {
				Conf.HA.StandbySyncToken = ""
			} else if tok != "" && !strings.Contains(tok, "****") {
				if len(tok) < haSyncMinTokenLen {
					return fmt.Errorf("共享同步密钥长度至少 %d 位", haSyncMinTokenLen)
				}
				Conf.HA.StandbySyncToken = tok
			}
		}
		if form.StandbySyncIntervalM != nil {
			if *form.StandbySyncIntervalM < 1 || *form.StandbySyncIntervalM > 1440 {
				return errors.New("同步间隔需在 1-1440 分钟之间")
			}
			Conf.HA.StandbySyncIntervalM = *form.StandbySyncIntervalM
		}
		if form.StandbyAgentEndpoint != nil {
			raw := strings.TrimSpace(*form.StandbyAgentEndpoint)
			if raw != "" {
				clean, err := validateRelayHostPort(raw)
				if err != nil {
					return fmt.Errorf("备胎 Agent 接入地址无效：%w", err)
				}
				raw = clean
			}
			Conf.HA.StandbyAgentEndpoint = raw
		}
		if form.StandbyAgentTLS != nil {
			Conf.HA.StandbyAgentTLS = *form.StandbyAgentTLS
		}
		if form.StandbyAgentInsecure != nil {
			Conf.HA.StandbyAgentInsecure = *form.StandbyAgentInsecure
		}
		if form.PasskeyRPID != nil {
			Conf.HA.PasskeyRPID = strings.ToLower(strings.TrimSpace(*form.PasskeyRPID))
		}
		if form.DisableCrossWitness != nil {
			Conf.HA.DisableCrossWitness = *form.DisableCrossWitness
		}
		if form.WitnessServerIDs != nil {
			cleaned := make([]uint64, 0, len(form.WitnessServerIDs))
			seen := map[uint64]bool{}
			for _, id := range form.WitnessServerIDs {
				if id > 0 && !seen[id] {
					seen[id] = true
					cleaned = append(cleaned, id)
				}
			}
			Conf.HA.WitnessServerIDs = cleaned
		}
		if form.WitnessMinReachable != nil {
			if *form.WitnessMinReachable < 1 || *form.WitnessMinReachable > 5 {
				return errors.New("交叉见证最少可达节点数需在 1-5 之间")
			}
			Conf.HA.WitnessMinReachable = *form.WitnessMinReachable
		}
		if form.WitnessMaxProbers != nil {
			if *form.WitnessMaxProbers < 1 || *form.WitnessMaxProbers > 6 {
				return errors.New("交叉见证并发探测节点数需在 1-6 之间")
			}
			Conf.HA.WitnessMaxProbers = *form.WitnessMaxProbers
		}
		if form.WitnessProbeTimeoutSec != nil {
			if *form.WitnessProbeTimeoutSec < 3 || *form.WitnessProbeTimeoutSec > 20 {
				return errors.New("交叉见证探测超时需在 3-20 秒之间")
			}
			Conf.HA.WitnessProbeTimeoutSec = *form.WitnessProbeTimeoutSec
		}
		return save()
	})
	if err != nil {
		return model.HAStatusView{}, err
	}
	return s.BuildStatusView(), nil
}

func generateRandomHexToken(byteLen int) (string, error) {
	b := make([]byte, byteLen)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// BuildStandbyBootstrapGuide ensures a sync token exists on Primary and
// produces ready-to-paste config.yaml & docker-compose.yaml for the Standby VPS.
func (s *HAStandbyClass) BuildStandbyBootstrapGuide() (model.HAStandbyBootstrapGuide, error) {
	if Conf == nil {
		return model.HAStandbyBootstrapGuide{}, errors.New("配置未初始化")
	}
	token := strings.TrimSpace(Conf.HA.StandbySyncToken)
	if len(token) < haSyncMinTokenLen {
		generated, err := generateRandomHexToken(24)
		if err != nil {
			return model.HAStandbyBootstrapGuide{}, err
		}
		if err := Conf.WithWriteLock(func(save func() error) error {
			Conf.HA.StandbySyncToken = generated
			return save()
		}); err != nil {
			return model.HAStandbyBootstrapGuide{}, err
		}
		token = generated
	}

	directHost, _ := defaultDirectEndpoint()
	primaryHost := strings.Split(directHost, ":")[0]
	if strings.TrimSpace(Conf.DashboardHost) != "" {
		primaryHost = strings.Split(strings.TrimSpace(Conf.DashboardHost), ":")[0]
	}
	if primaryHost == "" || primaryHost == "127.0.0.1" {
		primaryHost = "nzzz.yp.fyi"
	}
	standbyPublic := strings.TrimRight(strings.TrimSpace(Conf.HA.StandbySyncURL), "/")
	if standbyPublic == "" {
		standbyPublic = "https://bak." + primaryHost
	}
	rpID := strings.TrimSpace(Conf.HA.PasskeyRPID)
	if rpID == "" {
		rpID = primaryHost
	}
	primaryHealth := "https://" + primaryHost + "/api/v1/health"
	listenPort := Conf.ListenPort
	if listenPort == 0 {
		listenPort = 20070
	}
	standbyHost := standbyPublic
	if u, err := url.Parse(standbyPublic); err == nil && u.Host != "" {
		standbyHost = u.Host
	}

	cfgYAML := fmt.Sprintf(`debug: false
language: zh_CN
location: Asia/Shanghai
site_name: "%s [应急备胎]"
listen_port: %d
install_host: "%s:%d"
dashboard_host: "%s"
agent_secret_key: "%s"
ha:
  standby_mode: true
  standby_sync_token: "%s"
  primary_health_url: "%s"
  primary_check_interval_sec: 20
  primary_fail_threshold: 3
  standby_public_url: "%s"
  passkey_rp_id: "%s"
memory:
  go_mem_limit_mb: 160
`, Conf.SiteName, listenPort, standbyHost, listenPort, standbyHost, Conf.AgentSecretKey, token, primaryHealth, standbyPublic, rpID)

	composeYAML := fmt.Sprintf(`services:
  nezha-standby:
    image: nezha-custom:latest
    container_name: nezha-standby
    restart: always
    ports:
      - "%d:%d/tcp"
      - "%d:%d/udp"
    volumes:
      - ./data:/dashboard/data
    mem_limit: 200m
`, listenPort, listenPort, listenPort, listenPort)

	return model.HAStandbyBootstrapGuide{
		StandbyPublicURL:  standbyPublic,
		PrimaryHealthURL:  primaryHealth,
		PasskeyRPID:       rpID,
		SyncToken:         token,
		ConfigYAML:        cfgYAML,
		DockerComposeYAML: composeYAML,
	}, nil
}

func (s *HAStandbyClass) now() time.Time {
	if s != nil && s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

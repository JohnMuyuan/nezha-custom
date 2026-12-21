package rpc

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/hashicorp/go-uuid"

	"github.com/nezhahq/nezha/service/singleton"
)

const (
	udpHeartbeatVersion             byte = 1
	udpHeartbeatPayloadLen               = 1 + 16 + 8 + 8 // version + uuid + ts_ms + nonce
	udpHeartbeatMACLen                   = 32             // HMAC-SHA256
	udpHeartbeatPacketLen                = udpHeartbeatPayloadLen + udpHeartbeatMACLen
	udpHeartbeatMaxSkew                  = 60 * time.Second
	udpHeartbeatNonceTTL                 = 120 * time.Second
	udpHeartbeatMaxNoncesPerServer       = 64
	udpHeartbeatOnlineRecordMinGap       = 30 * time.Second
	udpHeartbeatReadBufferLen            = 256
)

type udpHeartbeatTracker struct {
	mu               sync.Mutex
	nonces           map[uint64]map[uint64]time.Time
	lastOnlineRecord map[uint64]time.Time
}

func newUDPHeartbeatTracker() *udpHeartbeatTracker {
	return &udpHeartbeatTracker{
		nonces:           make(map[uint64]map[uint64]time.Time),
		lastOnlineRecord: make(map[uint64]time.Time),
	}
}

func (t *udpHeartbeatTracker) recordNonce(serverID, nonce uint64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	perServer := t.nonces[serverID]
	if perServer == nil {
		perServer = make(map[uint64]time.Time)
		t.nonces[serverID] = perServer
	}
	cutoff := now.Add(-udpHeartbeatNonceTTL)
	for k, seenAt := range perServer {
		if seenAt.Before(cutoff) {
			delete(perServer, k)
		}
	}
	if _, dup := perServer[nonce]; dup {
		return false
	}
	for len(perServer) >= udpHeartbeatMaxNoncesPerServer {
		var oldestKey uint64
		var oldestTime time.Time
		first := true
		for k, seenAt := range perServer {
			if first || seenAt.Before(oldestTime) {
				oldestKey = k
				oldestTime = seenAt
				first = false
			}
		}
		delete(perServer, oldestKey)
	}
	perServer[nonce] = now
	return true
}

func (t *udpHeartbeatTracker) shouldRecordOnline(serverID uint64, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if prev, ok := t.lastOnlineRecord[serverID]; ok && now.Sub(prev) < udpHeartbeatOnlineRecordMinGap {
		return false
	}
	t.lastOnlineRecord[serverID] = now
	return true
}

// ParseAndVerifyUDPHeartbeat validates a 65-byte HMAC-SHA256-signed UDP
// heartbeat packet and returns the authenticated server ID. Invalid, expired,
// or replayed packets return ok=false so callers silently drop them.
func ParseAndVerifyUDPHeartbeat(
	pkt []byte,
	now time.Time,
	secretsForUUID func(uuidStr string) (serverID uint64, secrets []string, ok bool),
	recordNonce func(serverID, nonce uint64, now time.Time) bool,
) (uint64, bool) {
	if len(pkt) != udpHeartbeatPacketLen || pkt[0] != udpHeartbeatVersion {
		return 0, false
	}
	uuidStr, err := uuid.FormatUUID(pkt[1:17])
	if err != nil {
		return 0, false
	}
	tsMs := int64(binary.BigEndian.Uint64(pkt[17:25]))
	skew := now.Sub(time.UnixMilli(tsMs))
	if skew > udpHeartbeatMaxSkew || skew < -udpHeartbeatMaxSkew {
		return 0, false
	}
	nonce := binary.BigEndian.Uint64(pkt[25:33])
	serverID, secrets, ok := secretsForUUID(uuidStr)
	if !ok || serverID == 0 || len(secrets) == 0 {
		return 0, false
	}
	payload := pkt[:udpHeartbeatPayloadLen]
	sig := pkt[udpHeartbeatPayloadLen:udpHeartbeatPacketLen]
	matched := false
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(payload)
		if hmac.Equal(mac.Sum(nil), sig) {
			matched = true
			break
		}
	}
	if !matched {
		return 0, false
	}
	if recordNonce != nil && !recordNonce(serverID, nonce, now) {
		return 0, false
	}
	return serverID, true
}

func lookupUDPHeartbeatSecrets(uuidStr string) (uint64, []string, bool) {
	if singleton.ServerShared == nil {
		return 0, nil, false
	}
	serverID, found := singleton.ServerShared.UUIDToID(strings.ToLower(uuidStr))
	if !found {
		return 0, nil, false
	}
	server, _ := singleton.ServerShared.Get(serverID)
	if server == nil {
		return 0, nil, false
	}
	ownerID := server.GetUserID()
	var secrets []string
	if singleton.ServerTransferShared != nil {
		if s := singleton.ServerTransferShared.VerifiedHandshakeSecretForServer(serverID); s != "" {
			secrets = append(secrets, s)
		}
	}
	singleton.UserLock.RLock()
	if info, ok := singleton.UserInfoMap[ownerID]; ok && info.AgentSecret != "" {
		secrets = append(secrets, info.AgentSecret)
	}
	for secret, uid := range singleton.AgentSecretToUserId {
		if uid == 0 && secret != "" {
			secrets = append(secrets, secret)
		}
	}
	singleton.UserLock.RUnlock()
	if len(secrets) == 0 {
		return 0, nil, false
	}
	return serverID, secrets, true
}

// StartUDPHeartbeatServer opens an authenticated UDP liveness listener on addr.
// Malformed or unauthenticated datagrams are silently dropped with no reply to
// avoid any amplification surface. It closes automatically when ctx is canceled.
func StartUDPHeartbeatServer(ctx context.Context, addr string) error {
	pc, err := net.ListenPacket("udp", addr)
	if err != nil {
		return err
	}
	tracker := newUDPHeartbeatTracker()
	go func() {
		<-ctx.Done()
		_ = pc.Close()
	}()
	go func() {
		buf := make([]byte, udpHeartbeatReadBufferLen)
		for {
			n, _, err := pc.ReadFrom(buf)
			if err != nil {
				if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
					return
				}
				continue
			}
			if n != udpHeartbeatPacketLen {
				continue
			}
			now := time.Now()
			serverID, ok := ParseAndVerifyUDPHeartbeat(buf[:n], now, lookupUDPHeartbeatSecrets, tracker.recordNonce)
			if !ok {
				continue
			}
			server, _ := singleton.ServerShared.Get(serverID)
			if server == nil {
				continue
			}
			server.RecordUDPHeartbeat(now)
			if singleton.IsStandbyMode() && singleton.HAStandbyShared != nil {
				singleton.HAStandbyShared.RecordStandbyPresence(serverID, now)
			}
			if singleton.OnlineHistoryShared != nil && !server.RuntimeSnapshot().Reporting && tracker.shouldRecordOnline(serverID, now) {
				singleton.OnlineHistoryShared.RecordOnline(serverID, now)
			}
		}
	}()
	log.Printf("NEZHA>> UDP heartbeat listener started on %s", pc.LocalAddr().String())
	return nil
}

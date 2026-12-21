package main

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"net"
	"strings"
	"time"

	"github.com/hashicorp/go-uuid"
)

const (
	udpHeartbeatVersion     byte = 1
	udpHeartbeatPayloadLen       = 1 + 16 + 8 + 8
	udpHeartbeatPacketLen        = udpHeartbeatPayloadLen + 32
	udpHeartbeatInterval         = 10 * time.Second
	udpHeartbeatResolveTTL       = 5 * time.Minute
	udpHeartbeatWriteTimeout     = 2 * time.Second
)

func buildUDPHeartbeatPacket(uuidStr, secret string, now time.Time, nonce uint64) ([]byte, error) {
	uuidBytes, err := uuid.ParseUUID(strings.TrimSpace(uuidStr))
	if err != nil {
		return nil, err
	}
	pkt := make([]byte, udpHeartbeatPacketLen)
	pkt[0] = udpHeartbeatVersion
	copy(pkt[1:17], uuidBytes)
	binary.BigEndian.PutUint64(pkt[17:25], uint64(now.UnixMilli()))
	binary.BigEndian.PutUint64(pkt[25:33], nonce)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(pkt[:udpHeartbeatPayloadLen])
	copy(pkt[udpHeartbeatPayloadLen:], mac.Sum(nil))
	return pkt, nil
}

func randomUDPNonce() (uint64, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint64(b[:]), nil
}

// startUDPHeartbeatLoop transmits signed UDP heartbeats independently of the
// TCP gRPC reconnect loop. It uses an unconnected UDP socket so the OS selects
// the current egress IP automatically after dynamic-IP/NAT changes, and
// re-reads runtime config on each tick so rotated secrets take effect live.
func startUDPHeartbeatLoop(ctx context.Context) {
	var (
		pc           *net.UDPConn
		resolvedHost string
		resolvedAddr *net.UDPAddr
		resolvedAt   time.Time
	)
	reset := func() {
		if pc != nil {
			_ = pc.Close()
			pc = nil
		}
		resolvedAddr = nil
		resolvedHost = ""
	}
	defer reset()

	sendOnce := func() {
		cfg := loadRuntimeConfig()
		serverAddr := activeServerAddress(cfg)
		if cfg == nil || cfg.DisableUDPHeartbeat || activeServerTLS(cfg) || serverAddr == "" || cfg.ClientSecret == "" || cfg.UUID == "" {
			return
		}
		now := time.Now()
		if resolvedAddr == nil || resolvedHost != serverAddr || now.Sub(resolvedAt) >= udpHeartbeatResolveTTL {
			addr, err := net.ResolveUDPAddr("udp", serverAddr)
			if err != nil {
				printf("UDP heartbeat resolve %s failed: %v", serverAddr, err)
				return
			}
			resolvedAddr = addr
			resolvedHost = serverAddr
			resolvedAt = now
		}
		if pc == nil {
			conn, err := net.ListenUDP("udp", nil)
			if err != nil {
				printf("UDP heartbeat socket open failed: %v", err)
				return
			}
			pc = conn
		}
		nonce, err := randomUDPNonce()
		if err != nil {
			return
		}
		pkt, err := buildUDPHeartbeatPacket(cfg.UUID, cfg.ClientSecret, now, nonce)
		if err != nil {
			return
		}
		_ = pc.SetWriteDeadline(now.Add(udpHeartbeatWriteTimeout))
		if _, err := pc.WriteToUDP(pkt, resolvedAddr); err != nil {
			printf("UDP heartbeat send to %s failed: %v", serverAddr, err)
			reset()
		}
	}

	sendOnce()
	ticker := time.NewTicker(udpHeartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sendOnce()
		}
	}
}

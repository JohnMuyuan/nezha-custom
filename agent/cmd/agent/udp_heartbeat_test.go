package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"testing"
	"time"

	"github.com/hashicorp/go-uuid"
)

func TestBuildUDPHeartbeatPacket(t *testing.T) {
	const (
		uid    = "472b4f90-2c95-3fbe-1ba4-8085d74f3e1a"
		secret = "super-secret-token"
		nonce  = uint64(0x1122334455667788)
	)
	now := time.Unix(1_790_000_123, 456_000_000).UTC()
	pkt, err := buildUDPHeartbeatPacket(uid, secret, now, nonce)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(pkt) != udpHeartbeatPacketLen || pkt[0] != udpHeartbeatVersion {
		t.Fatalf("unexpected len=%d ver=%d", len(pkt), pkt[0])
	}
	gotUUID, err := uuid.FormatUUID(pkt[1:17])
	if err != nil || gotUUID != uid {
		t.Fatalf("uuid mismatch: got=%q err=%v", gotUUID, err)
	}
	if gotTs := int64(binary.BigEndian.Uint64(pkt[17:25])); gotTs != now.UnixMilli() {
		t.Fatalf("ts mismatch: got=%d want=%d", gotTs, now.UnixMilli())
	}
	if gotNonce := binary.BigEndian.Uint64(pkt[25:33]); gotNonce != nonce {
		t.Fatalf("nonce mismatch: got=%x want=%x", gotNonce, nonce)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(pkt[:udpHeartbeatPayloadLen])
	if !hmac.Equal(mac.Sum(nil), pkt[udpHeartbeatPayloadLen:]) {
		t.Fatal("HMAC mismatch")
	}
	if _, err := buildUDPHeartbeatPacket("not-a-uuid", secret, now, nonce); err == nil {
		t.Fatal("expected error for invalid uuid")
	}
}

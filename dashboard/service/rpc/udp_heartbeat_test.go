package rpc

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"testing"
	"time"

	"github.com/hashicorp/go-uuid"
	"github.com/stretchr/testify/require"
)

func makeTestUDPHeartbeat(t *testing.T, uuidStr, secret string, ts time.Time, nonce uint64) []byte {
	t.Helper()
	ub, err := uuid.ParseUUID(uuidStr)
	require.NoError(t, err)
	pkt := make([]byte, udpHeartbeatPacketLen)
	pkt[0] = udpHeartbeatVersion
	copy(pkt[1:17], ub)
	binary.BigEndian.PutUint64(pkt[17:25], uint64(ts.UnixMilli()))
	binary.BigEndian.PutUint64(pkt[25:33], nonce)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(pkt[:udpHeartbeatPayloadLen])
	copy(pkt[udpHeartbeatPayloadLen:], mac.Sum(nil))
	return pkt
}

func TestParseAndVerifyUDPHeartbeat(t *testing.T) {
	const (
		uid    = "472b4f90-2c95-3fbe-1ba4-8085d74f3e1a"
		secret = "super-secret-token"
	)
	now := time.Unix(1_790_000_000, 0).UTC()
	tracker := newUDPHeartbeatTracker()
	lookup := func(got string) (uint64, []string, bool) {
		if got == uid {
			return 42, []string{"old-secret", secret}, true
		}
		return 0, nil, false
	}

	pkt := makeTestUDPHeartbeat(t, uid, secret, now.Add(-5*time.Second), 99)
	sid, ok := ParseAndVerifyUDPHeartbeat(pkt, now, lookup, tracker.recordNonce)
	require.True(t, ok)
	require.Equal(t, uint64(42), sid)

	// Replay with the same nonce must be rejected.
	_, ok = ParseAndVerifyUDPHeartbeat(pkt, now, lookup, tracker.recordNonce)
	require.False(t, ok)

	// Wrong secret rejected.
	bad := makeTestUDPHeartbeat(t, uid, "wrong", now, 100)
	_, ok = ParseAndVerifyUDPHeartbeat(bad, now, lookup, tracker.recordNonce)
	require.False(t, ok)

	// Expired timestamp rejected.
	old := makeTestUDPHeartbeat(t, uid, secret, now.Add(-61*time.Second), 101)
	_, ok = ParseAndVerifyUDPHeartbeat(old, now, lookup, tracker.recordNonce)
	require.False(t, ok)

	// Future timestamp beyond skew rejected.
	future := makeTestUDPHeartbeat(t, uid, secret, now.Add(61*time.Second), 102)
	_, ok = ParseAndVerifyUDPHeartbeat(future, now, lookup, tracker.recordNonce)
	require.False(t, ok)

	// Truncated / wrong version rejected.
	_, ok = ParseAndVerifyUDPHeartbeat(pkt[:10], now, lookup, tracker.recordNonce)
	require.False(t, ok)
	pktV2 := append([]byte(nil), pkt...)
	pktV2[0] = 2
	_, ok = ParseAndVerifyUDPHeartbeat(pktV2, now, lookup, tracker.recordNonce)
	require.False(t, ok)

	// Nonce tracker expires old entries after TTL.
	_, ok = ParseAndVerifyUDPHeartbeat(makeTestUDPHeartbeat(t, uid, secret, now.Add(3*time.Minute), 99), now.Add(3*time.Minute), lookup, tracker.recordNonce)
	require.True(t, ok)
}

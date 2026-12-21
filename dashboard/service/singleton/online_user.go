package singleton

import (
	"cmp"
	"io"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/pkg/utils"
)

var (
	OnlineUserMap     = make(map[string]*model.OnlineUser)
	OnlineUserMapLock sync.Mutex
)

func AddOnlineUser(connId string, user *model.OnlineUser) {
	OnlineUserMapLock.Lock()
	defer OnlineUserMapLock.Unlock()
	OnlineUserMap[connId] = user
}

func normalizeOnlineUserIP(ip string) string {
	s := strings.TrimSpace(ip)
	if addr, err := netip.ParseAddr(s); err == nil {
		addr = addr.Unmap()
		if addr.Is6() && !addr.IsLoopback() {
			return netip.PrefixFrom(addr, 64).Masked().String()
		}
		return addr.String()
	}
	return s
}

func CountOnlineUsersByIP(ip string) int {
	target := normalizeOnlineUserIP(ip)
	if target == "" {
		return 0
	}
	OnlineUserMapLock.Lock()
	defer OnlineUserMapLock.Unlock()
	count := 0
	for _, u := range OnlineUserMap {
		if normalizeOnlineUserIP(u.IP) == target {
			count++
		}
	}
	return count
}

// AddOnlineUserWithLimit registers a viewer WebSocket connection while enforcing
// per-IP and global connection limits. When an IP reaches maxPerIP, its oldest
// existing connections are evicted and closed outside OnlineUserMapLock so a
// leaky client cannot accumulate unbounded sockets. If adding the connection
// would still exceed maxGlobal, the new connection is rejected without evicting
// any existing connections.
func AddOnlineUserWithLimit(connId string, user *model.OnlineUser, maxPerIP, maxGlobal int) (evicted int, rejected bool) {
	type ipEntry struct {
		id   string
		user *model.OnlineUser
	}

	targetIP := normalizeOnlineUserIP(user.IP)
	var toClose []io.Closer

	OnlineUserMapLock.Lock()
	var sameIP []ipEntry
	if maxPerIP > 0 && targetIP != "" {
		for id, existing := range OnlineUserMap {
			if id == connId {
				continue
			}
			if normalizeOnlineUserIP(existing.IP) == targetIP {
				sameIP = append(sameIP, ipEntry{id: id, user: existing})
			}
		}
	}

	evictCount := 0
	if maxPerIP > 0 && len(sameIP) >= maxPerIP {
		evictCount = len(sameIP) - maxPerIP + 1
	}

	_, replacingSameID := OnlineUserMap[connId]
	projectedTotal := len(OnlineUserMap) - evictCount
	if !replacingSameID {
		projectedTotal++
	}
	if maxGlobal > 0 && projectedTotal > maxGlobal {
		OnlineUserMapLock.Unlock()
		return 0, true
	}

	if evictCount > 0 {
		slices.SortFunc(sameIP, func(a, b ipEntry) int {
			if c := a.user.ConnectedAt.Compare(b.user.ConnectedAt); c != 0 {
				return c
			}
			return cmp.Compare(a.id, b.id)
		})
		for _, entry := range sameIP[:evictCount] {
			delete(OnlineUserMap, entry.id)
			if entry.user != nil && entry.user.Conn != nil {
				toClose = append(toClose, entry.user.Conn)
			}
			evicted++
		}
	}

	OnlineUserMap[connId] = user
	OnlineUserMapLock.Unlock()

	for _, c := range toClose {
		_ = c.Close()
	}
	return evicted, false
}

func RemoveOnlineUser(connId string) {
	OnlineUserMapLock.Lock()
	defer OnlineUserMapLock.Unlock()
	delete(OnlineUserMap, connId)
}

func BlockByIPs(ipList []string) error {
	OnlineUserMapLock.Lock()
	defer OnlineUserMapLock.Unlock()

	for _, ip := range ipList {
		if err := model.BlockIP(DB, ip, model.WAFBlockReasonTypeManual, model.BlockIDManual); err != nil {
			return err
		}
		for _, user := range OnlineUserMap {
			// The block covers the whole range (an IPv6 /64), not only this address.
			if model.SameWAFBlockRange(user.IP, ip) && user.Conn != nil {
				user.Conn.Close()
			}
		}
	}

	return nil
}

func GetOnlineUsers(limit, offset int) []*model.OnlineUser {
	OnlineUserMapLock.Lock()
	defer OnlineUserMapLock.Unlock()
	users := utils.MapValuesToSlice(OnlineUserMap)
	slices.SortFunc(users, func(i, j *model.OnlineUser) int {
		return i.ConnectedAt.Compare(j.ConnectedAt)
	})
	// Subtract before comparing: offset+limit can overflow even for valid positive inputs.
	if offset < 0 {
		offset = 0
	}
	if limit < 1 || offset >= len(users) {
		return nil
	}
	if limit >= len(users)-offset {
		return users[offset:]
	}
	return users[offset : offset+limit]
}

func GetOnlineUserCount() int {
	OnlineUserMapLock.Lock()
	defer OnlineUserMapLock.Unlock()
	return len(OnlineUserMap)
}

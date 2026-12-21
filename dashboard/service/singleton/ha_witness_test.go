package singleton

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nezhahq/nezha/model"
	pb "github.com/nezhahq/nezha/proto"
)

type fakeWitnessTaskStream struct {
	pb.NezhaService_RequestTaskServer
}

func makeOnlineWitnessPeer(id uint64, name, cc, ip string, now time.Time) *model.Server {
	s := &model.Server{
		Common: model.Common{ID: id},
		Name:   name,
		UUID:   "00000000-0000-0000-0000-0000000000" + strconvFormat(int64(id)),
		GeoIP:  &model.GeoIP{CountryCode: cc, IP: model.IP{IPv4Addr: ip}},
	}
	model.InitServer(s)
	s.RecordUDPHeartbeat(now)
	s.SetTaskStream(&fakeWitnessTaskStream{})
	return s
}

func TestHAWitnessProtectsUptimeWhenPeersReachTargetAndClosesWhenUnreachable(t *testing.T) {
	origDB := DB
	origConf := Conf
	origServerShared := ServerShared
	origOnline := OnlineHistoryShared
	origWitness := HAWitnessShared
	origGuard := HAGuardShared
	t.Cleanup(func() {
		DB = origDB
		Conf = origConf
		ServerShared = origServerShared
		OnlineHistoryShared = origOnline
		HAWitnessShared = origWitness
		HAGuardShared = origGuard
	})

	db := setupHATestDB(t)
	DB = db
	Conf = &ConfigClass{Config: &model.Config{}}
	HAGuardShared = NewHAGuard()

	now := time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC)
	target := makeOnlineWitnessPeer(37, "枣庄", "CN", "203.0.113.37", now)
	wUS := makeOnlineWitnessPeer(22, "搬瓦工", "US", "198.51.100.22", now)
	wHK := makeOnlineWitnessPeer(10, "HKLite", "HK", "198.51.100.10", now)
	wJP := makeOnlineWitnessPeer(15, "JPHyper", "JP", "198.51.100.15", now)

	sc := NewServerClass()
	sc.list[target.ID] = target
	sc.list[wUS.ID] = wUS
	sc.list[wHK.ID] = wHK
	sc.list[wJP.ID] = wJP
	ServerShared = sc

	oh := NewOnlineHistoryRecorder()
	OnlineHistoryShared = oh
	oh.RecordOnline(37, now.Add(-10*time.Minute))

	w := NewHAWitnessClass()
	w.nowFn = func() time.Time { return now }
	var mu sync.Mutex
	targetReachable := true
	w.probeFn = func(ctx context.Context, witness *model.Server, targetIP string) (bool, float64, string) {
		mu.Lock()
		ok := targetReachable
		mu.Unlock()
		if ok {
			return true, 42.5, ""
		}
		return false, 0, "timeout"
	}
	w.notifyFn = func(string) bool { return true }
	HAWitnessShared = w

	// Case 1: target disconnects, witnesses reach it -> Uptime stays open & offline alert suppressed
	if !w.BeginArbitration(target, now) {
		t.Fatal("expected BeginArbitration=true")
	}
	oh.RecordOffline(37, now) // must be deferred because witness is probing/protecting

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, prot, recs := w.SnapshotRecords()
		if prot == 1 && len(recs) == 1 && recs[0].Status == model.HAWitnessStatusAliveProtected {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !w.ProtectsOnlineHistory(37) {
		t.Fatal("expected target 37 uptime to be protected while witnesses reach it")
	}
	if sup, _ := w.SuppressesOfflineAlert(37); !sup {
		t.Fatal("expected offline alert suppressed while host is provably alive")
	}
	var ongoingCount int64
	if err := db.Model(&model.OnlineSession{}).Where("server_id = ? AND ongoing = ?", 37, true).Count(&ongoingCount).Error; err != nil {
		t.Fatal(err)
	}
	if ongoingCount != 1 {
		t.Fatalf("expected ongoing online session preserved, got count=%d", ongoingCount)
	}

	// Case 2: target reconnects -> clears arbitration cleanly
	w.RecordServerAlive(target)
	if w.ProtectsOnlineHistory(37) {
		t.Fatal("expected protection cleared after reconnect")
	}

	// Case 3: real outage -> all witnesses fail -> session closed & alert allowed
	mu.Lock()
	targetReachable = false
	mu.Unlock()
	now = now.Add(2 * time.Minute)
	wUS.RecordUDPHeartbeat(now)
	wHK.RecordUDPHeartbeat(now)
	wJP.RecordUDPHeartbeat(now)

	if !w.BeginArbitration(target, now) {
		t.Fatal("expected BeginArbitration=true for real outage")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, _, recs := w.SnapshotRecords()
		if len(recs) == 1 && recs[0].Status == model.HAWitnessStatusConfirmedOffline {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if w.ProtectsOnlineHistory(37) {
		t.Fatal("expected protection false once witnesses confirm unreachable")
	}
	if sup, _ := w.SuppressesOfflineAlert(37); sup {
		t.Fatal("expected offline alert allowed once witnesses confirm unreachable")
	}
	if err := db.Model(&model.OnlineSession{}).Where("server_id = ? AND ongoing = ?", 37, true).Count(&ongoingCount).Error; err != nil {
		t.Fatal(err)
	}
	if ongoingCount != 0 {
		t.Fatalf("expected ongoing online session closed on confirmed outage, got count=%d", ongoingCount)
	}
}

func TestHAWitnessRejectsSpoofedProbeResult(t *testing.T) {
	w := NewHAWitnessClass()
	taskID := haWitnessTaskIDMask | 99
	ch := make(chan *pb.TaskResult, 1)
	w.pending[taskID] = &pendingWitnessProbe{witnessID: 22, ch: ch}

	// Spoofed result from server 99 must be dropped and NOT delivered
	if !w.HandleProbeResult(99, &pb.TaskResult{Id: taskID, Successful: true, Delay: 10}) {
		t.Fatal("expected mask match to be consumed")
	}
	select {
	case <-ch:
		t.Fatal("spoofed result must not be delivered")
	default:
	}

	// Legitimate result from witness 22 succeeds
	if !w.HandleProbeResult(22, &pb.TaskResult{Id: taskID, Successful: true, Delay: 15}) {
		t.Fatal("expected legitimate result consumed")
	}
	select {
	case res := <-ch:
		if !res.GetSuccessful() || res.GetDelay() != 15 {
			t.Fatalf("unexpected result: %+v", res)
		}
	default:
		t.Fatal("expected legitimate result delivered")
	}
}

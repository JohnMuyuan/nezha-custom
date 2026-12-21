package singleton

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/nezhahq/nezha/model"
)

func TestSQLiteDSNWithPragmasAndWAL(t *testing.T) {
	require.Equal(t, ":memory:", sqliteDSNWithPragmas(":memory:"))
	require.Equal(t, "file::memory:?cache=shared", sqliteDSNWithPragmas("file::memory:?cache=shared"))

	dsn := sqliteDSNWithPragmas("/tmp/sqlite.db")
	require.Contains(t, dsn, "_busy_timeout=5000")
	require.Contains(t, dsn, "_synchronous=NORMAL")
	require.Contains(t, dsn, "_cache_size=-8000")
	require.Contains(t, dsn, "_temp_store=MEMORY")

	existing := sqliteDSNWithPragmas("/tmp/sqlite.db?_busy_timeout=1000")
	require.Equal(t, 1, strings.Count(existing, "_busy_timeout="))
	require.Contains(t, existing, "&_synchronous=NORMAL")

	dbPath := filepath.Join(t.TempDir(), "wal-test.db")
	originalConf, originalDB := Conf, DB
	Conf = &ConfigClass{Config: &model.Config{}}
	t.Cleanup(func() {
		if DB != nil && DB != originalDB {
			if sqlDB, err := DB.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
		Conf, DB = originalConf, originalDB
	})

	require.NoError(t, InitDBFromPath(dbPath))

	var journalMode string
	require.NoError(t, DB.Raw("PRAGMA journal_mode").Row().Scan(&journalMode))
	require.Equal(t, "wal", strings.ToLower(journalMode))

	var synchronous int
	require.NoError(t, DB.Raw("PRAGMA synchronous").Row().Scan(&synchronous))
	require.Equal(t, 1, synchronous, "NORMAL synchronous mode must be 1")

	var busyTimeout int
	require.NoError(t, DB.Raw("PRAGMA busy_timeout").Row().Scan(&busyTimeout))
	require.Equal(t, 5000, busyTimeout)
}

func TestOnlineHistoryBatchesMultipleServersInSweep(t *testing.T) {
	setupOnlineHistoryTestDB(t)
	r := NewOnlineHistoryRecorder()

	start := time.Now().UTC().Truncate(time.Second)
	for sid := uint64(1); sid <= 10; sid++ {
		r.RecordOnline(sid, start)
	}

	// Regular heartbeats at +28s should update in memory only (no per-server SQLite write).
	tick := start.Add(28 * time.Second)
	for sid := uint64(1); sid <= 10; sid++ {
		r.RecordOnline(sid, tick)
		stored := getOnlineSession(t, r.open[sid].id)
		require.True(t, stored.LastActiveAt.Equal(start), "server %d should defer heartbeat write to sweep", sid)
	}

	// One SweepStale flushes all 10 servers together in a single transaction.
	r.SweepStale(tick, func(uint64) (time.Time, bool) { return tick, true })
	for sid := uint64(1); sid <= 10; sid++ {
		stored := getOnlineSession(t, r.open[sid].id)
		require.True(t, stored.LastActiveAt.Equal(tick), "server %d should be persisted by batched sweep", sid)
		require.True(t, r.open[sid].lastPersist.Equal(tick))
	}
}

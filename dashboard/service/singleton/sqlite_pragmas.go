package singleton

import (
	"log"
	"strings"
)

func isSQLiteMemoryDSN(dsn string) bool {
	s := strings.TrimSpace(dsn)
	if s == "" || s == ":memory:" {
		return true
	}
	lower := strings.ToLower(s)
	return strings.Contains(lower, "mode=memory") || strings.HasPrefix(lower, "file::memory:")
}

// sqliteDSNWithPragmas appends connection-level SQLite pragmas that do not write
// pages on open (preserving page_count == 0 for enableIncrementalVacuumOnNewDB)
// while eliminating per-commit full fsync stalls and lock contention.
func sqliteDSNWithPragmas(path string) string {
	if isSQLiteMemoryDSN(path) {
		return path
	}
	params := []struct {
		key   string
		value string
	}{
		{"_busy_timeout", "5000"},
		{"_synchronous", "NORMAL"},
		{"_cache_size", "-8000"},
		{"_temp_store", "MEMORY"},
	}

	lower := strings.ToLower(path)
	var extra []string
	for _, p := range params {
		if strings.Contains(lower, strings.ToLower(p.key)+"=") {
			continue
		}
		extra = append(extra, p.key+"="+p.value)
	}
	if len(extra) == 0 {
		return path
	}
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return path + sep + strings.Join(extra, "&")
}

// enableSQLiteWALMode switches file-backed SQLite databases to WAL mode after
// incremental auto_vacuum initialization so readers never block writers and
// batched transactions avoid rollback-journal fsync storms.
func enableSQLiteWALMode(path string) {
	if DB == nil || isSQLiteMemoryDSN(path) {
		return
	}
	var mode string
	if err := DB.Raw("PRAGMA journal_mode = WAL").Row().Scan(&mode); err != nil {
		log.Printf("NEZHA>> SQLite: failed to enable WAL mode: %v", err)
		return
	}
	if err := DB.Exec("PRAGMA wal_autocheckpoint = 1000").Error; err != nil {
		log.Printf("NEZHA>> SQLite: failed to set wal_autocheckpoint: %v", err)
	}
	if err := DB.Exec("PRAGMA synchronous = NORMAL").Error; err != nil {
		log.Printf("NEZHA>> SQLite: failed to set synchronous=NORMAL: %v", err)
	}
	if err := DB.Exec("PRAGMA busy_timeout = 5000").Error; err != nil {
		log.Printf("NEZHA>> SQLite: failed to set busy_timeout: %v", err)
	}
}

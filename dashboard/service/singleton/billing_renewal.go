package singleton

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nezhahq/nezha/model"
)

var billingRenewalRunning atomic.Bool

// CurrentLocation returns the configured Dashboard timezone location.
func CurrentLocation() *time.Location {
	return currentLocation()
}

type billingDateStyle int

const (
	billingDateRFC3339MillisZ billingDateStyle = iota
	billingDateRFC3339Z
	billingDateRFC3339Offset
	billingDateLocalISO
	billingDateLocalSpace
	billingDateDashOnly
	billingDateSlashOnly
)

func parseBillingDateWithStyle(raw string, loc *time.Location) (time.Time, billingDateStyle, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.HasPrefix(s, "0000-00-00") {
		return time.Time{}, billingDateRFC3339MillisZ, false
	}

	// Detect exact layout so formatted output stays identical to Nezha Admin/User conventions
	// (especially JS Date.toISOString() "2006-01-02T15:04:05.000Z").
	if strings.HasSuffix(s, "Z") || strings.HasSuffix(s, "z") {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			if strings.Contains(s, ".") {
				return t, billingDateRFC3339MillisZ, true
			}
			return t, billingDateRFC3339Z, true
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return t, billingDateRFC3339Offset, true
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t, billingDateRFC3339Offset, true
	}

	localLayouts := []struct {
		layout string
		style  billingDateStyle
	}{
		{"2006-01-02T15:04:05-07:00", billingDateRFC3339Offset},
		{"2006-01-02T15:04:05", billingDateLocalISO},
		{"2006-01-02 15:04:05", billingDateLocalSpace},
		{"2006-01-02", billingDateDashOnly},
		{"2006/01/02", billingDateSlashOnly},
	}
	for _, entry := range localLayouts {
		if t, err := time.ParseInLocation(entry.layout, s, loc); err == nil {
			return t, entry.style, true
		}
	}
	return time.Time{}, billingDateRFC3339MillisZ, false
}

func formatBillingDateWithStyle(t time.Time, style billingDateStyle, origLoc, panelLoc *time.Location) string {
	switch style {
	case billingDateRFC3339MillisZ:
		return t.UTC().Format("2006-01-02T15:04:05.000Z")
	case billingDateRFC3339Z:
		return t.UTC().Format(time.RFC3339)
	case billingDateRFC3339Offset:
		if origLoc == nil {
			origLoc = panelLoc
		}
		return t.In(origLoc).Format(time.RFC3339)
	case billingDateLocalISO:
		return t.In(panelLoc).Format("2006-01-02T15:04:05")
	case billingDateLocalSpace:
		return t.In(panelLoc).Format("2006-01-02 15:04:05")
	case billingDateDashOnly:
		return t.In(panelLoc).Format("2006-01-02")
	case billingDateSlashOnly:
		return t.In(panelLoc).Format("2006/01/02")
	default:
		return t.UTC().Format("2006-01-02T15:04:05.000Z")
	}
}

// parseBillingCycleUnit resolves Nezha billingDataMod.cycle into a stepping unit.
// Half-year MUST be checked before Year so "半年" / "half-year" does not match "年"/"year".
func parseBillingCycleUnit(cycleRaw string) (kind string, count int, ok bool) {
	lower := strings.ToLower(strings.TrimSpace(cycleRaw))
	if lower == "" || lower == "-" || strings.Contains(lower, "一次性") || strings.Contains(lower, "one") {
		return "", 0, false
	}
	switch {
	case lower == "d" || strings.Contains(lower, "day") || strings.Contains(lower, "天") || strings.Contains(lower, "日"):
		return "day", 1, true
	case lower == "w" || lower == "wk" || strings.Contains(lower, "week") || strings.Contains(lower, "周"):
		return "week", 7, true
	case lower == "h" || lower == "半" || strings.Contains(lower, "半年") || strings.Contains(lower, "half") || strings.Contains(lower, "semi"):
		return "month", 6, true
	case lower == "y" || strings.Contains(lower, "年") || strings.Contains(lower, "year") || strings.Contains(lower, "yr") || strings.Contains(lower, "annual"):
		return "month", 12, true
	case lower == "q" || lower == "qr" || lower == "qtr" || strings.Contains(lower, "季") || strings.Contains(lower, "quarter"):
		return "month", 3, true
	case lower == "m" || lower == "mo" || lower == "mon" || strings.Contains(lower, "月") || strings.Contains(lower, "month"):
		return "month", 1, true
	default:
		return "", 0, false
	}
}

// advanceBillingCycleRange steps base forward in base.Location() by whole billing cycles
// without month-end day drift until nextEnd.After(now), returning (prevEnd, nextEnd, true).
// If base is already after now or cycleRaw is not a recognized recurring cycle, returns (base, base, false).
func advanceBillingCycleRange(base time.Time, cycleRaw string, now time.Time) (prevEnd, nextEnd time.Time, advanced bool) {
	if base.After(now) {
		return base, base, false
	}
	kind, count, ok := parseBillingCycleUnit(cycleRaw)
	if !ok {
		return base, base, false
	}

	loc := base.Location()
	prev := base
	switch kind {
	case "day":
		for k := 1; k <= 40000; k++ {
			cand := base.AddDate(0, 0, k*count)
			if cand.After(now) {
				return prev, cand, true
			}
			prev = cand
		}
		return prev, prev, false
	case "week":
		for k := 1; k <= 6000; k++ {
			cand := base.AddDate(0, 0, k*count)
			if cand.After(now) {
				return prev, cand, true
			}
			prev = cand
		}
		return prev, prev, false
	default: // "month" (1 / 3 / 6 / 12)
		for k := 1; k <= 2400; k++ {
			cand := makeClampedMonthDate(
				base.Year(),
				base.Month()+time.Month(k*count),
				base.Day(),
				base.Hour(),
				base.Minute(),
				base.Second(),
				loc,
			)
			if cand.After(now) {
				return prev, cand, true
			}
			prev = cand
		}
		return prev, prev, false
	}
}

// AdvanceAutoRenewalPublicNote checks a server's public_note JSON and, when billingDataMod
// has autoRenewal == "1", a recognized recurring cycle, and endDate <= now, rolls startDate
// and endDate forward to the active billing cycle while preserving all other fields and
// staying strictly compatible with Admin's PublicNoteSchema.strict().
func AdvanceAutoRenewalPublicNote(publicNote string, now time.Time) (string, bool) {
	trimmed := strings.TrimSpace(publicNote)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return publicNote, false
	}

	var root map[string]any
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return publicNote, false
	}
	billing, ok := root["billingDataMod"].(map[string]any)
	if !ok || billing == nil {
		return publicNote, false
	}

	autoRen, _ := billing["autoRenewal"].(string)
	if strings.TrimSpace(autoRen) != "1" {
		return publicNote, false
	}

	endRaw, _ := billing["endDate"].(string)
	endRawTrimmed := strings.TrimSpace(endRaw)
	if endRawTrimmed == "" || strings.HasPrefix(endRawTrimmed, "0000-00-00") {
		return publicNote, false
	}

	cycleRaw, _ := billing["cycle"].(string)
	if _, _, validCycle := parseBillingCycleUnit(cycleRaw); !validCycle {
		return publicNote, false
	}

	loc := now.Location()
	endOrig, endStyle, parsed := parseBillingDateWithStyle(endRawTrimmed, loc)
	if !parsed {
		return publicNote, false
	}
	endLocal := endOrig.In(loc)
	if endLocal.After(now) {
		return publicNote, false
	}

	prevEnd, nextEnd, advanced := advanceBillingCycleRange(endLocal, cycleRaw, now)
	if !advanced {
		return publicNote, false
	}

	billing["endDate"] = formatBillingDateWithStyle(nextEnd, endStyle, endOrig.Location(), loc)

	// Keep startDate aligned with the current active cycle [prevEnd, nextEnd], preserving its style.
	startStyle := endStyle
	startOrigLoc := endOrig.Location()
	if startRaw, ok := billing["startDate"].(string); ok && strings.TrimSpace(startRaw) != "" {
		if sOrig, sStyle, sParsed := parseBillingDateWithStyle(startRaw, loc); sParsed {
			startStyle = sStyle
			startOrigLoc = sOrig.Location()
		}
	}
	billing["startDate"] = formatBillingDateWithStyle(prevEnd, startStyle, startOrigLoc, loc)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(root); err != nil {
		return publicNote, false
	}
	nextNote := strings.TrimSuffix(buf.String(), "\n")
	if nextNote == publicNote {
		return publicNote, false
	}
	return nextNote, true
}

// RefreshAutoRenewalPublicNotes scans all servers and persists rolled-over billing dates
// for auto-renewing servers whose endDate has elapsed. Safe to call on startup and from
// periodic cron ticks; performs zero DB writes when nothing is due and never runs in Standby mode.
func RefreshAutoRenewalPublicNotes(now time.Time) int {
	if IsStandbyMode() || ServerShared == nil || DB == nil {
		return 0
	}
	if !billingRenewalRunning.CompareAndSwap(false, true) {
		return 0
	}
	defer billingRenewalRunning.Store(false)

	loc := currentLocation()
	localNow := now.In(loc)

	type pendingUpdate struct {
		id      uint64
		name    string
		oldNote string
		newNote string
	}
	var updates []pendingUpdate

	for _, srv := range ServerShared.Range {
		if srv == nil || strings.TrimSpace(srv.PublicNote) == "" {
			continue
		}
		if nextNote, changed := AdvanceAutoRenewalPublicNote(srv.PublicNote, localNow); changed {
			updates = append(updates, pendingUpdate{
				id:      srv.ID,
				name:    srv.Name,
				oldNote: srv.PublicNote,
				newNote: nextNote,
			})
		}
	}
	if len(updates) == 0 {
		return 0
	}

	updatedCount := 0
	for _, u := range updates {
		// Optimistic concurrency guard: never clobber a concurrent admin edit.
		res := DB.Model(&model.Server{}).
			Where("id = ? AND public_note = ?", u.id, u.oldNote).
			Update("public_note", u.newNote)
		if res.Error != nil {
			log.Printf("NEZHA>> AutoRenewal public_note update failed for server #%d (%s): %v", u.id, u.name, res.Error)
			continue
		}
		if res.RowsAffected == 0 {
			continue
		}
		if ServerShared.UpdatePublicNote(u.id, u.oldNote, u.newNote) {
			updatedCount++
			log.Printf("NEZHA>> AutoRenewal rolled forward public_note for server #%d (%s)", u.id, u.name)
		}
	}

	if updatedCount > 0 {
		InvalidateAutoCycleTrafficCache()
		if HAStandbyShared != nil && Conf != nil && strings.TrimSpace(Conf.HA.StandbySyncURL) != "" {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				if err := HAStandbyShared.PushSyncToStandby(ctx); err != nil {
					log.Printf("NEZHA>> AutoRenewal standby sync failed: %v", err)
				}
			}()
		}
	}
	return updatedCount
}

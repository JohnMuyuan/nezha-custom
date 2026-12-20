package model

import (
	"gorm.io/gorm"
	"math"
	"sort"
	"time"
)

// 在线统计窗口的取值边界（天）。后台管理端可设置统计范围，查询窗口不允许
// 超过该设置，历史数据按该设置做保留清理。
const (
	DefaultOnlineStatsDays    = 7
	GuestMaxOnlineStatsDays   = 90
	MinOnlineStatsDays        = 7
	MaxOnlineStatsDays        = 3650
	DefaultOnlineSummarySlots = 60
	MinOnlineSummarySlots     = 12
	MaxOnlineSummarySlots     = 120
)

// OnlineActiveWindow 服务器状态上报距该窗口内视为在线。与 MCP server.list
// 的 onlineWindow 口径保持一致；超过该窗口未上报的进行中会话由定时清扫关闭。
const OnlineActiveWindow = 30 * time.Second

// OnlineSession 记录一台服务器的一段连续在线时间。Ongoing=true 表示会话
// 仍在进行（此时 EndedAt 为零值）；会话结束时写入 EndedAt 并置 Ongoing=false。
// LastActiveAt 由上报侧节流持久化，用于 dashboard 异常停机后把进行中的会话
// 结转到最后一次已知活跃时刻。
type OnlineSession struct {
	ID        uint64    `gorm:"primaryKey" json:"id,omitempty"`
	CreatedAt time.Time `gorm:"index;<-:create" json:"created_at,omitempty"`
	UpdatedAt time.Time `gorm:"autoUpdateTime" json:"updated_at,omitempty"`
	ServerID  uint64    `gorm:"index:idx_online_sessions_server_started;index:idx_online_sessions_server_closed,priority:1;index:idx_online_sessions_server_open,priority:1" json:"server_id,omitempty"`
	StartedAt time.Time `gorm:"index:idx_online_sessions_server_started;index:idx_online_sessions_server_open,priority:3" json:"started_at,omitempty"`
	EndedAt   time.Time `gorm:"index;index:idx_online_sessions_server_closed,priority:3" json:"ended_at,omitempty"` // 会话结束时刻，进行中为零值
	// 上报侧节流持久化的最后活跃时刻（≥OnlineActiveWindow 间隔写一次）
	LastActiveAt time.Time `json:"last_active_at,omitempty"`
	Ongoing      bool      `gorm:"index:idx_online_sessions_server_closed,priority:2;index:idx_online_sessions_server_open,priority:2" json:"ongoing"`
}

// BeforeSave keeps SQLite's lexicographic timestamp comparisons chronological.
// Query parameters and map-based updates must use UTC as well.
func (s *OnlineSession) BeforeSave(_ *gorm.DB) error {
	s.StartedAt = s.StartedAt.UTC()
	s.EndedAt = s.EndedAt.UTC()
	s.LastActiveAt = s.LastActiveAt.UTC()
	return nil
}

// OnlinePeriod 是裁剪到查询窗口后的在线时间段，供前端时间轴直接渲染。
type OnlinePeriod struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end"`
	Ongoing bool      `json:"ongoing"`
}

// DailyOnlineStat 是单个自然日（面板时区）在查询窗口内的在线秒数。
// 窗口首尾为非整日时，只统计与窗口重叠的部分。
type DailyOnlineStat struct {
	Date          string `json:"date"`
	OnlineSeconds uint64 `json:"online_seconds"`
}

// OnlineHistoryResponse 是单台服务器在线时间段统计的聚合结果。
type OnlineHistoryResponse struct {
	ServerID   uint64 `json:"server_id"`
	ServerName string `json:"server_name"`
	Days       int    `json:"days"`
	MaxDays    int    `json:"max_days"`
	// Daily 拆日所用面板时区：IANA 名与窗口末端相对 UTC 的偏移秒数，
	// 前端按同一时区渲染，保证跨时区访客的图形与数字一致
	Timezone           string    `json:"timezone"`
	TzOffset           int       `json:"tz_offset"`
	WindowStart        time.Time `json:"window_start"`
	WindowEnd          time.Time `json:"window_end"`
	TotalOnlineSeconds uint64    `json:"total_online_seconds"`
	OnlineRate         float64   `json:"online_rate"`
	TrackedSeconds     uint64                  `json:"tracked_seconds,omitempty"`
	TrackedDays        int                     `json:"tracked_days,omitempty"`
	TrackedOnlineRate  *float64                `json:"tracked_online_rate,omitempty"`
	DataStart          *time.Time              `json:"data_start,omitempty"`
	CurrentlyOnline    bool                    `json:"currently_online"`
	// 从未上报过的服务器该值为 nil；指针避免把 Go 零值时间序列化成 0001-01-01
	LastActive   *time.Time              `json:"last_active,omitempty"`
	Periods      []OnlinePeriod          `json:"periods"`
	Daily        []DailyOnlineStat       `json:"daily"`
	DailySummary []DailyOnlineSummaryDay `json:"daily_summary,omitempty"`
}

// DailyOnlineSummaryDay 是首页卡片 30 天在线率条的单日聚合数据。
// TrackedSeconds 为 0 表示该日尚无统计记录（早于服务器创建或系统开始记录时刻）。
type DailyOnlineSummaryDay struct {
	Date           string `json:"date"`
	OnlineSeconds  uint64 `json:"online_seconds"`
	TrackedSeconds uint64 `json:"tracked_seconds"`
}

// OnlineSummarySlot 是将在线统计窗口等分为固定格数后的单个时间槽。
// 无论总跨度为 1/7/30/90 天，格子数保持固定，每格对应更精细或更长的连续时段。
type OnlineSummarySlot struct {
	Start          time.Time `json:"start"`
	End            time.Time `json:"end"`
	OnlineSeconds  uint64    `json:"online_seconds"`
	TrackedSeconds uint64    `json:"tracked_seconds"`
}

// ServerOnlineSummary 是单台服务器在首页卡片展示用的最近 N 天在线率摘要。
type ServerOnlineSummary struct {
	ServerID           uint64                  `json:"server_id"`
	OnlineRate         *float64                `json:"online_rate"`
	TotalOnlineSeconds uint64                  `json:"total_online_seconds"`
	TrackedSeconds     uint64                  `json:"tracked_seconds"`
	TrackedDays        int                     `json:"tracked_days"`
	CurrentlyOnline    bool                    `json:"currently_online"`
	Daily              []DailyOnlineSummaryDay `json:"daily"`
	Slots              []OnlineSummarySlot     `json:"slots,omitempty"`
}

// OnlineSummaryResponse 批量返回所有可见服务器的最近 N 天在线率摘要。
type OnlineSummaryResponse struct {
	Days        int                            `json:"days"`
	MaxDays     int                            `json:"max_days"`
	Slots       int                            `json:"slots,omitempty"`
	Timezone    string                         `json:"timezone"`
	WindowStart time.Time                      `json:"window_start"`
	WindowEnd   time.Time                      `json:"window_end"`
	Servers     map[uint64]ServerOnlineSummary `json:"servers"`
}

// OnlineSummaryWindowStart 返回覆盖最近 days 个自然日（含今天）的起始日界。
func OnlineSummaryWindowStart(now time.Time, days int, loc *time.Location) time.Time {
	if loc == nil {
		loc = time.UTC
	}
	if days < 1 {
		days = 1
	}
	nowLoc := now.In(loc)
	todayDate := time.Date(nowLoc.Year(), nowLoc.Month(), nowLoc.Day(), 0, 0, 0, 0, time.UTC)
	firstDate := todayDate.AddDate(0, 0, -(days - 1))
	return onlineCalendarBoundary(firstDate, loc).UTC()
}

// BuildDailyOnlineSummary 按面板时区生成恰好 days 个自然日（从 days-1 天前到今天）的在线率明细。
// dataStart 表示该服务器最早的有效统计起点；早于 dataStart 的日期 TrackedSeconds=0（未统计），
// 避免新机或刚开启在线统计功能时将无数据日期误标为红色离线。
func BuildDailyOnlineSummary(
	periods []OnlinePeriod,
	now time.Time,
	days int,
	loc *time.Location,
	dataStart time.Time,
) (daily []DailyOnlineSummaryDay, totalOnline uint64, totalTracked uint64, trackedDays int, rate *float64) {
	if loc == nil {
		loc = time.UTC
	}
	if days < 1 {
		days = 1
	}
	nowUTC := now.UTC()
	nowLoc := now.In(loc)
	todayDate := time.Date(nowLoc.Year(), nowLoc.Month(), nowLoc.Day(), 0, 0, 0, 0, time.UTC)
	firstDate := todayDate.AddDate(0, 0, -(days - 1))

	daily = make([]DailyOnlineSummaryDay, 0, days)
	dayStarts := make([]time.Time, 0, days)
	dayEnds := make([]time.Time, 0, days)

	for i := 0; i < days; i++ {
		d := firstDate.AddDate(0, 0, i)
		start := onlineCalendarBoundary(d, loc).UTC()
		end := onlineCalendarBoundary(d.AddDate(0, 0, 1), loc).UTC()
		if end.After(nowUTC) {
			end = nowUTC
		}
		if !start.Before(end) {
			end = start
		}
		dayStarts = append(dayStarts, start)
		dayEnds = append(dayEnds, end)
		daily = append(daily, DailyOnlineSummaryDay{Date: d.Format("2006-01-02")})
	}

	dayDurations := make([]time.Duration, len(daily))
	for _, p := range periods {
		pStart := p.Start.UTC()
		pEnd := p.End.UTC()
		if !pStart.Before(pEnd) {
			continue
		}
		i := sort.Search(len(dayStarts), func(idx int) bool {
			return dayStarts[idx].After(pStart)
		}) - 1
		if i < 0 {
			i = 0
		}
		for ; i < len(dayStarts) && dayStarts[i].Before(pEnd); i++ {
			overlapStart := maxTime(pStart, dayStarts[i])
			overlapEnd := minTime(pEnd, dayEnds[i])
			if overlapStart.Before(overlapEnd) {
				dayDurations[i] += overlapEnd.Sub(overlapStart)
			}
		}
	}

	var dataStartUTC time.Time
	if !dataStart.IsZero() {
		dataStartUTC = dataStart.UTC()
	}

	for i := range daily {
		var trackedDur time.Duration
		if !dataStartUTC.IsZero() && dayEnds[i].After(dataStartUTC) {
			tStart := maxTime(dayStarts[i], dataStartUTC)
			if tStart.Before(dayEnds[i]) {
				trackedDur = dayEnds[i].Sub(tStart)
			}
		}
		// 若该日已有实际在线会话但因时钟误差早于 dataStart，仍按实际在线时长补足 trackedDur
		if dayDurations[i] > trackedDur {
			trackedDur = dayDurations[i]
		}
		onlineSec := uint64(dayDurations[i].Seconds())
		trackedSec := uint64(trackedDur.Seconds())
		if onlineSec > trackedSec {
			onlineSec = trackedSec
		}
		daily[i].OnlineSeconds = onlineSec
		daily[i].TrackedSeconds = trackedSec
		if trackedSec > 0 {
			trackedDays++
			totalOnline += onlineSec
			totalTracked += trackedSec
		}
	}

	if totalTracked > 0 {
		v := math.Min(100, math.Max(0, float64(totalOnline)/float64(totalTracked)*100))
		v = math.Round(v*100) / 100
		rate = &v
	}
	return daily, totalOnline, totalTracked, trackedDays, rate
}

// BuildOnlineSummarySlots 将 [windowStart, windowEnd] 均匀切分为 slotCount 个固定时间槽，
// 精确汇总每个槽位内的在线秒数与有效统计秒数（早于 dataStart 的部分不计入分母）。
func BuildOnlineSummarySlots(
	periods []OnlinePeriod,
	windowStart, windowEnd time.Time,
	slotCount int,
	dataStart time.Time,
) []OnlineSummarySlot {
	if slotCount < 1 {
		slotCount = DefaultOnlineSummarySlots
	}
	startUTC := windowStart.UTC()
	endUTC := windowEnd.UTC()
	totalDur := endUTC.Sub(startUTC)
	if totalDur <= 0 {
		return nil
	}

	slots := make([]OnlineSummarySlot, slotCount)
	slotStarts := make([]time.Time, slotCount)
	slotEnds := make([]time.Time, slotCount)
	for i := 0; i < slotCount; i++ {
		s := startUTC.Add(time.Duration(int64(totalDur) * int64(i) / int64(slotCount)))
		var e time.Time
		if i == slotCount-1 {
			e = endUTC
		} else {
			e = startUTC.Add(time.Duration(int64(totalDur) * int64(i+1) / int64(slotCount)))
		}
		slotStarts[i] = s
		slotEnds[i] = e
		slots[i] = OnlineSummarySlot{Start: s, End: e}
	}

	slotDurations := make([]time.Duration, slotCount)
	for _, p := range periods {
		pStart := p.Start.UTC()
		pEnd := p.End.UTC()
		if !pStart.Before(pEnd) {
			continue
		}
		i := sort.Search(slotCount, func(idx int) bool {
			return slotStarts[idx].After(pStart)
		}) - 1
		if i < 0 {
			i = 0
		}
		for ; i < slotCount && slotStarts[i].Before(pEnd); i++ {
			overlapStart := maxTime(pStart, slotStarts[i])
			overlapEnd := minTime(pEnd, slotEnds[i])
			if overlapStart.Before(overlapEnd) {
				slotDurations[i] += overlapEnd.Sub(overlapStart)
			}
		}
	}

	var dataStartUTC time.Time
	if !dataStart.IsZero() {
		dataStartUTC = dataStart.UTC()
	}

	for i := range slots {
		var trackedDur time.Duration
		if !dataStartUTC.IsZero() && slotEnds[i].After(dataStartUTC) {
			tStart := maxTime(slotStarts[i], dataStartUTC)
			if tStart.Before(slotEnds[i]) {
				trackedDur = slotEnds[i].Sub(tStart)
			}
		}
		if slotDurations[i] > trackedDur {
			trackedDur = slotDurations[i]
		}
		onlineSec := uint64(math.Round(slotDurations[i].Seconds()))
		trackedSec := uint64(math.Round(trackedDur.Seconds()))
		if onlineSec > trackedSec {
			onlineSec = trackedSec
		}
		slots[i].OnlineSeconds = onlineSec
		slots[i].TrackedSeconds = trackedSec
	}
	return slots
}

// ClipOnlineSessions 把与窗口 [windowStart, windowEnd) 相交的会话裁剪成
// OnlinePeriod 列表。进行中的会话以 windowEnd 为右边界（保留 Ongoing 标记）。
// 输入需按 StartedAt 升序；输出与输入同序。
func ClipOnlineSessions(sessions []OnlineSession, windowStart, windowEnd time.Time) []OnlinePeriod {
	periods := make([]OnlinePeriod, 0, len(sessions))
	for _, s := range sessions {
		start := s.StartedAt
		if start.Before(windowStart) {
			start = windowStart
		}
		end := s.EndedAt
		ongoing := s.Ongoing || end.IsZero()
		if ongoing || end.After(windowEnd) {
			end = windowEnd
		}
		if !start.Before(end) {
			// 与窗口零交集（理论上不会由查询条件选出）或空会话
			continue
		}
		periods = append(periods, OnlinePeriod{Start: start, End: end, Ongoing: ongoing})
	}
	return periods
}

// DailyOnlineBreakdown 把在线时间段按面板时区的自然日拆分，返回窗口覆盖的
// 每一天的在线秒数（含在线为 0 秒的日期），按日期升序。
// 取整口径：每天先累计原始时长（日界切分不损失精度），仅在每日汇总时向下
// 取整一次；调用方以各日之和作为总时长，保证响应内部 total 与 daily[] 严格
// 对账，不与"逐段截断再累加"的口径混用（亚秒会话会让后者系统性偏小）。
// 时段二分定位起始日界后逐日推进，复杂度 O(P·log D + D)；单服务器的会话
// 互不重叠，内层推进总量受窗口天数约束，长窗口（如 days=3650）下不会出现
// 时段数×天数的双重循环。
func DailyOnlineBreakdown(periods []OnlinePeriod, windowStart, windowEnd time.Time, loc *time.Location) []DailyOnlineStat {
	first := windowStart.In(loc)
	// Advance a timezone-independent calendar, not a normalized local midnight:
	// midnight DST gaps can normalize into the previous day and repeat dates.
	date := time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, time.UTC)
	var days []DailyOnlineStat
	var dayStarts, dayEnds []time.Time
	for {
		start := onlineCalendarBoundary(date, loc)
		if !start.Before(windowEnd) {
			break
		}
		nextDate := date.AddDate(0, 0, 1)
		end := onlineCalendarBoundary(nextDate, loc)
		if start.Before(end) {
			dayStarts = append(dayStarts, start)
			dayEnds = append(dayEnds, end)
			days = append(days, DailyOnlineStat{Date: date.Format("2006-01-02")})
		}
		date = nextDate
	}

	if len(days) == 0 {
		return days
	}

	dayDurations := make([]time.Duration, len(days))
	for _, p := range periods {
		// 该时段覆盖的第一天：不晚于时段开始的最后一个日界
		i := sort.Search(len(dayStarts), func(i int) bool {
			return dayStarts[i].After(p.Start)
		}) - 1
		if i < 0 {
			i = 0
		}
		// 逐日推进，累加该时段与每一天 [dayStart, nextDay) 的交集
		for ; i < len(dayStarts) && dayStarts[i].Before(p.End); i++ {
			overlapStart := maxTime(p.Start, dayStarts[i])
			overlapEnd := minTime(p.End, dayEnds[i])
			if overlapStart.Before(overlapEnd) {
				dayDurations[i] += overlapEnd.Sub(overlapStart)
			}
		}
	}
	for i := range days {
		days[i].OnlineSeconds = uint64(dayDurations[i].Seconds())
	}
	return days
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// A missing midnight (or an entirely skipped date) starts at the timezone
// transition, not at the previous date returned by time.Date normalization.
func onlineCalendarBoundary(date time.Time, loc *time.Location) time.Time {
	boundary := time.Date(date.Year(), date.Month(), date.Day(), 0, 0, 0, 0, loc)
	if boundary.Format("2006-01-02") < date.Format("2006-01-02") {
		_, end := boundary.ZoneBounds()
		if !end.IsZero() {
			return end
		}
	}
	// time.Date may choose the second midnight in a rollback. Recover the
	// earlier occurrence using the offset on the preceding side of the transition.
	zoneStart, _ := boundary.ZoneBounds()
	if !zoneStart.IsZero() {
		_, currentOffset := boundary.Zone()
		_, previousOffset := zoneStart.Add(-time.Nanosecond).Zone()
		if previousOffset > currentOffset {
			earlier := boundary.Add(-time.Duration(previousOffset-currentOffset) * time.Second)
			if earlier.Format("2006-01-02 15:04:05") == boundary.Format("2006-01-02 15:04:05") {
				boundary = earlier
			}
		}
	}
	return boundary
}

// OnlineHistoryWindowStart defines the shared query and retention calendar window.
func OnlineHistoryWindowStart(now time.Time, days int, loc *time.Location) time.Time {
	// Calendar days follow the dashboard timezone, not the host timezone;
	// DST days can contain 23 or 25 hours. Queries and pruning must agree.
	if loc == nil {
		loc = time.UTC
	}
	return now.In(loc).AddDate(0, 0, -days).UTC()
}

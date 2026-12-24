package controller

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

const (
	onlineSummaryCacheTTL       = 60 * time.Second
	onlineSummaryCacheStaleTTL  = 180 * time.Second
	onlineHistoryShortCacheTTL  = 30 * time.Second
	onlineHistoryShortStaleTTL  = 90 * time.Second
	onlineHistoryLongCacheTTL   = 60 * time.Second
	onlineHistoryLongStaleTTL   = 180 * time.Second
)

// Get server online history
// @Summary Get server online history
// @Security BearerAuth
// @Schemes
// @Description Get online periods and aggregated uptime statistics of a specific server
// @Tags common
// @Param id path uint true "Server ID"
// @Param days query int false "Query window in days (default: configured online_stats_days, clamped to it)"
// @Produce json
// @Success 200 {object} model.CommonResponse[model.OnlineHistoryResponse]
// @Router /server/{id}/online-history [get]
func getServerOnlineHistory(c *gin.Context) (*model.OnlineHistoryResponse, error) {
	idStr := c.Param("id")
	serverID, err := strconv.ParseUint(idStr, 10, 64)
	if err != nil {
		return nil, err
	}

	server, ok := singleton.ServerShared.Get(serverID)
	// Hidden and unknown IDs deliberately share one response so sequential
	// server IDs cannot be enumerated by callers who may not view them.
	if !ok || server == nil || !userCanViewServer(c, server) {
		return nil, singleton.Localizer.ErrorT("server not found")
	}
	_, isMember := c.Get(model.CtxKeyAuthorizedUser)

	maxDays := singleton.Conf.OnlineHistoryRetentionDays()
	if maxDays < model.MinOnlineStatsDays || maxDays > model.MaxOnlineStatsDays {
		maxDays = model.DefaultOnlineStatsDays
	}
	// 游客允许查看最多 90 天在线率历史（受限于后台配置的保留天数）。
	if !isMember && maxDays > model.GuestMaxOnlineStatsDays {
		maxDays = model.GuestMaxOnlineStatsDays
	}
	days := maxDays
	if daysStr := c.Query("days"); daysStr != "" {
		d, err := strconv.Atoi(daysStr)
		if err != nil || d < 1 {
			return nil, singleton.Localizer.ErrorT("invalid days parameter")
		}
		// 查询窗口收敛到允许的统计范围内
		if d > maxDays {
			d = maxDays
		}
		days = d
	}

	freshTTL, staleTTL := onlineHistoryShortCacheTTL, onlineHistoryShortStaleTTL
	if days > 7 {
		freshTTL, staleTTL = onlineHistoryLongCacheTTL, onlineHistoryLongStaleTTL
	}
	cacheKey := fmt.Sprintf("online-history::%s::%p::%d::%d::%d", dbStorageIdentity(), singleton.OnlineHistoryShared, serverID, days, maxDays)
	cached, err := onlineHistoryQueryCache.GetOrLoad(requestContext(c), cacheKey, freshTTL, staleTTL, heavyQueryGate, func(_ context.Context) (*model.OnlineHistoryResponse, error) {
		return buildServerOnlineHistory(server, serverID, days, maxDays, time.Now())
	})
	if err != nil {
		return nil, err
	}
	// Overlay O(1) live runtime status so online/offline transitions and last_active
	// stay real-time even when historical sessions are served from cache.
	out := *cached
	now := time.Now()
	runtime := server.RuntimeSnapshot()
	effectiveLastActive := runtime.EffectiveLastActive(now)
	out.CurrentlyOnline = (runtime.Reporting && !runtime.LastActive.IsZero() && now.Sub(runtime.LastActive) <= model.OnlineActiveWindow) || runtime.IsUDPAlive(now)
	if !effectiveLastActive.IsZero() {
		lastActiveUTC := effectiveLastActive.UTC()
		out.LastActive = &lastActiveUTC
	} else {
		out.LastActive = nil
	}
	return &out, nil
}

func buildServerOnlineHistory(server *model.Server, serverID uint64, days, maxDays int, now time.Time) (*model.OnlineHistoryResponse, error) {
	windowEnd := now
	windowStart := model.OnlineHistoryWindowStart(now, days, singleton.Loc)

	sessions, err := singleton.OnlineHistoryShared.Sessions(serverID, windowStart, windowEnd)
	if err != nil {
		return nil, newGormError("%v", err)
	}

	periods := model.ClipOnlineSessions(sessions, windowStart, windowEnd)
	daily := model.DailyOnlineBreakdown(periods, windowStart, windowEnd, singleton.Loc)
	// 总时长取各日之和，与 daily[] 严格对账（每日累计原始时长后统一取整，
	// 口径见 DailyOnlineBreakdown）
	var totalSeconds uint64
	for _, d := range daily {
		totalSeconds += d.OnlineSeconds
	}
	windowSeconds := uint64(windowEnd.Sub(windowStart).Seconds())
	onlineRate := 0.0
	if windowSeconds > 0 {
		onlineRate = float64(totalSeconds) / float64(windowSeconds) * 100
	}

	runtime := server.RuntimeSnapshot()
	effectiveLastActive := runtime.EffectiveLastActive(now)
	currentlyOnline := (runtime.Reporting && !runtime.LastActive.IsZero() && now.Sub(runtime.LastActive) <= model.OnlineActiveWindow) || runtime.IsUDPAlive(now)
	var lastActive *time.Time
	if !effectiveLastActive.IsZero() {
		lastActiveUTC := effectiveLastActive.UTC()
		lastActive = &lastActiveUTC
	}

	// 响应统一以 UTC 序列化，避免窗口时间与库中读回的会话时间混用
	// 本地偏移与 Z 两种写法（时段为值拷贝，不影响调用方）
	utcPeriods := make([]model.OnlinePeriod, len(periods))
	for i, p := range periods {
		utcPeriods[i] = model.OnlinePeriod{Start: p.Start.UTC(), End: p.End.UTC(), Ongoing: p.Ongoing}
	}

	// 计算有效统计口径（排除早于系统开始记录或服务器创建前的空白天，避免将未记录期算作离线）
	loc := singleton.Loc
	if loc == nil {
		loc = time.UTC
	}
	summaryWindowStart := model.OnlineSummaryWindowStart(now, days, loc)
	globalEarliest := singleton.OnlineHistoryShared.EarliestSessionStart()
	dataStart := resolveServerDataStart(server, sessions, globalEarliest, summaryWindowStart)
	summaryPeriods := model.ClipOnlineSessions(sessions, summaryWindowStart, windowEnd)
	dailySummary, _, trackedSeconds, trackedDays, trackedRate := model.BuildDailyOnlineSummary(
		summaryPeriods, now, days, loc, dataStart,
	)

	var dataStartPtr *time.Time
	if !dataStart.IsZero() {
		ds := dataStart.UTC()
		dataStartPtr = &ds
	}

	return &model.OnlineHistoryResponse{
		ServerID:           serverID,
		ServerName:         server.Name,
		Days:               days,
		MaxDays:            maxDays,
		Timezone:           loc.String(),
		TzOffset:           tzOffsetSeconds(now, loc),
		WindowStart:        windowStart.UTC(),
		WindowEnd:          windowEnd.UTC(),
		TotalOnlineSeconds: totalSeconds,
		OnlineRate:         onlineRate,
		TrackedSeconds:     trackedSeconds,
		TrackedDays:        trackedDays,
		TrackedOnlineRate:  trackedRate,
		DataStart:          dataStartPtr,
		CurrentlyOnline:    currentlyOnline,
		LastActive:         lastActive,
		Periods:            utcPeriods,
		Daily:              daily,
		DailySummary:       dailySummary,
	}, nil
}

func resolveServerDataStart(srv *model.Server, sessions []model.OnlineSession, globalEarliest, windowStart time.Time) time.Time {
	var dataStart time.Time
	if !globalEarliest.IsZero() {
		dataStart = globalEarliest.UTC()
	}
	if srv != nil && !srv.CreatedAt.IsZero() {
		createdUTC := srv.CreatedAt.UTC()
		if dataStart.IsZero() || createdUTC.After(dataStart) {
			dataStart = createdUTC
		}
	}
	if len(sessions) > 0 {
		firstSess := sessions[0].StartedAt.UTC()
		if dataStart.IsZero() || firstSess.Before(dataStart) {
			dataStart = firstSess
		}
	}
	if !dataStart.IsZero() && dataStart.Before(windowStart) {
		dataStart = windowStart
	}
	return dataStart
}

// Get batched online rate summary for all visible servers (homepage 30-day pill bars).
// @Summary Get batched server online rate summary
// @Security BearerAuth
// @Schemes
// @Description Batch daily uptime stats and overall online rate for all visible servers
// @Tags common
// @Param days query int false "Window in days (default: 30, clamped to configured max)"
// @Produce json
// @Success 200 {object} model.CommonResponse[model.OnlineSummaryResponse]
// @Router /server/online-summary [get]
func getServerOnlineSummary(c *gin.Context) (*model.OnlineSummaryResponse, error) {
	_, isMember := c.Get(model.CtxKeyAuthorizedUser)

	maxDays := singleton.Conf.OnlineHistoryRetentionDays()
	if maxDays < model.MinOnlineStatsDays || maxDays > model.MaxOnlineStatsDays {
		maxDays = model.DefaultOnlineStatsDays
	}
	if !isMember && maxDays > model.GuestMaxOnlineStatsDays {
		maxDays = model.GuestMaxOnlineStatsDays
	}

	days := 30
	if daysStr := c.Query("days"); daysStr != "" {
		d, err := strconv.Atoi(daysStr)
		if err != nil || d < 1 {
			return nil, singleton.Localizer.ErrorT("invalid days parameter")
		}
		days = d
	}
	if days > maxDays {
		days = maxDays
	}
	if days > 90 {
		days = 90
	}

	slotCount := model.DefaultOnlineSummarySlots
	if slotsStr := c.Query("slots"); slotsStr != "" {
		if s, err := strconv.Atoi(slotsStr); err == nil {
			if s < model.MinOnlineSummarySlots {
				s = model.MinOnlineSummarySlots
			}
			if s > model.MaxOnlineSummarySlots {
				s = model.MaxOnlineSummarySlots
			}
			slotCount = s
		}
	}

	allServers := singleton.ServerShared.GetSortedList()
	visibleServers := make([]*model.Server, 0, len(allServers))
	visibleIDs := make([]uint64, 0, len(allServers))
	for _, srv := range allServers {
		if srv != nil && userCanViewServer(c, srv) {
			visibleServers = append(visibleServers, srv)
			visibleIDs = append(visibleIDs, srv.ID)
		}
	}

	cacheKey := fmt.Sprintf("online-summary::%s::%p::%d::%d::%d::%s::%s", dbStorageIdentity(), singleton.OnlineHistoryShared, days, maxDays, slotCount, serviceResponseCacheKey(c), visibilityKey(visibleIDs))
	return onlineSummaryQueryCache.GetOrLoad(requestContext(c), cacheKey, onlineSummaryCacheTTL, onlineSummaryCacheStaleTTL, heavyQueryGate, func(_ context.Context) (*model.OnlineSummaryResponse, error) {
		return buildServerOnlineSummary(visibleServers, visibleIDs, days, maxDays, slotCount, time.Now())
	})
}

func buildServerOnlineSummary(visibleServers []*model.Server, visibleIDs []uint64, days, maxDays, slotCount int, now time.Time) (*model.OnlineSummaryResponse, error) {
	loc := singleton.Loc
	if loc == nil {
		loc = time.UTC
	}

	windowStart := model.OnlineSummaryWindowStart(now, days, loc)
	windowEnd := now.UTC()
	slotWindowStart := windowEnd.Add(-time.Duration(days) * 24 * time.Hour)
	queryStart := windowStart
	if slotWindowStart.Before(queryStart) {
		queryStart = slotWindowStart
	}

	sessionsByServer, globalEarliest, err := singleton.OnlineHistoryShared.SessionsByServers(visibleIDs, queryStart, windowEnd)
	if err != nil {
		return nil, newGormError("%v", err)
	}

	serversMap := make(map[uint64]model.ServerOnlineSummary, len(visibleServers))
	for _, srv := range visibleServers {
		sessions := sessionsByServer[srv.ID]
		periods := model.ClipOnlineSessions(sessions, windowStart, windowEnd)

		// 计算该台服务器的有效统计起点：
		// 早于该时刻的日期不计入分母（前端以中性灰显示“暂无统计”），避免误判为离线。
		dataStart := resolveServerDataStart(srv, sessions, globalEarliest, windowStart)

		daily, totalOnline, totalTracked, trackedDays, rate := model.BuildDailyOnlineSummary(
			periods, now, days, loc, dataStart,
		)

		slotPeriods := model.ClipOnlineSessions(sessions, slotWindowStart, windowEnd)
		slotDataStart := resolveServerDataStart(srv, sessions, globalEarliest, slotWindowStart)
		slots := model.BuildOnlineSummarySlots(slotPeriods, slotWindowStart, windowEnd, slotCount, slotDataStart)

		runtime := srv.RuntimeSnapshot()
		currentlyOnline := (runtime.Reporting && !runtime.LastActive.IsZero() && now.Sub(runtime.LastActive) <= model.OnlineActiveWindow) || runtime.IsUDPAlive(now)

		serversMap[srv.ID] = model.ServerOnlineSummary{
			ServerID:           srv.ID,
			OnlineRate:         rate,
			TotalOnlineSeconds: totalOnline,
			TrackedSeconds:     totalTracked,
			TrackedDays:        trackedDays,
			CurrentlyOnline:    currentlyOnline,
			Daily:              daily,
			Slots:              slots,
		}
	}

	return &model.OnlineSummaryResponse{
		Days:        days,
		MaxDays:     maxDays,
		Slots:       slotCount,
		Timezone:    loc.String(),
		WindowStart: windowStart,
		WindowEnd:   windowEnd,
		Servers:     serversMap,
	}, nil
}

// tzOffsetSeconds 返回指定时区在给定时刻相对 UTC 的偏移秒数。
func tzOffsetSeconds(at time.Time, loc *time.Location) int {
	_, offset := at.In(loc).Zone()
	return offset
}

package tsdb

import (
	"fmt"
	"log"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/VictoriaMetrics/VictoriaMetrics/lib/storage"

	"github.com/nezhahq/nezha/model"
)

// QueryPeriod 查询时间段
type QueryPeriod string

const (
	Period1Day   QueryPeriod = "1d"
	Period7Days  QueryPeriod = "7d"
	Period30Days QueryPeriod = "30d"
)

// ParseQueryPeriod 解析查询时间段
func ParseQueryPeriod(s string) (QueryPeriod, error) {
	switch s {
	case "1d", "":
		return Period1Day, nil
	case "7d":
		return Period7Days, nil
	case "30d":
		return Period30Days, nil
	default:
		return "", fmt.Errorf("invalid period: %s, expected 1d, 7d, or 30d", s)
	}
}

// Duration 返回时间段的时长
func (p QueryPeriod) Duration() time.Duration {
	switch p {
	case Period7Days:
		return 7 * 24 * time.Hour
	case Period30Days:
		return 30 * 24 * time.Hour
	default:
		return 24 * time.Hour
	}
}

// DownsampleInterval 返回降采样间隔
// 1d: 30秒一个点 (2880个点)
// 7d: 30分钟一个点 (336个点)
// 30d: 2小时一个点 (360个点)
func (p QueryPeriod) DownsampleInterval() time.Duration {
	switch p {
	case Period7Days:
		return 30 * time.Minute
	case Period30Days:
		return 2 * time.Hour
	default:
		return 30 * time.Second
	}
}

// Type aliases for model types used in tsdb package
type (
	DataPoint             = model.DataPoint
	ServiceHistorySummary = model.ServiceHistorySummary
	ServerServiceStats    = model.ServerServiceStats
	ServiceHistoryResult  = model.ServiceHistoryResponse
	MetricDataPoint       = model.ServerMetricsDataPoint
)

type rawDataPoint struct {
	timestamp int64
	value     float64
	status    float64
	hasDelay  bool
	hasStatus bool
}

func (db *TSDB) QueryServiceHistory(serviceID uint64, period QueryPeriod) (*ServiceHistoryResult, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, fmt.Errorf("TSDB is closed")
	}

	now := time.Now()
	tr := storage.TimeRange{
		MinTimestamp: now.Add(-period.Duration()).UnixMilli(),
		MaxTimestamp: now.UnixMilli(),
	}

	serviceIDStr := strconv.FormatUint(serviceID, 10)

	delayData, err := db.queryMetricByServiceID(MetricServiceDelay, serviceIDStr, tr)
	if err != nil {
		return nil, fmt.Errorf("failed to query delay data: %w", err)
	}

	statusData, err := db.queryMetricByServiceID(MetricServiceStatus, serviceIDStr, tr)
	if err != nil {
		return nil, fmt.Errorf("failed to query status data: %w", err)
	}

	result := &ServiceHistoryResult{
		ServiceID: serviceID,
		Servers:   make([]ServerServiceStats, 0),
	}

	serverDataMap := make(map[uint64]map[int64]*rawDataPoint)

	for serverID, points := range delayData {
		if serverDataMap[serverID] == nil {
			serverDataMap[serverID] = make(map[int64]*rawDataPoint)
		}
		for _, p := range points {
			serverDataMap[serverID][p.timestamp] = &rawDataPoint{
				timestamp: p.timestamp,
				value:     p.value,
				hasDelay:  true,
			}
		}
	}

	for serverID, points := range statusData {
		if serverDataMap[serverID] == nil {
			serverDataMap[serverID] = make(map[int64]*rawDataPoint)
		}
		for _, p := range points {
			if existing, ok := serverDataMap[serverID][p.timestamp]; ok {
				existing.status = p.value
				existing.hasStatus = true
			} else {
				serverDataMap[serverID][p.timestamp] = &rawDataPoint{
					timestamp: p.timestamp,
					status:    p.value,
					hasStatus: true,
				}
			}
		}
	}

	for serverID, pointsMap := range serverDataMap {
		points := make([]rawDataPoint, 0, len(pointsMap))
		for _, p := range pointsMap {
			points = append(points, *p)
		}
		stats := calculateStats(points, period.DownsampleInterval())
		result.Servers = append(result.Servers, ServerServiceStats{
			ServerID: serverID,
			Stats:    stats,
		})
	}

	sort.Slice(result.Servers, func(i, j int) bool {
		return result.Servers[i].ServerID < result.Servers[j].ServerID
	})

	return result, nil
}

type DailyServiceStats struct {
	Up    uint64
	Down  uint64
	Delay float64
}

func (db *TSDB) QueryServiceDailyStats(serviceID uint64, today time.Time, days int) ([]DailyServiceStats, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, fmt.Errorf("TSDB is closed")
	}

	stats := make([]DailyServiceStats, days)
	serviceIDStr := strconv.FormatUint(serviceID, 10)

	start := today.AddDate(0, 0, -(days - 1))
	tr := storage.TimeRange{
		MinTimestamp: start.UnixMilli(),
		MaxTimestamp: today.UnixMilli(),
	}

	statusData, err := db.queryMetricByServiceID(MetricServiceStatus, serviceIDStr, tr)
	if err != nil {
		return nil, err
	}
	delayData, err := db.queryMetricByServiceID(MetricServiceDelay, serviceIDStr, tr)
	if err != nil {
		return nil, err
	}

	for _, points := range statusData {
		for _, p := range points {
			ts := time.UnixMilli(p.timestamp)
			dayIndex := (days - 1) - int(today.Sub(ts).Hours())/24
			if dayIndex < 0 || dayIndex >= days {
				continue
			}
			if p.value >= 0.5 {
				stats[dayIndex].Up++
			} else {
				stats[dayIndex].Down++
			}
		}
	}

	delayCount := make([]int, days)
	for _, points := range delayData {
		for _, p := range points {
			ts := time.UnixMilli(p.timestamp)
			dayIndex := (days - 1) - int(today.Sub(ts).Hours())/24
			if dayIndex < 0 || dayIndex >= days {
				continue
			}
			stats[dayIndex].Delay = (stats[dayIndex].Delay*float64(delayCount[dayIndex]) + p.value) / float64(delayCount[dayIndex]+1)
			delayCount[dayIndex]++
		}
	}

	return stats, nil
}

type metricPoint struct {
	timestamp int64
	value     float64
}

func (db *TSDB) queryMetricByServiceID(metric MetricType, serviceID string, tr storage.TimeRange) (map[uint64][]metricPoint, error) {
	tfs := storage.NewTagFilters()
	if err := tfs.Add(nil, []byte(metric), false, false); err != nil {
		return nil, err
	}
	if err := tfs.Add([]byte("service_id"), []byte(serviceID), false, false); err != nil {
		return nil, err
	}

	deadline := uint64(time.Now().Add(30 * time.Second).Unix())

	var search storage.Search
	search.Init(nil, db.storage, []*storage.TagFilters{tfs}, tr, 100000, deadline)
	defer search.MustClose()

	result := make(map[uint64][]metricPoint)
	var timestamps []int64
	var values []float64

	for search.NextMetricBlock() {
		mbr := search.MetricBlockRef
		var block storage.Block
		mbr.BlockRef.MustReadBlock(&block)

		mn := storage.GetMetricName()
		if err := mn.Unmarshal(mbr.MetricName); err != nil {
			log.Printf("NEZHA>> TSDB: failed to unmarshal metric name: %v", err)
			storage.PutMetricName(mn)
			continue
		}

		serverIDBytes := mn.GetTagValue("server_id")
		if len(serverIDBytes) == 0 {
			storage.PutMetricName(mn)
			continue
		}

		serverID, err := strconv.ParseUint(string(serverIDBytes), 10, 64)
		if err != nil {
			log.Printf("NEZHA>> TSDB: failed to parse server_id %q: %v", string(serverIDBytes), err)
			storage.PutMetricName(mn)
			continue
		}
		storage.PutMetricName(mn)

		if err := block.UnmarshalData(); err != nil {
			log.Printf("NEZHA>> TSDB: failed to unmarshal block data: %v", err)
			continue
		}

		timestamps = timestamps[:0]
		values = values[:0]
		timestamps, values = block.AppendRowsWithTimeRangeFilter(timestamps, values, tr)

		for i := range timestamps {
			// Releases before FiniteStateValue stored agent-reported ±Inf as is;
			// read it back as the value that is stored for such a report today.
			result[serverID] = append(result[serverID], metricPoint{
				timestamp: timestamps[i],
				value:     model.FiniteStateValue(values[i]),
			})
		}
	}

	if err := search.Error(); err != nil {
		return nil, err
	}

	return result, nil
}

func calculateStats(points []rawDataPoint, downsampleInterval time.Duration) ServiceHistorySummary {
	if len(points) == 0 {
		return ServiceHistorySummary{}
	}

	sort.Slice(points, func(i, j int) bool {
		return points[i].timestamp < points[j].timestamp
	})

	var totalDelay float64
	var delayCount int
	var totalUp, totalDown uint64

	for _, p := range points {
		if p.hasDelay {
			totalDelay += p.value
			delayCount++
		}
		if p.hasStatus {
			if p.status >= 0.5 {
				totalUp++
			} else {
				totalDown++
			}
		}
	}

	summary := ServiceHistorySummary{
		TotalUp:   totalUp,
		TotalDown: totalDown,
	}

	if delayCount > 0 {
		summary.AvgDelay = totalDelay / float64(delayCount)
	}

	if totalUp+totalDown > 0 {
		summary.UpPercent = float32(totalUp) / float32(totalUp+totalDown) * 100
	}

	summary.DataPoints = downsample(points, downsampleInterval)

	return summary
}

func downsample(points []rawDataPoint, interval time.Duration) []DataPoint {
	if len(points) == 0 {
		return nil
	}

	intervalMs := interval.Milliseconds()
	result := make([]DataPoint, 0)

	// points 已排序，线性扫描分桶
	bucketStart := (points[0].timestamp / intervalMs) * intervalMs
	var totalDelay float64
	var delayCount, upCount, statusCount int

	flushBucket := func() {
		var avgDelay float64
		if delayCount > 0 {
			avgDelay = totalDelay / float64(delayCount)
		}
		var status uint8
		if statusCount > 0 && upCount > statusCount/2 {
			status = 1
		}
		result = append(result, DataPoint{
			Timestamp: bucketStart,
			Delay:     avgDelay,
			Status:    status,
		})
	}

	for _, p := range points {
		key := (p.timestamp / intervalMs) * intervalMs
		if key != bucketStart {
			flushBucket()
			bucketStart = key
			totalDelay = 0
			delayCount = 0
			upCount = 0
			statusCount = 0
		}
		if p.hasDelay {
			totalDelay += p.value
			delayCount++
		}
		if p.hasStatus {
			statusCount++
			if p.status >= 0.5 {
				upCount++
			}
		}
	}
	flushBucket()

	return result
}

func downsampleMetrics(points []rawDataPoint, interval time.Duration, useLastValue bool) []MetricDataPoint {
	if len(points) == 0 {
		return nil
	}

	sort.Slice(points, func(i, j int) bool {
		return points[i].timestamp < points[j].timestamp
	})

	intervalMs := interval.Milliseconds()
	result := make([]MetricDataPoint, 0)

	bucketStart := (points[0].timestamp / intervalMs) * intervalMs
	// Keep a running mean instead of a sum: samples are agent-supplied, and a sum
	// of finite samples can overflow to Inf, which JSON cannot encode. The mean
	// of finite samples is always finite.
	var mean float64
	var count int
	var last rawDataPoint

	flushBucket := func() {
		var value float64
		if useLastValue {
			value = last.value
		} else if count > 0 {
			value = mean
		}
		result = append(result, MetricDataPoint{
			Timestamp: bucketStart,
			Value:     value,
		})
	}

	for _, p := range points {
		key := (p.timestamp / intervalMs) * intervalMs
		if key != bucketStart {
			flushBucket()
			bucketStart = key
			mean = 0
			count = 0
		}
		count++
		// Divide before subtracting: p.value-mean itself may overflow.
		mean += p.value/float64(count) - mean/float64(count)
		last = p
	}
	flushBucket()

	return result
}

// isCumulativeMetric 判断指标是否为累积型（单调递增）
func isCumulativeMetric(metric MetricType) bool {
	switch metric {
	case MetricServerNetInTransfer, MetricServerNetOutTransfer, MetricServerUptime:
		return true
	default:
		return false
	}
}

func (db *TSDB) QueryServerMetrics(serverID uint64, metric MetricType, period QueryPeriod) ([]MetricDataPoint, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, fmt.Errorf("TSDB is closed")
	}

	now := time.Now()
	tr := storage.TimeRange{
		MinTimestamp: now.Add(-period.Duration()).UnixMilli(),
		MaxTimestamp: now.UnixMilli(),
	}

	serverIDStr := strconv.FormatUint(serverID, 10)

	tfs := storage.NewTagFilters()
	if err := tfs.Add(nil, []byte(metric), false, false); err != nil {
		return nil, err
	}
	if err := tfs.Add([]byte("server_id"), []byte(serverIDStr), false, false); err != nil {
		return nil, err
	}

	deadline := uint64(time.Now().Add(30 * time.Second).Unix())

	var search storage.Search
	search.Init(nil, db.storage, []*storage.TagFilters{tfs}, tr, 100000, deadline)
	defer search.MustClose()

	var points []rawDataPoint
	var timestamps []int64
	var values []float64

	for search.NextMetricBlock() {
		mbr := search.MetricBlockRef
		var block storage.Block
		mbr.BlockRef.MustReadBlock(&block)

		if err := block.UnmarshalData(); err != nil {
			log.Printf("NEZHA>> TSDB: failed to unmarshal block data: %v", err)
			continue
		}

		timestamps = timestamps[:0]
		values = values[:0]
		timestamps, values = block.AppendRowsWithTimeRangeFilter(timestamps, values, tr)

		for i := range timestamps {
			// Stored ±Inf from older releases, see queryMetricByServiceID.
			points = append(points, rawDataPoint{
				timestamp: timestamps[i],
				value:     model.FiniteStateValue(values[i]),
			})
		}
	}

	if err := search.Error(); err != nil {
		return nil, err
	}

	return downsampleMetrics(points, period.DownsampleInterval(), isCumulativeMetric(metric)), nil
}

func (db *TSDB) QueryServiceHistoryByServerID(serverID uint64, period QueryPeriod) (map[uint64]*ServiceHistoryResult, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, fmt.Errorf("TSDB is closed")
	}

	now := time.Now()
	tr := storage.TimeRange{
		MinTimestamp: now.Add(-period.Duration()).UnixMilli(),
		MaxTimestamp: now.UnixMilli(),
	}

	serverIDStr := strconv.FormatUint(serverID, 10)

	delayData, err := db.queryMetricByServerID(MetricServiceDelay, serverIDStr, tr)
	if err != nil {
		return nil, fmt.Errorf("failed to query delay data: %w", err)
	}

	statusData, err := db.queryMetricByServerID(MetricServiceStatus, serverIDStr, tr)
	if err != nil {
		return nil, fmt.Errorf("failed to query status data: %w", err)
	}

	serviceDataMap := make(map[uint64]map[int64]*rawDataPoint)

	for serviceID, points := range delayData {
		if serviceDataMap[serviceID] == nil {
			serviceDataMap[serviceID] = make(map[int64]*rawDataPoint)
		}
		for _, p := range points {
			serviceDataMap[serviceID][p.timestamp] = &rawDataPoint{
				timestamp: p.timestamp,
				value:     p.value,
				hasDelay:  true,
			}
		}
	}

	for serviceID, points := range statusData {
		if serviceDataMap[serviceID] == nil {
			serviceDataMap[serviceID] = make(map[int64]*rawDataPoint)
		}
		for _, p := range points {
			if existing, ok := serviceDataMap[serviceID][p.timestamp]; ok {
				existing.status = p.value
				existing.hasStatus = true
			} else {
				serviceDataMap[serviceID][p.timestamp] = &rawDataPoint{
					timestamp: p.timestamp,
					status:    p.value,
					hasStatus: true,
				}
			}
		}
	}

	results := make(map[uint64]*ServiceHistoryResult)

	for serviceID, pointsMap := range serviceDataMap {
		points := make([]rawDataPoint, 0, len(pointsMap))
		for _, p := range pointsMap {
			points = append(points, *p)
		}
		stats := calculateStats(points, period.DownsampleInterval())
		results[serviceID] = &ServiceHistoryResult{
			ServiceID: serviceID,
			Servers: []ServerServiceStats{{
				ServerID: serverID,
				Stats:    stats,
			}},
		}
	}

	return results, nil
}

func (db *TSDB) queryMetricByServerID(metric MetricType, serverID string, tr storage.TimeRange) (map[uint64][]metricPoint, error) {
	tfs := storage.NewTagFilters()
	if err := tfs.Add(nil, []byte(metric), false, false); err != nil {
		return nil, err
	}
	if err := tfs.Add([]byte("server_id"), []byte(serverID), false, false); err != nil {
		return nil, err
	}

	deadline := uint64(time.Now().Add(30 * time.Second).Unix())

	var search storage.Search
	search.Init(nil, db.storage, []*storage.TagFilters{tfs}, tr, 100000, deadline)
	defer search.MustClose()

	result := make(map[uint64][]metricPoint)
	var timestamps []int64
	var values []float64

	for search.NextMetricBlock() {
		mbr := search.MetricBlockRef
		var block storage.Block
		mbr.BlockRef.MustReadBlock(&block)

		mn := storage.GetMetricName()
		if err := mn.Unmarshal(mbr.MetricName); err != nil {
			log.Printf("NEZHA>> TSDB: failed to unmarshal metric name: %v", err)
			storage.PutMetricName(mn)
			continue
		}

		serviceIDBytes := mn.GetTagValue("service_id")
		if len(serviceIDBytes) == 0 {
			storage.PutMetricName(mn)
			continue
		}

		serviceID, err := strconv.ParseUint(string(serviceIDBytes), 10, 64)
		if err != nil {
			log.Printf("NEZHA>> TSDB: failed to parse service_id %q: %v", string(serviceIDBytes), err)
			storage.PutMetricName(mn)
			continue
		}
		storage.PutMetricName(mn)

		if err := block.UnmarshalData(); err != nil {
			log.Printf("NEZHA>> TSDB: failed to unmarshal block data: %v", err)
			continue
		}

		timestamps = timestamps[:0]
		values = values[:0]
		timestamps, values = block.AppendRowsWithTimeRangeFilter(timestamps, values, tr)

		for i := range timestamps {
			// Stored ±Inf from older releases, see queryMetricByServiceID.
			result[serviceID] = append(result[serviceID], metricPoint{
				timestamp: timestamps[i],
				value:     model.FiniteStateValue(values[i]),
			})
		}
	}

	if err := search.Error(); err != nil {
		return nil, err
	}

	return result, nil
}

// RawServicePoint 表示一次探测的原始时间、延迟与可达性状态。
type RawServicePoint struct {
	Timestamp int64
	Delay     float64
	Status    float64
	HasDelay  bool
	HasStatus bool
}

// QueryAllServiceRawPoints 一次性扫描时间窗口内所有服务器×探测目标的原始延迟与状态样本，
// 仅执行两次 TSDB tag 扫描（delay + status），避免前端 N+1 请求与服务端重复检索。
func (db *TSDB) QueryAllServiceRawPoints(since, now time.Time) (map[uint64]map[uint64][]RawServicePoint, error) {
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, fmt.Errorf("TSDB is closed")
	}

	tr := storage.TimeRange{
		MinTimestamp: since.UnixMilli(),
		MaxTimestamp: now.UnixMilli(),
	}

	delayData, err := db.queryAllServiceMetric(MetricServiceDelay, tr)
	if err != nil {
		return nil, fmt.Errorf("failed to query bulk delay data: %w", err)
	}
	statusData, err := db.queryAllServiceMetric(MetricServiceStatus, tr)
	if err != nil {
		return nil, fmt.Errorf("failed to query bulk status data: %w", err)
	}

	type pairKey struct {
		serverID  uint64
		serviceID uint64
	}
	merged := make(map[pairKey]map[int64]*RawServicePoint)

	for pair, points := range delayData {
		key := pairKey{serverID: pair[0], serviceID: pair[1]}
		tsMap := merged[key]
		if tsMap == nil {
			tsMap = make(map[int64]*RawServicePoint, len(points))
			merged[key] = tsMap
		}
		for _, p := range points {
			tsMap[p.timestamp] = &RawServicePoint{
				Timestamp: p.timestamp,
				Delay:     p.value,
				HasDelay:  true,
			}
		}
	}

	for pair, points := range statusData {
		key := pairKey{serverID: pair[0], serviceID: pair[1]}
		tsMap := merged[key]
		if tsMap == nil {
			tsMap = make(map[int64]*RawServicePoint, len(points))
			merged[key] = tsMap
		}
		for _, p := range points {
			if existing, ok := tsMap[p.timestamp]; ok {
				existing.Status = p.value
				existing.HasStatus = true
			} else {
				tsMap[p.timestamp] = &RawServicePoint{
					Timestamp: p.timestamp,
					Status:    p.value,
					HasStatus: true,
				}
			}
		}
	}

	result := make(map[uint64]map[uint64][]RawServicePoint)
	for key, tsMap := range merged {
		pts := make([]RawServicePoint, 0, len(tsMap))
		for _, p := range tsMap {
			pts = append(pts, *p)
		}
		sort.Slice(pts, func(i, j int) bool {
			return pts[i].Timestamp < pts[j].Timestamp
		})
		if result[key.serverID] == nil {
			result[key.serverID] = make(map[uint64][]RawServicePoint)
		}
		result[key.serverID][key.serviceID] = pts
	}

	return result, nil
}

func (db *TSDB) queryAllServiceMetric(metric MetricType, tr storage.TimeRange) (map[[2]uint64][]metricPoint, error) {
	tfs := storage.NewTagFilters()
	if err := tfs.Add(nil, []byte(metric), false, false); err != nil {
		return nil, err
	}

	deadline := uint64(time.Now().Add(30 * time.Second).Unix())

	var search storage.Search
	search.Init(nil, db.storage, []*storage.TagFilters{tfs}, tr, 100000, deadline)
	defer search.MustClose()

	result := make(map[[2]uint64][]metricPoint)
	var timestamps []int64
	var values []float64

	for search.NextMetricBlock() {
		mbr := search.MetricBlockRef
		var block storage.Block
		mbr.BlockRef.MustReadBlock(&block)

		mn := storage.GetMetricName()
		if err := mn.Unmarshal(mbr.MetricName); err != nil {
			log.Printf("NEZHA>> TSDB: failed to unmarshal metric name: %v", err)
			storage.PutMetricName(mn)
			continue
		}

		serverIDBytes := mn.GetTagValue("server_id")
		serviceIDBytes := mn.GetTagValue("service_id")
		if len(serverIDBytes) == 0 || len(serviceIDBytes) == 0 {
			storage.PutMetricName(mn)
			continue
		}

		serverID, err1 := strconv.ParseUint(string(serverIDBytes), 10, 64)
		serviceID, err2 := strconv.ParseUint(string(serviceIDBytes), 10, 64)
		storage.PutMetricName(mn)
		if err1 != nil || err2 != nil {
			continue
		}

		if err := block.UnmarshalData(); err != nil {
			log.Printf("NEZHA>> TSDB: failed to unmarshal block data: %v", err)
			continue
		}

		timestamps = timestamps[:0]
		values = values[:0]
		timestamps, values = block.AppendRowsWithTimeRangeFilter(timestamps, values, tr)

		pair := [2]uint64{serverID, serviceID}
		for i := range timestamps {
			result[pair] = append(result[pair], metricPoint{
				timestamp: timestamps[i],
				value:     model.FiniteStateValue(values[i]),
			})
		}
	}

	if err := search.Error(); err != nil {
		return nil, err
	}

	return result, nil
}

// QueryAllServiceBucketedPoints 流式扫描并按时间桶即时聚合所有服务器×探测目标的延迟与状态，
// 专为 7d / 30d 全节点延迟总览设计，避免在低内存容器上将数千万原始样本全量载入内存。
func (db *TSDB) QueryAllServiceBucketedPoints(since, now time.Time, bucketMs int64) (map[uint64]map[uint64][]RawServicePoint, error) {
	if bucketMs <= 0 {
		return db.QueryAllServiceRawPoints(since, now)
	}
	db.mu.RLock()
	defer db.mu.RUnlock()
	if db.closed {
		return nil, fmt.Errorf("TSDB is closed")
	}

	tr := storage.TimeRange{
		MinTimestamp: since.UnixMilli(),
		MaxTimestamp: now.UnixMilli(),
	}

	type bucketAgg struct {
		delaySum    float64
		delayCount  int
		statusSum   float64
		statusCount int
	}
	type pairKey struct {
		serverID  uint64
		serviceID uint64
	}
	merged := make(map[pairKey]map[int64]*bucketAgg)

	scan := func(metric MetricType, isDelay bool) error {
		tfs := storage.NewTagFilters()
		if err := tfs.Add(nil, []byte(metric), false, false); err != nil {
			return err
		}
		deadline := uint64(time.Now().Add(30 * time.Second).Unix())
		var search storage.Search
		search.Init(nil, db.storage, []*storage.TagFilters{tfs}, tr, 100000, deadline)
		defer search.MustClose()

		var timestamps []int64
		var values []float64

		for search.NextMetricBlock() {
			mbr := search.MetricBlockRef
			var block storage.Block
			mbr.BlockRef.MustReadBlock(&block)

			mn := storage.GetMetricName()
			if err := mn.Unmarshal(mbr.MetricName); err != nil {
				storage.PutMetricName(mn)
				continue
			}
			serverIDBytes := mn.GetTagValue("server_id")
			serviceIDBytes := mn.GetTagValue("service_id")
			if len(serverIDBytes) == 0 || len(serviceIDBytes) == 0 {
				storage.PutMetricName(mn)
				continue
			}
			serverID, err1 := strconv.ParseUint(string(serverIDBytes), 10, 64)
			serviceID, err2 := strconv.ParseUint(string(serviceIDBytes), 10, 64)
			storage.PutMetricName(mn)
			if err1 != nil || err2 != nil {
				continue
			}
			if err := block.UnmarshalData(); err != nil {
				continue
			}

			timestamps = timestamps[:0]
			values = values[:0]
			timestamps, values = block.AppendRowsWithTimeRangeFilter(timestamps, values, tr)
			if len(timestamps) == 0 {
				continue
			}

			pk := pairKey{serverID: serverID, serviceID: serviceID}
			bMap := merged[pk]
			if bMap == nil {
				bMap = make(map[int64]*bucketAgg)
				merged[pk] = bMap
			}

			for i := range timestamps {
				v := model.FiniteStateValue(values[i])
				bKey := (timestamps[i] / bucketMs) * bucketMs
				agg := bMap[bKey]
				if agg == nil {
					agg = &bucketAgg{}
					bMap[bKey] = agg
				}
				if isDelay {
					if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
						agg.delaySum += v
						agg.delayCount++
					}
				} else {
					clamped := math.Max(0, math.Min(1, v))
					agg.statusSum += clamped
					agg.statusCount++
				}
			}
		}
		return search.Error()
	}

	if err := scan(MetricServiceDelay, true); err != nil {
		return nil, fmt.Errorf("failed to scan bucketed delay data: %w", err)
	}
	if err := scan(MetricServiceStatus, false); err != nil {
		return nil, fmt.Errorf("failed to scan bucketed status data: %w", err)
	}

	result := make(map[uint64]map[uint64][]RawServicePoint)
	for pk, bMap := range merged {
		pts := make([]RawServicePoint, 0, len(bMap))
		for ts, agg := range bMap {
			pt := RawServicePoint{Timestamp: ts}
			if agg.delayCount > 0 {
				pt.Delay = agg.delaySum / float64(agg.delayCount)
				pt.HasDelay = true
			}
			if agg.statusCount > 0 {
				pt.Status = agg.statusSum / float64(agg.statusCount)
				pt.HasStatus = true
			}
			if pt.HasDelay || pt.HasStatus {
				pts = append(pts, pt)
			}
		}
		sort.Slice(pts, func(i, j int) bool {
			return pts[i].Timestamp < pts[j].Timestamp
		})
		if result[pk.serverID] == nil {
			result[pk.serverID] = make(map[uint64][]RawServicePoint)
		}
		result[pk.serverID][pk.serviceID] = pts
	}

	return result, nil
}

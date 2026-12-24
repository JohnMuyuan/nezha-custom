package controller

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

type runInspectionForm struct {
	Scopes []string `json:"scopes,omitempty"`
}

// GET /api/v1/server/inspections
func listServerInspections(c *gin.Context) (map[uint64]*model.InspectionSummary, error) {
	if singleton.InspectionShared == nil {
		return map[uint64]*model.InspectionSummary{}, nil
	}
	allowed := make(map[uint64]struct{})
	for _, server := range singleton.ServerShared.Range {
		if userCanViewServer(c, server) {
			allowed[server.ID] = struct{}{}
		}
	}

	// Cache per inspection revision + viewer key so repeated homepage loads return
	// immediately (<1ms) while reflecting new inspection runs instantaneously.
	cacheKey := fmt.Sprintf("insp::%s::%p::%d::%s::%s", dbStorageIdentity(), singleton.InspectionShared, singleton.InspectionShared.Revision(), serviceResponseCacheKey(c), visibilityKey(mapIDs(allowed)))
	return inspectionsSummaryCache.GetOrLoad(requestContext(c), cacheKey, 60*time.Second, 0, nil, func(_ context.Context) (map[uint64]*model.InspectionSummary, error) {
		return singleton.InspectionShared.ListSummaries(allowed), nil
	})
}

// GET /api/v1/server/:id/inspection
func getServerInspection(c *gin.Context) (*model.ServerInspectionPayload, error) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		return nil, errors.New("invalid server id")
	}
	server, ok := singleton.ServerShared.Get(id)
	if !ok || server == nil || !userCanViewServer(c, server) {
		return nil, errors.New("server not found")
	}
	if singleton.InspectionShared == nil {
		return &model.ServerInspectionPayload{ServerID: id}, nil
	}
	payload := singleton.InspectionShared.Get(id)
	if _, isMember := c.Get(model.CtxKeyAuthorizedUser); !isMember || !server.HasPermission(c) {
		payload = publicInspection(payload)
	}
	return payload, nil
}

// publicInspection keeps the verdicts a public status page shows and drops what
// locates the machine: its address, the hops next to it and raw agent errors.
func publicInspection(payload *model.ServerInspectionPayload) *model.ServerInspectionPayload {
	public := *payload
	public.LastError = ""
	if payload.IPQuality != nil {
		quality := *payload.IPQuality
		quality.IP = ""
		public.IPQuality = &quality
	}
	if payload.Backhaul != nil {
		backhaul := *payload.Backhaul
		backhaul.Routes = slices.Clone(backhaul.Routes)
		for i := range backhaul.Routes {
			hops := make([]string, 0, len(backhaul.Routes[i].Hops))
			for _, hop := range backhaul.Routes[i].Hops {
				if addr, err := netip.ParseAddr(hop); err == nil && addr.Is4() && !addr.IsPrivate() {
					octets := addr.As4()
					hops = append(hops, fmt.Sprintf("%d.%d.*.*", octets[0], octets[1]))
				}
			}
			backhaul.Routes[i].Hops = slices.Compact(hops)
		}
		public.Backhaul = &backhaul
	}
	return &public
}

// POST /api/v1/server/:id/inspection/run (admin required)
func runServerInspection(c *gin.Context) (any, error) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		return nil, errors.New("invalid server id")
	}
	var form runInspectionForm
	_ = c.ShouldBindJSON(&form)
	if singleton.InspectionShared == nil {
		return nil, errors.New("inspection service unavailable")
	}
	if err := singleton.InspectionShared.TriggerServer(id, form.Scopes); err != nil {
		return nil, err
	}
	return gin.H{"server_id": id, "started": true}, nil
}

// POST /api/v1/server/inspections/run-all (admin required)
func runAllServerInspections(c *gin.Context) (any, error) {
	var form runInspectionForm
	_ = c.ShouldBindJSON(&form)
	if singleton.InspectionShared == nil {
		return nil, errors.New("inspection service unavailable")
	}
	queued := singleton.InspectionShared.TriggerAllOnline(form.Scopes)
	return gin.H{"queued": queued}, nil
}

// POST /api/v1/setting/expiry-notify/test (admin required)
func testExpiryNotification(c *gin.Context) (any, error) {
	count, msg, err := singleton.CheckAndSendExpiryNotifications(true)
	if err != nil {
		return nil, err
	}
	return gin.H{"matched": count, "message": msg}, nil
}

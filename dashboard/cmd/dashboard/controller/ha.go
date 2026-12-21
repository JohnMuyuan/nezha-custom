package controller

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

// GET /api/v1/health — public lightweight health probe for Standby watchdog & external checks.
func getHAHealth(c *gin.Context) {
	if singleton.HAStandbyShared == nil {
		c.JSON(http.StatusOK, model.HAHealthResponse{
			Status:  "ok",
			Mode:    "primary",
			Version: singleton.Version,
		})
		return
	}
	c.JSON(http.StatusOK, singleton.HAStandbyShared.BuildHealthResponse())
}

// POST /api/v1/ha/standby-sync — HMAC-authenticated Primary -> Standby hot sync receiver.
func receiveStandbySync(c *gin.Context) {
	if singleton.HAStandbyShared == nil {
		c.JSON(http.StatusServiceUnavailable, model.CommonResponse[any]{Success: false, Error: "HA 服务未初始化"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(c.Request.Body, 16<<20))
	if err != nil {
		c.JSON(http.StatusBadRequest, model.CommonResponse[any]{Success: false, Error: "读取同步请求失败"})
		return
	}
	if err := singleton.HAStandbyShared.VerifySyncSignature(
		c.GetHeader("X-Nezha-HA-Timestamp"),
		c.GetHeader("X-Nezha-HA-Signature"),
		body,
	); err != nil {
		c.JSON(http.StatusUnauthorized, model.CommonResponse[any]{Success: false, Error: err.Error()})
		return
	}
	var payload model.HASyncPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		c.JSON(http.StatusBadRequest, model.CommonResponse[any]{Success: false, Error: "同步数据 JSON 解析失败"})
		return
	}
	if err := singleton.HAStandbyShared.ApplySyncPayload(payload); err != nil {
		c.JSON(http.StatusInternalServerError, model.CommonResponse[any]{Success: false, Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, model.CommonResponse[any]{
		Success: true,
		Data: gin.H{
			"servers":  len(payload.Servers),
			"users":    len(payload.Users),
			"passkeys": len(payload.PasskeyCredentials),
		},
	})
}

// GET /api/v1/ha/standby-presence — HMAC-authenticated Standby -> Primary presence telemetry.
func serveStandbyPresence(c *gin.Context) {
	if singleton.HAStandbyShared == nil {
		c.JSON(http.StatusServiceUnavailable, model.CommonResponse[any]{Success: false, Error: "HA 服务未初始化"})
		return
	}
	if err := singleton.HAStandbyShared.VerifySyncSignature(
		c.GetHeader("X-Nezha-HA-Timestamp"),
		c.GetHeader("X-Nezha-HA-Signature"),
		nil,
	); err != nil {
		c.JSON(http.StatusUnauthorized, model.CommonResponse[any]{Success: false, Error: err.Error()})
		return
	}
	c.JSON(http.StatusOK, model.CommonResponse[model.HAStandbyPresenceResponse]{
		Success: true,
		Data:    singleton.HAStandbyShared.BuildStandbyPresence(),
	})
}

// GET /api/v1/ha/status
func getHAStatus(_ *gin.Context) (model.HAStatusView, error) {
	if singleton.HAStandbyShared == nil {
		return model.HAStatusView{}, errors.New("HA 服务未初始化")
	}
	return singleton.HAStandbyShared.BuildStatusView(), nil
}

// PUT /api/v1/ha/config
func updateHAConfig(c *gin.Context) (model.HAStatusView, error) {
	if singleton.HAStandbyShared == nil {
		return model.HAStatusView{}, errors.New("HA 服务未初始化")
	}
	var form model.HAConfigForm
	if err := c.ShouldBindJSON(&form); err != nil {
		return model.HAStatusView{}, err
	}
	return singleton.HAStandbyShared.UpdatePrimaryConfig(form)
}

// POST /api/v1/ha/sync-now
func triggerStandbySyncNow(c *gin.Context) (model.HAStatusView, error) {
	if singleton.HAStandbyShared == nil {
		return model.HAStatusView{}, errors.New("HA 服务未初始化")
	}
	if err := singleton.HAStandbyShared.PushSyncToStandby(c.Request.Context()); err != nil {
		return singleton.HAStandbyShared.BuildStatusView(), err
	}
	return singleton.HAStandbyShared.BuildStatusView(), nil
}

// POST /api/v1/ha/self-check
func triggerHASelfCheckNow(_ *gin.Context) (model.HAStatusView, error) {
	if singleton.HAGuardShared != nil {
		singleton.HAGuardShared.RunSelfCheckOnce()
	}
	if singleton.HAStandbyShared == nil {
		return model.HAStatusView{}, errors.New("HA 服务未初始化")
	}
	return singleton.HAStandbyShared.BuildStatusView(), nil
}

// POST /api/v1/ha/push-fallbacks
func pushHAFallbackPool(c *gin.Context) (model.HAFallbackPushResult, error) {
	if singleton.AgentRelayShared == nil {
		return model.HAFallbackPushResult{}, errors.New("中转路由服务未初始化")
	}
	var req struct {
		ServerIDs []uint64 `json:"server_ids"`
	}
	_ = c.ShouldBindJSON(&req)
	return singleton.AgentRelayShared.PushFailoverPoolToAll(c.Request.Context(), req.ServerIDs)
}

// GET /api/v1/ha/standby-bootstrap
func getStandbyBootstrapGuide(_ *gin.Context) (model.HAStandbyBootstrapGuide, error) {
	if singleton.HAStandbyShared == nil {
		return model.HAStandbyBootstrapGuide{}, errors.New("HA 服务未初始化")
	}
	return singleton.HAStandbyShared.BuildStandbyBootstrapGuide()
}

// POST /api/v1/ha/witness-test/:server_id
func testHAWitnessServer(c *gin.Context) (model.HAWitnessRecordView, error) {
	if singleton.HAWitnessShared == nil {
		return model.HAWitnessRecordView{}, errors.New("交叉见证服务尚未初始化")
	}
	serverID, err := parseRelayUintParam(c, "server_id")
	if err != nil {
		return model.HAWitnessRecordView{}, err
	}
	return singleton.HAWitnessShared.TestServerNow(c.Request.Context(), serverID)
}

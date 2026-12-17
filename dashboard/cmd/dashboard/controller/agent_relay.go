package controller

import (
	"errors"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

func parseRelayUintParam(c *gin.Context, name string) (uint64, error) {
	raw := strings.TrimSpace(c.Param(name))
	id, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || id == 0 {
		return 0, errors.New("无效的 ID 参数")
	}
	return id, nil
}

func isTruthyQuery(c *gin.Context, key string) bool {
	v := strings.TrimSpace(c.Query(key))
	return v == "1" || strings.EqualFold(v, "true")
}

// GET /api/v1/agent-relay/overview
func getAgentRelayOverview(_ *gin.Context) (model.AgentRelayOverview, error) {
	if singleton.AgentRelayShared == nil {
		return model.AgentRelayOverview{}, errors.New("中转路由服务尚未初始化")
	}
	return singleton.AgentRelayShared.BuildOverview()
}

// POST /api/v1/agent-relay/nodes
func upsertAgentRelayNode(c *gin.Context) (model.AgentRelayNodeView, error) {
	if singleton.AgentRelayShared == nil {
		return model.AgentRelayNodeView{}, errors.New("中转路由服务尚未初始化")
	}
	var form model.AgentRelayNodeForm
	if err := c.ShouldBindJSON(&form); err != nil {
		return model.AgentRelayNodeView{}, err
	}
	return singleton.AgentRelayShared.UpsertNode(c.Request.Context(), form)
}

// POST /api/v1/agent-relay/nodes/:id/deploy
func deployAgentRelayNode(c *gin.Context) (model.AgentRelayNodeView, error) {
	if singleton.AgentRelayShared == nil {
		return model.AgentRelayNodeView{}, errors.New("中转路由服务尚未初始化")
	}
	id, err := parseRelayUintParam(c, "id")
	if err != nil {
		return model.AgentRelayNodeView{}, err
	}
	return singleton.AgentRelayShared.DeployNode(c.Request.Context(), id)
}

// POST /api/v1/agent-relay/nodes/:id/check
func checkAgentRelayNode(c *gin.Context) (model.AgentRelayNodeView, error) {
	if singleton.AgentRelayShared == nil {
		return model.AgentRelayNodeView{}, errors.New("中转路由服务尚未初始化")
	}
	id, err := parseRelayUintParam(c, "id")
	if err != nil {
		return model.AgentRelayNodeView{}, err
	}
	return singleton.AgentRelayShared.CheckNode(c.Request.Context(), id)
}

// POST /api/v1/agent-relay/nodes/:id/stop
func stopAgentRelayNode(c *gin.Context) (model.AgentRelayNodeView, error) {
	if singleton.AgentRelayShared == nil {
		return model.AgentRelayNodeView{}, errors.New("中转路由服务尚未初始化")
	}
	id, err := parseRelayUintParam(c, "id")
	if err != nil {
		return model.AgentRelayNodeView{}, err
	}
	return singleton.AgentRelayShared.StopNode(c.Request.Context(), id, false, isTruthyQuery(c, "force"))
}

// DELETE /api/v1/agent-relay/nodes/:id
func deleteAgentRelayNode(c *gin.Context) (model.AgentRelayNodeView, error) {
	if singleton.AgentRelayShared == nil {
		return model.AgentRelayNodeView{}, errors.New("中转路由服务尚未初始化")
	}
	id, err := parseRelayUintParam(c, "id")
	if err != nil {
		return model.AgentRelayNodeView{}, err
	}
	return singleton.AgentRelayShared.StopNode(c.Request.Context(), id, true, isTruthyQuery(c, "force"))
}

// POST /api/v1/agent-relay/routes/:server_id
func applyAgentRelayRoute(c *gin.Context) (model.AgentRelayRoute, error) {
	if singleton.AgentRelayShared == nil {
		return model.AgentRelayRoute{}, errors.New("中转路由服务尚未初始化")
	}
	serverID, err := parseRelayUintParam(c, "server_id")
	if err != nil {
		return model.AgentRelayRoute{}, err
	}
	var form model.AgentRelayRouteForm
	if err := c.ShouldBindJSON(&form); err != nil {
		return model.AgentRelayRoute{}, err
	}
	return singleton.AgentRelayShared.ApplyRoute(c.Request.Context(), serverID, form.RelayNodeID)
}

// DELETE /api/v1/agent-relay/routes/:server_id
func deleteAgentRelayRoute(c *gin.Context) (any, error) {
	if singleton.AgentRelayShared == nil {
		return nil, errors.New("中转路由服务尚未初始化")
	}
	serverID, err := parseRelayUintParam(c, "server_id")
	if err != nil {
		return nil, err
	}
	if err := singleton.AgentRelayShared.ClearRouteRecord(serverID); err != nil {
		return nil, err
	}
	return gin.H{"cleared": true}, nil
}

// GET /api/v1/agent-relay/routes/:server_id/manual-script
func getAgentRelayManualScript(c *gin.Context) (model.AgentRelayManualScript, error) {
	if singleton.AgentRelayShared == nil {
		return model.AgentRelayManualScript{}, errors.New("中转路由服务尚未初始化")
	}
	serverID, err := parseRelayUintParam(c, "server_id")
	if err != nil {
		return model.AgentRelayManualScript{}, err
	}
	var relayNodeID *uint64
	if raw := strings.TrimSpace(c.Query("relay_node_id")); raw != "" && raw != "0" {
		id, parseErr := strconv.ParseUint(raw, 10, 64)
		if parseErr != nil {
			return model.AgentRelayManualScript{}, errors.New("无效的 relay_node_id 参数")
		}
		relayNodeID = &id
	}
	return singleton.AgentRelayShared.BuildManualScript(serverID, relayNodeID)
}

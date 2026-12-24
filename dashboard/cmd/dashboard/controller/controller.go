package controller

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	jwt "github.com/appleboy/gin-jwt/v2"
	"github.com/gin-contrib/pprof"
	"github.com/gin-gonic/gin"
	swaggerfiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"

	"github.com/nezhahq/nezha/cmd/dashboard/controller/waf"
	docs "github.com/nezhahq/nezha/cmd/dashboard/docs"
	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/pkg/utils"
	"github.com/nezhahq/nezha/service/singleton"
)

func ServeWeb(frontendDist fs.FS) http.Handler {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(dashboardRequestLogger(), dashboardRecovery())
	// gin trusts X-Forwarded-For from every peer by default, which would let a
	// client that connects directly pick its own rate-limit bucket.
	if err := r.SetTrustedProxies(singleton.GinTrustedProxies()); err != nil {
		log.Fatal("trusted proxies: " + err.Error())
	}

	if singleton.Conf.Debug {
		gin.SetMode(gin.DebugMode)
		pprof.Register(r)
	}
	if singleton.Conf.Debug {
		log.Printf("NEZHA>> Swagger(%s) UI available at http://localhost:%d/swagger/index.html", docs.SwaggerInfo.Version, singleton.Conf.ListenPort)
		r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerfiles.Handler))
	}

	r.Use(waf.RealIp)
	r.Use(waf.Waf)
	r.Use(recordPath)

	routers(r, frontendDist)

	kickoffTransferGC()

	return r
}

func routers(r *gin.Engine, frontendDist fs.FS) {
	authMiddleware, err := jwt.New(initParams())
	if err != nil {
		log.Fatal("JWT Error:" + err.Error())
	}
	if err := authMiddleware.MiddlewareInit(); err != nil {
		log.Fatal("authMiddleware.MiddlewareInit Error:" + err.Error())
	}
	// Signature-only view of the auth middleware for IsDashboardCredential:
	// same key and pinned algorithm, claims validation deliberately skipped.
	dashboardCredentialJWTParser = newDashboardCredentialJWTParser(authMiddleware)
	// /mcp accepts PAT or MCP-only OAuth credentials (闸 1 + 闸 2).
	// 不放在 /api/v1 下：MCP client 配置 URL 更短，且 MCP transport 协议演进与 REST API
	// 解耦。两种凭据共享权限身份；不接受 JWT 以避免浏览器误触。
	// mcpOriginGuard 防止 DNS rebinding / 浏览器跨站调用。
	registerMCPOAuthRoutes(r)
	r.GET(mcpOAuthFrontendPath, func(c *gin.Context) {
		// The authorization request in the query must not leak through Referer.
		// Framing is forbidden by fallbackToFrontend for the whole admin frontend.
		c.Header("Referrer-Policy", "no-referrer")
		c.Next()
	}, fallbackToFrontend(frontendDist))
	r.POST("/mcp", mcpOriginGuard(), mcpOAuthAccessAuth, apiTokenAuthMiddleware(), mcpEndpoint)
	// Streamable HTTP 规范要求：不实现 standalone SSE / session 时，GET / DELETE
	// 必须显式返回 405，让客户端走 POST-only 路径并跳过 session 终止流程。
	// 不显式注册时，Gin 会走 NoRoute → fallbackToFrontend，对 MCP 客户端是 HTML/404。
	r.GET("/mcp", mcpOriginGuard(), mcpMethodNotAllowed)
	r.DELETE("/mcp", mcpOriginGuard(), mcpMethodNotAllowed)
	r.GET("/mcp/download/:token", mcpOriginGuard(), transferDownloadHandler)
	r.POST("/mcp/upload/:token", mcpOriginGuard(), transferUploadHandler)
	r.GET("/agent-upgrade/download/:token", serveAgentUpgradeBinary)
	registerAgentcompatRoutes(r)

	// Per-router tiered IP rate limiters protect heavy DB queries, public
	// bootstrap polling, WebSocket upgrades, and login endpoints from runaway
	// scripts without affecting normal multi-tab browsing or HA internal probes.
	rlPublicAuth := newIPRateLimiter("public-auth", 0.25, 12).Middleware()
	rlPublicBootstrap := newIPRateLimiter("public-bootstrap", 1.0, 30).Middleware()
	rlHeavyMetrics := newIPRateLimiter("heavy-metrics", 1.5, 30).Middleware()
	rlHeavyQuery := newIPRateLimiter("heavy-query", 0.5, 18).Middleware()
	rlWSUpgrade := newIPRateLimiter("ws-upgrade", 0.25, 10).Middleware()
	rlHeavyAdmin := newIPRateLimiter("heavy-admin", 0.2, 6).Middleware()

	// 所有 /api/v1 请求体统一限长：ShouldBindJSON 会完整读取请求体
	// （GHSA-8fgr-wx8p-v6q7）。
	api := r.Group("api/v1", restRequestBodyLimitMiddleware(restAPIRequestMaxBodyBytes))
	api.GET("/health", getHAHealth)
	api.POST("/ha/standby-sync", receiveStandbySync)
	api.GET("/ha/standby-presence", serveStandbyPresence)
	api.POST("/login", rlPublicAuth, authMiddleware.LoginHandler)
	api.GET("/auth/policy", commonHandler(getAuthPolicy))
	api.POST("/passkey/login/begin", rlPublicAuth, commonHandler(passkeyLoginBegin))
	api.POST("/passkey/login/finish", rlPublicAuth, commonHandler(passkeyLoginFinish(authMiddleware)))
	api.POST("/passkey/login/totp", rlPublicAuth, commonHandler(passkeyLoginTOTP(authMiddleware)))

	fallbackAuthMw := fallbackAuthMiddleware(authMiddleware)
	fallbackAuth := api.Group("", fallbackAuthMw)
	// Binding needs the real JWT session; anonymous OAuth login remains available.
	fallbackAuth.GET("/oauth2/:provider", commonHandler(oauth2redirect))
	fallbackAuth.GET("/setting", rlPublicBootstrap, commonHandler(listConfig))
	fallbackAuth.GET("/oauth2/callback", commonHandler(oauth2callback(authMiddleware)))
	// With several providers each one is given its own callback path.
	fallbackAuth.GET("/oauth2/callback/:provider", commonHandler(oauth2callback(authMiddleware)))

	jwtMw := authMiddleware.MiddlewareFunc()
	patMw := apiTokenAuthMiddleware()
	authMw := jwtOrPATAuthMiddleware(patMw, jwtMw)
	// optional 路由：ForceAuth=true 走严格 PAT-or-JWT；ForceAuth=false 走
	// PAT-or-FallbackJWT，保证两种模式下 PAT 都会被解析，restScopeMiddleware
	// 才能按 scope 真实收口（否则匿名 PAT 请求会被当 guest，scope 失效）。
	optionalAuthMw := utils.IfOr(singleton.Conf.ForceAuth, authMw, patOrFallbackAuthMiddleware(patMw, fallbackAuthMw))

	optionalAuth := api.Group("", optionalAuthMw)
	optionalAuth.GET("/ws/server", rlWSUpgrade, restScopeMiddleware(model.ScopeInventoryRead), commonHandler(serverStream))
	optionalAuth.GET("/server-group", rlPublicBootstrap, restScopeMiddleware(model.ScopeInventoryRead), commonHandler(listServerGroup))

	optionalAuth.GET("/service", rlPublicBootstrap, restScopeMiddleware(model.ScopeServiceRead), commonHandler(showService))
	optionalAuth.GET("/service/server", rlHeavyQuery, restScopeMiddleware(model.ScopeServiceRead), commonHandler(listServerWithServices))
	optionalAuth.GET("/service/latency-overview", rlHeavyQuery, restScopeMiddleware(model.ScopeServiceRead), commonHandler(getLatencyOverview))
	optionalAuth.GET("/service/:id/history", rlHeavyQuery, restScopeMiddleware(model.ScopeServiceRead), commonHandler(getServiceHistory))
	optionalAuth.GET("/server/:id/service", rlHeavyQuery, restScopeMiddleware(model.ScopeServiceRead), commonHandler(listServerServices))
	optionalAuth.GET("/server/:id/metrics", rlHeavyMetrics, restScopeMiddleware(model.ScopeServerRead), commonHandler(getServerMetrics))
	optionalAuth.GET("/server/online-summary", rlHeavyQuery, restScopeMiddleware(model.ScopeServerRead), commonHandler(getServerOnlineSummary))
	optionalAuth.GET("/server/:id/online-history", rlHeavyQuery, restScopeMiddleware(model.ScopeServerRead), commonHandler(getServerOnlineHistory))
	optionalAuth.GET("/inspections", rlHeavyQuery, restScopeMiddleware(model.ScopeServerRead), commonHandler(listServerInspections))
	optionalAuth.GET("/server/:id/inspection", rlHeavyQuery, restScopeMiddleware(model.ScopeServerRead), commonHandler(getServerInspection))

	// CSRF middleware applies group-wide. Safe methods short-circuit and
	// PAT bearer requests bypass — so the only callers gated are
	// cookie-JWT POST/PATCH/PUT/DELETE, which is exactly the H6 surface.
	auth := api.Group("", authMw, csrfMiddleware())

	// 「自我管理」类端点 — 显式禁止 PAT 访问（避免 PAT 自我提权链）。
	patForbidden := restPATForbiddenMiddleware()
	auth.POST("/refresh-token", patForbidden, authMiddleware.RefreshHandler)
	auth.POST("/logout", patForbidden, commonHandler(logout))
	auth.GET("/profile", patForbidden, commonHandler(getProfile))
	auth.POST("/profile", patForbidden, commonHandler(updateProfile))
	auth.POST("/profile/2fa/setup", patForbidden, commonHandler(setupTOTP))
	auth.POST("/profile/2fa/enable", patForbidden, commonHandler(enableTOTP))
	auth.POST("/profile/2fa/disable", patForbidden, commonHandler(disableTOTP))
	auth.GET("/profile/passkeys", patForbidden, commonHandler(listPasskeys))
	auth.POST("/profile/passkey/register/begin", patForbidden, commonHandler(passkeyRegisterBegin))
	auth.POST("/profile/passkey/register/finish", patForbidden, commonHandler(passkeyRegisterFinish))
	auth.PUT("/profile/passkeys/:id", patForbidden, commonHandler(renamePasskey))
	auth.DELETE("/profile/passkeys/:id", patForbidden, commonHandler(deletePasskey))
	auth.PUT("/profile/auth-policy", patForbidden, commonHandler(updateAuthPolicy))
	auth.GET("/profile/trusted-devices", patForbidden, commonHandler(listTrustedDevices))
	auth.DELETE("/profile/trusted-devices/:id", patForbidden, commonHandler(revokeTrustedDevice))
	auth.DELETE("/profile/trusted-devices", patForbidden, commonHandler(revokeAllTrustedDevices))
	auth.POST("/oauth2/:provider/unbind", patForbidden, commonHandler(unbindOauth2))
	auth.GET("/mcp/oauth/consent", patForbidden, mcpOAuthAvailable, commonHandler(mcpOAuthConsentInfo))
	auth.POST("/mcp/oauth/consent", patForbidden, mcpOAuthAvailable, commonHandler(mcpOAuthConsent))
	// Management remains available when MCP is off so users can still revoke access.
	mcpOAuthManagement := auth.Group("/mcp/oauth", patForbidden, mcpOAuthManagementHeaders)
	mcpOAuthManagement.GET("/grants", commonHandler(listMCPOAuthGrants))
	mcpOAuthManagement.DELETE("/grants/:id", commonHandler(revokeMCPOAuthGrant))
	mcpOAuthManagement.GET("/clients", adminHandler(listMCPOAuthClients))
	mcpOAuthManagement.PUT("/clients/:id", adminHandler(updateMCPOAuthClient))
	auth.GET("/api-tokens", patForbidden, commonHandler(listAPITokens))
	auth.POST("/api-tokens", patForbidden, commonHandler(createAPIToken))
	auth.DELETE("/api-tokens/:id", patForbidden, commonHandler(deleteAPIToken))

	// 资源族划分：
	//   - nezha:inventory:* —— 对“服务器台账”的枚举与删除（列出 server / server-group、
	//     删除 server / server-group）。这是管理后台清单管理动作。
	//   - nezha:server:*    —— 对已知 server 的运行态操作（exec、文件读写、编辑配置、
	//     force-update、batch-move）。
	auth.POST("/terminal", restScopeMiddleware(model.ScopeServerExec), commonHandler(createTerminal))
	auth.GET("/ws/terminal/:id", restScopeMiddleware(model.ScopeServerExec), commonHandler(terminalStream))
	auth.POST("/file", restScopeAllOf(model.ScopeServerRead, model.ScopeServerWrite, model.ScopeServerDelete), commonHandler(createFM))
	auth.GET("/ws/file/:id", restScopeAllOf(model.ScopeServerRead, model.ScopeServerWrite, model.ScopeServerDelete), commonHandler(fmStream))
	auth.GET("/server", restScopeMiddleware(model.ScopeInventoryRead), listHandler(listServer))
	auth.PATCH("/server/:id", restScopeMiddleware(model.ScopeServerWrite), commonHandler(updateServer))
	auth.GET("/server/config/:id", restScopeMiddleware(serverConfigSensitiveScope()), commonHandler(getServerConfig))
	auth.POST("/server/config", restScopeMiddleware(model.ScopeServerWrite), commonHandler(setServerConfig))
	auth.POST("/batch-delete/server", restScopeMiddleware(model.ScopeInventoryDelete), commonHandler(batchDeleteServer))
	auth.POST("/batch-move/server", restScopeMiddleware(model.ScopeServerWrite), commonHandler(batchMoveServer))
	auth.POST("/force-update/server", restScopeMiddleware(model.ScopeServerWrite), commonHandler(forceUpdateServer))
	auth.POST("/server-group", restScopeMiddleware(model.ScopeServerWrite), commonHandler(createServerGroup))
	auth.PATCH("/server-group/:id", restScopeMiddleware(model.ScopeServerWrite), commonHandler(updateServerGroup))
	auth.POST("/batch-delete/server-group", restScopeMiddleware(model.ScopeInventoryDelete), commonHandler(batchDeleteServerGroup))

	// transfer — 严格使用 nezha:transfer 资源族 scope（read/write/delete）。
	// 注意：曾经计划让 nezha:server:read 兼听只读 transfer，但 restScopeMiddleware
	// / APIToken.HasScope 不做 server↔transfer 别名展开，前端 SCOPE_OPTIONS 也已经
	// 单独暴露 nezha:transfer:read，所以这里维持精确匹配语义。
	auth.GET("/transfer", restScopeMiddleware(model.ScopeTransferRead), listHandler(listServerTransfer))
	auth.POST("/transfer/:id/cancel", restScopeMiddleware(model.ScopeTransferWrite), commonHandler(cancelServerTransfer))
	auth.POST("/transfer/:id/retry", restScopeMiddleware(model.ScopeTransferWrite), commonHandler(retryServerTransfer))
	auth.GET("/ws/transfer", restScopeMiddleware(model.ScopeTransferRead), commonHandler(transferStream))

	// service monitor
	auth.GET("/service/list", restScopeMiddleware(model.ScopeServiceRead), listHandler(listService))
	auth.POST("/service", restScopeMiddleware(model.ScopeServiceWrite), commonHandler(createService))
	auth.PATCH("/service/:id", restScopeMiddleware(model.ScopeServiceWrite), commonHandler(updateService))
	auth.POST("/batch-delete/service", restScopeMiddleware(model.ScopeServiceDelete), commonHandler(batchDeleteService))

	auth.GET("/notification-group", restScopeMiddleware(model.ScopeNotificationGroupRead), commonHandler(listNotificationGroup))
	auth.POST("/notification-group", restScopeMiddleware(model.ScopeNotificationGroupWrite), commonHandler(createNotificationGroup))
	auth.PATCH("/notification-group/:id", restScopeMiddleware(model.ScopeNotificationGroupWrite), commonHandler(updateNotificationGroup))
	auth.POST("/batch-delete/notification-group", restScopeMiddleware(model.ScopeNotificationGroupDelete), commonHandler(batchDeleteNotificationGroup))

	auth.GET("/notification", restScopeMiddleware(model.ScopeNotificationRead), listHandler(listNotification))
	auth.POST("/notification", restScopeMiddleware(model.ScopeNotificationWrite), commonHandler(createNotification))
	auth.PATCH("/notification/:id", restScopeMiddleware(model.ScopeNotificationWrite), commonHandler(updateNotification))
	auth.POST("/batch-delete/notification", restScopeMiddleware(model.ScopeNotificationDelete), commonHandler(batchDeleteNotification))

	auth.GET("/alert-rule", restScopeMiddleware(model.ScopeAlertRuleRead), listHandler(listAlertRule))
	auth.POST("/alert-rule", restScopeMiddleware(model.ScopeAlertRuleWrite), commonHandler(createAlertRule))
	auth.PATCH("/alert-rule/:id", restScopeMiddleware(model.ScopeAlertRuleWrite), commonHandler(updateAlertRule))
	auth.POST("/batch-delete/alert-rule", restScopeMiddleware(model.ScopeAlertRuleDelete), commonHandler(batchDeleteAlertRule))

	auth.GET("/cron", restScopeMiddleware(model.ScopeCronRead), listHandler(listCron))
	auth.POST("/cron", restScopeMiddleware(model.ScopeCronWrite), commonHandler(createCron))
	auth.PATCH("/cron/:id", restScopeMiddleware(model.ScopeCronWrite), commonHandler(updateCron))
	auth.POST("/cron/:id/manual", restScopeMiddleware(model.ScopeCronExec), commonHandler(manualTriggerCron))
	auth.POST("/batch-delete/cron", restScopeMiddleware(model.ScopeCronDelete), commonHandler(batchDeleteCron))

	auth.GET("/ddns", restScopeMiddleware(model.ScopeDDNSRead), listHandler(listDDNS))
	auth.GET("/ddns/providers", restScopeMiddleware(model.ScopeDDNSRead), commonHandler(listProviders))
	auth.POST("/ddns", restScopeMiddleware(model.ScopeDDNSWrite), commonHandler(createDDNS))
	auth.PATCH("/ddns/:id", restScopeMiddleware(model.ScopeDDNSWrite), commonHandler(updateDDNS))
	auth.POST("/batch-delete/ddns", restScopeMiddleware(model.ScopeDDNSDelete), commonHandler(batchDeleteDDNS))

	auth.GET("/nat", restScopeMiddleware(model.ScopeNATRead), listHandler(listNAT))
	auth.POST("/nat", restScopeMiddleware(model.ScopeNATWrite), commonHandler(createNAT))
	auth.PATCH("/nat/:id", restScopeMiddleware(model.ScopeNATWrite), commonHandler(updateNAT))
	auth.POST("/batch-delete/nat", restScopeMiddleware(model.ScopeNATDelete), commonHandler(batchDeleteNAT))

	// 管理员资源 — 仅 nezha:* / nezha:admin:* 持有者可调（adminHandler 进一步校验 user.Role）。
	auth.GET("/user", restScopeMiddleware(model.ScopeAdminAll), adminHandler(listUser))
	auth.POST("/user", restScopeMiddleware(model.ScopeAdminAll), adminHandler(createUser))
	auth.POST("/batch-delete/user", restScopeMiddleware(model.ScopeAdminAll), adminHandler(batchDeleteUser))
	auth.GET("/waf", restScopeMiddleware(model.ScopeAdminAll), pAdminHandler(listBlockedAddress))
	auth.POST("/batch-delete/waf", restScopeMiddleware(model.ScopeAdminAll), adminHandler(batchDeleteBlockedAddress))
	auth.GET("/online-user", restScopeMiddleware(model.ScopeAdminAll), pAdminHandler(listOnlineUser))
	auth.POST("/online-user/batch-block", restScopeMiddleware(model.ScopeAdminAll), adminHandler(batchBlockOnlineUser))
	auth.PATCH("/setting", restScopeMiddleware(model.ScopeAdminAll), adminHandler(updateConfig))
	auth.POST("/setting/expiry-notify/test", restScopeMiddleware(model.ScopeAdminAll), adminHandler(testExpiryNotification))
	auth.POST("/inspections/run-all", rlHeavyAdmin, restScopeMiddleware(model.ScopeAdminAll), adminHandler(runAllServerInspections))
	auth.POST("/inspections/:id/run", restScopeMiddleware(model.ScopeAdminAll), adminHandler(runServerInspection))
	auth.POST("/maintenance", restScopeMiddleware(model.ScopeAdminAll), adminHandler(runMaintenance))
	auth.GET("/database/usage", restScopeMiddleware(model.ScopeAdminAll), adminHandler(getDatabaseUsage))
	auth.POST("/database/history-cleanup", rlHeavyAdmin, restScopeMiddleware(model.ScopeAdminAll), adminHandler(startHistoryCleanup))
	auth.POST("/database/compact", rlHeavyAdmin, restScopeMiddleware(model.ScopeAdminAll), adminHandler(startDatabaseCompaction))
	auth.PUT("/database/history-retention", restScopeMiddleware(model.ScopeAdminAll), adminHandler(setHistoryRetention))

	aiOpsGroup := auth.Group("/ai-ops", patForbidden, restScopeMiddleware(model.ScopeAdminAll))
	aiOpsGroup.GET("/config", adminHandler(getAIOpsConfig))
	aiOpsGroup.PUT("/config", adminHandler(updateAIOpsConfig))
	aiOpsGroup.POST("/test-model", adminHandler(testAIOpsModel))
	aiOpsGroup.GET("/sessions", adminHandler(listAIOpsSessions))
	aiOpsGroup.GET("/sessions/:id", adminHandler(getAIOpsSession))
	aiOpsGroup.DELETE("/sessions/:id", adminHandler(deleteAIOpsSession))
	aiOpsGroup.POST("/sessions/:id/cancel", adminHandler(cancelAIOpsSession))
	aiOpsGroup.POST("/chat", adminHandler(postAIOpsChat))
	aiOpsGroup.GET("/incidents", adminHandler(listAIOpsIncidents))
	aiOpsGroup.POST("/patrol-now", adminHandler(triggerAIOpsPatrolNow))
	aiOpsGroup.DELETE("/incidents", adminHandler(clearAIOpsIncidents))
	aiOpsGroup.POST("/servers/:id/restore-ssh-keys", adminHandler(restoreServerSSHKeys))
	aiOpsGroup.POST("/incidents/:id/restore-quarantined-keys", adminHandler(restoreIncidentQuarantinedSSHKeys))
	aiOpsGroup.POST("/servers/:id/toggle-offline-ignore", adminHandler(toggleAIOpsServerOfflineIgnore))

	backupGroup := auth.Group("/backup", patForbidden, restScopeMiddleware(model.ScopeAdminAll))
	backupGroup.GET("/config", adminHandler(getBackupConfig))
	backupGroup.PUT("/config", adminHandler(updateBackupConfig))
	backupGroup.POST("/export", rlHeavyAdmin, adminHandler(exportBackupArchive))
	backupGroup.POST("/telegram-now", rlHeavyAdmin, adminHandler(triggerTelegramBackupNow))
	backupGroup.POST("/restore", adminHandler(restoreBackupArchive))
	backupGroup.POST("/migrate-agents", adminHandler(batchMigrateAgents))

	expiryGroup := auth.Group("/expiry-notify", patForbidden, restScopeMiddleware(model.ScopeAdminAll))
	expiryGroup.GET("/config", adminHandler(getExpiryNotifyConfig))
	expiryGroup.PUT("/config", adminHandler(updateExpiryNotifyConfig))
	expiryGroup.POST("/test-email", adminHandler(testExpiryNotifyEmail))
	expiryGroup.POST("/test-telegram", adminHandler(testExpiryNotifyTelegram))
	expiryGroup.POST("/send-now", adminHandler(sendExpiryNotifyNow))

	agentUpgradeGroup := auth.Group("/agent-upgrade", patForbidden, restScopeMiddleware(model.ScopeAdminAll))
	agentUpgradeGroup.GET("/latest", adminHandler(getLatestAgentUpgradeRelease))
	agentUpgradeGroup.POST("/run", adminHandler(startBatchAgentUpgrade))
	agentUpgradeGroup.GET("/jobs/:id", adminHandler(getAgentUpgradeJob))

	agentRelayGroup := auth.Group("/agent-relay", patForbidden, restScopeMiddleware(model.ScopeAdminAll))
	agentRelayGroup.GET("/overview", adminHandler(getAgentRelayOverview))
	agentRelayGroup.POST("/nodes", adminHandler(upsertAgentRelayNode))
	agentRelayGroup.POST("/nodes/:id/deploy", adminHandler(deployAgentRelayNode))
	agentRelayGroup.POST("/nodes/:id/check", adminHandler(checkAgentRelayNode))
	agentRelayGroup.POST("/nodes/:id/stop", adminHandler(stopAgentRelayNode))
	agentRelayGroup.DELETE("/nodes/:id", adminHandler(deleteAgentRelayNode))
	agentRelayGroup.POST("/routes/:server_id", adminHandler(applyAgentRelayRoute))
	agentRelayGroup.DELETE("/routes/:server_id", adminHandler(deleteAgentRelayRoute))
	agentRelayGroup.GET("/routes/:server_id/manual-script", adminHandler(getAgentRelayManualScript))

	haGroup := auth.Group("/ha", patForbidden, restScopeMiddleware(model.ScopeAdminAll))
	haGroup.GET("/status", adminHandler(getHAStatus))
	haGroup.PUT("/config", adminHandler(updateHAConfig))
	haGroup.POST("/sync-now", adminHandler(triggerStandbySyncNow))
	haGroup.POST("/self-check", adminHandler(triggerHASelfCheckNow))
	haGroup.POST("/push-fallbacks", adminHandler(pushHAFallbackPool))
	haGroup.GET("/standby-bootstrap", adminHandler(getStandbyBootstrapGuide))
	haGroup.POST("/witness-test/:server_id", adminHandler(testHAWitnessServer))

	registerFrontendRoutes(auth)

	r.NoRoute(fallbackToFrontend(frontendDist))
}

func recordPath(c *gin.Context) {
	url := c.Request.URL.String()
	for _, p := range c.Params {
		url = strings.Replace(url, p.Value, ":"+p.Key, 1)
	}
	c.Set("MatchedPath", url)
}

func newErrorResponse(err error) model.CommonResponse[any] {
	return model.CommonResponse[any]{
		Success: false,
		Error:   err.Error(),
	}
}

type handlerFunc[T any] func(c *gin.Context) (T, error)
type pHandlerFunc[S ~[]E, E any] func(c *gin.Context) (*model.Value[S], error)

// There are many error types in gorm, so create a custom type to represent all
// gorm errors here instead
type gormError struct {
	msg string
	a   []any
}

func newGormError(format string, args ...any) error {
	return &gormError{
		msg: format,
		a:   args,
	}
}

func (ge *gormError) Error() string {
	return fmt.Sprintf(ge.msg, ge.a...)
}

type wsError struct {
	msg string
	a   []any
}

func newWsError(format string, args ...any) error {
	return &wsError{
		msg: format,
		a:   args,
	}
}

func (we *wsError) Error() string {
	return fmt.Sprintf(we.msg, we.a...)
}

var errNoop = errors.New("wrote")

func commonHandler[T any](handler handlerFunc[T]) func(*gin.Context) {
	return func(c *gin.Context) {
		handle(c, handler)
	}
}

func adminHandler[T any](handler handlerFunc[T]) func(*gin.Context) {
	return func(c *gin.Context) {
		auth, ok := c.Get(model.CtxKeyAuthorizedUser)
		if !ok {
			c.JSON(http.StatusOK, newErrorResponse(singleton.Localizer.ErrorT("unauthorized")))
			return
		}

		user := *auth.(*model.User)
		if !user.Role.IsAdmin() {
			c.JSON(http.StatusOK, newErrorResponse(singleton.Localizer.ErrorT("permission denied")))
			return
		}

		handle(c, handler)
	}
}

func handle[T any](c *gin.Context, handler handlerFunc[T]) {
	data, err := handler(c)
	if err == nil {
		c.JSON(http.StatusOK, model.CommonResponse[T]{Success: true, Data: data})
		return
	}
	switch e := err.(type) {
	case *busyError:
		retrySec := e.retryAfterSec
		if retrySec < 1 {
			retrySec = 1
		}
		c.Header("Retry-After", fmt.Sprintf("%d", retrySec))
		c.JSON(http.StatusTooManyRequests, newErrorResponse(e))
		return
	case *gormError:
		log.Printf("NEZHA>> gorm error: %v", err)
		c.JSON(http.StatusOK, newErrorResponse(singleton.Localizer.ErrorT("database error")))
		return
	case *wsError:
		// Connection is upgraded to WebSocket, so c.Writer is no longer usable
		if msg := err.Error(); msg != "" {
			log.Printf("NEZHA>> websocket error: %v", err)
		}
		return
	default:
		if !errors.Is(err, errNoop) {
			c.JSON(http.StatusOK, newErrorResponse(err))
		}
		return
	}
}

func listHandler[S ~[]E, E model.CommonInterface](handler handlerFunc[S]) func(*gin.Context) {
	return func(c *gin.Context) {
		data, err := handler(c)
		if err != nil {
			c.JSON(http.StatusOK, newErrorResponse(err))
			return
		}

		filtered := filter(c, data)
		c.JSON(http.StatusOK, model.CommonResponse[S]{Success: true, Data: model.SearchByIDCtx(c, filtered)})
	}
}

func pCommonHandler[S ~[]E, E any](handler pHandlerFunc[S, E]) func(*gin.Context) {
	return func(c *gin.Context) {
		data, err := handler(c)
		if err != nil {
			c.JSON(http.StatusOK, newErrorResponse(err))
			return
		}

		c.JSON(http.StatusOK, model.PaginatedResponse[S, E]{Success: true, Data: data})
	}
}

func pAdminHandler[S ~[]E, E any](handler pHandlerFunc[S, E]) func(*gin.Context) {
	return func(c *gin.Context) {
		auth, ok := c.Get(model.CtxKeyAuthorizedUser)
		if !ok {
			c.JSON(http.StatusOK, newErrorResponse(singleton.Localizer.ErrorT("unauthorized")))
			return
		}
		user := *auth.(*model.User)
		if !user.Role.IsAdmin() {
			c.JSON(http.StatusOK, newErrorResponse(singleton.Localizer.ErrorT("permission denied")))
			return
		}

		data, err := handler(c)
		if err != nil {
			c.JSON(http.StatusOK, newErrorResponse(err))
			return
		}

		c.JSON(http.StatusOK, model.PaginatedResponse[S, E]{Success: true, Data: data})
	}
}

func filter[S ~[]E, E model.CommonInterface](ctx *gin.Context, s S) S {
	return slices.DeleteFunc(s, func(e E) bool {
		return !e.HasPermission(ctx)
	})
}

func getUid(c *gin.Context) uint64 {
	user, _ := c.MustGet(model.CtxKeyAuthorizedUser).(*model.User)
	return user.ID
}

func fallbackToFrontend(frontendDist fs.FS) func(*gin.Context) {
	serveFile := func(c *gin.Context, name string, file fs.File, customStatusCode int, installation string) bool {
		defer file.Close()
		fileStat, err := file.Stat()
		if err != nil {
			return false
		}
		if fileStat.IsDir() {
			return false
		}
		readSeeker, ok := file.(io.ReadSeeker)
		if !ok {
			return false
		}
		modified := fileStat.ModTime()
		if name == "index.html" {
			c.Header("Cache-Control", "no-store")
			// Two frontend installs can share a timestamp; never answer 304 with
			// the previous frontend's HTML after a runtime switch.
			modified = time.Time{}
		} else if installation != "" {
			// Installed directories are immutable. Bind validation to the install,
			// not timestamps: switching to an older release must not reuse newer JS.
			etag := sha256.Sum256([]byte(installation + "\x00" + name))
			c.Header("ETag", fmt.Sprintf(`"%x"`, etag))
			c.Header("Cache-Control", "no-cache")
			modified = time.Time{}
		} else {
			// Built-in embed.FS reports zero ModTime(), so without an explicit ETag and
			// Cache-Control header, browsers re-download megabytes of static bundles on
			// every visit. Content-hashed Vite assets under assets/ are immutable.
			etag := sha256.Sum256([]byte("builtin:" + singleton.Version + "\x00" + name))
			c.Header("ETag", fmt.Sprintf(`"%x"`, etag[:16]))
			if strings.HasPrefix(name, "assets/") || strings.Contains(name, "/assets/") {
				c.Header("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				c.Header("Cache-Control", "no-cache")
			}
			modified = time.Time{}
		}
		var writer http.ResponseWriter = c.Writer
		// Only override the status for SPA error pages. Rewriting a real asset's
		// 304 or 206 to 200 corrupts browser cache or partial-content responses.
		if customStatusCode != http.StatusOK {
			writer = utils.NewGinCustomWriter(c, customStatusCode)
		}
		http.ServeContent(writer, c.Request, name, modified, readSeeker)
		return true
	}

	checkLocalFileOrFs := func(c *gin.Context, frontendFS fs.FS, templateRoot, filePath string, customStatusCode int) bool {
		if filePath != "" {
			localDirectory := templateRoot
			var installation string
			if singleton.Conf.FrontendStore != nil {
				localDirectory = singleton.Conf.FrontendStore.Directory(templateRoot)
				if localDirectory != templateRoot {
					installation = templateRoot
				}
			}
			localRoot, err := os.OpenRoot(localDirectory)
			if err == nil {
				defer localRoot.Close()
				// URL paths must stay inside the selected template root; never join them against the process cwd.
				if file, err := localRoot.Open(filePath); err == nil && serveFile(c, filePath, file, customStatusCode, installation) {
					return true
				}
			}
		}

		if !fs.ValidPath(filePath) {
			return false
		}
		templateFS, err := fs.Sub(frontendFS, templateRoot)
		if err != nil {
			return false
		}
		file, err := templateFS.Open(filePath)
		if err != nil {
			return false
		}
		if serveFile(c, filePath, file, customStatusCode, "") {
			return true
		}
		return false
	}

	frontendPageUrlRegistry := []*regexp.Regexp{
		// official user frontend
		regexp.MustCompile(`^/$`),
		regexp.MustCompile(`^/latency$`),
		regexp.MustCompile(`^/server/\d*$`),
		// backend frontend
		regexp.MustCompile(`^/dashboard/$`),
		regexp.MustCompile(`^/dashboard/login$`),
		regexp.MustCompile(`^/dashboard/service$`),
		regexp.MustCompile(`^/dashboard/cron$`),
		regexp.MustCompile(`^/dashboard/notification$`),
		regexp.MustCompile(`^/dashboard/alert-rule$`),
		regexp.MustCompile(`^/dashboard/ddns$`),
		regexp.MustCompile(`^/dashboard/nat$`),
		regexp.MustCompile(`^/dashboard/server-group$`),
		regexp.MustCompile(`^/dashboard/notification-group$`),
		regexp.MustCompile(`^/dashboard/profile$`),
		regexp.MustCompile(`^/dashboard/settings$`),
		regexp.MustCompile(`^/dashboard/settings/user$`),
		regexp.MustCompile(`^/dashboard/settings/online-user$`),
		regexp.MustCompile(`^/dashboard/settings/waf$`),
		regexp.MustCompile(`^/dashboard/settings/api-tokens$`),
		regexp.MustCompile(`^/dashboard/settings/mcp-oauth$`),
		regexp.MustCompile(`^/dashboard/mcp/authorize$`),
		regexp.MustCompile(`^/dashboard/settings/frontends$`),
		regexp.MustCompile(`^/dashboard/settings/backup$`),
		regexp.MustCompile(`^/dashboard/settings/database$`),
		// 注意：这里的白名单决定哪些 URL 走 index.html fallback；漏一条就会把
		// 直接刷新该页面变成 404（HTTP 状态码层面，body 仍是 index.html，所以
		// 浏览器内 SPA 看起来正常，但 monitoring / 链接预览会以为站点挂了）。
		// 新增前端路由时必须在 admin-frontend/src/main.tsx 与这里同步加。
		regexp.MustCompile(`^/dashboard/transfer$`),
		regexp.MustCompile(`^/dashboard/ai-ops$`),
		regexp.MustCompile(`^/dashboard/migration$`),
		regexp.MustCompile(`^/dashboard/expiry-notify$`),
		regexp.MustCompile(`^/dashboard/relay$`),
	}

	getFallbackStatusCode := func(path string) int {
		for _, reg := range frontendPageUrlRegistry {
			if reg.MatchString(path) {
				return http.StatusOK
			}
		}
		return http.StatusNotFound
	}

	return func(c *gin.Context) {
		if strings.HasPrefix(c.Request.URL.Path, "/api") {
			c.JSON(http.StatusNotFound, newErrorResponse(errors.New("404 Not Found")))
			return
		}

		// redirect for /dashboard to /dashboard/
		if c.Request.URL.Path == "/dashboard" {
			c.Redirect(http.StatusMovedPermanently, "/dashboard/")
			return
		}

		fallbackStatusCode := getFallbackStatusCode(c.Request.URL.Path)
		userTemplate, adminTemplate := singleton.Conf.FrontendSelection()
		// Only /dashboard/ belongs to the admin frontend; /dashboard.. must not be trimmed into ../.
		if strings.HasPrefix(c.Request.URL.Path, "/dashboard/") {
			// The admin frontend routes on the client, so index.html served for any
			// method or path spelling under /dashboard/ can render the OAuth consent
			// view. It must not be embedded by another site for clickjacking.
			c.Header("X-Frame-Options", "DENY")
			c.Header("Content-Security-Policy", "frame-ancestors 'none'")
			stripPath := strings.TrimPrefix(c.Request.URL.Path, "/dashboard/")
			if checkLocalFileOrFs(c, frontendDist, adminTemplate, stripPath, http.StatusOK) {
				return
			}
			if !checkLocalFileOrFs(c, frontendDist, adminTemplate, "index.html", fallbackStatusCode) {
				c.JSON(http.StatusNotFound, newErrorResponse(errors.New("404 Not Found")))
			}
			return
		}
		stripPath := strings.TrimPrefix(c.Request.URL.Path, "/")
		if checkLocalFileOrFs(c, frontendDist, userTemplate, stripPath, http.StatusOK) {
			return
		}
		if !checkLocalFileOrFs(c, frontendDist, userTemplate, "index.html", fallbackStatusCode) {
			c.JSON(http.StatusNotFound, newErrorResponse(errors.New("404 Not Found")))
		}
	}
}

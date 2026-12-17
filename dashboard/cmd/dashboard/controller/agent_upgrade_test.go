package controller

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

func TestBuildAgentUpgradeScriptAndValidation(t *testing.T) {
	validSHA := strings.Repeat("a", 64)
	script, err := buildAgentUpgradeScript("https://github.com/JohnMuyuan/nezha-custom/releases/download/agent-v2.12.0-custom.1/nezha-agent_linux_amd64", validSHA)
	require.NoError(t, err)
	require.Contains(t, script, "systemctl --no-block restart nezha-agent")
	require.Contains(t, script, "rc-service nezha-agent restart")
	require.Contains(t, script, `touch "$1"`)
	require.Contains(t, script, ".nezha-agent.ready.")
	require.Contains(t, script, "UPGRADE_STAGED|")

	// Reject shell injection in URL or malformed SHA.
	_, err = buildAgentUpgradeScript("https://example.com/a';rm -rf /", validSHA)
	require.Error(t, err)
	_, err = buildAgentUpgradeScript("https://example.com/a b", validSHA)
	require.Error(t, err)
	_, err = buildAgentUpgradeScript("https://example.com/a", "not-a-sha")
	require.Error(t, err)

	// Reject invalid mirror prefixes.
	_, err = normalizeMirrorPrefix("javascript:alert(1)")
	require.Error(t, err)
	_, err = normalizeMirrorPrefix("https://mirror.example.com/x'y")
	require.Error(t, err)
	got, err := normalizeMirrorPrefix("https://ghproxy.example.com")
	require.NoError(t, err)
	require.Equal(t, "https://ghproxy.example.com/", got)

	// Parse SHA256SUMS.txt.
	sums := parseSHA256Sums(strings.NewReader(validSHA + "  nezha-agent_linux_amd64\nbadline\n" + strings.Repeat("B", 64) + " *nezha-agent_linux_arm64\n"))
	require.Equal(t, validSHA, sums["nezha-agent_linux_amd64"])
	require.Equal(t, strings.Repeat("b", 64), sums["nezha-agent_linux_arm64"])
}

func TestPanelUpgradeBaseURLAndRedaction(t *testing.T) {
	prev := singleton.Conf
	defer func() { singleton.Conf = prev }()
	singleton.Conf = &singleton.ConfigClass{Config: &model.Config{ConfigDashboard: model.ConfigDashboard{InstallHost: "nzzz.yp.fyi:20070"}}}
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "https://nzzz.yp.fyi/api/v1/agent-upgrade/run", nil)
	require.Equal(t, "http://nzzz.yp.fyi:20070", panelUpgradeBaseURL(c))

	singleton.Conf.InstallHost = ""
	c.Request.Header.Set("X-Forwarded-Proto", "https")
	require.Equal(t, "https://nzzz.yp.fyi", panelUpgradeBaseURL(c))

	require.Equal(t, "/agent-upgrade/download/[redacted]", credentialFreeRequestPath("/agent-upgrade/download/"+strings.Repeat("f", 64)))
}

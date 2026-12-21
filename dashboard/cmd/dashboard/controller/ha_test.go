package controller

import (
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/service/singleton"
)

func TestResolveWebAuthnRPStandbySubdomainReuse(t *testing.T) {
	origConf := singleton.Conf
	t.Cleanup(func() { singleton.Conf = origConf })

	singleton.Conf = &singleton.ConfigClass{Config: &model.Config{
		ConfigForGuests: model.ConfigForGuests{SiteName: "Standby"},
		ConfigDashboard: model.ConfigDashboard{DashboardHost: "bak.nzzz.yp.fyi"},
		HA: model.HAConf{
			StandbyMode: true,
			PasskeyRPID: "nzzz.yp.fyi",
		},
	}}

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest("POST", "https://bak.nzzz.yp.fyi/api/v1/passkey/login/begin", nil)
	c.Request.Host = "bak.nzzz.yp.fyi"
	c.Request.Header.Set("X-Forwarded-Proto", "https")

	rpID, origins, _ := resolveWebAuthnRP(c)
	if rpID != "nzzz.yp.fyi" {
		t.Fatalf("rpID = %q, want nzzz.yp.fyi", rpID)
	}
	if !slices.Contains(origins, "https://bak.nzzz.yp.fyi") {
		t.Fatalf("expected https://bak.nzzz.yp.fyi in origins, got %v", origins)
	}

	// Unrelated host must NOT adopt PasskeyRPID
	c2, _ := gin.CreateTestContext(httptest.NewRecorder())
	c2.Request = httptest.NewRequest("POST", "https://unrelated.example.com/api/v1/passkey/login/begin", nil)
	c2.Request.Host = "unrelated.example.com"
	c2.Request.Header.Set("X-Forwarded-Proto", "https")
	rpID2, _, _ := resolveWebAuthnRP(c2)
	if rpID2 == "nzzz.yp.fyi" {
		t.Fatalf("unrelated host must not inherit parent RPID, got %q", rpID2)
	}
}

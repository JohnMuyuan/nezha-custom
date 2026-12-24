package controller

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	jwt "github.com/appleboy/gin-jwt/v2"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/bcrypt"

	"github.com/nezhahq/nezha/model"
	"github.com/nezhahq/nezha/pkg/idcodec"
	"github.com/nezhahq/nezha/service/singleton"
)

const mockBackupLoginPassword = "login password for tests"

type backupTestEnv struct {
	router *gin.Engine
	admin  *http.Cookie
	member *http.Cookie
	csrf   string
	pat    string
	dir    string
}

func newBackupTestEnv(t *testing.T) *backupTestEnv {
	t.Helper()
	dir := t.TempDir()
	cleanup, memberID := setupMCPTestWithDatabase(t, filepath.Join(dir, "sqlite.db"))
	t.Cleanup(cleanup)
	singleton.Conf.JWTSecretKey = strings.Repeat("backup-route-test-signing-key-", 3)
	require.NoError(t, idcodec.Init([]byte(singleton.Conf.JWTSecretKey)))
	require.NoError(t, singleton.DB.AutoMigrate(&model.JWTSession{}, &model.PasskeyCredential{}, &model.TrustedDevice{}))
	hash, err := bcrypt.GenerateFromPassword([]byte(mockBackupLoginPassword), bcrypt.MinCost)
	require.NoError(t, err)
	adminUser := model.User{Common: model.Common{ID: 1}, Username: "root", Password: string(hash), Role: model.RoleAdmin}
	require.NoError(t, singleton.DB.Create(&adminUser).Error)

	env := &backupTestEnv{dir: dir}
	oldRestart := singleton.RequestRestart
	t.Cleanup(func() { singleton.RequestRestart = oldRestart })

	gin.SetMode(gin.TestMode)
	env.router = gin.New()
	oldParser := dashboardCredentialJWTParser
	t.Cleanup(func() { dashboardCredentialJWTParser = oldParser })
	routers(env.router, fstest.MapFS{})

	env.admin = env.login(t, &adminUser)
	var member model.User
	require.NoError(t, singleton.DB.First(&member, memberID).Error)
	env.member = env.login(t, &member)
	env.csrf = issueCSRFToken()
	_, env.pat = mkToken(t, adminUser.ID, []string{model.ScopeNezhaAll}, nil)
	return env
}

func (env *backupTestEnv) login(t *testing.T, user *model.User) *http.Cookie {
	t.Helper()
	ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
	ctx.Request = httptest.NewRequest("POST", "https://example.com/api/v1/login", nil)
	claims, err := issueJWTSession(ctx, user, 1)
	require.NoError(t, err)
	mw, err := jwt.New(initParams())
	require.NoError(t, err)
	token, _, err := mw.TokenGenerator(claims)
	require.NoError(t, err)
	return &http.Cookie{Name: "nz-jwt", Value: token}
}

type backupCaller struct {
	cookie *http.Cookie
	csrf   string
	pat    string
}

func (env *backupTestEnv) as(c backupCaller, method, path string, body any) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != nil {
		data, _ := json.Marshal(body)
		reader = bytes.NewReader(data)
	}
	req := httptest.NewRequest(method, "https://example.com"+path, reader)
	req.Header.Set("Content-Type", "application/json")
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	if c.csrf != "" {
		req.AddCookie(&http.Cookie{Name: csrfCookieName, Value: c.csrf})
		req.Header.Set(csrfHeaderName, c.csrf)
	}
	if c.pat != "" {
		req.Header.Set("Authorization", "Bearer "+c.pat)
	}
	rec := httptest.NewRecorder()
	env.router.ServeHTTP(rec, req)
	return rec
}

func (env *backupTestEnv) adminCaller() backupCaller {
	return backupCaller{cookie: env.admin, csrf: env.csrf}
}

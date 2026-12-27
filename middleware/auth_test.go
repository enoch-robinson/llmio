package middleware

import (
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func openAuthDB(t *testing.T, dsn string, options ...gorm.Option) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dsn), options...)
	if err != nil {
		t.Fatalf("open auth database: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	previous := models.DB
	t.Cleanup(func() {
		models.DB = previous
		service.InvalidateAuthKeyCache()
		sqlDB.Close()
	})
	if err := db.AutoMigrate(&models.AuthKey{}); err != nil {
		t.Fatalf("migrate auth_keys: %v", err)
	}
	models.DB = db
	service.InvalidateAuthKeyCache()
	return db
}

func insertAuthKey(t *testing.T, db *gorm.DB, key *models.AuthKey) {
	t.Helper()
	if err := db.Create(key).Error; err != nil {
		t.Fatalf("create auth key: %v", err)
	}
}

func setupTestDB(t *testing.T, keys ...*models.AuthKey) *gorm.DB {
	t.Helper()
	db := openAuthDB(t, ":memory:")
	for _, key := range keys {
		insertAuthKey(t, db, key)
	}
	return db
}

func lockAuthDB(t *testing.T, timeoutMS int, key string) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth.db")
	db := openAuthDB(t, fmt.Sprintf("%s?_pragma=busy_timeout(%d)", path, timeoutMS))
	if key != "" {
		insertAuthKey(t, db, &models.AuthKey{
			Name:     "Test Project",
			Key:      key,
			Status:   new(true),
			AllowAll: new(true),
		})
	}
	locker, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { locker.Close() })
	if _, err := locker.Exec("BEGIN EXCLUSIVE"); err != nil {
		t.Fatalf("lock auth database: %v", err)
	}
	return locker
}

func dropAuthTable(t *testing.T) {
	t.Helper()
	db := openAuthDB(t, filepath.Join(t.TempDir(), "auth.db"))
	if err := db.Migrator().DropTable(&models.AuthKey{}); err != nil {
		t.Fatalf("drop auth_keys: %v", err)
	}
}

func allowInference(adminToken string) AuthConfig {
	return AuthConfig{AdminToken: adminToken, AllowAdminTokenInference: true}
}

func disallowInference(adminToken string) AuthConfig {
	return AuthConfig{AdminToken: adminToken, AllowAdminTokenInference: false}
}

func authTestContext(path string, headers map[string]string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, path, nil)
	for k, v := range headers {
		c.Request.Header.Set(k, v)
	}
	return c, rec
}

func assertAuthStatus(t *testing.T, c *gin.Context, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if c.IsAborted() != (want != http.StatusOK) || c.Writer.Status() != want || rec.Code != want {
		t.Fatalf("aborted=%v writer=%d response=%d, want status %d (body=%s)",
			c.IsAborted(), c.Writer.Status(), rec.Code, want, rec.Body)
	}
}

func assertModelAccess(t *testing.T, c *gin.Context, allowAll bool) {
	t.Helper()
	if got := c.Request.Context().Value(consts.ContextKeyAllowAllModel); got != allowAll {
		t.Errorf("AllowAllModel = %v, want %v", got, allowAll)
	}
}

func assertKeyContext(t *testing.T, c *gin.Context, id uint, ioLog bool, allowed []string) {
	t.Helper()
	ctx := c.Request.Context()
	if got := ctx.Value(consts.ContextKeyAuthKeyID); got != id {
		t.Errorf("AuthKeyID = %v, want %d", got, id)
	}
	if got := ctx.Value(consts.ContextKeyAuthKeyIOLog); got != ioLog {
		t.Errorf("AuthKeyIOLog = %v, want %v", got, ioLog)
	}
	assertModelAccess(t, c, allowed == nil)
	got := ctx.Value(consts.ContextKeyAllowModels)
	if allowed == nil {
		if got != nil {
			t.Errorf("AllowModels = %v, want nil", got)
		}
	} else if !reflect.DeepEqual(got, allowed) {
		t.Errorf("AllowModels = %#v, want %#v", got, allowed)
	}
}

func TestCheckAuthKey(t *testing.T) {
	admin := allowInference("secret-admin-token")
	config := allowInference("admin-token")
	now := time.Now()
	active := func(key string, expiry *time.Time) *models.AuthKey {
		return &models.AuthKey{
			Name:      "Test Project",
			Key:       key,
			Status:    new(true),
			AllowAll:  new(true),
			ExpiresAt: expiry,
		}
	}
	disabled := &models.AuthKey{Name: "Disabled Project", Key: "disabled-key", Status: new(false)}
	expired := active("expired-key", new(now.Add(-24*time.Hour)))
	valid := active("valid-key", new(now.Add(24*time.Hour)))
	permanent := active("never-expire-key", nil)

	for _, tc := range []struct {
		name   string
		config AuthConfig
		key    string
		stored *models.AuthKey
		want   int
	}{
		{"EmptyAdminToken", AuthConfig{}, "", nil, http.StatusOK},
		{"AdminTokenMatch", admin, admin.AdminToken, nil, http.StatusOK},
		{"EmptyKey", config, "", nil, http.StatusUnauthorized},
		{"InvalidKey", config, "invalid-key", active("valid-key", nil), http.StatusUnauthorized},
		{"DisabledKey", config, disabled.Key, disabled, http.StatusUnauthorized},
		{"ExpiredKey", config, expired.Key, expired, http.StatusUnauthorized},
		{"NotExpiredKey", config, valid.Key, valid, http.StatusOK},
		{"NilExpiry", config, permanent.Key, permanent, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := setupTestDB(t)
			if tc.stored != nil {
				insertAuthKey(t, db, tc.stored)
			}
			c, rec := authTestContext("/", nil)
			checkAuthKey(c, tc.key, tc.config)
			assertAuthStatus(t, c, rec, tc.want)
			if tc.want == http.StatusOK {
				assertModelAccess(t, c, true)
			}
		})
	}
}

func TestCheckAuthKey_ValidAuthKey(t *testing.T) {
	for _, tc := range []struct {
		name     string
		key      string
		allowAll bool
		ioLog    bool
		models   []string
	}{
		{"AllowAll", "test-key-456", true, true, nil},
		{"RequireModel", "test-key-789", false, false, []string{"gpt-3.5-turbo", "gpt-4"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			key := models.AuthKey{
				Name:     "Test Project",
				Key:      tc.key,
				Status:   new(true),
				AllowAll: new(tc.allowAll),
				IOLog:    new(tc.ioLog),
				Models:   tc.models,
			}
			setupTestDB(t, &key)
			c, rec := authTestContext("/", nil)
			checkAuthKey(c, tc.key, allowInference("admin-token"))
			assertAuthStatus(t, c, rec, http.StatusOK)
			assertKeyContext(t, c, key.ID, tc.ioLog, tc.models)
		})
	}
}

// issue #38：Anthropic 侧要能收 Authorization: Bearer。
func TestAuthAnthropic_HeaderForms(t *testing.T) {
	const admin = "admin-token"
	for _, tc := range []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"x-api-key 单独给", map[string]string{"x-api-key": admin}, http.StatusOK},
		{"Authorization: Bearer 单独给", map[string]string{"Authorization": "Bearer " + admin}, http.StatusOK},
		{"两个都给且一致", map[string]string{"x-api-key": admin, "Authorization": "Bearer " + admin}, http.StatusOK},
		{"两个都给但 x-api-key 是错的", map[string]string{"x-api-key": "wrong", "Authorization": "Bearer " + admin}, http.StatusUnauthorized},
		{"非 Bearer 方案不认", map[string]string{"Authorization": "Basic " + admin}, http.StatusUnauthorized},
		{"两个都没给", nil, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupTestDB(t)
			c, rec := authTestContext("/anthropic/v1/messages", tc.headers)
			AuthAnthropic(allowInference(admin))(c)
			assertAuthStatus(t, c, rec, tc.want)
			if tc.want == http.StatusOK {
				assertModelAccess(t, c, true)
			}
		})
	}
}

func TestAuthAnthropic_BearerAuthKey(t *testing.T) {
	key := models.AuthKey{
		Name:     "Claude Code（ANTHROPIC_AUTH_TOKEN）",
		Key:      "sk-llmio-claude-code",
		Status:   new(true),
		IOLog:    new(true),
		AllowAll: new(true),
	}
	setupTestDB(t, &key)
	c, rec := authTestContext("/anthropic/v1/messages", map[string]string{"Authorization": "Bearer " + key.Key})
	AuthAnthropic(allowInference("admin-token"))(c)
	assertAuthStatus(t, c, rec, http.StatusOK)
	assertKeyContext(t, c, key.ID, true, nil)
}

func TestAuthOpenAI_BearerUnchanged(t *testing.T) {
	setupTestDB(t)
	c, rec := authTestContext("/v1/chat/completions", map[string]string{"Authorization": "Bearer admin-token"})
	AuthOpenAI(allowInference("admin-token"))(c)
	assertAuthStatus(t, c, rec, http.StatusOK)
	assertModelAccess(t, c, true)
}

// TestCheckAuthKey_BusyDBIsNotUnauthorized 回归 2026-11-25 事故：
// 库被读事务占住时 SELECT auth_keys 撞 SQLITE_BUSY，中间件却回 401，
// 客户端据此丢掉可用的键、每隔一次请求就断线。撞锁不是键的错：应回 503。
func TestCheckAuthKey_BusyDBIsNotUnauthorized(t *testing.T) {
	locker := lockAuthDB(t, 50, "busy-test-key")
	defer locker.Exec("ROLLBACK")
	c, rec := authTestContext("/", nil)
	checkAuthKey(c, "busy-test-key", allowInference("admin-token"))
	assertAuthStatus(t, c, rec, http.StatusServiceUnavailable)
	assertHeader(t, rec, "Retry-After", "1")
}

func TestCheckAuthKey_RetriesInstantBusy(t *testing.T) {
	locker := lockAuthDB(t, 50, "retry-test-key")
	// 退避（150ms）期间释放锁：第一次撞锁、第二次成功。
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(100 * time.Millisecond)
		if _, err := locker.Exec("ROLLBACK"); err != nil {
			t.Errorf("failed to release lock: %v", err)
		}
	}()

	c, rec := authTestContext("/", nil)
	checkAuthKey(c, "retry-test-key", allowInference("admin-token"))
	<-released
	assertAuthStatus(t, c, rec, http.StatusOK)
	if got := c.Request.Context().Value(consts.ContextKeyAuthKeyID); got == nil {
		t.Error("expected auth key id in context")
	}
}

func TestCheckAuthKey_OtherDBErrorIsInternalServerError(t *testing.T) {
	dropAuthTable(t)
	c, rec := authTestContext("/", nil)
	checkAuthKey(c, "any-key", allowInference("admin-token"))
	assertAuthStatus(t, c, rec, http.StatusInternalServerError)
}

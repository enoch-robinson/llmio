package middleware

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"

	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) common.Response {
	t.Helper()
	var body common.Response
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("failed to decode response %q: %v", rec.Body.String(), err)
	}
	return body
}

func assertSameResponse(t *testing.T, a, b *httptest.ResponseRecorder) {
	t.Helper()
	if a.Code != b.Code {
		t.Fatalf("status differs: %d vs %d", a.Code, b.Code)
	}
	if a.Body.String() != b.Body.String() {
		t.Fatalf("body differs: %q vs %q", a.Body.String(), b.Body.String())
	}
	if !reflect.DeepEqual(a.Header(), b.Header()) {
		t.Fatalf("headers differ: %v vs %v", a.Header(), b.Header())
	}
}

func TestCheckAuthKey_DisabledUnifiedRejection(t *testing.T) {

	expired := time.Now().Add(-time.Hour)
	setupTestDB(t,
		&models.AuthKey{Name: "valid", Key: "valid-auth-key", Status: new(true), AllowAll: new(true)},
		&models.AuthKey{Name: "disabled", Key: "disabled-auth-key", Status: new(false), AllowAll: new(true)},
		&models.AuthKey{Name: "expired", Key: "expired-auth-key", Status: new(true), AllowAll: new(true), ExpiresAt: &expired},
	)
	admin := "console-admin-token"
	config := disallowInference(admin)
	var reference *httptest.ResponseRecorder
	for _, key := range []string{admin, "random-invalid-key", "disabled-auth-key"} {
		c, rec := authTestContext("/", nil)
		checkAuthKey(c, key, config)
		assertAuthStatus(t, c, rec, http.StatusUnauthorized)
		assertErrorResponse(t, rec, http.StatusUnauthorized, inferenceAdminTokenRejectedMessage)
		if reference == nil {
			reference = rec
		} else {
			assertSameResponse(t, reference, rec)
		}
	}

	c, rec := authTestContext("/", nil)
	checkAuthKey(c, "expired-auth-key", config)
	assertAuthStatus(t, c, rec, http.StatusUnauthorized)
	assertErrorResponse(t, rec, http.StatusUnauthorized, "Token has expired")

	c, rec = authTestContext("/", nil)
	checkAuthKey(c, "valid-auth-key", config)
	assertAuthStatus(t, c, rec, http.StatusOK)
	assertModelAccess(t, c, true)
}

func TestCheckAuthKey_SameValueAuthKeyIsTreatedAsAdminToken(t *testing.T) {
	admin := "shared-admin-token"
	cases := []struct {
		name       string
		allow      bool
		expired    bool
		wantStatus int
		wantAllow  bool
	}{
		{name: "关闭时按管理令牌拒绝", allow: false, wantStatus: http.StatusUnauthorized},
		{name: "开启时按管理令牌放行", allow: true, wantStatus: http.StatusOK, wantAllow: true},
		{name: "关闭时即使 AuthKey 已过期也按管理令牌拒绝", allow: false, expired: true, wantStatus: http.StatusUnauthorized},
		{name: "开启时即使 AuthKey 已过期也按管理令牌放行", allow: true, expired: true, wantStatus: http.StatusOK, wantAllow: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			authKey := models.AuthKey{
				Name:     "same-value",
				Key:      admin,
				Status:   new(true),
				AllowAll: new(false),
				Models:   []string{"only-this-model"},
			}
			if tc.expired {
				expired := time.Now().Add(-time.Hour)
				authKey.ExpiresAt = &expired
			}
			setupTestDB(t, &authKey)
			config := AuthConfig{AdminToken: admin, AllowAdminTokenInference: tc.allow}
			c, rec := authTestContext("/", nil)
			checkAuthKey(c, admin, config)
			assertAuthStatus(t, c, rec, tc.wantStatus)
			if tc.wantStatus == http.StatusUnauthorized {
				assertErrorResponse(t, rec, tc.wantStatus, inferenceAdminTokenRejectedMessage)
				return
			}
			assertModelAccess(t, c, tc.wantAllow)
			if c.Request.Context().Value(consts.ContextKeyAuthKeyID) != nil {
				t.Fatal("admin token must not be recorded as an AuthKey")
			}
		})
	}
}

func TestCheckAuthKey_AuthKeyQueryCount(t *testing.T) {
	db := setupTestDB(t)

	var queries atomic.Int64
	if err := db.Callback().Query().After("gorm:query").Register("test:count_auth_key_queries", func(*gorm.DB) {
		queries.Add(1)
	}); err != nil {
		t.Fatalf("register query callback: %v", err)
	}

	admin := "admin-token-query-count"
	cases := []struct {
		name     string
		config   AuthConfig
		key      string
		wantRows int64
	}{
		{"关闭时管理令牌查询一次", disallowInference(admin), admin, 1},
		{"关闭时随机无效键查询一次", disallowInference(admin), "random-invalid-key", 1},
		{"开启时管理令牌不查询", allowInference(admin), admin, 0},
		{"开启时随机无效键查询一次", allowInference(admin), "another-random-key", 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			queries.Store(0)
			c, _ := authTestContext("/", nil)
			checkAuthKey(c, tc.key, tc.config)
			if got := queries.Load(); got != tc.wantRows {
				t.Fatalf("AuthKey queries = %d, want %d", got, tc.wantRows)
			}
		})
	}
}

func TestCheckAuthKey_EmptyAdminTokenAllowsWhenInferenceDisabled(t *testing.T) {
	setupTestDB(t)

	for _, key := range []string{"", "any-key"} {
		c, rec := authTestContext("/", nil)
		checkAuthKey(c, key, disallowInference(""))
		assertAuthStatus(t, c, rec, http.StatusOK)
		assertModelAccess(t, c, true)
	}
}

func TestCheckAuthKey_DisabledDatabaseErrorsConsistent(t *testing.T) {
	admin := "admin-token-db-error"
	secret := "random-key-db-error"
	config := disallowInference(admin)

	for _, tc := range []struct {
		name     string
		canceled bool
		want     int
	}{
		{"busy", false, http.StatusServiceUnavailable},
		{"canceled", true, http.StatusServiceUnavailable},
		{"missing table", false, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs *bytes.Buffer
			if tc.want == http.StatusInternalServerError {
				dropAuthTable(t)
				logs = captureSlog(t)
			} else {
				locker := lockAuthDB(t, 1, "")
				defer locker.Exec("ROLLBACK")
				if tc.canceled {
					// singleflight 内的查询不跟随请求 ctx，等后台查询自然结束后再清理全局 DB。
					defer time.Sleep(700 * time.Millisecond)
				}
			}
			run := func(key string) *httptest.ResponseRecorder {
				c, rec := authTestContext("/", nil)
				if tc.canceled {
					ctx, cancel := context.WithCancel(context.Background())
					cancel()
					c.Request = c.Request.WithContext(ctx)
				}
				checkAuthKey(c, key, config)
				assertAuthStatus(t, c, rec, tc.want)
				if tc.want == http.StatusServiceUnavailable {
					assertHeader(t, rec, "Retry-After", "1")
				}
				return rec
			}
			assertSameResponse(t, run(admin), run(secret))
			if logs != nil {
				if output := logs.String(); strings.Contains(output, admin) || strings.Contains(output, secret) {
					t.Fatalf("logs contain submitted tokens: %q", output)
				}
			}
		})
	}
}

func TestCheckAuthKey_RejectionLogsNeverContainSubmittedTokens(t *testing.T) {
	var gormLogs bytes.Buffer
	openAuthDB(t, ":memory:", &gorm.Config{
		Logger: gormlogger.New(log.New(&gormLogs, "", 0), gormlogger.Config{
			SlowThreshold:             time.Second,
			LogLevel:                  gormlogger.Info,
			IgnoreRecordNotFoundError: false,
		}),
	})
	gormLogs.Reset()

	slogLogs := captureSlog(t)
	admin := "secret-admin-token-value"
	invalid := "secret-invalid-token-value"
	config := disallowInference(admin)

	for _, key := range []string{admin, invalid} {
		c, _ := authTestContext("/", nil)
		checkAuthKey(c, key, config)
	}

	if output := slogLogs.String(); strings.Contains(output, admin) || strings.Contains(output, invalid) {
		t.Fatalf("slog contains submitted tokens: %q", output)
	}
	if gormLogs.Len() != 0 {
		t.Fatalf("auth key lookup wrote GORM logs: %q", gormLogs.String())
	}
}

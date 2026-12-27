package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/atopos31/llmio/common"
	"github.com/gin-gonic/gin"
)

func authGET(path string, headers http.Header) *http.Request {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for name, values := range headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	return req
}

func serveAuthRequest(t *testing.T, router http.Handler, req *http.Request, want int) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s: status = %d, want %d (body=%s)", req.Method, req.URL.Path, rec.Code, want, rec.Body)
	}
	return rec
}

func assertHeader(t *testing.T, rec *httptest.ResponseRecorder, name, want string) {
	t.Helper()
	if got := rec.Header().Get(name); got != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

func assertErrorResponse(t *testing.T, rec *httptest.ResponseRecorder, code int, message string) {
	t.Helper()
	body := decodeResponse(t, rec)
	if body.Code != code || body.Message != message {
		t.Fatalf("response = %+v, want code %d and message %q", body, code, message)
	}
}

func authOK(c *gin.Context) {
	common.Success(c, "ok")
}

func TestAPIAdminTokenHeader(t *testing.T) {
	const token = "console-admin-token"
	const bearer = "Bearer " + token
	const challenge = `Bearer realm="llmio"`
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.GET("/api/ok", Auth(token), authOK)
	router.GET("/inference", AuthOpenAI(allowInference(token)), authOK)

	for _, tc := range []struct {
		name    string
		headers http.Header
		wantMsg string
	}{
		{"专用头正确", http.Header{AdminTokenHeader: {token}}, ""},
		{"专用头正确且 Bearer 错误时只认专用头", http.Header{AdminTokenHeader: {token}, "Authorization": {"Bearer wrong"}}, ""},
		{"专用头错误且 Bearer 正确时不回落 Bearer", http.Header{AdminTokenHeader: {"wrong"}, "Authorization": {bearer}}, "Invalid token"},
		{"专用头为空且 Bearer 正确时不回落 Bearer", http.Header{AdminTokenHeader: {""}, "Authorization": {bearer}}, "Invalid token"},
		{"专用头带 Bearer 前缀视为原始值比较失败", http.Header{AdminTokenHeader: {bearer}, "Authorization": {bearer}}, "Invalid token"},
		{"无专用头时 Bearer 兼容", http.Header{"Authorization": {bearer}}, ""},
		{"无专用头时 Bearer 错误", http.Header{"Authorization": {"Bearer wrong"}}, "Invalid token"},
		{"缺少 Authorization", nil, "Authorization header is missing"},
		{"非 Bearer 方案", http.Header{"Authorization": {"Basic YWRtaW4="}}, "Invalid authorization header"},
		{"空 Bearer 凭据", http.Header{"Authorization": {"Bearer "}}, "Invalid token"},
		{"多个专用头/合法在前非法在后", http.Header{AdminTokenHeader: {token, "wrong"}}, "Invalid token"},
		{"多个专用头/空值在前非法在后", http.Header{AdminTokenHeader: {"", "wrong"}}, "Invalid token"},
		{"多个专用头/两个相同合法值", http.Header{AdminTokenHeader: {token, token}}, "Invalid token"},
		{"多个专用头/两个空值", http.Header{AdminTokenHeader: {"", ""}}, "Invalid token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := authGET("/api/ok", tc.headers)
			if tc.wantMsg == "" {
				rec := serveAuthRequest(t, router, req, http.StatusOK)
				assertHeader(t, rec, "WWW-Authenticate", "")
				return
			}
			rec := serveAuthRequest(t, router, req, http.StatusUnauthorized)
			assertHeader(t, rec, "WWW-Authenticate", challenge)
			assertErrorResponse(t, rec, http.StatusUnauthorized, tc.wantMsg)
		})
	}

	t.Run("推理入口指纹头被忽略且 401 不带 WWW-Authenticate", func(t *testing.T) {
		req := authGET("/inference", http.Header{AdminTokenHeader: {token}})
		rec := serveAuthRequest(t, router, req, http.StatusUnauthorized)
		assertHeader(t, rec, "WWW-Authenticate", "")
		assertErrorResponse(t, rec, http.StatusUnauthorized, "Authorization key is missing")
	})

	t.Run("未配置 TOKEN 时不校验", func(t *testing.T) {
		noAuthRouter := gin.New()
		noAuthRouter.Use(Cors())
		noAuthRouter.GET("/api/ok", Auth(""), authOK)
		req := authGET("/api/ok", http.Header{AdminTokenHeader: {"anything"}})
		serveAuthRequest(t, noAuthRouter, req, http.StatusOK)
	})
}

func TestCorsAllowsAdminTokenHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(Cors())
	router.GET("/api/version", Auth("token"), func(c *gin.Context) {
		common.Success(c, "v1")
	})

	checkCORS := func(t *testing.T, rec *httptest.ResponseRecorder, header string, names ...string) {
		t.Helper()
		assertHeader(t, rec, "Access-Control-Allow-Origin", "*")
		assertHeader(t, rec, "Access-Control-Allow-Credentials", "")
		values := strings.ToLower(rec.Header().Get(header))
		for _, name := range names {
			if !strings.Contains(values, name) {
				t.Errorf("%s = %q, missing %s", header, values, name)
			}
		}
	}
	t.Run("预检允许专用头且不携带凭据", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodOptions, "/api/version", nil)
		req.Header.Set("Origin", "https://console.example.com")
		req.Header.Set("Access-Control-Request-Method", "GET")
		req.Header.Set("Access-Control-Request-Headers", "X-LLMIO-Admin-Token, Authorization")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusNoContent && rec.Code != http.StatusOK {
			t.Fatalf("preflight status = %d", rec.Code)
		}
		checkCORS(t, rec, "Access-Control-Allow-Headers", "if-match", "x-llmio-admin-token", "authorization")
	})

	t.Run("实际请求带专用头时返回 CORS 头", func(t *testing.T) {
		req := authGET("/api/version", http.Header{
			"Origin":         {"https://console.example.com"},
			AdminTokenHeader: {"token"},
		})
		rec := serveAuthRequest(t, router, req, http.StatusOK)
		checkCORS(t, rec, "Access-Control-Expose-Headers", "retry-after")
	})
}

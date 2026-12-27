package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/gin-gonic/gin"
)

type fakeLimiterClock struct {
	mu      sync.Mutex
	current time.Time
}

func testLimiter(limit int) (*authFailureLimiter, *fakeLimiterClock) {
	clock := &fakeLimiterClock{current: time.Unix(1_700_000_000, 0)}
	return newAuthFailureLimiter(limit, time.Minute, clock.Now), clock
}

func (f *fakeLimiterClock) Now() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.current
}

func (f *fakeLimiterClock) Advance(d time.Duration) {
	f.mu.Lock()
	f.current = f.current.Add(d)
	f.mu.Unlock()
}

func TestLoadAuthRateLimitConfig_Limit(t *testing.T) {
	cases := []struct {
		name        string
		value       *string
		want        int
		wantInvalid bool
	}{
		{"未设置默认 10", nil, 10, false},
		{"0 关闭", new("0"), 0, false},
		{"1 合法", new("1"), 1, false},
		{"1000 合法", new("1000"), 1000, false},
		{"负数回退", new("-1"), 10, true},
		{"超过上限回退", new("1001"), 10, true},
		{"非数字回退", new("abc"), 10, true},
		{"空值回退", new(""), 10, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withEnv(t, EnvAdminAuthFailLimit, tc.value)
			withEnv(t, EnvAdminAuthFailWindow, nil)
			logs := captureSlog(t)

			got := LoadAuthRateLimitConfig().Limit
			if got != tc.want {
				t.Fatalf("Limit = %d, want %d", got, tc.want)
			}
			assertConfigLog(t, logs.String(), EnvAdminAuthFailLimit, "10", tc.wantInvalid)
		})
	}
}

func TestLoadAuthRateLimitConfig_Window(t *testing.T) {
	cases := []struct {
		name        string
		value       *string
		want        time.Duration
		wantInvalid bool
	}{
		{"未设置默认 1m", nil, time.Minute, false},
		{"1s 合法", new("1s"), time.Second, false},
		{"90s 合法", new("90s"), 90 * time.Second, false},
		{"24h 合法", new("24h"), 24 * time.Hour, false},
		{"0s 回退", new("0s"), time.Minute, true},
		{"小于 1s 回退", new("500ms"), time.Minute, true},
		{"超过 24h 回退", new("24h1s"), time.Minute, true},
		{"非法格式回退", new("abc"), time.Minute, true},
		{"空值回退", new(""), time.Minute, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withEnv(t, EnvAdminAuthFailLimit, nil)
			withEnv(t, EnvAdminAuthFailWindow, tc.value)
			logs := captureSlog(t)

			got := LoadAuthRateLimitConfig().Window
			if got != tc.want {
				t.Fatalf("Window = %v, want %v", got, tc.want)
			}
			assertConfigLog(t, logs.String(), EnvAdminAuthFailWindow, "1m0s", tc.wantInvalid)
		})
	}
}

func TestAuthFailureLimiter_SlidingWindow(t *testing.T) {
	limiter, clock := testLimiter(3)
	const ip = "203.0.113.9"
	for range 2 {
		limiter.recordFailure(ip)
		clock.Advance(10 * time.Second)
	}
	limiter.recordFailure(ip)

	check := func(advance, wantRemaining time.Duration) {
		t.Helper()
		clock.Advance(advance)
		limited, remaining := limiter.tooMany(ip)
		if limited != (wantRemaining > 0) || remaining != wantRemaining {
			t.Fatalf("at %v: tooMany = (%v, %v), want remaining %v", clock.Now(), limited, remaining, wantRemaining)
		}
	}
	check(0, 40*time.Second)
	check(500*time.Millisecond, 39500*time.Millisecond)
	check(39*time.Second, 500*time.Millisecond)
	// 窗口边界：第一次失败恰好满 60 秒后退出窗口，不再超限。
	check(500*time.Millisecond, 0)
	// 任意滚动窗口：剩余两次失败在 10s 与 20s，60s 时再记一次后，
	// 65s 仍超限（最早 10s 的失败在 70s 才退出）。
	limiter.recordFailure(ip)
	check(5*time.Second, 5*time.Second)
	check(5*time.Second, 0)
}

func TestAuthFailureLimiter_LimitOneAndDisabled(t *testing.T) {
	limiter, clock := testLimiter(1)
	limiter.recordFailure("ip")
	if limited, remaining := limiter.tooMany("ip"); !limited || remaining != time.Minute {
		t.Fatalf("tooMany = (%v, %v), want (true, 1m)", limited, remaining)
	}
	clock.Advance(time.Minute)
	if limited, _ := limiter.tooMany("ip"); limited {
		t.Fatal("entry should expire after window")
	}

	disabled := newAuthFailureLimiter(0, time.Minute, clock.Now)
	for range 5 {
		disabled.recordFailure("ip")
	}
	if limited, _ := disabled.tooMany("ip"); limited {
		t.Fatal("limit=0 must not limit")
	}
	if len(disabled.entries) != 0 {
		t.Fatalf("limit=0 should not store entries: %d", len(disabled.entries))
	}
}

func TestAuthFailureLimiter_CapacityAndLRU(t *testing.T) {
	for _, tc := range []struct {
		name     string
		gap      time.Duration
		revisitA bool
		evict    string
		keep     string
	}{
		{"过期清理优先于 LRU 淘汰", 2 * time.Minute, false, "a", "b"},
		{"按最久未见淘汰", time.Second, true, "b", "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limiter, clock := testLimiter(1)
			limiter.maxEntries = 2
			limiter.recordFailure("a")
			clock.Advance(tc.gap)
			limiter.recordFailure("b")
			if tc.revisitA {
				clock.Advance(time.Second)
				limiter.tooMany("a")
				clock.Advance(time.Second)
			}
			limiter.recordFailure("c")
			if _, ok := limiter.entries[tc.evict]; ok {
				t.Errorf("entry %s should be evicted", tc.evict)
			}
			for _, id := range []string{tc.keep, "c"} {
				if _, ok := limiter.entries[id]; !ok {
					t.Errorf("entry %s should be kept", id)
				}
			}
			if len(limiter.entries) != 2 {
				t.Fatalf("entries = %d, want 2", len(limiter.entries))
			}
		})
	}
}

func TestAuthFailureLimiter_Concurrent(t *testing.T) {
	limiter := newAuthFailureLimiter(50, time.Minute, time.Now)
	limiter.maxEntries = 16

	var wg sync.WaitGroup
	for worker := range 16 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := range 100 {
				identity := fmt.Sprintf("id-%d", (worker+i)%64)
				limiter.recordFailure(identity)
				_, _ = limiter.tooMany(identity)
			}
		}(worker)
	}
	wg.Wait()

	limiter.mu.Lock()
	defer limiter.mu.Unlock()
	if len(limiter.entries) > limiter.maxEntries {
		t.Fatalf("entries = %d, want <= %d", len(limiter.entries), limiter.maxEntries)
	}
}

func newRateLimitTestRouter(limitMiddleware gin.HandlerFunc) *gin.Engine {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(Cors())
	api := router.Group("/api", limitMiddleware, Auth("admin-token"))
	api.GET("/ok", authOK)
	api.GET("/handler401", func(c *gin.Context) {
		common.ErrorWithHttpStatus(c, http.StatusUnauthorized, http.StatusUnauthorized, "handler denied")
		c.Abort()
	})
	api.GET("/boom", func(c *gin.Context) {
		common.ErrorWithHttpStatus(c, http.StatusInternalServerError, http.StatusInternalServerError, "boom")
		c.Abort()
	})
	return router
}

func rateLimitRouter(limit int) (*gin.Engine, *fakeLimiterClock) {
	limiter, clock := testLimiter(limit)
	return newRateLimitTestRouter(adminAuthRateLimitMiddleware(limiter)), clock
}

func rateRequest(t *testing.T, router *gin.Engine, headers http.Header, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := authGET("/api/ok", headers)
	rec := serveAuthRequest(t, router, req, want)
	if want == http.StatusTooManyRequests {
		if body := decodeResponse(t, rec); body.Code != want {
			t.Fatalf("body code = %d, want %d", body.Code, want)
		}
	}
	return rec
}

func wrongBearerAttempts(t *testing.T, router *gin.Engine, count int) {
	t.Helper()
	wrong := http.Header{"Authorization": {"Bearer wrong-token"}}
	for i := range count {
		t.Logf("attempt %d", i+1)
		rateRequest(t, router, wrong, http.StatusUnauthorized)
	}
}

func TestAdminAuthRateLimit_ThresholdAndRecovery(t *testing.T) {
	router, clock := rateLimitRouter(10)
	wrongBearerAttempts(t, router, 10)
	rec := rateRequest(t, router, http.Header{"Authorization": {"Bearer wrong-token"}}, http.StatusTooManyRequests)
	assertHeader(t, rec, "Retry-After", "60")

	// 超限后缺少凭据的请求仍进入 Auth，不被预检查拦截。
	rec = rateRequest(t, router, nil, http.StatusUnauthorized)
	assertErrorResponse(t, rec, http.StatusUnauthorized, "Authorization header is missing")
	clock.Advance(time.Minute)
	rateRequest(t, router, http.Header{"Authorization": {"Bearer admin-token"}}, http.StatusOK)
}

func TestAdminAuthRateLimit_ExportedDefaultIntegration(t *testing.T) {
	router := newRateLimitTestRouter(AdminAuthRateLimit(10, time.Minute))
	wrongBearerAttempts(t, router, 10)
	rateRequest(t, router, http.Header{"Authorization": {"Bearer wrong-token"}}, http.StatusTooManyRequests)
}

func TestAdminAuthRateLimit_Disabled(t *testing.T) {
	router := newRateLimitTestRouter(AdminAuthRateLimit(0, time.Minute))
	wrongBearerAttempts(t, router, 25)
	rateRequest(t, router, http.Header{"Authorization": {"Bearer admin-token"}}, http.StatusOK)
}

func TestAdminAuthRateLimit_OnlyCountsFailedNonEmptyCredential(t *testing.T) {
	valid := http.Header{"Authorization": {"Bearer admin-token"}}
	wrong := http.Header{"Authorization": {"Bearer wrong-token"}}
	for _, tc := range []struct {
		name    string
		path    string
		headers http.Header
		want    int
	}{
		{"缺失 Authorization 头", "/api/ok", nil, http.StatusUnauthorized},
		{"非 Bearer 方案", "/api/ok", http.Header{"Authorization": {"Basic YWRtaW4="}}, http.StatusUnauthorized},
		{"空 Bearer 凭据", "/api/ok", http.Header{"Authorization": {"Bearer "}}, http.StatusUnauthorized},
		{"处理器自身 401", "/api/handler401", valid, http.StatusUnauthorized},
		{"处理器 5xx", "/api/boom", valid, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router, _ := rateLimitRouter(1)
			for range 3 {
				serveAuthRequest(t, router, authGET(tc.path, tc.headers), tc.want)
			}
			rateRequest(t, router, wrong, http.StatusUnauthorized)
			rateRequest(t, router, wrong, http.StatusTooManyRequests)
		})
	}
}

func TestAdminAuthRateLimit_SuccessDoesNotReset(t *testing.T) {
	router, _ := rateLimitRouter(2)
	wrong := http.Header{"Authorization": {"Bearer wrong-token"}}
	right := http.Header{"Authorization": {"Bearer admin-token"}}
	rateRequest(t, router, wrong, http.StatusUnauthorized)
	rateRequest(t, router, right, http.StatusOK)
	rateRequest(t, router, wrong, http.StatusUnauthorized)
	// 已达上限：即使携带正确凭据，预检查也直接 429，不进入认证。
	rateRequest(t, router, right, http.StatusTooManyRequests)
}

func TestAdminAuthRateLimit_429HeadersAndCORS(t *testing.T) {
	router, clock := rateLimitRouter(1)
	headers := http.Header{
		"Authorization": {"Bearer wrong-token"},
		"Origin":        {"https://console.example.com"},
	}
	rateRequest(t, router, headers, http.StatusUnauthorized)
	clock.Advance(25 * time.Second)
	rec := rateRequest(t, router, headers, http.StatusTooManyRequests)
	assertHeader(t, rec, "Retry-After", "35")
	assertHeader(t, rec, "Cache-Control", "no-store")
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" && got != "https://console.example.com" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want CORS header on 429", got)
	}
}

func TestAdminAuthRateLimit_RetryAfterMinimumOneSecond(t *testing.T) {
	router, clock := rateLimitRouter(1)
	wrong := http.Header{"Authorization": {"Bearer wrong-token"}}
	rateRequest(t, router, wrong, http.StatusUnauthorized)
	clock.Advance(59*time.Second + 900*time.Millisecond)
	rec := rateRequest(t, router, wrong, http.StatusTooManyRequests)
	assertHeader(t, rec, "Retry-After", "1")
}

func TestAdminAuthRateLimit_UsesNormalizedClientIP(t *testing.T) {
	gin.SetMode(gin.TestMode)
	router := gin.New()
	if err := router.SetTrustedProxies(DefaultTrustedProxies()); err != nil {
		t.Fatalf("SetTrustedProxies: %v", err)
	}
	limiter, _ := testLimiter(1)
	router.GET("/api/fail", adminAuthRateLimitMiddleware(limiter), func(c *gin.Context) {
		markAuthFailure(c)
		common.ErrorWithHttpStatus(c, http.StatusUnauthorized, http.StatusUnauthorized, "bad")
	})

	for _, tc := range []struct {
		xff  string
		want int
	}{
		{"2001:db8:1:2::1", http.StatusUnauthorized},
		{"2001:db8:1:2::ffff", http.StatusTooManyRequests},
		{"198.51.100.1", http.StatusUnauthorized},
		{"::ffff:198.51.100.1", http.StatusTooManyRequests},
	} {
		t.Logf("X-Forwarded-For = %s", tc.xff)
		req := authGET("/api/fail", http.Header{
			"Authorization":   {"Bearer wrong-token"},
			"X-Forwarded-For": {tc.xff},
		})
		req.RemoteAddr = "127.0.0.1:1234"
		serveAuthRequest(t, router, req, tc.want)
	}
}

func TestAdminAuthRateLimit_DedicatedHeaderCounting(t *testing.T) {
	wrong := http.Header{AdminTokenHeader: {"wrong"}}
	withBearer := http.Header{AdminTokenHeader: {"wrong"}, "Authorization": {"Bearer admin-token"}}
	for _, tc := range []struct {
		name    string
		headers http.Header
	}{
		{"错误的非空专用头计数", wrong},
		{"错误专用头即使 Bearer 正确也计数", withBearer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			router, _ := rateLimitRouter(1)
			rateRequest(t, router, tc.headers, http.StatusUnauthorized)
			rec := rateRequest(t, router, tc.headers, http.StatusTooManyRequests)
			assertHeader(t, rec, "Retry-After", "60")
		})
	}

	t.Run("多个同名专用头含非空值时计入限流且超限返回 429", func(t *testing.T) {
		router, _ := rateLimitRouter(1)
		for _, step := range []struct {
			first string
			want  int
		}{
			{"", http.StatusUnauthorized},
			{"", http.StatusTooManyRequests},
			{"admin-token", http.StatusTooManyRequests},
		} {
			req := authGET("/api/ok", http.Header{AdminTokenHeader: {step.first, "wrong"}})
			req.RemoteAddr = "198.51.100.77:12345"
			serveAuthRequest(t, router, req, step.want)
		}
	})

	t.Run("空专用头不计数", func(t *testing.T) {
		router, _ := rateLimitRouter(1)
		empty := http.Header{AdminTokenHeader: {""}, "Authorization": {"Bearer admin-token"}}
		for range 3 {
			rateRequest(t, router, empty, http.StatusUnauthorized)
		}
		rateRequest(t, router, wrong, http.StatusUnauthorized)
		rateRequest(t, router, wrong, http.StatusTooManyRequests)
	})

	t.Run("超限后非空专用头预检查直接 429 空专用头仍进入认证", func(t *testing.T) {
		router, _ := rateLimitRouter(1)
		rateRequest(t, router, wrong, http.StatusUnauthorized)
		rateRequest(t, router, http.Header{AdminTokenHeader: {"admin-token"}}, http.StatusTooManyRequests)
		rec := rateRequest(t, router, http.Header{AdminTokenHeader: {""}}, http.StatusUnauthorized)
		assertErrorResponse(t, rec, http.StatusUnauthorized, "Invalid token")
	})
}

func TestAuthFailureLimiter_CapsFailuresAtLimit(t *testing.T) {
	limiter, _ := testLimiter(3)

	for range 20 {
		limiter.recordFailure("198.51.100.99")
	}
	limiter.mu.Lock()
	gotLen := len(limiter.entries["198.51.100.99"].failures)
	limiter.mu.Unlock()
	if gotLen != 3 {
		t.Fatalf("len(failures) = %d, want capped at limit 3", gotLen)
	}
}

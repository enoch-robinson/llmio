package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/providers"
	"gorm.io/gorm"
)

type blockedAdmission struct{}

type canceledAttempt struct {
	status int
	cancel context.CancelFunc
	calls  int
}

func (a *canceledAttempt) RoundTrip(r *http.Request) (*http.Response, error) {
	a.calls++
	r.Body.Close()
	if a.status == 0 {
		a.cancel()
		return nil, r.Context().Err()
	}
	return &http.Response{StatusCode: a.status, Header: make(http.Header), Body: io.NopCloser(a)}, nil
}

func (a *canceledAttempt) Read([]byte) (int, error) {
	a.cancel()
	return 0, context.Canceled
}

func TestBalanceChatMixedClientCancellation(t *testing.T) {
	setupBalanceTestDB(t)
	const proxy = "http://mixed-cancel.test.invalid"
	client := providers.GetClient(proxy)
	old := client.Transport
	defer func() { client.Transport = old }()
	protected := providers.ProtectedClient(proxy)
	oldProtected := protected.Transport
	defer func() { protected.Transport = oldProtected }()
	cfg := privacy.Default()
	cfg.Policies[0].Mode = "enforce"
	e, err := privacy.Compile(cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	oldEngine := engine.Load()
	defer engine.Store(oldEngine)
	cases := []struct {
		status                          int
		stream, bridge, private, revoke bool
	}{
		{}, {status: 503}, {status: 200}, {status: 200, stream: true},
		{status: 200, bridge: true}, {private: true},
		{private: true, revoke: true},
	}
	for _, tc := range cases {
		ctx, cancel := context.WithCancel(t.Context())
		parent := ctx
		var release func()
		attempt := &canceledAttempt{status: tc.status, cancel: cancel}
		client.Transport, protected.Transport = attempt, attempt
		before, meta := newBalanceChatFixture(t, 1, "https://example.invalid")
		before.raw = []byte(balanceTestBody)
		before.Stream = tc.stream
		meta.mixed, meta.generation = true, routeGeneration.Load()
		p := meta.ProviderMap[1]
		p.ID = 1
		p.Proxy, p.ErrorMatcher = proxy, "unavailable"
		if tc.bridge {
			p.Type, p.ErrorMatcher = consts.StyleAnthropic, ""
		}
		if tc.private {
			engine.Store(e)
			if err := before.Protect(ctx, e.Match(42, before.Model)); err != nil {
				cancel()
				t.Fatal(err)
			}
			revokeDispatch()
			ctx, release, err = DispatchContext(parent, before.plan)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			if tc.revoke {
				attempt.cancel = func() {
					revokeDispatch()
					select {
					case <-ctx.Done():
					case <-time.After(2 * time.Second):
						t.Error("policy change did not stop dispatch")
					}
				}
			}
		}
		meta.ProviderMap[1] = p
		res, _, logID, stop, err := BalanceChat(ctx, time.Now(), consts.StyleOpenAI, before, meta, models.ReqMeta{}, NewBridgeNotes())
		if release != nil {
			release()
		}
		parentErr := parent.Err()
		engine.Store(oldEngine)
		if res != nil {
			res.Body.Close()
			stop(nil)
			AbandonLog(logID)
		}
		cancel()
		if tc.revoke {
			if parentErr != nil || !errors.Is(err, privacy.Unavailable) || attempt.calls != 1 || len(meta.WeightItems) != 1 {
				t.Errorf("policy revocation: parent=%v err=%v calls=%d remaining=%d", parentErr, err, attempt.calls, len(meta.WeightItems))
			}
			continue
		}
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), errClientCancelReason) || attempt.calls != 1 || len(meta.WeightItems) != 1 {
			t.Errorf("%+v: err=%v calls=%d remaining=%d", tc, err, attempt.calls, len(meta.WeightItems))
		}
	}
	if err := FlushLogWriter(t.Context()); err != nil {
		t.Fatal(err)
	}
	var logs []models.ChatLog
	if err := models.DB.Find(&logs).Error; err != nil || len(logs) != len(cases) {
		t.Fatalf("cancel logs=%d err=%v", len(logs), err)
	}
	protectedLogs, revokedLogs := 0, 0
	for _, row := range logs {
		if row.Error == privacy.Unavailable.Code {
			revokedLogs++
			continue
		}
		if row.Error == errClientCancelReason {
			protectedLogs++
		}
		if !strings.Contains(row.Error, errClientCancelReason) || strings.Contains(row.Error, "example.invalid") {
			t.Errorf("missing cancellation attribution: %s", row.Error)
		}
	}
	if protectedLogs != 1 || revokedLogs != 1 {
		t.Errorf("redacted cancellations=%d policy revocations=%d, want one each", protectedLogs, revokedLogs)
	}
}

type slowRequestBuilder struct{ providers.OpenAI }

func (p *slowRequestBuilder) BuildReq(ctx context.Context, h http.Header, model string, raw []byte) (*http.Request, error) {
	time.Sleep(1050 * time.Millisecond) // consume the one-second budget before Do
	return p.OpenAI.BuildReq(ctx, h, model, raw)
}

func TestBalanceChatPrivacyDeadlineDuringBuild(t *testing.T) {
	setupBalanceTestDB(t)
	cfg := privacy.Default()
	cfg.Policies[0].Mode = "enforce"
	e, err := privacy.Compile(cfg, 1)
	if err != nil {
		t.Fatal(err)
	}
	old := engine.Swap(e)
	defer engine.Store(old)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("POST sent after the preparation deadline")
	}))
	defer up.Close()
	before, meta := newBalanceChatFixture(t, 1, up.URL)
	p := e.Match(42, before.Model)
	before.raw = []byte(`{"model":"test-model","messages":[{"role":"user","content":"hello"}]}`)
	if err := before.Protect(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	meta.mixed, meta.TimeOut, meta.generation = true, 1, routeGeneration.Load()
	provider := meta.ProviderMap[1]
	provider.ID = 1
	meta.ProviderMap[1] = provider
	meta.ParsedProviders = map[uint]providers.Provider{1: &slowRequestBuilder{providers.OpenAI{BaseURL: up.URL}}}
	_, _, _, _, err = BalanceChat(t.Context(), time.Now(), consts.StyleOpenAI, before, meta, models.ReqMeta{}, NewBridgeNotes())
	if err == nil || !strings.Contains(err.Error(), "retry time out") || p.Attempts != 0 {
		t.Fatalf("preparation timeout: attempts=%d err=%v", p.Attempts, err)
	}
}

func (blockedAdmission) RoundTrip(r *http.Request) (*http.Response, error) {
	<-r.Context().Done()
	return nil, chatgpt.ErrBusy
}

func TestDoWithHeaderTimeoutBeforeDispatch(t *testing.T) {
	client := &http.Client{Transport: blockedAdmission{}}
	req, _ := http.NewRequest(http.MethodPost, "https://example.invalid", nil)
	_, _, err := doWithHeaderTimeout(t.Context(), client, req, time.Millisecond)
	if !errors.Is(err, errResponseHeaderTimeout) || !errors.Is(err, errAdmissionTimeout) || chatgpt.CanFailover(err) {
		t.Fatalf("local admission timed out before POST: %v", err)
	}
}

// TestDoWithHeaderTimeoutFires 验证:响应头超过预算未到达时返回 errResponseHeaderTimeout,
// 而不是与客户端断开难以区分的 context.Canceled。
func TestDoWithHeaderTimeoutFires(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(500 * time.Millisecond) // 迟迟不回响应头,模拟慢首字供应商
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = doWithHeaderTimeout(context.Background(), &http.Client{}, req, 100*time.Millisecond)
	if !errors.Is(err, errResponseHeaderTimeout) {
		t.Fatalf("err = %v, want errResponseHeaderTimeout", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatal("header timeout must not be reported as context.Canceled")
	}
}

// TestDoWithHeaderTimeoutBodyNotCutOff 验证核心正确性:
// 头阶段超时只约束响应头等待,不限制流式 body 的传输时长。
// 服务端先立即返回响应头,随后以慢于头超时的节奏持续输出 SSE,
// 若超时错误地作用于整个响应,body 会被截断。
func TestDoWithHeaderTimeoutBodyNotCutOff(t *testing.T) {
	const chunks = 8
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		for i := 0; i < chunks; i++ {
			time.Sleep(80 * time.Millisecond)
			_, _ = io.WriteString(w, "data: chunk\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, cancel, err := doWithHeaderTimeout(context.Background(), &http.Client{}, req, 150*time.Millisecond)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer cancel(nil)
	defer res.Body.Close()

	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if got := strings.Count(string(body), "data: chunk"); got != chunks {
		t.Fatalf("streamed %d/%d chunks, body was cut off by header timeout", got, chunks)
	}
}

// TestDoWithHeaderTimeoutZeroMeansNoLimit 验证:TimeOut=0 时保持原语义(不限制头等待时间)。
func TestDoWithHeaderTimeoutZeroMeansNoLimit(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(250 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, cancel, err := doWithHeaderTimeout(context.Background(), &http.Client{}, req, 0)
	if err != nil {
		t.Fatalf("do with headerTimeout=0: %v", err)
	}
	defer cancel(nil)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
}

// TestDoWithHeaderTimeoutParentCancelNotMisreported 验证:客户端主动断开
// 不会被误报为 errResponseHeaderTimeout(保证日志与重试策略的准确性)。
func TestDoWithHeaderTimeoutParentCancelNotMisreported(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		<-block // 挂住,永不返回响应头
	}))
	defer srv.Close()
	defer close(block) // 先于 srv.Close 执行,释放 handler

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()

	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 头超时设为 1h,确保触发的一定是父 ctx 取消
	_, _, err = doWithHeaderTimeout(ctx, &http.Client{}, req, time.Hour)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if errors.Is(err, errResponseHeaderTimeout) {
		t.Fatal("parent cancel must not be reported as errResponseHeaderTimeout")
	}
}

// newBalanceChatFixture 构造指向测试服务器的 BalanceChat 入参。
func newBalanceChatFixture(t *testing.T, providerID uint, baseURL string) (Before, ProvidersWithMeta) {
	t.Helper()
	before := Before{
		Model:  "test-model",
		Stream: true,
		raw:    []byte(`{"model":"test-model","messages":[]}`),
	}
	meta := ProvidersWithMeta{
		ModelWithProviderMap: map[uint]models.ModelWithProvider{
			providerID: {Model: gorm.Model{ID: providerID}, ProviderID: providerID, ProviderModel: "provider-model"},
		},
		WeightItems: map[uint]int{providerID: 1},
		ProviderMap: map[uint]models.Provider{
			providerID: {
				Name:   fmt.Sprintf("provider-%d", providerID),
				Type:   string(consts.StyleOpenAI),
				Config: fmt.Sprintf(`{"base_url":%q,"api_key":"test-key"}`, baseURL),
			},
		},
		MaxRetry: 3,
		TimeOut:  5,
	}
	return before, meta
}

// TestBalanceChatStreamEndToEnd 集成验证:BalanceChat -> doWithHeaderTimeout -> SSE
// 全链路可建立流并完整转发慢速 body,且返回的 cancel 在 body 消费后可安全调用。
func TestBalanceChatStreamEndToEnd(t *testing.T) {
	const chunks = 5
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		for i := 0; i < chunks; i++ {
			time.Sleep(40 * time.Millisecond)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"c\"}}]}\n\n")
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	before, meta := newBalanceChatFixture(t, 7, srv.URL+"/v1")

	res, log, _, cancel, err := BalanceChat(context.Background(), time.Now(), string(consts.StyleOpenAI), before, meta, models.ReqMeta{}, NewBridgeNotes())
	if err != nil {
		t.Fatalf("BalanceChat: %v", err)
	}
	defer cancel(nil)
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if got := strings.Count(string(body), "data: {"); got != chunks {
		t.Fatalf("forwarded %d/%d chunks", got, chunks)
	}
	if !strings.Contains(string(body), "data: [DONE]") {
		t.Error("body missing [DONE] terminator")
	}
	if log.ProviderName != "provider-7" || log.Retry != 0 {
		t.Errorf("log = provider:%s retry:%d, want provider-7 retry:0", log.ProviderName, log.Retry)
	}
}

// TestBalanceChatFailoverOnFastFailure 集成验证:供应商快速失败(连接拒绝)时
// 重试机制切换到健康供应商,并写入失败日志。
func TestBalanceChatFailoverOnFastFailure(t *testing.T) {
	models.Init(context.Background(), filepath.Join(t.TempDir(), "llmio-test.db"))
	// 路由解析缓存是包级的，跨测试会命中上个库的候选（指向已关闭的假上游），先清掉
	InvalidateModelRouteCache()
	t.Cleanup(InvalidateModelRouteCache)

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer good.Close()

	// 构造一个已关闭的地址,制造快速失败
	bad := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	badURL := bad.URL
	bad.Close()

	before := Before{Model: "test-model", Stream: true, raw: []byte(`{"model":"test-model"}`)}
	// rotor 策略按权重降序确定性轮转:bad(权重 2)必先被选中,
	// 快速失败后 Delete 移除,第二次 Pop 命中 good。
	meta := ProvidersWithMeta{
		ModelWithProviderMap: map[uint]models.ModelWithProvider{
			11: {Model: gorm.Model{ID: 11}, ProviderID: 11, ProviderModel: "pm-bad"},
			22: {Model: gorm.Model{ID: 22}, ProviderID: 22, ProviderModel: "pm-good"},
		},
		WeightItems: map[uint]int{11: 2, 22: 1},
		Strategy:    consts.BalancerRotor,
		ProviderMap: map[uint]models.Provider{
			11: {Name: "bad-provider", Type: string(consts.StyleOpenAI), Config: fmt.Sprintf(`{"base_url":%q,"api_key":"k"}`, badURL+"/v1")},
			22: {Name: "good-provider", Type: string(consts.StyleOpenAI), Config: fmt.Sprintf(`{"base_url":%q,"api_key":"k"}`, good.URL+"/v1")},
		},
		MaxRetry: 3,
		TimeOut:  5,
	}

	res, log, _, cancel, err := BalanceChat(context.Background(), time.Now(), string(consts.StyleOpenAI), before, meta, models.ReqMeta{}, NewBridgeNotes())
	if err != nil {
		t.Fatalf("BalanceChat: %v", err)
	}
	defer cancel(nil)
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	if log.ProviderName != "good-provider" || log.Retry != 1 {
		t.Errorf("log = provider:%s retry:%d, want good-provider retry:1 (bad provider fails fast first)", log.ProviderName, log.Retry)
	}
	if !strings.Contains(res.Request.URL.String(), good.URL) {
		t.Errorf("final request host = %s, want good provider %s", res.Request.URL, good.URL)
	}

	// 失败日志最终异步落库
	deadline := time.Now().Add(2 * time.Second)
	for {
		var logs []models.ChatLog
		logs, err = gorm.G[models.ChatLog](models.DB).Where("provider_name = ?", "bad-provider").Find(context.Background())
		if err == nil && len(logs) > 0 {
			if !strings.Contains(logs[0].Error, "connection refused") {
				t.Errorf("retry log error = %q, want connection refused", logs[0].Error)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retry log for bad-provider not found: %v", err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

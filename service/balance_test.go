package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

const balanceTestBody = `{"model":"test-model","messages":[{"role":"user","content":"hi"}]}`

// setupBalanceTestDB 起一个临时 SQLite 并写入包级 models.DB。
// BalanceChat 的失败尝试异步落库，关闭临时库前必须等写入器排空。
func setupBalanceTestDB(t *testing.T) {
	t.Helper()
	setupServiceDB(t, &models.Config{}, &models.Model{}, &models.ModelWithProvider{}, &models.Provider{},
		&models.ChatLog{}, &models.ChatIO{}, &models.PrivacyEvent{})
	InvalidateModelRouteCache()
	t.Cleanup(InvalidateModelRouteCache)
	InvalidateSelfHealPolicy()
	t.Cleanup(InvalidateSelfHealPolicy)
	failed := LogWriteFailures()
	t.Cleanup(func() {
		if err := flushTestLogs(context.Background()); err != nil {
			t.Error(err)
		}
		if n := LogWriteFailures() - failed; n != 0 {
			t.Errorf("日志落库失败 %d 条", n)
		}
	})
}

// newUpstream 起一个固定返回指定状态码的上游，并统计被调用次数。
// 处理器内不要调 t.Errorf：上游协程可能在测试结束后才被调用。
func newUpstream(t *testing.T, status int, body string) (*httptest.Server, *int32) {
	t.Helper()
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func testOpenAIProvider(id uint, name, baseURL string) models.Provider {
	return models.Provider{
		Model:  gorm.Model{ID: id},
		Name:   name,
		Type:   consts.StyleOpenAI,
		Config: fmt.Sprintf(`{"base_url":%q,"api_key":"test-key"}`, baseURL),
	}
}

// balanceTestMeta 组装「一个主关联 + 一个备用关联」的候选池。
// 关联的 Backup 标记与 splitWeightItems 的分池结果保持一致（生产路径由同一字段驱动）。
func balanceTestMeta(primaryBaseURL, backupBaseURL string) ProvidersWithMeta {
	return ProvidersWithMeta{
		ModelWithProviderMap: map[uint]models.ModelWithProvider{
			101: {Model: gorm.Model{ID: 101}, ProviderID: 1, ProviderModel: "primary-model", Backup: new(false)},
			102: {Model: gorm.Model{ID: 102}, ProviderID: 2, ProviderModel: "backup-model", Backup: new(true)},
		},
		WeightItems:       map[uint]int{101: 1},
		BackupWeightItems: map[uint]int{102: 1},
		ProviderMap: map[uint]models.Provider{
			1: testOpenAIProvider(1, "primary-provider", primaryBaseURL),
			2: testOpenAIProvider(2, "backup-provider", backupBaseURL),
		},
		MaxRetry: 3,
		TimeOut:  5,
		Strategy: consts.BalancerDefault,
	}
}

func runBalanceChat(t *testing.T, meta ProvidersWithMeta) (*http.Response, *models.ChatLog, uint, context.CancelCauseFunc, error) {
	t.Helper()
	before := relayInput()
	before.SessionID = "session-for-test"
	return BalanceChat(context.Background(), time.Now(), consts.StyleOpenAI, before, meta, models.ReqMeta{
		Header:    http.Header{},
		RemoteIP:  "127.0.0.1",
		UserAgent: "llmio-test",
	}, NewBridgeNotes())
}

func tryChat(t *testing.T, ctx context.Context, style string, before Before, meta ProvidersWithMeta) (*http.Response, *models.ChatLog, error) {
	t.Helper()
	res, log, id, cancel, err := BalanceChat(ctx, time.Now(), style, before, meta, models.ReqMeta{}, NewBridgeNotes())
	if err == nil {
		t.Cleanup(func() {
			res.Body.Close()
			cancel(nil)
			AbandonLog(id)
		})
	}
	return res, log, err
}

func chatOK(t *testing.T, style string, before Before, meta ProvidersWithMeta) (*http.Response, *models.ChatLog) {
	t.Helper()
	res, log, err := tryChat(t, t.Context(), style, before, meta)
	requireNoError(t, err)
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", res.StatusCode)
	}
	return res, log
}

func chatFailureForTest(t *testing.T, ctx context.Context, before Before, meta ProvidersWithMeta) error {
	t.Helper()
	_, _, err := tryChat(t, ctx, consts.StyleOpenAI, before, meta)
	if err == nil {
		t.Fatal("expected failure")
	}
	return err
}

func TestBalanceChatPoolWeights(t *testing.T) {
	setupBalanceTestDB(t)
	type route struct {
		weight, status int
		calls          int32
	}
	cases := []struct {
		name            string
		primary, backup route
		winner          string
		mixedBody       string
	}{
		{"healthy primary", route{1, 200, 1}, route{1, 200, 0}, "primary", ""},
		{"fallback", route{1, 500, 1}, route{1, 200, 1}, "backup", ""},
		{"ordinary 502", route{1, 502, 1}, route{1, 200, 1}, "backup", ""},
		{"mixed 502", route{1, 502, 1}, route{1, 200, 0}, "", `{"error":"busy"}`},
		{"both exhausted", route{1, 500, 1}, route{1, 500, 1}, "", ""},
		{"no backup", route{1, 500, 1}, route{}, "", ""},
		{"zero primary", route{0, 200, 0}, route{1, 200, 1}, "backup", ""},
		{"negative primary", route{-2, 200, 0}, route{1, 200, 1}, "backup", ""},
		{"invalid backup", route{1, 500, 1}, route{0, 200, 0}, "", ""},
		{"no candidates", route{0, 200, 0}, route{-1, 200, 0}, "", ""},
		{"rate limit", route{1, 429, 3}, route{1, 200, 0}, "", ""},
		{"mixed explicit rejection", route{1, 503, 1}, route{1, 200, 1}, "backup", `{"error":"busy"}`},
		{"mixed possible output", route{1, 503, 1}, route{1, 200, 0}, "", `{"error":"busy","usage":{}}`},
		{"mixed ambiguous rate limit", route{1, 429, 1}, route{1, 200, 0}, "", "partial output"},
	}
	for _, strategy := range []string{consts.BalancerLottery, consts.BalancerRotor} {
		for _, tc := range cases {
			t.Run(strategy+"/"+tc.name, func(t *testing.T) {
				primary, primaryCalls := newUpstream(t, tc.primary.status, cmp.Or(tc.mixedBody, "primary response"))
				backup, backupCalls := newUpstream(t, tc.backup.status, "backup response")
				meta := balanceTestMeta(primary.URL, backup.URL)
				meta.Strategy, meta.mixed = strategy, tc.mixedBody != ""
				meta.WeightItems[101], meta.BackupWeightItems[102] = tc.primary.weight, tc.backup.weight
				if tc.backup.status == 0 {
					meta.BackupWeightItems = nil
					delete(meta.ModelWithProviderMap, 102)
				}
				res, log, err := tryChat(t, t.Context(), consts.StyleOpenAI, relayInput(), meta)
				if got, alt := atomic.LoadInt32(primaryCalls), atomic.LoadInt32(backupCalls); got != tc.primary.calls || alt != tc.backup.calls {
					t.Fatalf("calls=%d/%d want=%d/%d, err=%v", got, alt, tc.primary.calls, tc.backup.calls, err)
				}
				if tc.winner == "" {
					if err == nil || strings.Contains(err.Error(), "backup providers exhausted") != (tc.backup.calls > 0) {
						t.Fatalf("unexpected terminal error: %v", err)
					}
					if meta.mixed && !strings.Contains(err.Error(), "ambiguous upstream response") {
						t.Fatalf("missing replay guard: %v", err)
					}
					if tc.backup.calls > 0 && !strings.Contains(err.Error(), "backup response") {
						t.Fatalf("missing final failure: %v", err)
					}
					return
				}
				if err != nil || res.StatusCode != http.StatusOK {
					t.Fatalf("expected success, err=%v", err)
				}
				if log.ProviderName != tc.winner+"-provider" || log.ProviderModel != tc.winner+"-model" ||
					log.Backup != (tc.winner == "backup") || log.Retry != int(tc.primary.calls+tc.backup.calls)-1 {
					t.Fatalf("unexpected route: %s/%s backup=%t retry=%d", log.ProviderName, log.ProviderModel, log.Backup, log.Retry)
				}
			})
		}
	}
}

func TestBalanceChatSubscriptionBindRejection(t *testing.T) {
	setupBalanceTestDB(t)
	old := chatgpt.Default
	chatgpt.Default = nil
	t.Cleanup(func() { chatgpt.Default = old })
	ctx := context.WithValue(t.Context(), consts.ContextKeyAllowAllModel, true)
	ctx = context.WithValue(ctx, consts.ContextKeyAuthKeyID, uint(1))
	for _, tc := range []struct {
		name    string
		withAPI bool
	}{
		{"bind only", false},
		{"bind after API rejection", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api, calls := newUpstream(t, http.StatusNotFound, `{"error":{"message":"paid model missing"}}`)
			meta := balanceTestMeta(api.URL, "")
			meta.mixed = true
			meta.ProviderMap[2] = models.Provider{Model: gorm.Model{ID: 2}, Type: consts.StyleChatGPT}
			if !tc.withAPI {
				meta.WeightItems = nil
			}
			err := chatFailureForTest(t, ctx, relayInput(), meta)
			if !tc.withAPI {
				if !errors.Is(err, chatgpt.ErrUnavailable) || atomic.LoadInt32(calls) != 0 {
					t.Fatalf("expected local bind rejection: %v", err)
				}
				return
			}
			relay, ok := errors.AsType[*RelayError](err)
			if !ok || relay.Status != http.StatusNotFound || !strings.Contains(err.Error(), "paid model missing") || atomic.LoadInt32(calls) != 1 {
				t.Fatalf("lost upstream rejection: %v", err)
			}
		})
	}
}

func TestModelRouteCacheFiltersWeightsBeforeDirectPreference(t *testing.T) {
	setupBalanceTestDB(t)
	model := models.Model{Name: "weights", PreferDirect: new(true)}
	requireNoError(t, models.DB.Create(&model).Error)
	var eligible uint
	for _, tc := range []struct {
		style  string
		weight int
		backup bool
	}{
		{consts.StyleOpenAI, 0, false},
		{consts.StyleChatGPT, -1, true},
		{consts.StyleAnthropic, 4, true},
	} {
		p := models.Provider{Name: tc.style, Type: tc.style, Config: `{}`}
		requireNoError(t, models.DB.Create(&p).Error)
		link := models.ModelWithProvider{ModelID: model.ID, ProviderID: p.ID, Weight: tc.weight, Status: new(true), Backup: &tc.backup}
		requireNoError(t, models.DB.Create(&link).Error)
		if tc.weight > 0 {
			eligible = link.ID
		}
	}
	check := func(meta *ProvidersWithMeta, err error) {
		t.Helper()
		requireNoError(t, err)
		if meta.mixed || len(meta.ModelWithProviderMap) != 1 || len(meta.ProviderMap) != 1 || len(meta.WeightItems) != 0 || len(meta.BackupWeightItems) != 1 || meta.BackupWeightItems[eligible] != 4 {
			t.Fatalf("unexpected pools: primary=%v backup=%v mixed=%t", meta.WeightItems, meta.BackupWeightItems, meta.mixed)
		}
		delete(meta.BackupWeightItems, eligible)
	}
	for range 2 {
		check(ProvidersWithMetaBymodelsName(t.Context(), consts.StyleOpenAI, Before{Model: model.Name}))
	}
	check(loadProvidersWithMeta(t.Context(), modelRouteCacheKey{style: consts.StyleOpenAI, model: model.Name, unfiltered: true}))
}

func TestRecordLogPreservesBackupFlag(t *testing.T) {
	setupBalanceTestDB(t)
	logId, err := BeginLog(models.ChatLog{
		ID:           mustLogID(t),
		Name:         "test-model",
		ProviderName: "backup-provider",
		Backup:       true,
	})
	if err != nil {
		t.Fatalf("BeginLog() error: %v", err)
	}

	processer := func(_ context.Context, _ io.Reader, _ bool, _ time.Time, _ bool) (*models.ChatLog, *models.OutputUnion, error) {
		return &models.ChatLog{FirstChunkTime: time.Second, Size: 7}, &models.OutputUnion{}, nil
	}
	RecordLog(t.Context(), time.Now(), io.NopCloser(strings.NewReader("data")), processer, logId, Before{}, false, NewBridgeNotes())
	got := waitChatLogs(t, "test-model", 1)[0]
	if got.ID != logId || !got.Backup || got.ProviderName != "backup-provider" || got.Status != consts.StatusSuccess || got.Size != 7 {
		t.Errorf("路由快照或结算结果不符: %+v", got)
	}
}

// mustLogID 取一个预分配 ID 供测试直接 BeginLog 用。
func mustLogID(t *testing.T) uint {
	t.Helper()
	id, err := allocLogID(context.Background())
	if err != nil {
		t.Fatalf("allocLogID: %v", err)
	}
	return id
}

// BalanceChat 返回时，重试日志可以还在写库：日志是观测，不是请求的前置条件。
//
// 给 chat_logs 的写入挂一个会阻塞的 GORM 回调，模拟"库写不动"。BalanceChat
// 必须先返回；写入器晚一步再把这批日志落库。旧实现会卡在回调上等日志写完。
func TestBalanceChatDoesNotWaitForRetryLogWrites(t *testing.T) {
	setupBalanceTestDB(t)

	blocked := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	started := sync.OnceFunc(func() { close(blocked) })
	models.DB.Callback().Create().Before("gorm:create").Register("test:block_retry_log", func(tx *gorm.DB) {
		if tx.Statement.Schema == nil || tx.Statement.Schema.Name != "ChatLog" {
			return
		}
		started()
		<-release
	})
	t.Cleanup(func() { models.DB.Callback().Create().Remove("test:block_retry_log") })

	primary, _ := newUpstream(t, http.StatusInternalServerError, `{"error":"boom"}`)
	backup, _ := newUpstream(t, http.StatusOK, `{"ok":true}`)

	done := make(chan struct{})
	go func() {
		defer close(done)
		res, _, id, cancel, err := runBalanceChat(t, balanceTestMeta(primary.URL, backup.URL))
		if err != nil {
			t.Errorf("期望降级到备用后成功，实际 error: %v", err)
			return
		}
		AbandonLog(id)
		cancel(nil)
		_ = res.Body.Close()
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("BalanceChat 仍未返回")
	}
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("失败尝试的日志没有进入写库阶段")
	}
	unblock()
	waitChatLogs(t, "test-model", 1)
}

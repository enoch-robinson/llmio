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
	models.Init(context.Background(), filepath.Join(t.TempDir(), "llmio.db"))
	// 路由解析缓存是包级的，跨测试会命中上个库的候选（指向已关闭的假上游），先清掉
	InvalidateModelRouteCache()
	t.Cleanup(InvalidateModelRouteCache)
	t.Cleanup(func() {
		if models.DB == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := FlushLogWriter(ctx); err != nil {
			t.Errorf("等待重试日志落库: %v", err)
		}
		// Windows 下文件被占用会导致 TempDir 清理失败，必须先关连接
		if sqlDB, err := models.DB.DB(); err == nil {
			_ = sqlDB.Close()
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
	before := Before{
		Model:     "test-model",
		Stream:    false,
		SessionID: "session-for-test",
		raw:       []byte(balanceTestBody),
	}
	return BalanceChat(context.Background(), time.Now(), consts.StyleOpenAI, before, meta, models.ReqMeta{
		Header:    http.Header{},
		RemoteIP:  "127.0.0.1",
		UserAgent: "llmio-test",
	}, NewBridgeNotes())
}

func chatOK(t *testing.T, style string, before Before, meta ProvidersWithMeta) (*http.Response, *models.ChatLog) {
	t.Helper()
	res, log, id, cancel, err := BalanceChat(t.Context(), time.Now(), style, before, meta, models.ReqMeta{}, NewBridgeNotes())
	requireNoError(t, err)
	t.Cleanup(func() {
		res.Body.Close()
		cancel(nil)
		AbandonLog(id)
	})
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", res.StatusCode)
	}
	return res, log
}

func chatFailureForTest(t *testing.T, ctx context.Context, before Before, meta ProvidersWithMeta) error {
	t.Helper()
	res, _, id, cancel, err := BalanceChat(ctx, time.Now(), consts.StyleOpenAI, before, meta, models.ReqMeta{}, NewBridgeNotes())
	if err == nil {
		res.Body.Close()
		cancel(nil)
		AbandonLog(id)
		t.Fatal("expected failure")
	}
	return err
}

func TestBalanceChatPoolWeights(t *testing.T) {
	setupBalanceTestDB(t)
	cases := []struct {
		name                        string
		primaryWeight, backupWeight int
		primaryStatus, backupStatus int
		primaryCalls, backupCalls   int32
		winner                      string
	}{
		{"healthy primary", 1, 1, 200, 200, 1, 0, "primary"},
		{"fallback", 1, 1, 500, 200, 1, 1, "backup"},
		{"both exhausted", 1, 1, 500, 500, 1, 1, ""},
		{"no backup", 1, 0, 500, 0, 1, 0, ""},
		{"zero primary", 0, 1, 200, 200, 0, 1, "backup"},
		{"negative primary", -2, 1, 200, 200, 0, 1, "backup"},
		{"invalid backup", 1, 0, 500, 200, 1, 0, ""},
		{"no candidates", 0, -1, 200, 200, 0, 0, ""},
		{"rate limit", 1, 1, 429, 200, 3, 0, ""},
	}
	for _, strategy := range []string{consts.BalancerLottery, consts.BalancerRotor} {
		for _, tc := range cases {
			t.Run(strategy+"/"+tc.name, func(t *testing.T) {
				primary, primaryCalls := newUpstream(t, tc.primaryStatus, "primary response")
				backup, backupCalls := newUpstream(t, tc.backupStatus, "backup response")
				meta := balanceTestMeta(primary.URL, backup.URL)
				meta.Strategy = strategy
				meta.WeightItems[101], meta.BackupWeightItems[102] = tc.primaryWeight, tc.backupWeight
				if tc.backupStatus == 0 {
					meta.BackupWeightItems = nil
					delete(meta.ModelWithProviderMap, 102)
				}
				res, log, id, cancel, err := runBalanceChat(t, meta)
				if err == nil {
					defer AbandonLog(id)
					defer cancel(nil)
					defer res.Body.Close()
				}
				if got, alt := atomic.LoadInt32(primaryCalls), atomic.LoadInt32(backupCalls); got != tc.primaryCalls || alt != tc.backupCalls {
					t.Fatalf("calls=%d/%d want=%d/%d, err=%v", got, alt, tc.primaryCalls, tc.backupCalls, err)
				}
				if tc.winner == "" {
					if err == nil || strings.Contains(err.Error(), "backup providers exhausted") != (tc.backupCalls > 0) {
						t.Fatalf("unexpected terminal error: %v", err)
					}
					if tc.backupCalls > 0 && !strings.Contains(err.Error(), "backup response") {
						t.Fatalf("missing final failure: %v", err)
					}
					return
				}
				if err != nil || res.StatusCode != http.StatusOK {
					t.Fatalf("expected success, err=%v", err)
				}
				if log.ProviderName != tc.winner+"-provider" || log.ProviderModel != tc.winner+"-model" ||
					log.Backup != (tc.winner == "backup") || log.Retry != int(tc.primaryCalls+tc.backupCalls)-1 {
					t.Fatalf("unexpected route: %s/%s backup=%t retry=%d", log.ProviderName, log.ProviderModel, log.Backup, log.Retry)
				}
			})
		}
	}
}

func TestBalanceChatMixedReplay(t *testing.T) {
	setupBalanceTestDB(t)
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		fallback bool
	}{
		{"explicit rejection", 503, `{"error":"busy"}`, true},
		{"possible output", 503, `{"error":"busy","usage":{}}`, false},
		{"ambiguous rate limit", 429, `partial output`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			primary, calls := newUpstream(t, tc.status, tc.body)
			backup, alt := newUpstream(t, 200, `{}`)
			meta := balanceTestMeta(primary.URL, backup.URL)
			meta.mixed = true
			before := Before{Model: "test-model", raw: []byte(balanceTestBody)}
			if tc.fallback {
				_, log := chatOK(t, consts.StyleOpenAI, before, meta)
				if !log.Backup || log.Retry != 1 || atomic.LoadInt32(alt) != 1 {
					t.Fatalf("unexpected fallback: %+v", log)
				}
			} else {
				err := chatFailureForTest(t, t.Context(), before, meta)
				if !strings.Contains(err.Error(), "ambiguous upstream response") || atomic.LoadInt32(alt) != 0 {
					t.Fatalf("unexpected replay or error: %v", err)
				}
			}
			if n := atomic.LoadInt32(calls); n != 1 {
				t.Fatalf("primary received %d POSTs", n)
			}
		})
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
			before := Before{Model: "test-model", raw: []byte(balanceTestBody)}
			err := chatFailureForTest(t, ctx, before, meta)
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

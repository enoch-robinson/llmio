package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupErrstageDB(t *testing.T, baseURL string) {
	t.Helper()
	db, err := models.OpenSQLite(filepath.Join(t.TempDir(), "errstage-handler.db"), false)
	requireNoError(t, err)
	seedRelayDB(t, db, models.Provider{Name: "prov-errstage"}, baseURL, "sk-test", "test-model", models.Model{Name: "m-test", MaxRetry: 1, TimeOut: 5})
}

func setupErrorBodyDB(t *testing.T, baseURL, matcher string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "errorbody-handler.db")), &gorm.Config{})
	requireNoError(t, err)
	seedRelayDB(t, db, models.Provider{Name: "prov-errorbody", ErrorMatcher: matcher}, baseURL, "sk-test", "test-model", models.Model{Name: "m-test", MaxRetry: 1, TimeOut: 5})
}

func setupModelDB(t *testing.T, baseURL string, timeOut, maxRetry int, model string) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "model.db")), &gorm.Config{})
	requireNoError(t, err)
	seedRelayDB(t, db, models.Provider{Name: "p"}, baseURL, "k", "u", models.Model{Name: model, MaxRetry: maxRetry, TimeOut: timeOut})
}

func seedRelayDB(t *testing.T, db *gorm.DB, provider models.Provider, url, key, upstream string, model models.Model) {
	t.Helper()
	pool, err := db.DB()
	requireNoError(t, err)
	t.Cleanup(func() { requireNoError(t, pool.Close()) })
	requireNoError(t, db.AutoMigrate(&models.Provider{}, &models.Model{}, &models.ModelWithProvider{}, &models.ChatLog{}, &models.Config{}))
	provider.Type = consts.StyleOpenAI
	provider.Config = `{"base_url":"` + url + `","api_key":"` + key + `"}`
	model.Strategy = consts.BalancerDefault
	requireNoError(t, db.Create(&provider).Error)
	requireNoError(t, db.Create(&model).Error)
	requireNoError(t, db.Create(&models.ModelWithProvider{
		ModelID: model.ID, ProviderID: provider.ID, ProviderModel: upstream,
		Status: new(true), Weight: 1,
	}).Error)
	prev := models.DB
	models.DB = db
	service.InvalidateModelRouteCache()
	t.Cleanup(func() {
		flushAsyncLogs(t)
		models.DB = prev
		service.InvalidateModelRouteCache()
	})
}

func relayContext(ctx context.Context, body string) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	ctx = context.WithValue(ctx, consts.ContextKeyAllowAllModel, true)
	c.Request = httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	return c, w
}

func doChatRequest(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	c, w := relayContext(context.Background(), `{"model":"m-test","messages":[{"role":"user","content":"hi"}]}`)
	ChatCompletionsHandler(c)
	return w
}

func countLogs(t *testing.T, status string) (int64, error) {
	t.Helper()
	return gorm.G[models.ChatLog](models.DB).Where("status = ?", status).Count(context.Background(), "id")
}

func waitRelayLog(t *testing.T, status string) models.ChatLog {
	t.Helper()
	waitFor(t, status+" log", func() bool {
		n, err := countLogs(t, status)
		return err == nil && n > 0
	})
	var log models.ChatLog
	requireNoError(t, models.DB.Where("status = ?", status).First(&log).Error)
	return log
}

func TestChatHandlerStreamClientCancelMarksStage(t *testing.T) {
	started := make(chan struct{})
	upstream := relayServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		writeFrame(w, "data: {\"id\":\"1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
		close(started)
		<-r.Context().Done()
	})
	setupErrstageDB(t, upstream.URL)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, _ := relayContext(ctx, relayStreamRequest)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ChatCompletionsHandler(c)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("stream not started")
	}
	waitFor(t, "在途日志", func() bool {
		for _, log := range service.RunningLogs() {
			if log.Status == consts.StatusRunning {
				return true
			}
		}
		return false
	})
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("chatHandler 未在取消后返回")
	}
	log := waitRelayLog(t, consts.StatusError)
	if !strings.HasPrefix(log.Error, "[response_stream] canceled by client") {
		t.Fatalf("unexpected cancellation: %q", log.Error)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("等待 %s 超时", what)
}

package handler

import (
	"net/http/httptest"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

func putProvider(t *testing.T, id, body string, code int) {
	t.Helper()
	w := callHandler(UpdateProvider, jsonRequest(t, "PUT", "/api/providers/"+id, []byte(body)), idParam(id))
	checkEnvelope(t, "PUT /api/providers/"+id+" "+body, w, apiStatus(code), code, nil)
}

func deleteProvider(t *testing.T, id string, code int) {
	t.Helper()
	w := callHandler(DeleteProvider, jsonRequest(t, "DELETE", "/api/providers/"+id, nil), idParam(id))
	checkEnvelope(t, "DELETE /api/providers/"+id, w, apiStatus(code), code, nil)
}

func TestUpdateProviderClearAndPreserveOptionalFields(t *testing.T) {
	setupProviderDB(t)
	insertFixture(t, &models.Provider{
		Name: "p1", Type: consts.StyleOpenAI, Config: `{"base_url":"https://example.invalid"}`,
		Console: "https://console.example", Proxy: "http://127.0.0.1:7890", ErrorMatcher: "sample",
	})
	body := `{"name":"p1","type":"openai","config":"{\"base_url\":\"https://example.invalid\"}"}`
	putProvider(t, "1", body, 200)
	var got models.Provider
	requireNoError(t, models.DB.First(&got, 1).Error)
	if got.Console != "https://console.example" || got.Proxy != "http://127.0.0.1:7890" || got.ErrorMatcher != "sample" {
		t.Fatalf("省略可选字段应保留原值: %+v", got)
	}
	clear := `{"name":"p1","type":"openai","config":"{\"base_url\":\"https://example.invalid\"}","console":"","proxy":"","error_matcher":""}`
	putProvider(t, "1", clear, 200)
	requireNoError(t, models.DB.First(&got, 1).Error)
	if got.Console != "" || got.Proxy != "" || got.ErrorMatcher != "" {
		t.Fatalf("显式空串应清空可选字段: %+v", got)
	}
	if got.Config != `{"base_url":"https://example.invalid"}` {
		t.Fatalf("config 应保持不变: %q", got.Config)
	}
}

func TestUpdateProviderDuplicateName(t *testing.T) {
	setupProviderDB(t)
	insertFixture(t, &models.Provider{Name: "a", Type: consts.StyleOpenAI})
	insertFixture(t, &models.Provider{Name: "b", Type: consts.StyleOpenAI})
	putProvider(t, "2", `{"name":"a","type":"openai"}`, 400)
	var got models.Provider
	requireNoError(t, models.DB.First(&got, 2).Error)
	if got.Name != "b" {
		t.Fatalf("拒绝重名不应改动名称: %q", got.Name)
	}
	putProvider(t, "2", `{"name":"b","type":"openai","proxy":"http://127.0.0.1:7890"}`, 200)
	requireNoError(t, models.DB.First(&got, 2).Error)
	if got.Name != "b" || got.Proxy != "http://127.0.0.1:7890" {
		t.Fatalf("自身不改名应允许: %+v", got)
	}
}

func TestUpdateProviderRejectsChatGPTType(t *testing.T) {
	setupProviderDB(t)
	insertFixture(t, &models.Provider{Name: "p1", Type: consts.StyleOpenAI})
	putProvider(t, "1", `{"name":"p1","type":"chatgpt-oauth"}`, 400)
	insertFixture(t, &models.Provider{Name: "sub", Type: consts.StyleChatGPT})
	putProvider(t, "2", `{"name":"sub","type":"openai"}`, 400)
}

func TestCreateProviderConcurrentDuplicateName(t *testing.T) {
	setupGuardedProvidersDB(t)
	runConcurrentName(t, 4, func(_ int) *httptest.ResponseRecorder {
		return writeProviderResponse(t, "POST", "", `{"name":"same","type":"openai"}`)
	})
	var count int64
	requireNoError(t, models.DB.Model(&models.Provider{}).Where("name = ?", "same").Count(&count).Error)
	if count != 1 {
		t.Fatalf("并发创建同名提供商应只落一条，got=%d", count)
	}
}

func TestUpdateProviderConcurrentRenameConflict(t *testing.T) {
	setupGuardedProvidersDB(t)
	insertFixture(t, &models.Provider{Name: "a", Type: consts.StyleOpenAI})
	insertFixture(t, &models.Provider{Name: "b", Type: consts.StyleOpenAI})
	insertFixture(t, &models.Provider{Name: "c", Type: consts.StyleOpenAI})
	runConcurrentName(t, 2, func(i int) *httptest.ResponseRecorder {
		id := []string{"2", "3"}[i]
		return writeProviderResponse(t, "PUT", id, `{"name":"target","type":"openai"}`)
	})
	var dupes int64
	requireNoError(t, models.DB.Model(&models.Provider{}).Where("name = ?", "target").Count(&dupes).Error)
	if dupes != 1 {
		t.Fatalf("并发重命名应只成功一个，dupes=%d", dupes)
	}
}

func TestDeleteProviderWithAssociationsInOneTransaction(t *testing.T) {
	setupProviderDB(t)
	insertFixture(t, &models.Provider{Name: "p1", Type: consts.StyleOpenAI})
	insertFixture(t, &models.Provider{Name: "p2", Type: consts.StyleOpenAI})
	insertFixture(t, &models.Model{Name: "m", MaxRetry: 3, TimeOut: 60, Strategy: consts.BalancerDefault})
	insertFixture(t, &models.ModelWithProvider{ModelID: 1, ProviderID: 1, ProviderModel: "up1"})
	insertFixture(t, &models.ModelWithProvider{ModelID: 1, ProviderID: 1, ProviderModel: "up2"})
	insertFixture(t, &models.ModelWithProvider{ModelID: 1, ProviderID: 2, ProviderModel: "keep"})
	deleteProvider(t, "1", 200)
	var providers, routes int64
	requireNoError(t, models.DB.Model(&models.Provider{}).Where("id = ?", 1).Count(&providers).Error)
	requireNoError(t, models.DB.Model(&models.ModelWithProvider{}).Where("provider_id = ?", 1).Count(&routes).Error)
	if providers != 0 || routes != 0 {
		t.Fatalf("提供商及其关联应被删除，providers=%d routes=%d", providers, routes)
	}
	var kept models.ModelWithProvider
	requireNoError(t, models.DB.Where("provider_id = ?", 2).First(&kept).Error)
	if kept.ProviderModel != "keep" {
		t.Fatalf("其他提供商关联不应被删除: %+v", kept)
	}
}

func TestDeleteProviderMissingReturnsNotFound(t *testing.T) {
	setupProviderDB(t)
	deleteProvider(t, "999", 404)
}

func TestDeleteProviderRollsBackWhenAssociationDeleteFails(t *testing.T) {
	setupProviderDB(t)
	insertFixture(t, &models.Provider{Name: "p1", Type: consts.StyleOpenAI})
	insertFixture(t, &models.Model{Name: "m", MaxRetry: 3, TimeOut: 60, Strategy: consts.BalancerDefault})
	insertFixture(t, &models.ModelWithProvider{ModelID: 1, ProviderID: 1, ProviderModel: "up"})
	requireNoError(t, models.DB.Exec(`CREATE TRIGGER reject_route_delete BEFORE UPDATE OF deleted_at ON model_with_providers
		BEGIN SELECT RAISE(ABORT, 'route delete rejected'); END`).Error)
	deleteProvider(t, "1", 500)
	var providers, routes int64
	requireNoError(t, models.DB.Model(&models.Provider{}).Where("id = ?", 1).Count(&providers).Error)
	requireNoError(t, models.DB.Model(&models.ModelWithProvider{}).Where("provider_id = ?", 1).Count(&routes).Error)
	if providers != 1 || routes != 1 {
		t.Fatalf("关联删除失败时提供商删除应回滚，providers=%d routes=%d", providers, routes)
	}
}

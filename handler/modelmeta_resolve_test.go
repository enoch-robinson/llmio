package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/atopos31/llmio/service/modelmeta"
	"github.com/gin-gonic/gin"
)

type resolveEnvelope struct {
	Code int                    `json:"code"`
	Data modelmeta.NameMetadata `json:"data"`
}

func callResolve(t *testing.T, body string) (*httptest.ResponseRecorder, resolveEnvelope) {
	t.Helper()
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/model-meta/resolve", bytes.NewBufferString(body))
	c.Request.Header.Set("Content-Type", "application/json")
	ResolveModelMetadata(c)
	var env resolveEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("解响应失败: %v（原文 %s）", err, w.Body.String())
	}
	return w, env
}

func TestResolveModelMetadataByName(t *testing.T) {
	setupModelMetaHandler(t)

	w, env := callResolve(t, `{"name":"reseller-only-model"}`)
	if w.Code != http.StatusOK || env.Code != http.StatusOK || !env.Data.Matched {
		t.Fatalf("命中失败: status=%d body=%s", w.Code, w.Body.String())
	}
	if env.Data.Source != modelmeta.SourceModelsDev || env.Data.ContextLimit != 0 {
		t.Errorf("响应 = %+v", env.Data)
	}
	if env.Data.ReasoningEfforts != nil {
		t.Errorf("源未提供的推理等级不应被猜：%v", env.Data.ReasoningEfforts)
	}

	// 同名模型跨上游但公开字段不一致：不挑一个，返回冲突未命中。
	_, env = callResolve(t, `{"name":"claude-sonnet-4-5"}`)
	if env.Data.Matched || env.Data.Reason != modelmeta.ReasonNameConflict {
		t.Errorf("冲突模型 = %+v，期望 conflict", env.Data)
	}

	_, env = callResolve(t, `{"name":"unknown-model"}`)
	if env.Data.Matched || env.Data.Reason != modelmeta.ReasonNoModelMatch {
		t.Errorf("未知模型 = %+v", env.Data)
	}
}

func TestResolveModelMetadataOfficialExceptionOffline(t *testing.T) {
	setupModelMetaHandler(t)
	// 换成一个尚未抓取任何目录的管理器（来源不联网）：
	// 官方例外不应依赖目录缓存或网络。
	prevMgr := modelMetaManager
	modelMetaManager = func() *modelmeta.Manager {
		return modelmeta.NewManager(stubMetaSource{})
	}
	t.Cleanup(func() { modelMetaManager = prevMgr })

	_, env := callResolve(t, `{"name":"claude-opus-5.6"}`)
	if !env.Data.Matched || env.Data.Source != modelmeta.SourceOfficial {
		t.Fatalf("官方例外未命中: %+v", env.Data)
	}
	if env.Data.DefaultReasoningEffort != "medium" {
		t.Errorf("default = %q", env.Data.DefaultReasoningEffort)
	}
}

func TestResolveModelMetadataBadRequest(t *testing.T) {
	cases := []string{`{}`, `{"name":"   "}`, `{"name":`}
	for _, body := range cases {
		_, env := callResolve(t, body)
		if env.Code != http.StatusBadRequest {
			t.Errorf("body %q code = %d，期望 400", body, env.Code)
		}
	}
}

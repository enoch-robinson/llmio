package handler

import (
	"testing"

	"github.com/atopos31/llmio/service/modelmeta"
)

func callResolve(t *testing.T, body string, code int) modelmeta.NameMetadata {
	t.Helper()
	req := jsonRequest(t, "POST", "/api/model-meta/resolve", []byte(body))
	var data modelmeta.NameMetadata
	w := callHandler(ResolveModelMetadata, req)
	t.Logf("resolve %s: HTTP %d body=%s", body, w.Code, w.Body)
	checkEnvelope(t, req.RequestURI+" "+body, w, 200, code, &data)
	return data
}

func TestResolveModelMetadataByName(t *testing.T) {
	setupModelMetaHandler(t)

	data := callResolve(t, `{"name":"reseller-only-model"}`, 200)
	if !data.Matched {
		t.Fatalf("命中失败: %+v", data)
	}
	if data.Source != modelmeta.SourceModelsDev || data.ContextLimit != 0 {
		t.Errorf("响应 = %+v", data)
	}
	if data.ReasoningEfforts != nil {
		t.Errorf("源未提供的推理等级不应被猜：%v", data.ReasoningEfforts)
	}

	// 同名模型跨上游但公开字段不一致：不挑一个，返回冲突未命中。
	data = callResolve(t, `{"name":"claude-sonnet-4-5"}`, 200)
	if data.Matched || data.Reason != modelmeta.ReasonNameConflict {
		t.Errorf("冲突模型 = %+v，期望 conflict", data)
	}

	data = callResolve(t, `{"name":"unknown-model"}`, 200)
	if data.Matched || data.Reason != modelmeta.ReasonNoModelMatch {
		t.Errorf("未知模型 = %+v", data)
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

	data := callResolve(t, `{"name":"claude-opus-5.6"}`, 200)
	if !data.Matched || data.Source != modelmeta.SourceOfficial {
		t.Fatalf("官方例外未命中: %+v", data)
	}
	if data.DefaultReasoningEffort != "medium" {
		t.Errorf("default = %q", data.DefaultReasoningEffort)
	}
}

func TestResolveModelMetadataBadRequest(t *testing.T) {
	cases := []string{`{}`, `{"name":"   "}`, `{"name":`}
	for _, body := range cases {
		t.Run(body, func(t *testing.T) {
			callResolve(t, body, 400)
		})
	}
}

package service

import (
	"reflect"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service/modelmeta"
)

func officialDiscoveryFixture(t *testing.T) (*modelmeta.Manager, models.ModelAutofillPolicy) {
	t.Helper()
	entries := []modelmeta.Entry{
		{Provider: "openai", ProviderName: "OpenAI", Model: "gpt-6.3-astra"},
		{Provider: "openai", ProviderName: "OpenAI", Model: "gpt-6.1-terra"},
		{Provider: "anthropic", ProviderName: "Anthropic", Model: "claude-opus-5-6"},
		{Provider: "anthropic", ProviderName: "Anthropic", Model: "claude-opus-4-6"},
	}
	cat := modelmeta.NewCatalog(modelmeta.SourceModelsDev, time.Now(), entries, map[string]modelmeta.ProviderInfo{
		"openai":    {API: "https://api.openai.com/v1"},
		"anthropic": {API: "https://api.anthropic.com"},
	})
	manager := modelmeta.NewManager()
	manager.SetCatalog(cat)
	return manager, models.ModelAutofillPolicy{Enabled: true, Sources: []string{modelmeta.SourceModelsDev}}
}

func TestDiscoveryExplicitFalseSuppressesFallbackEfforts(t *testing.T) {
	manager := modelmeta.NewManager()
	manager.SetCatalog(modelmeta.NewCatalog(modelmeta.SourceModelsDev, time.Now(), []modelmeta.Entry{
		{Provider: "openai", Model: "ordinary", Reasoning: new(false)},
	}, nil))
	manager.SetCatalog(modelmeta.NewCatalog(modelmeta.SourceLiteLLM, time.Now(), []modelmeta.Entry{
		{Provider: "openai", Model: "ordinary", ReasoningEfforts: []string{"low"}, DefaultReasoningEffort: "low"},
	}, nil))
	policy := models.ModelAutofillPolicy{Enabled: true, Sources: []string{modelmeta.SourceModelsDev, modelmeta.SourceLiteLLM}}
	routes := []discoveryRoute{{ProviderType: consts.StyleOpenAI, ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`, ProviderModel: "ordinary"}}
	got := aggregateDiscovery(routes, consts.StyleOpenAI, manager, policy)
	if got.Reasoning == nil || *got.Reasoning || len(got.ReasoningEfforts) != 0 || got.DefaultReasoningEffort != "" {
		t.Errorf("public discovery: %+v", got)
	}
}

func TestAggregateDiscoveryVerifiedReasoningProtocolsAndIntersection(t *testing.T) {
	manager, policy := officialDiscoveryFixture(t)
	route := func(style, model string) discoveryRoute {
		return discoveryRoute{
			Name: model, ProviderType: style, ProviderModel: model,
			ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`,
		}
	}
	routes := []discoveryRoute{route(consts.StyleOpenAIRes, "gpt-6.3-astra")}
	native := aggregateDiscovery(routes, consts.StyleOpenAIRes, manager, policy)
	if !native.Responses || !reflect.DeepEqual(native.ReasoningEfforts, []string{"low", "medium", "high", "xhigh", "max"}) || native.DefaultReasoningEffort != "medium" {
		t.Fatalf("native Responses = %+v", native)
	}

	// Chat 协议保守排除 max。
	chatRoutes := []discoveryRoute{route(consts.StyleOpenAI, "gpt-6.3-astra")}
	chat := aggregateDiscovery(chatRoutes, consts.StyleOpenAI, manager, policy)
	if !reflect.DeepEqual(chat.ReasoningEfforts, []string{"low", "medium", "high", "xhigh"}) {
		t.Fatalf("Chat efforts = %v", chat.ReasoningEfforts)
	}

	// 多线路按安全交集：原生 Responses 与可转换 Chat 同时作为候选时，
	// Chat 的协议转换不能透传原生推理等级。
	mixed := aggregateDiscovery([]discoveryRoute{
		route(consts.StyleOpenAIRes, "gpt-6.3-astra"),
		route(consts.StyleOpenAI, "gpt-6.3-astra"),
	}, consts.StyleOpenAIRes, manager, policy)
	if len(mixed.ReasoningEfforts) != 0 || mixed.Reasoning != nil {
		t.Fatalf("mixed protocol efforts = %v reasoning=%v，期望交集为空", mixed.ReasoningEfforts, mixed.Reasoning)
	}

	// Claude 仅原生 Messages 生效；转 Chat 不照搬。
	claudeBase := `{"base_url":"https://api.anthropic.com"}`
	claudeRoutes := []discoveryRoute{{
		Name: "claude-opus-4-6", ProviderType: consts.StyleAnthropic, ProviderModel: "claude-opus-4-6",
		ProviderConfig: claudeBase,
	}}
	claude := aggregateDiscovery(claudeRoutes, consts.StyleAnthropic, manager, policy)
	if !reflect.DeepEqual(claude.ReasoningEfforts, []string{"low", "medium", "high", "max"}) || claude.DefaultReasoningEffort != "high" {
		t.Fatalf("claude messages = %+v", claude)
	}
	converted := []discoveryRoute{{
		Name: "claude-opus-4-6", ProviderType: consts.StyleAnthropic, ProviderModel: "claude-opus-4-6",
		ProviderConfig: claudeBase,
	}}
	convertedRes := aggregateDiscovery(converted, consts.StyleOpenAI, manager, policy)
	if len(convertedRes.ReasoningEfforts) != 0 || convertedRes.Reasoning != nil {
		t.Fatalf("converted claude = %+v", convertedRes)
	}
}

func TestAggregateDiscoveryIntersectsCatalogWithVerifiedProtocol(t *testing.T) {
	cat := modelmeta.NewCatalog(modelmeta.SourceModelsDev, time.Now(), []modelmeta.Entry{{
		Provider: "openai", ProviderName: "OpenAI",
		Model: "gpt-6.3-astra", ReasoningEfforts: []string{"low", "max"},
	}}, map[string]modelmeta.ProviderInfo{
		"openai": {API: "https://api.openai.com/v1"},
	})
	manager := modelmeta.NewManager()
	manager.SetCatalog(cat)
	policy := models.ModelAutofillPolicy{Enabled: true, Sources: []string{modelmeta.SourceModelsDev}}
	route := discoveryRoute{
		Name: "gpt-6.3-astra", ProviderType: consts.StyleOpenAI, ProviderModel: "gpt-6.3-astra",
		ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`,
	}

	got := aggregateDiscovery([]discoveryRoute{route}, consts.StyleOpenAI, manager, policy)
	if !reflect.DeepEqual(got.ReasoningEfforts, []string{"low"}) {
		t.Fatalf("Chat 目录等级未与协议范围取交集：%v", got.ReasoningEfforts)
	}
}

func TestAggregateDiscoveryManualOverridesBeatVerifiedReasoning(t *testing.T) {
	manager, policy := officialDiscoveryFixture(t)
	base := discoveryRoute{
		Name: "gpt-6.3-astra", ProviderType: consts.StyleOpenAIRes, ProviderModel: "gpt-6.3-astra",
		ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`,
	}
	manualEfforts := []string{"high", "low"}
	base.Discovery = &models.ModelDiscovery{ReasoningEfforts: manualEfforts, DefaultReasoningEffort: "high"}
	got := aggregateDiscovery([]discoveryRoute{base}, consts.StyleOpenAIRes, manager, policy)
	if !reflect.DeepEqual(got.ReasoningEfforts, manualEfforts) || got.DefaultReasoningEffort != "high" {
		t.Fatalf("手动覆盖被自动结果改动：%+v", got.ModelDiscovery)
	}

	manualFalse := false
	base.Discovery = &models.ModelDiscovery{Reasoning: &manualFalse}
	got = aggregateDiscovery([]discoveryRoute{base}, consts.StyleOpenAIRes, manager, policy)
	if got.Reasoning == nil || *got.Reasoning || len(got.ReasoningEfforts) != 0 {
		t.Fatalf("手动 reasoning=false 被自动结果改动：%+v", got.ModelDiscovery)
	}
}

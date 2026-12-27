package service

import (
	"slices"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service/modelmeta"
)

func TestSubscriptionDiscoveryUsesConfirmedLimitsAndEffortsOnly(t *testing.T) {
	manager := modelmeta.NewManager()
	manager.SetCatalog(modelmeta.NewCatalog(modelmeta.SourceModelsDev, time.Now(), []modelmeta.Entry{
		{Provider: "openai", Model: "same-id", ContextLimit: 64000, OutputLimit: 8192,
			Reasoning: new(true), ReasoningEfforts: []string{"high"}, PDF: new(true)},
	}, nil))
	policy := models.ModelAutofillPolicy{Enabled: true, Sources: []string{modelmeta.SourceModelsDev}}
	r := discoveryRoute{ProviderType: consts.StyleOpenAI, ProviderModel: "same-id",
		ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`}
	if got := aggregateDiscovery([]discoveryRoute{r}, consts.StyleOpenAI, manager, policy); got.ContextLimit != 64000 || got.OutputLimit != 8192 || !slices.Equal(got.ReasoningEfforts, []string{"high"}) {
		t.Fatalf("public API reference missing: %+v", got)
	}
	r.ProviderType = consts.StyleChatGPT
	for _, style := range []string{consts.StyleOpenAI, consts.StyleOpenAIRes} {
		r.Discovery = nil
		got := aggregateDiscovery([]discoveryRoute{r}, style, manager, policy)
		if got.ContextLimit != 0 || got.OutputLimit != 0 || got.Reasoning != nil || len(got.ReasoningEfforts) != 0 || got.PDF != nil {
			t.Errorf("%s inherited API metadata: %+v", style, got)
		}
		r.Discovery = &models.ModelDiscovery{ContextLimit: 32000, OutputLimit: 4096,
			ReasoningEfforts: []string{"low", "medium"}, DefaultReasoningEffort: "low", PDF: new(false)}
		got = aggregateDiscovery([]discoveryRoute{r}, style, manager, policy)
		if got.ContextLimit != 32000 || got.OutputLimit != 4096 || got.Reasoning == nil || !*got.Reasoning ||
			!slices.Equal(got.ReasoningEfforts, []string{"low", "medium"}) || got.DefaultReasoningEffort != "low" || got.PDF == nil || *got.PDF {
			t.Errorf("%s lost configured metadata: %+v", style, got)
		}
	}
}

// 与实际派发一样，先按协议和请求能力过滤，再应用直连偏好。
func TestDiscoveryMixedPoolLimits(t *testing.T) {
	manager := modelmeta.NewManager()
	manager.SetCatalog(modelmeta.NewCatalog(modelmeta.SourceModelsDev, time.Now(), []modelmeta.Entry{
		{Provider: "openai", Model: "chat", ContextLimit: 64000},
		{Provider: "openai", Model: "responses", ContextLimit: 16000},
	}, nil))
	policy := models.ModelAutofillPolicy{Enabled: true, Sources: []string{modelmeta.SourceModelsDev}}
	route := func(style, model string, bits int) discoveryRoute {
		return discoveryRoute{
			ProviderType: style, ProviderModel: model, ProviderConfig: `{"base_url":"https://api.openai.com/v1"}`,
			ToolCall: bits&1 != 0, Image: bits&2 != 0, StructuredOutput: bits&4 != 0,
		}
	}
	chatTypes := inferenceTypes(consts.StyleOpenAI)
	for _, prefer := range []bool{true, false} {
		for combination := range 8 * 8 * 8 * 8 {
			routes := []discoveryRoute{
				route(consts.StyleOpenAI, "chat", combination),
				route(consts.StyleOpenAI, "chat", combination>>3),
				route(consts.StyleAnthropic, "chat", combination>>6),
				route(consts.StyleOpenAIRes, "responses", combination>>9),
			}
			routes[0].PreferDirect = new(prefer)
			for request := range 8 {
				var eligible []models.Provider
				for _, r := range routes {
					if !slices.Contains(chatTypes, r.ProviderType) {
						continue
					}
					if (request&1 != 0 && !r.ToolCall) || (request&2 != 0 && !r.Image) || (request&4 != 0 && !r.StructuredOutput) {
						continue
					}
					eligible = append(eligible, models.Provider{Type: r.ProviderType})
				}
				for _, p := range poolFor(eligible, consts.StyleOpenAI, &prefer) {
					if p.Type == consts.StyleOpenAIRes {
						t.Fatalf("routes=%04o request=%o prefer_direct=%t: Responses entered Chat pool", combination, request, prefer)
					}
				}
			}
			got := aggregateDiscovery(routes, consts.StyleOpenAI, manager, policy)
			if !got.Chat || !got.Responses || got.ContextLimit != 64000 {
				t.Fatalf("routes=%04o prefer_direct=%t: unexpected combined catalog: %+v", combination, prefer, got)
			}
			res := aggregateDiscovery(routes[3:], consts.StyleOpenAIRes, manager, policy)
			if res.Chat || !res.Responses || res.ContextLimit != 16000 {
				t.Fatalf("routes=%04o prefer_direct=%t: unexpected Responses catalog: %+v", combination, prefer, res)
			}
		}
	}
}

func TestDiscoveryAnthropicDefaultPool(t *testing.T) {
	manager := modelmeta.NewManager()
	policy := models.ModelAutofillPolicy{}
	for _, tc := range []struct {
		name       string
		prefer     *bool
		structured bool
	}{
		{"legacy prefers direct", nil, true},
		{"prefer direct", new(true), true},
		{"weighted mix", new(false), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := []discoveryRoute{
				{ProviderType: consts.StyleOpenAI, PreferDirect: tc.prefer, Image: true, ToolCall: true},
				{ProviderType: consts.StyleAnthropic, StructuredOutput: true},
			}
			got := aggregateDiscovery(routes, consts.StyleAnthropic, manager, policy)
			if got.StructuredOutput != tc.structured || !got.Image || got.ToolCall {
				t.Fatalf("structured=%t image=%t tools=%t", got.StructuredOutput, got.Image, got.ToolCall)
			}
		})
	}
}

func TestDiscoveryResponsesWithSubscription(t *testing.T) {
	routes := []discoveryRoute{{ProviderType: consts.StyleChatGPT}, {ProviderType: consts.StyleOpenAIRes, Image: true}}
	for _, style := range []string{consts.StyleOpenAI, consts.StyleOpenAIRes} {
		got := aggregateDiscovery(routes, style, modelmeta.NewManager(), models.ModelAutofillPolicy{})
		if got.Image != (style == consts.StyleOpenAIRes) {
			t.Errorf("%s: unexpected Responses image support: %t", style, got.Image)
		}
	}
}

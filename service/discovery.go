package service

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service/modelmeta"
	"gorm.io/gorm"
)

// PublicModel 只包含可以交给调用者的逻辑模型信息，不含上游 ID、配置、成本或备注。
type PublicModel struct {
	Name      string
	CreatedAt time.Time
	models.ModelDiscovery
	ToolCall, Image, StructuredOutput bool
	Chat, Responses                   bool
}

type discoveryRoute struct {
	Name             string
	CreatedAt        time.Time
	Discovery        *models.ModelDiscovery `gorm:"serializer:json"`
	PreferDirect     *bool
	ProviderType     string
	ProviderModel    string
	ProviderConfig   string
	ToolCall         bool
	Image            bool
	StructuredOutput bool
}

// 三个路由条件可以任意组合，位值同时表示冲突时的优先级。
func (r discoveryRoute) capabilityMask() int {
	mask := 0
	if r.ToolCall {
		mask |= 4
	}
	if r.Image {
		mask |= 2
	}
	if r.StructuredOutput {
		mask |= 1
	}
	return mask
}

// subscriptionAllowed 判断请求上下文对应的 API Key 是否能使用 ChatGPT 订阅模型。
// 管理员 Token 和未配置 Token 的访问只设置 AllowAllModel、没有 AuthKeyID，仍被
// 禁止；全模型 API Key（AllowAllModel=true 且 AuthKeyID 非零）与显式授权了该模型
// 的 API Key 均可访问。
func subscriptionAllowed(ctx context.Context, model string) bool {
	authKeyID, _ := ctx.Value(consts.ContextKeyAuthKeyID).(uint)
	if authKeyID == 0 {
		return false
	}
	all, ok := ctx.Value(consts.ContextKeyAllowAllModel).(bool)
	if !ok {
		return false
	}
	if all {
		return true
	}
	allowed, ok := ctx.Value(consts.ContextKeyAllowModels).([]string)
	return ok && slices.Contains(allowed, model)
}

// Both the public metadata API and the console's name-only catalog must
// filter the same live routes, including the current SIWC authorization.
func discoveryQuery(ctx context.Context, name string) (*gorm.DB, error) {
	all, ok := ctx.Value(consts.ContextKeyAllowAllModel).(bool)
	if !ok {
		return nil, errors.New("missing model authorization")
	}
	// 名称没有唯一索引。与 loadProvidersWithMeta 的 First 一致，在过滤上游
	// 之前取同名的首条存活记录，避免暴露无法路由的同名模型或产生重复游标。
	db := models.DB.WithContext(ctx)
	visible := db.Model(&models.Model{}).Select("MIN(id)").Where("name <> ''").Group("name")
	if !all {
		allowed, ok := ctx.Value(consts.ContextKeyAllowModels).([]string)
		if !ok {
			return nil, errors.New("missing allowed models")
		}
		visible = visible.Where("name IN ?", allowed)
	}
	if name != "" {
		visible = visible.Where("name = ?", name)
	}
	q := db.Model(&models.Model{}).Where("models.id IN (?)", visible).
		Where("models.id NOT IN (?)", mixedSubscriptionIDs(db)).
		Joins("JOIN model_with_providers AS mp ON mp.model_id = models.id AND mp.deleted_at IS NULL").
		Joins("JOIN providers AS p ON p.id = mp.provider_id AND p.deleted_at IS NULL").
		Where("mp.status = ?", true)
	authKeyID, _ := ctx.Value(consts.ContextKeyAuthKeyID).(uint)
	if authKeyID == 0 || chatgpt.Default == nil {
		q = q.Where("p.type <> ?", consts.StyleChatGPT)
	} else if s := chatgpt.Default.Status(); !s.CatalogAvailable() || len(s.Models) == 0 {
		q = q.Where("p.type <> ?", consts.StyleChatGPT)
	} else {
		ids := make([]string, 0, len(s.Models))
		for _, model := range s.Models {
			ids = append(ids, model.ID)
		}
		q = q.Where("(p.type <> ? OR (p.id = ? AND mp.provider_model IN ?))", consts.StyleChatGPT, s.ProviderID, ids)
	}

	return q.Order("models.display_order DESC, models.id, mp.id"), nil
}

// DiscoverModelNames builds multiple protocol menus from one snapshot, without
// reading provider configuration or computing unused capability metadata.
func DiscoverModelNames(ctx context.Context, styles ...string) (map[string][]string, error) {
	q, err := discoveryQuery(ctx, "")
	if err != nil {
		return nil, err
	}
	var routes []struct{ Name, ProviderType string }
	if err := q.Select("models.name, p.type AS provider_type").Scan(&routes).Error; err != nil {
		return nil, err
	}
	result := make(map[string][]string, len(styles))
	for _, style := range styles {
		types := ServableTypes(style)
		names := []string{}
		for _, r := range routes {
			// The public OpenAI list also includes Responses-only routes.
			if style == consts.StyleOpenAI && r.ProviderType == consts.StyleOpenAIRes {
				continue
			}
			if slices.Contains(types, r.ProviderType) && (len(names) == 0 || names[len(names)-1] != r.Name) {
				names = append(names, r.Name)
			}
		}
		result[style] = names
	}
	return result, nil
}

// DiscoverModels 与管理台 ModelsByTypes 不同：先按凭据、协议和启用状态筛选，
// 再聚合。只查本地数据库，不向上游或元数据服务发送任何请求。
func DiscoverModels(ctx context.Context, style, name string) ([]PublicModel, error) {
	q, err := discoveryQuery(ctx, name)
	if err != nil {
		return nil, err
	}
	q = q.Where("p.type IN ?", ServableTypes(style))
	// 一次查出所有启用关联。只提取匹配目录需要的 base_url，不读取凭据或采购价。
	var rows []discoveryRoute
	err = q.Select(`models.name, models.created_at, models.discovery, models.prefer_direct,
		p.type AS provider_type, mp.provider_model,
		CASE WHEN json_valid(p.config) THEN json_object('base_url',json_extract(p.config,'$.base_url')) ELSE '{}' END AS provider_config,
		COALESCE(mp.image,0) AS image, COALESCE(mp.tool_call,0) AS tool_call,
		COALESCE(mp.structured_output,0) AS structured_output`).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	var result []PublicModel
	policy := discoveryPolicy(ctx)
	for len(rows) > 0 {
		end := 1
		for end < len(rows) && rows[end].Name == rows[0].Name {
			end++
		}
		result = append(result, aggregateDiscovery(rows[:end], style, modelmeta.Default(), policy))
		rows = rows[end:]
	}
	return result, nil
}

func aggregateDiscovery(routes []discoveryRoute, style string, manager *modelmeta.Manager, policy models.ModelAutofillPolicy) PublicModel {
	first := routes[0]
	m := PublicModel{Name: first.Name, CreatedAt: first.CreatedAt}
	if first.Discovery != nil {
		m.ModelDiscovery = *first.Discovery
	}
	if m.DisplayName == "" {
		m.DisplayName = m.Name
	}
	direct := false
	for _, r := range routes {
		m.Responses = m.Responses || r.ProviderType == consts.StyleOpenAIRes || r.ProviderType == consts.StyleChatGPT
		m.Chat = m.Chat || r.ProviderType != consts.StyleOpenAIRes
		direct = direct || r.ProviderType == style
	}
	if !m.Chat {
		style = consts.StyleOpenAIRes
	}
	// 工具/图片/结构化请求先过滤能力再优先直连。只声明一条关联能同时满足
	// 的组合，优先保留 Agent 必需的工具，再考虑视觉和结构化输出。
	var best int
	anthropicStructured := true
	var directChat [8]bool
	for _, r := range routes {
		if m.Chat && r.ProviderType == consts.StyleOpenAIRes {
			continue
		}
		if style == consts.StyleAnthropic {
			// BeforerAnthropic 对 tools 同时要求 structured_output。单独的
			// output_config.format 不参与过滤，因此按默认候选池取交集。
			r.ToolCall = r.ToolCall && r.StructuredOutput
			if !direct || r.ProviderType == style || (first.PreferDirect != nil && !*first.PreferDirect) {
				anthropicStructured = anthropicStructured && r.StructuredOutput
			}
		}
		score := r.capabilityMask()
		if r.ProviderType == consts.StyleOpenAI && (first.PreferDirect == nil || *first.PreferDirect) {
			// loadProvidersWithMeta 先按请求能力过滤，再挑直连。记录有直连可用的
			// 条件组合，不能因普通文本有直连就假定工具、图片等请求也有。
			for required := range directChat {
				if required&score == required {
					directChat[required] = true
				}
			}
		}
		if score > best {
			best = score
			m.ToolCall, m.Image, m.StructuredOutput = r.ToolCall, r.Image, r.StructuredOutput
		}
	}
	if style == consts.StyleAnthropic {
		m.StructuredOutput = anthropicStructured
	}
	var entries []modelmeta.Entry
	if policy.Enabled {
		for _, r := range routes {
			// 订阅目录只确认模型身份。即使同名且 base_url 命中公共 API，
			// 也不能据此推断订阅限额或推理档位。保留管理员填写的 Discovery；
			// 未知项仍参与交集，避免借用其他候选的能力。
			if r.ProviderType == consts.StyleChatGPT {
				entries = append(entries, modelmeta.Entry{})
				continue
			}
			// Responses 不给 Chat 增添功能，但客户端仍可发未声明的请求。只有
			// 该关联能接的所有条件组合都有直连覆盖，才可忽略它的限制与协议差异。
			if m.Chat && r.ProviderType == consts.StyleOpenAIRes && directChat[r.capabilityMask()] {
				continue
			}
			e, _ := manager.LookupDiscovery(modelmeta.Query{
				ProviderType: r.ProviderType, ProviderModel: r.ProviderModel, ProviderConfig: r.ProviderConfig,
			}, policy)
			// 互转不能保证透传 PDF 文档和推理参数，不能照搬上游原生能力。
			if r.ProviderType != style {
				e.Reasoning, e.PDF = nil, nil
				e.ReasoningEfforts, e.DefaultReasoningEffort = nil, ""
			}
			entries = append(entries, e)
		}
	}
	applyDiscoveryMetadata(&m.ModelDiscovery, entries)
	return m
}

// 自动声明取所有候选（含备用）的安全交集。未知限制不能当成无限；
// 显式覆盖只针对已填写的字段，绝不从目录复制价格、上游 ID 或任意字符串。
func applyDiscoveryMetadata(d *models.ModelDiscovery, entries []modelmeta.Entry) {
	if len(entries) > 0 {
		contextLimit, outputLimit := entries[0].ContextLimit, entries[0].OutputLimit
		reasoning, pdf := entries[0].Reasoning, entries[0].PDF
		efforts := slices.Clone(entries[0].ReasoningEfforts)
		def := entries[0].DefaultReasoningEffort
		for _, e := range entries[1:] {
			contextLimit, outputLimit = min(contextLimit, e.ContextLimit), min(outputLimit, e.OutputLimit)
			reasoning, pdf = commonSupport(reasoning, e.Reasoning), commonSupport(pdf, e.PDF)
			efforts = slices.DeleteFunc(efforts, func(level string) bool {
				return !slices.Contains(e.ReasoningEfforts, level)
			})
			if def != e.DefaultReasoningEffort {
				def = ""
			}
		}
		if d.ContextLimit == 0 && contextLimit > 0 && contextLimit <= 100_000_000 {
			d.ContextLimit = contextLimit
		}
		if d.OutputLimit == 0 && outputLimit > 0 && outputLimit <= 100_000_000 {
			d.OutputLimit = outputLimit
		}
		if d.PDF == nil {
			d.PDF = pdf
		}
		if d.Reasoning == nil && len(d.ReasoningEfforts) == 0 {
			d.Reasoning = reasoning
		}
		if len(d.ReasoningEfforts) == 0 && (d.Reasoning == nil || *d.Reasoning) {
			for _, level := range efforts {
				if models.ValidReasoningEffort(level) && !slices.Contains(d.ReasoningEfforts, level) {
					d.ReasoningEfforts = append(d.ReasoningEfforts, level)
				}
			}
			if slices.Contains(d.ReasoningEfforts, def) {
				d.DefaultReasoningEffort = def
			}
		}
	}
	if len(d.ReasoningEfforts) != 0 {
		d.Reasoning = new(true)
	}
}

func commonSupport(a, b *bool) *bool {
	if (a != nil && !*a) || (b != nil && !*b) {
		return new(false)
	}
	if a == nil || b == nil {
		return nil
	}
	return new(true)
}

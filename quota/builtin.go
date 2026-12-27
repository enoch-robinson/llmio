package quota

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// BuiltinInfo 描述一个内置适配器，供前端列出可选项。
type BuiltinInfo struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	Verified       bool   `json:"verified"`
	Doc            string `json:"doc"`
	DefaultBaseURL string `json:"defaultBaseUrl"`
	DefaultPath    string `json:"defaultPath"`
	// Generic 为真表示"自定义端点"类型：必须由用户给 path 与字段映射。
	Generic bool `json:"generic"`
	// NeedsLogin 为真表示该适配器需要账号会话（env 里要填账号口令），
	// 前端据此显示不同的表单字段。
	NeedsLogin bool `json:"needsLogin"`
	// EnvKeys 是该适配器从 env 白名单读取的键，供前端提示。
	EnvKeys []string `json:"envKeys,omitempty"`
}

// 顺序即前端展示顺序：先已实测的，再未实测的，最后是通用占位。
var builtinRegistry = []BuiltinInfo{
	{
		ID: "deepseek", Label: "DeepSeek 余额", Verified: true,
		Doc:            "GET /user/balance",
		DefaultBaseURL: "https://api.deepseek.com",
		DefaultPath:    "/user/balance",
	},
	{
		ID: "moonshot", Label: "Moonshot / Kimi 余额",
		Doc:            "GET /users/me/balance",
		DefaultBaseURL: "https://api.moonshot.cn/v1",
		DefaultPath:    "/users/me/balance",
	},
	{
		ID: "scnet", Label: "国家超算 TokenPlan（登录型）",
		Doc:            "走控制台会话：RSA 加密 SSO 登录 + cookie jar。需填账号口令",
		DefaultBaseURL: "https://www.scnet.cn",
		NeedsLogin:     true,
		EnvKeys:        []string{"SCNET_USER", "SCNET_PASS"},
	},
	{
		ID: "opencode", Label: "opencode.ai 套餐（登录型）",
		Doc:            "GET /console/api/go/status。需填会话 Cookie 与 x-org-id",
		DefaultBaseURL: "https://opencode.ai",
		DefaultPath:    "/console/api/go/status",
		NeedsLogin:     true,
		EnvKeys:        []string{"OPENCODE_COOKIE", "OPENCODE_ORG_ID"},
	},
	{
		ID: "commandcode", Label: "Command Code 套餐（额度 + 订阅周期）", Verified: true,
		Doc:            "GET /alpha/billing/credits + /alpha/billing/subscriptions。Bearer API Key 鉴权",
		DefaultBaseURL: "https://api.commandcode.ai",
		DefaultPath:    commandCodeCreditsPath,
	},
	{
		ID: "custom", Label: "自定义端点（配 path + 字段映射）", Verified: true,
		Doc:            "自己填 path / 请求头，并用 itemsPath + 字段映射解析响应",
		DefaultBaseURL: "https://api.example.com",
		DefaultPath:    "/v1/usage",
		Generic:        true,
	},
}

// ListBuiltins 返回可用的内置适配器清单。
func ListBuiltins() []BuiltinInfo {
	return slices.Clone(builtinRegistry)
}

func findBuiltin(id string) (BuiltinInfo, bool) {
	for _, info := range builtinRegistry {
		if info.ID == id {
			return info, true
		}
	}
	return BuiltinInfo{}, false
}

func checkedBuiltin(id, path string) (BuiltinInfo, error) {
	info, ok := findBuiltin(id)
	if !ok {
		return BuiltinInfo{}, fmt.Errorf("未知内置适配器：%s", id)
	}
	if info.Generic && path == "" {
		return BuiltinInfo{}, fmt.Errorf("「自定义端点」类型需要填写请求路径(path)")
	}
	return info, nil
}

// BuiltinConfig 是调用内置适配器的参数。
type BuiltinConfig struct {
	BuiltinID string
	BaseURL   string
	APIKey    string
	Path      string
	Method    string
	Query     any
	Headers   map[string]any
	ItemsPath string
	Map       map[string]any
	TimeoutMs int
	// Env 是登录型适配器读取的账号/会话白名单。**不继承进程环境**。
	Env map[string]string
	// ID / Name 供占位符与诊断使用。
	ID   string
	Name string
}

// RunBuiltin 执行一次内置适配器取数。
//
// client 为 nil 时按适配器默认超时新建。登录型适配器会自建带 cookie jar 的 client。
func RunBuiltin(cfg BuiltinConfig, client *http.Client) (*HTTPAdapterResult, error) {
	info, err := checkedBuiltin(cfg.BuiltinID, cfg.Path)
	if err != nil {
		return nil, err
	}
	base := cmp.Or(cfg.BaseURL, info.DefaultBaseURL)
	cfg.Path = cmp.Or(cfg.Path, info.DefaultPath)
	switch cfg.BuiltinID {
	case "scnet":
		return runSCNet(cfg, base)
	case "opencode":
		return runOpencode(cfg, base)
	case "commandcode":
		return runCommandCode(cfg, base)
	}

	data, err := fetchJSON(joinURL(base, cfg.Path, cfg.Query), cfg.APIKey, cfg.Headers, httpTimeout(cfg.TimeoutMs), client)
	if err != nil {
		return nil, err
	}

	// custom 没有自带解析；内置类型也允许显式映射覆盖官方结构。
	if info.Generic || cfg.ItemsPath != "" || len(cfg.Map) > 0 {
		return mappedResult(data, HTTPAdapterConfig{ItemsPath: cfg.ItemsPath, Map: cfg.Map})
	}
	items, err := parseBuiltin(cfg.BuiltinID, data)
	if err != nil {
		return nil, err
	}
	return &HTTPAdapterResult{Items: items, Raw: data}, nil
}

// parseBuiltin 是各内置适配器自己的响应解析。
//
// 产出的是**契约行**（map），不是归一后的 Item——归一只在契约那一层做。
func parseBuiltin(id string, data any) ([]map[string]any, error) {
	switch id {
	case "deepseek":
		return parseDeepseek(data)
	case "moonshot":
		return parseMoonshot(data)
	}
	// 注意：custom 永远不会走到这里——它在 RunBuiltin 里已被通用映射分支拦下。
	return nil, fmt.Errorf("内置适配器 %s 没有解析实现", id)
}

func balanceRow(id, label, currency string, amount any, extra map[string]any) map[string]any {
	status := StatusExhausted
	if n := toFloat(amount); n != nil && *n > 0 {
		status = StatusOK
	}
	return map[string]any{
		"id":        id,
		"label":     label,
		"unit":      currency,
		"window":    string(WindowTotal),
		"format":    "{remaining} {unit}",
		"status":    string(status),
		"extra":     extra,
		"remaining": amount,
	}
}

func parseDeepseek(data any) ([]map[string]any, error) {
	root, ok := data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("DeepSeek 余额响应不是对象")
	}
	available, _ := root["is_available"].(bool)
	infos, _ := root["balance_infos"].([]any)

	if len(infos) == 0 {
		// 没有余额明细时，至少把「账户是否可用」报出来——
		// 不可用是明确信号（欠费/停用），比空列表有用。
		row := map[string]any{
			"id": "available", "label": "账户可用", "unit": "", "window": "total",
			"extra": map[string]any{"isAvailable": available},
		}
		if available {
			row["status"] = string(StatusUnknown)
		} else {
			// 不可用即余额为 0，给一个明确的数值而不是"未知"
			row["remaining"] = float64(0)
			row["status"] = string(StatusExhausted)
		}
		return []map[string]any{row}, nil
	}

	out := make([]map[string]any, 0, len(infos))
	for _, b := range records(infos) {
		currency := toStr(b["currency"])
		extra := map[string]any{
			"granted":     b["granted_balance"],
			"toppedUp":    b["topped_up_balance"],
			"isAvailable": available,
		}
		out = append(out, balanceRow("balance-"+currency, fmt.Sprintf("余额 (%s)", currency), currency, b["total_balance"], extra))
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("DeepSeek 响应里的 balance_infos 没有可用条目")
	}
	return out, nil
}

func parseMoonshot(data any) ([]map[string]any, error) {
	root, ok := data.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("Moonshot 余额响应不是对象")
	}
	// 有的部署直接给顶层，有的包一层 data
	d := root
	if inner, ok := root["data"].(map[string]any); ok {
		d = inner
	}

	total := firstPresent(d, "available_balance", "availableBalance")
	if total == nil {
		return nil, fmt.Errorf("Moonshot 响应里没有 available_balance")
	}
	extra := map[string]any{"voucher": d["voucher_balance"], "cash": d["cash_balance"]}
	return []map[string]any{balanceRow("balance", "账户余额", string(UnitCNY), total, extra)}, nil
}

type meterWindow struct {
	key    string
	window Window
}

func (m meterWindow) row(used, total *float64) map[string]any {
	if used == nil && total == nil {
		return nil
	}
	row := map[string]any{
		"id":    m.key,
		"label": WindowLabel(m.window) + "限额",
	}
	if used != nil {
		row["used"] = *used
	}
	if total != nil {
		row["total"] = *total
	}
	return row
}

// joinURL 拼接 base 与 path，并附上 query。
//
// query 允许对象或字符串：对象转成 URL 查询串（跳过空值），
// 字符串去掉前导 ? 后原样附加。与前端配置的两种写法对应。
func joinURL(base, path string, query any) string {
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u := strings.TrimSuffix(base, "/") + path

	qs := ""
	switch q := query.(type) {
	case map[string]any:
		vals := url.Values{}
		for key, value := range q {
			if v := toStr(value); v != "" {
				vals.Set(key, v)
			}
		}
		qs = vals.Encode()
	case string:
		qs = strings.TrimPrefix(q, "?")
	}
	if qs == "" {
		return u
	}
	if strings.Contains(u, "?") {
		return u + "&" + qs
	}
	return u + "?" + qs
}

// fetchJSON 拉一个 JSON 端点。失败时错误里带上响应片段。
func fetchJSON(u, apiKey string, headers map[string]any, timeout time.Duration, client *http.Client) (any, error) {
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("构造请求失败: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	for k, v := range headers {
		req.Header.Set(k, Fill(toStrForHeader(v), HTTPAdapterVars{APIKey: apiKey}))
	}

	if timeout <= 0 {
		timeout = DefaultHTTPTimeout
	}
	res, err := sendRequest(req, client, timeout)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	return readJSONResponse(res)
}

// formEncode 构造 application/x-www-form-urlencoded 请求体。
// 值按传入顺序写出，不排序——登录表单的字段顺序与原实现保持一致。
func formEncode(pairs [][2]string) io.Reader {
	var b bytes.Buffer
	for i, p := range pairs {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(url.QueryEscape(p[0]))
		b.WriteByte('=')
		b.WriteString(url.QueryEscape(p[1]))
	}
	return &b
}

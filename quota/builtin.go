package quota

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// BuiltinInfo 描述一个内置适配器，供前端列出可选项。
type BuiltinInfo struct {
	ID             string `json:"id"`
	Label          string `json:"label"`
	Verified       bool   `json:"verified"`
	Doc            string `json:"doc"`
	DefaultBaseURL string `json:"defaultBaseUrl"`
	DefaultPath    string `json:"defaultPath"`
	// Generic 为真表示自定义端点：必须提供 path，字段映射可选。
	Generic bool `json:"generic"`
	// NeedsLogin 为真表示该适配器需要账号会话（env 里要填账号口令），
	// 前端据此显示不同的表单字段。
	NeedsLogin bool `json:"needsLogin"`
	// EnvKeys 是该适配器从 env 白名单读取的键，供前端提示。
	EnvKeys []string `json:"envKeys,omitempty"`
}

type builtinRunner func(BuiltinConfig, *http.Client) (*HTTPAdapterResult, error)

type builtinAdapter struct {
	BuiltinInfo
	run builtinRunner
}

// 展示、保存校验与执行使用同一份注册表，顺序即前端展示顺序。
var builtinRegistry = []builtinAdapter{
	{
		BuiltinInfo: BuiltinInfo{
			ID: "deepseek", Label: "DeepSeek 余额", Verified: true,
			Doc:            "GET /user/balance",
			DefaultBaseURL: "https://api.deepseek.com",
			DefaultPath:    "/user/balance",
		},
		run: jsonEndpoint(parseDeepseek),
	},
	{
		BuiltinInfo: BuiltinInfo{
			ID: "moonshot", Label: "Moonshot / Kimi 余额",
			Doc:            "GET /users/me/balance",
			DefaultBaseURL: "https://api.moonshot.cn/v1",
			DefaultPath:    "/users/me/balance",
		},
		run: jsonEndpoint(parseMoonshot),
	},
	{
		BuiltinInfo: BuiltinInfo{
			ID: "scnet", Label: "国家超算 TokenPlan（登录型）",
			Doc:            "走控制台会话：RSA 加密 SSO 登录 + cookie jar。需填账号口令",
			DefaultBaseURL: "https://www.scnet.cn",
			NeedsLogin:     true,
			EnvKeys:        []string{"SCNET_USER", "SCNET_PASS"},
		},
		run: runSCNet,
	},
	{
		BuiltinInfo: BuiltinInfo{
			ID: "opencode", Label: "opencode.ai 套餐（登录型）",
			Doc:            "GET /console/api/go/status。需填会话 Cookie 与 x-org-id",
			DefaultBaseURL: "https://opencode.ai",
			DefaultPath:    "/console/api/go/status",
			NeedsLogin:     true,
			EnvKeys:        []string{"OPENCODE_COOKIE", "OPENCODE_ORG_ID"},
		},
		run: runOpencode,
	},
	{
		BuiltinInfo: BuiltinInfo{
			ID: "commandcode", Label: "Command Code 套餐（额度 + 订阅周期）", Verified: true,
			Doc:            "GET /alpha/billing/credits + /alpha/billing/subscriptions。Bearer API Key 鉴权",
			DefaultBaseURL: "https://api.commandcode.ai",
			DefaultPath:    commandCodeCreditsPath,
		},
		run: runCommandCode,
	},
	{
		BuiltinInfo: BuiltinInfo{
			ID: "custom", Label: "自定义端点（配 path + 字段映射）", Verified: true,
			Doc:            "自己填 path / 请求头，并用 itemsPath + 字段映射解析响应",
			DefaultBaseURL: "https://api.example.com",
			DefaultPath:    "/v1/usage",
			Generic:        true,
		},
		run: jsonEndpoint(nil),
	},
}

// ListBuiltins 返回可用的内置适配器清单。
func ListBuiltins() []BuiltinInfo {
	list := make([]BuiltinInfo, len(builtinRegistry))
	for i, adapter := range builtinRegistry {
		list[i] = adapter.BuiltinInfo
	}
	return list
}

func checkedBuiltin(id, path string) (builtinAdapter, error) {
	for _, adapter := range builtinRegistry {
		if adapter.ID != id {
			continue
		}
		if adapter.Generic && path == "" {
			return builtinAdapter{}, fmt.Errorf("「自定义端点」类型需要填写请求路径(path)")
		}
		return adapter, nil
	}
	return builtinAdapter{}, fmt.Errorf("未知内置适配器：%s", id)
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
// 普通 JSON 端点可传入 client。登录型与多端点适配器自行管理 client。
func RunBuiltin(cfg BuiltinConfig, client *http.Client) (*HTTPAdapterResult, error) {
	adapter, err := checkedBuiltin(cfg.BuiltinID, cfg.Path)
	if err != nil {
		return nil, err
	}
	cfg.BaseURL = cmp.Or(cfg.BaseURL, adapter.DefaultBaseURL)
	cfg.Path = cmp.Or(cfg.Path, adapter.DefaultPath)
	return adapter.run(cfg, client)
}

// 单端点允许显式映射覆盖默认解析；custom 始终使用映射。
func jsonEndpoint(parse func(any) ([]map[string]any, error)) builtinRunner {
	return func(cfg BuiltinConfig, client *http.Client) (*HTTPAdapterResult, error) {
		data, err := cfg.fetchJSON(client)
		if err != nil {
			return nil, err
		}
		if parse == nil || cfg.ItemsPath != "" || len(cfg.Map) > 0 {
			return mappedResult(data, HTTPAdapterConfig{ItemsPath: cfg.ItemsPath, Map: cfg.Map})
		}
		items, err := parse(data)
		if err != nil {
			return nil, err
		}
		return &HTTPAdapterResult{Items: items, Raw: data}, nil
	}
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

type meterReading struct {
	used, total *float64
	resetAt     any
	exceeded    bool
}

// 按协议顺序取窗口，缺失值不补零。原始行的 window 类型由适配器保留。
func meterRows[W ~string](
	meters map[string]any, keys []string, unit Unit, format string,
	read func(map[string]any) meterReading,
) []map[string]any {
	rows := make([]map[string]any, 0, len(keys))
	for _, key := range keys {
		fields, _ := meters[key].(map[string]any)
		m := read(fields)
		if m.used == nil && m.total == nil {
			continue
		}
		window := NormalizeWindow(key)
		row := map[string]any{
			"id":      key,
			"label":   WindowLabel(window) + "限额",
			"window":  W(window),
			"unit":    string(unit),
			"format":  format,
			"resetAt": m.resetAt,
		}
		if m.used != nil {
			row["used"] = *m.used
		}
		if m.total != nil {
			row["total"] = *m.total
		}
		if m.exceeded {
			row["status"] = string(StatusExhausted)
		}
		rows = append(rows, row)
	}
	return rows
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

// 内置端点允许自定义头覆盖 Bearer，插值只提供 apiKey。
func (cfg BuiltinConfig) fetchJSON(client *http.Client) (any, error) {
	req, err := newRequest(http.MethodGet, joinURL(cfg.BaseURL, cfg.Path, cfg.Query), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if cfg.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+cfg.APIKey)
	}
	for k, v := range cfg.Headers {
		req.Header.Set(k, Fill(toStrForHeader(v), HTTPAdapterVars{APIKey: cfg.APIKey}))
	}
	return requestJSON(client, req, httpTimeout(cfg.TimeoutMs, DefaultHTTPTimeout))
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

package models

import (
	"net/http"
	"time"

	"github.com/atopos31/llmio/consts"
	"gorm.io/gorm"
)

type Provider struct {
	gorm.Model
	Name         string
	Type         string
	Config       string
	Console      string // 控制台地址
	Proxy        string // HTTP 代理地址
	ErrorMatcher string // 响应体错误识别规则，多行或分号分隔 sample
}

type AnthropicConfig struct {
	BaseUrl string `json:"base_url"`
	ApiKey  string `json:"api_key"`
	Version string `json:"version"`
}

// ModelDiscovery 是模型面向客户端的公开元数据，与内部备注（Remark）和采购成本
// （ModelWithProvider 的计价字段）分开保存，避免内部信息被模型发现接口直接带出。
//
// 单位约定：
//   - ContextLimit / OutputLimit 单位是 token，0 表示未提供；
//   - InputPrice / OutputPrice / CacheReadPrice 单位是 USD / 百万 token，
//     仅表示显式对外报价，nil 表示未提供，指针指向 0 表示明确免费；
//   - Reasoning nil 表示未知，false 表示明确不支持。
//
// 字符串字段限制在管理端写入时校验，JSON 使用 snake_case，空的可选项省略。
type ModelDiscovery struct {
	DisplayName            string   `json:"display_name,omitempty"`
	Description            string   `json:"description,omitempty"`
	ContextLimit           int      `json:"context_limit,omitempty"`
	OutputLimit            int      `json:"output_limit,omitempty"`
	Reasoning              *bool    `json:"reasoning,omitempty"`
	ReasoningEfforts       []string `json:"reasoning_efforts,omitempty"`
	DefaultReasoningEffort string   `json:"default_reasoning_effort,omitempty"`
	PDF                    *bool    `json:"supports_pdf_input,omitempty"`
	InputPrice             *float64 `json:"input_price,omitempty"`
	OutputPrice            *float64 `json:"output_price,omitempty"`
	CacheReadPrice         *float64 `json:"cache_read_price,omitempty"`
}

// ValidReasoningEffort is the allowlist for both administrator input and external catalogs.
func ValidReasoningEffort(value string) bool {
	switch value {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	}
	return false
}

type Model struct {
	gorm.Model
	Name         string
	Remark       string
	MaxRetry     int    // 重试次数限制
	TimeOut      int    // 超时时间 单位秒
	Strategy     string // 负载均衡策略 默认 lottery
	Breaker      *bool  // 是否开启熔断
	DisplayOrder int    // 模型展示顺序，值越大越靠前
	// PreferDirect 优先匹配相同协议：候选池里先挑说客户端协议的提供商，一个都没有
	// 才退回可转换的那些。关掉则整池按权重摇（见 service.poolFor）。
	// 未指定时默认开启。
	PreferDirect *bool
	// Discovery 是可选的公开模型元数据。nil 表示未配置，{} 表示清空全部可选项。
	Discovery *ModelDiscovery `gorm:"serializer:json" json:"discovery,omitempty"`
}

type ModelWithProvider struct {
	gorm.Model
	ModelID          uint
	ProviderModel    string
	ProviderID       uint
	ToolCall         *bool // 能否接受带有工具调用的请求
	StructuredOutput *bool // 能否接受带有结构化输出的请求
	Image            *bool // 能否接受带有图片的请求(视觉)
	WithHeader       *bool // 是否透传header
	Status           *bool // 是否启用
	// Backup 是否为备用关联：不参与日常轮询，仅当主关联在本请求内全部不可用后接管。
	Backup             *bool
	TierPolicy         string            `gorm:"not null;default:''"` // 空值与 client 等价，老关联不主动加速
	FastFallback       bool              `gorm:"not null;default:false"`
	CacheSessionPolicy string            `gorm:"not null;default:'passthrough'"`
	CustomerHeaders    map[string]string `gorm:"serializer:json"` // 自定义headers
	ExtraBody          map[string]any    `gorm:"serializer:json"` // 额外请求体参数
	Weight             int
	InputPrice         *float64
	CacheReadPrice     *float64
	OutputPrice        *float64
	Currency           string
	// Peak 这一条关联的峰谷计费条款，nil 表示没配（按基础价计费）。
	//
	// 与三档单价同处一行是刻意的：乘数就是乘在它们上面的，
	// 拆到别处就会出现"价格改了、条款还指着旧的那套"的可能。
	Peak *PeakTerms `gorm:"serializer:json"`
}

// ChatLog 请求日志，分析聚合的事实表。
//
// 刻意不内嵌 gorm.Model：created_at 需要参与复合索引，内嵌结构的字段无法单独
// 打标签；字段集合与 gorm.Model 等价，对外访问与 JSON 形态不变。
// 索引按聚合的实际查询形态设计：created_at（范围/排序，标签必须留住）、
// (status, created_at)、(auth_key_id, created_at)、(name, created_at)、
// (provider_name, created_at)、(provider_model, created_at)、(user_agent, created_at)。
type ChatLog struct {
	ID        uint      `gorm:"primarykey"`
	CreatedAt time.Time `gorm:"index;index:idx_chat_logs_status_created,priority:2;index:idx_chat_logs_key_created,priority:2;index:idx_chat_logs_name_created,priority:2;index:idx_chat_logs_provider_name_created,priority:2;index:idx_chat_logs_provider_model_created,priority:2;index:idx_chat_logs_ua_created,priority:2"`
	UpdatedAt time.Time
	// DeletedAt 故意不建索引：chat_logs 的每一条
	// 删除路径都是 Unscoped 硬删除（定时清理、按 id 清理），这一列恒为 NULL。
	// 那条索引命中整张表，却因为"看起来选择性很高"永远排在查询计划器首选，
	// 把按时间窗取数的那类查询从索引范围扫描逼成全表扫 + 临时 B 树排序。
	DeletedAt gorm.DeletedAt

	// 复合索引的最左前缀已覆盖单列等值查询。
	Name          string `gorm:"index:idx_chat_logs_name_created,priority:1"`
	TraceID       string `gorm:"index"`
	ProviderModel string `gorm:"index:idx_chat_logs_provider_model_created,priority:1"`
	ProviderName  string `gorm:"index:idx_chat_logs_provider_name_created,priority:1"`
	Status        string `gorm:"index:idx_chat_logs_status_created,priority:1"` // error or success
	Style         string // 类型（客户端协议）
	// UpstreamStyle 实际使用的上游协议。直连时与 Style 相同；不同即说明这次转发经过了
	// 一层协议翻译（见 service/bridge.go）。
	UpstreamStyle string `gorm:"index" json:"upstream_style,omitempty"`
	// BridgeNotes 这次协议翻译"改了什么"，逗号分隔的短码（见 bridge.Note）。
	// 只作排查用：丢了哪个参数、补了什么默认值，客户端从响应里看不出来，这里留个线索。
	BridgeNotes string `json:"bridge_notes,omitempty"`
	UserAgent   string `gorm:"index:idx_chat_logs_ua_created,priority:1"` // 用户代理
	RemoteIP    string // 访问ip
	AuthKeyID   uint   `gorm:"index:idx_chat_logs_key_created,priority:1"` // 使用的AuthKey ID
	SessionID   string `gorm:"index"`                                      // 请求体中的session_id
	ChatIO      bool   // 是否开启IO记录
	// Backup 本次响应由备用关联提供：主关联在本请求内全部失败出局后降级接管。
	Backup bool

	Error          string        // if status is error, this field will be set
	Retry          int           // 重试次数
	ProxyTime      time.Duration // 代理耗时
	FirstChunkTime time.Duration // 首个chunk耗时
	ChunkTime      time.Duration // chunk耗时
	Tps            float64
	Size           int // 响应大小 字节
	Usage
	InputPrice     float64 `json:"input_price"`
	CacheReadPrice float64 `json:"cache_read_price"`
	OutputPrice    float64 `json:"output_price"`
	Currency       string  `json:"currency"`
	// PeakPeriod 记录本条请求命中的计费时段名，空表示按基础价计费。
	// 只作展示与排查用——价格本身已按实际生效值快照到上面三个字段，
	// 因此成本计算不依赖本字段，改了时段配置也不会影响历史成本。
	PeakPeriod string `json:"peak_period,omitempty"`
}

func (l ChatLog) WithError(err error) ChatLog {
	l.Error = err.Error()
	l.Status = consts.StatusError
	return l
}

type Usage struct {
	PromptTokens        int64               `json:"prompt_tokens"`
	CompletionTokens    int64               `json:"completion_tokens"`
	TotalTokens         int64               `json:"total_tokens"`
	PromptTokensDetails PromptTokensDetails `json:"prompt_tokens_details" gorm:"serializer:json"`
}

type PromptTokensDetails struct {
	CachedTokens            int64                `json:"cached_tokens"`
	AudioTokens             int64                `json:"audio_tokens"`
	CacheUnreported         bool                 `json:"cache_unreported,omitempty"`
	CacheInvalid            bool                 `json:"cache_invalid,omitempty"`
	StreamTerminal          string               `json:"stream_terminal,omitempty"`
	ResponsesDiagnostic     *ResponsesDiagnostic `json:"responses_diagnostic,omitempty"`
	CacheWriteTokens        *int64               `json:"cache_write_tokens,omitempty"`
	CacheWriteTokensDetails *struct {
		TTL30mTokens *int64 `json:"ttl_30m_tokens,omitempty"`
		TTL12hTokens *int64 `json:"ttl_12h_tokens,omitempty"`
	} `json:"cache_write_tokens_details,omitempty"`
	CacheDiagnostic *CacheDiagnostic `json:"cache_diagnostic,omitempty"`
}

type ChatIO struct {
	gorm.Model
	LogId uint `gorm:"index"`
	// Input 是请求体。它是三列里唯一走**块表**的（见 docs/db-compression-phase0.md
	// 与 models/body.go），因为只有它带着 97% 的跨行重复。
	//
	// `type:text` 与 OutputUnion 同理，保持 TEXT 亲和性。
	// 钉的是 TEXT，但帧按 BLOB 落进去——SQLite 的列亲和性只转换 TEXT↔数字，
	// 不碰 BLOB，所以 `typeof(input)` 仍然分得清明文与帧。
	Input BodyBytes `gorm:"type:text"`
	// SkipCompress 只对**这一次写入**生效：压不动或撞锁时退回明文存储。
	//
	// 它不是数据库列（gorm:"-"），也不参与读路径——读只认帧头。存在的理由是
	// "压缩是优化，IO 记录是观测"：线上并发写把库锁住时，入块表失败被当成整条
	// 记录失败，结果成功的聊天请求被标成 error；撞锁时退回明文重写一次，
	// 代价是多占几百 KB，换的是这条 IO 记录还在、请求状态不撒谎。
	SkipCompress bool `gorm:"-" json:"-"`
	OutputUnion
}

// OutputUnion 是响应体的两种形态，互斥（见 service/process.go）。
//
// 两列都走 compress 序列化器：库里存压缩帧，Go 侧仍是 string / []string，
// 前端契约（OfStringArray 必须是真数组）完全不受影响。
//
// `type:text` 固定列类型，明文和 BLOB 帧可共存。
// 详见 docs/db-compression-safety.md §1.1 C1。
type OutputUnion struct {
	OfString      string   `gorm:"type:text;serializer:compress"`
	OfStringArray []string `gorm:"type:text;serializer:compress"`
}

type ReqMeta struct {
	UserAgent string // 用户代理
	RemoteIP  string // 访问ip
	Header    http.Header
}

type AuthKey struct {
	gorm.Model
	Name       string // 项目名称
	Key        string
	Status     *bool      // 是否启用
	IOLog      *bool      // 是否记录IO
	AllowAll   *bool      // 是否允许所有模型
	Models     []string   `gorm:"serializer:json"` // 允许的模型列表
	ExpiresAt  *time.Time // nil=永不过期，有值=具体过期时间
	UsageCount int64      // 使用次数统计
	LastUsedAt *time.Time // 最后使用时间
}

// Package modelmeta 从公开的聚合模型数据库取「模型能力」与「每百万 token 价格」，
// 为「模型 × 上游」关联弹窗生成预填建议，也为对外模型发现提供只读的能力快照。
//
// 这个包**只读**：它产出的建议由前端预填进表单，保存路径完全沿用既有的
// Create/UpdateModelProvider，不做任何服务端补值（§4.2）。
package modelmeta

import (
	"cmp"
	"context"
	"errors"
	"iter"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

const (
	SourceVercel      = consts.ModelMetaSourceVercel
	SourceHuggingFace = consts.ModelMetaSourceHuggingFace
	SourceModelsDev   = consts.ModelMetaSourceModelsDev
	SourceLiteLLM     = consts.ModelMetaSourceLiteLLM
)

// 两个只在官方主机精确匹配时才查询的来源主机。
const (
	vercelOfficialHost      = "ai-gateway.vercel.sh"
	huggingFaceOfficialHost = "router.huggingface.co"
)

var sourceOfficialHosts = map[string]string{
	SourceVercel:      vercelOfficialHost,
	SourceHuggingFace: huggingFaceOfficialHost,
}

func isOfficialHostSource(name string) bool {
	_, ok := sourceOfficialHosts[name]
	return ok
}

func eligibleSources(policy models.ModelAutofillPolicy, host string) []string {
	names := normalizePolicy(policy).Sources
	return slices.DeleteFunc(names, func(name string) bool {
		required := sourceOfficialHosts[name]
		return required != "" && required != host
	})
}

// DefaultSources 是按序尝试的来源。策略里 Sources 留空时用它。
var DefaultSources = consts.ModelMetaDefaultSources

const DefaultTTL = 24 * time.Hour

// ErrCatalogPreparing 表示没有可用快照，首次抓取或重试已在后台进行。
var ErrCatalogPreparing = errors.New("model metadata catalog is being prepared")

// ErrUnknownSource 表示策略里写了这个包不认识的来源名。
var ErrUnknownSource = errors.New("unknown model metadata source")

// Entry 的布尔能力和价格为 nil 时表示来源未提供，不等于 false 或免费。
type Entry struct {
	Source       string
	Provider     string // 源内的上游 id（models.dev 的顶层键 / LiteLLM 的 litellm_provider）
	ProviderName string
	Model        string // 源内的模型 id，原样保留
	// Status 是源标出的生命周期："" / "deprecated" / "beta"。
	Status string

	ToolCall         *bool
	StructuredOutput *bool
	Image            *bool
	Reasoning        *bool
	PDF              *bool

	// ReasoningEfforts / DefaultReasoningEffort 只在源明确给出支持等级/默认值时
	// 才有值；缺失或空列表保持 nil / ""，不能从模型名或类型猜测。
	ReasoningEfforts       []string
	DefaultReasoningEffort string

	InputPrice     *float64
	CacheReadPrice *float64
	OutputPrice    *float64
	Currency       string

	// ContextLimit / OutputLimit 用于候选提示及模型发现。0 表示未知，
	// 只有可信的上游和模型匹配才能作为自动声明的依据。
	ContextLimit int
	OutputLimit  int

	// PriceReferenceOnly 表示这个条目的价格只能作参考，不应被静默当作
	// 可直接填写的确定性价格（例如复杂分档计费，或多渠道报价不一致）。
	PriceReferenceOnly bool
}

type indexHit struct {
	idx  int
	rule string
	// 尾名别名可能跨命名空间歧义或丢掉计费后缀。
	// 去掉 LiteLLM 冗余的 `<provider>/` 前缀、仍保留完整 vendor/model 的
	// 别名不算弱匹配。
	weak bool
}

// Catalog 是一次抓取结果建成的内存索引。查询只读它，不再碰网络。
type Catalog struct {
	Source    string
	FetchedAt time.Time
	// EntryCount 是条数，用于日志与测试断言。
	EntryCount int

	entries []Entry
	// 完整模型优先。别名只进小写索引，完整 ID 不同的别名冲突记为 -1。
	exact map[string]map[string]indexHit
	lower map[string]map[string]indexHit
	// byModel 是**跨上游**的索引，键是完整归一化后的模型 id（canonicalID）。
	// 只有在已对齐的上游里找不到时才查它，用来产出候选而非可填写值（§3.4.2）。
	byModel        map[string][]int
	providerNames  map[string]string
	providerByURL  map[string]string
	providerByHost map[string]string
	// providerStyle 是上游 id -> llmio 协议风格，只用于跨上游候选的排序。
	// 折不出来就没有这个键（不是空串键）。
	providerStyle map[string]string

	// fullIDOnly 表示这个目录只接受原始完整模型 id，不做尾名别名、
	// 后缀/日期/点横线等归一化。新官方目录用它避免跨命名空间尾名碰撞。
	fullIDOnly bool
}

// ProviderInfo 是源在模型条目之外提供的上游信息。
type ProviderInfo struct {
	API string // base_url
	Npm string // SDK 包名，用来折出协议风格
}

// Source 一个可查询的模型元数据来源。
type Source interface {
	Name() string
	Fetch(ctx context.Context) (*Catalog, error)
}

func NewCatalog(source string, fetchedAt time.Time, entries []Entry, infos map[string]ProviderInfo) *Catalog {
	c := &Catalog{
		Source:         source,
		FetchedAt:      fetchedAt,
		EntryCount:     len(entries),
		entries:        entries,
		exact:          make(map[string]map[string]indexHit, 64),
		lower:          make(map[string]map[string]indexHit, 64),
		byModel:        make(map[string][]int, len(entries)),
		providerNames:  make(map[string]string, 64),
		providerByURL:  make(map[string]string, 64),
		providerByHost: make(map[string]string, 64),
		providerStyle:  make(map[string]string, 64),
		fullIDOnly:     isOfficialHostSource(source),
	}
	for i, e := range entries {
		hit := indexHit{idx: i}
		if c.exact[e.Provider] == nil {
			c.exact[e.Provider] = make(map[string]indexHit)
			c.lower[e.Provider] = make(map[string]indexHit)
		}
		// 全名优先：先写进索引的不会被别名顶掉。
		putIfAbsent(c.exact[e.Provider], e.Model, hit)
		putIfAbsent(c.lower[e.Provider], lowerID(e.Model), hit)

		canon := canonicalID(e.Model)
		c.byModel[canon] = append(c.byModel[canon], i)

		if e.ProviderName != "" && c.providerNames[e.Provider] == "" {
			c.providerNames[e.Provider] = e.ProviderName
		}
	}
	if !c.fullIDOnly {
		for i, e := range entries {
			tail := pathTail(e.Model)
			if tail != e.Model {
				c.addAlias(i, tail, true)
			}
			if rest, ok := strings.CutPrefix(e.Model, e.Provider+"/"); ok && rest != tail {
				c.addAlias(i, rest, false)
			}
		}
	}

	for id, info := range infos {
		if u := normalizeURL(info.API); u != "" && preferProvider(c.providerByURL[u], id) {
			c.providerByURL[u] = id
		}
		if h := hostOf(info.API); h != "" && preferProvider(c.providerByHost[h], id) {
			c.providerByHost[h] = id
		}
		if s := npmStyle(info.Npm); s != "" {
			c.providerStyle[id] = s
		}
	}
	return c
}

func (c *Catalog) addAlias(idx int, alias string, weak bool) {
	if alias == "" {
		return
	}
	e := c.entries[idx]
	if key := canonicalID(alias); key != canonicalID(e.Model) {
		c.byModel[key] = append(c.byModel[key], idx)
	}
	if e.Provider == "" {
		return
	}
	index, key := c.lower[e.Provider], lowerID(alias)
	prev, exists := index[key]
	if !exists {
		index[key] = indexHit{idx: idx, rule: RuleIDPrefix, weak: weak}
	} else if prev.rule == RuleIDPrefix && lowerID(c.entries[prev.idx].Model) != lowerID(e.Model) {
		index[key] = indexHit{idx: -1}
	}
}

func putIfAbsent(m map[string]indexHit, key string, hit indexHit) {
	if key == "" {
		return
	}
	if _, ok := m[key]; !ok {
		m[key] = hit
	}
}

// 同一主机的基名优先于 -coding-plan 变体，同长按字典序，避免依赖 map 迭代顺序。
func preferProvider(current, candidate string) bool {
	if current == "" || candidate == "" {
		return candidate != ""
	}
	if len(candidate) != len(current) {
		return len(candidate) < len(current)
	}
	return candidate < current
}

func (c *Catalog) providerName(id string) string {
	return cmp.Or(c.providerNames[id], id)
}

type catalogState struct {
	source   Source
	cat      *Catalog
	lastErr  error
	inflight bool
}

type Manager struct {
	sources map[string]*catalogState
	ttl     time.Duration
	now     func() time.Time
	mu      sync.Mutex
}

func NewManager(sources ...Source) *Manager {
	if len(sources) == 0 {
		client := defaultHTTPClient()
		for name := range endpoints {
			sources = append(sources, remoteSource{name, client})
		}
	}
	m := &Manager{
		sources: make(map[string]*catalogState, len(sources)),
		ttl:     DefaultTTL,
		now:     time.Now,
	}
	for _, src := range sources {
		m.sources[src.Name()] = &catalogState{source: src}
	}
	return m
}

var (
	defaultOnce    sync.Once
	defaultManager *Manager
)

// Default 返回进程级的管理器。抓取结果在进程内共享，不随请求走。
func Default() *Manager {
	defaultOnce.Do(func() { defaultManager = NewManager() })
	return defaultManager
}

// Catalog 优先返回已有快照；陈旧或缺失时在后台刷新，不阻塞查询。
func (m *Manager) Catalog(ctx context.Context, name string) (*Catalog, error) {
	cat, _, err := m.load(name)
	return cat, err
}

func (m *Manager) load(name string) (cat *Catalog, cold bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.sources[name]
	if state == nil || state.source == nil {
		return nil, false, ErrUnknownSource
	}
	if !state.inflight && (state.cat == nil || m.now().Sub(state.cat.FetchedAt) >= m.ttl) {
		state.inflight = true
		go m.refreshBackground(name, state)
	}
	if state.cat == nil {
		return nil, state.lastErr == nil, ErrCatalogPreparing
	}
	return state.cat, false, nil
}

func (m *Manager) refreshBackground(name string, state *catalogState) {
	defer func() {
		m.mu.Lock()
		state.inflight = false
		m.mu.Unlock()
	}()
	if _, err := m.Refresh(context.Background(), name); err != nil {
		slog.Warn("modelmeta: 后台抓取失败", "source", name, "error", err)
	}
}

// Refresh 同步抓一次并写进缓存。抓失败时保留上一次成功的缓存并记下错误。
func (m *Manager) Refresh(ctx context.Context, name string) (*Catalog, error) {
	m.mu.Lock()
	state := m.sources[name]
	m.mu.Unlock()
	if state == nil || state.source == nil {
		return nil, ErrUnknownSource
	}
	cat, err := state.source.Fetch(ctx)
	m.mu.Lock()
	state.lastErr = err
	if err == nil {
		state.cat = cat
	} else {
		cat = state.cat
	}
	m.mu.Unlock()
	if err != nil && cat != nil {
		slog.Warn("modelmeta: 抓取失败，沿用上次成功的缓存",
			"source", name, "cached_at", cat.FetchedAt, "error", err)
	}
	return cat, err
}

func (m *Manager) Invalidate(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if state := m.sources[name]; state != nil && state.source != nil {
		state.cat = nil
	} else {
		delete(m.sources, name)
	}
}

func (m *Manager) SetCatalog(cat *Catalog) {
	if cat == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if state := m.sources[cat.Source]; state != nil {
		state.cat = cat
	} else {
		m.sources[cat.Source] = &catalogState{cat: cat}
	}
}

type catalogRead struct {
	cat      *Catalog
	fallback bool
	wait     bool
}

func (m *Manager) catalogs(policy models.ModelAutofillPolicy, host string) iter.Seq[catalogRead] {
	return func(yield func(catalogRead) bool) {
		fallback := false
		for _, name := range eligibleSources(policy, host) {
			official := isOfficialHostSource(name)
			cat, cold, err := m.load(name)
			if err == ErrUnknownSource && !official {
				continue
			}
			if !yield(catalogRead{cat: cat, fallback: fallback, wait: official && cold}) {
				return
			}
			fallback = fallback || official
		}
	}
}

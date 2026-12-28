package service

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/atopos31/llmio/quota"
)

// 即便刷新间隔调到 1 秒，也不该每秒去打一遍所有上游。
const MinCacheTTL = 10 * time.Second

const (
	defaultHTTPTimeout   = 20 * time.Second
	defaultScriptTimeout = 30 * time.Second
)

type SourceResult struct {
	ID        string               `json:"id"`
	Name      string               `json:"name"`
	Type      quota.DataSourceType `json:"type"`
	Enabled   bool                 `json:"enabled"`
	Note      string               `json:"note,omitempty"`
	OK        bool                 `json:"ok"`
	Items     []quota.Item         `json:"items"`
	Status    quota.Status         `json:"status"`
	Error     string               `json:"error,omitempty"`
	Warning   string               `json:"warning,omitempty"`
	LatencyMs int64                `json:"latencyMs"`
	UpdatedAt int64                `json:"updatedAt"`
	Cached    bool                 `json:"cached"`
}

type WorstItem struct {
	ID         string       `json:"id"`
	Label      string       `json:"label"`
	Status     quota.Status `json:"status"`
	Percent    *float64     `json:"percent"`
	SourceID   string       `json:"sourceId"`
	SourceName string       `json:"sourceName"`
}

type QuotaSummary struct {
	TotalSources int        `json:"totalSources"`
	OKSources    int        `json:"okSources"`
	FailSources  int        `json:"failSources"`
	TotalItems   int        `json:"totalItems"`
	Worst        *WorstItem `json:"worst"`
}

type RunAllResult struct {
	GeneratedAt     int64          `json:"generatedAt"`
	RefreshInterval int            `json:"refreshInterval"`
	WarningAt       float64        `json:"warningAt"`
	Sources         []SourceResult `json:"sources"`
	Summary         QuotaSummary   `json:"summary"`
}

type TestResult struct {
	OK         bool         `json:"ok"`
	Items      []quota.Item `json:"items"`
	Status     quota.Status `json:"status"`
	Error      string       `json:"error,omitempty"`
	Warning    string       `json:"warning,omitempty"`
	RawValue   any          `json:"rawValue,omitempty"`
	DurationMs int64        `json:"durationMs"`
}

// SortSourceResults 成功的在前，同组内按名称升序。
func SortSourceResults(rs []SourceResult) {
	sort.SliceStable(rs, func(i, j int) bool {
		if rs[i].OK != rs[j].OK {
			return rs[i].OK
		}
		return rs[i].Name < rs[j].Name
	})
}

// BuildSummary 只统计成功源的条目。先比状态，再比已用百分比，同分取先遇到的。
func BuildSummary(results []SourceResult) QuotaSummary {
	sum := QuotaSummary{TotalSources: len(results)}
	var worstRank int
	var worstPct float64
	for _, r := range results {
		if !r.OK {
			sum.FailSources++
			continue
		}
		sum.OKSources++
		sum.TotalItems += len(r.Items)
		for _, it := range r.Items {
			rank := quota.StatusRank(it.Status)
			pct := -1.0
			if it.Percent != nil {
				pct = *it.Percent
			}
			if sum.Worst != nil && (rank < worstRank || rank == worstRank && pct <= worstPct) {
				continue
			}
			worstRank, worstPct = rank, pct
			sum.Worst = &WorstItem{
				ID: it.ID, Label: it.Label, Status: it.Status, Percent: it.Percent,
				SourceID: r.ID, SourceName: r.Name,
			}
		}
	}
	return sum
}

type QuotaStore struct {
	path string
	// 串行化配置的读改写和缓存失效。上游取数期间不持锁。
	mu          sync.Mutex
	cache       map[string]cachedResult
	sequence    uint64
	invalidated uint64
}

type cachedResult struct {
	ts       time.Time
	data     SourceResult
	sequence uint64
}

func NewQuotaStore(path string) *QuotaStore {
	if strings.TrimSpace(path) == "" {
		path = quota.ConfigPath()
	}
	return &QuotaStore{path: path, cache: map[string]cachedResult{}}
}

func (s *QuotaStore) Path() string { return s.path }

func (s *QuotaStore) Load() (*quota.Config, error) {
	return quota.LoadConfig(s.path)
}

func (s *QuotaStore) SafeConfig() (*quota.Config, error) {
	cfg, err := s.Load()
	if err != nil {
		return nil, err
	}
	return quota.MaskConfig(cfg), nil
}

func (s *QuotaStore) persistLocked(cfg *quota.Config, id string) error {
	if err := quota.SaveConfig(s.path, cfg); err != nil {
		return err
	}
	s.invalidateLocked(id)
	return nil
}

func (s *QuotaStore) Save(cfg *quota.Config) error {
	if err := quota.ValidateConfig(cfg); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.persistLocked(cfg, "")
}

// 传 0 表示用默认值（归一层会填上），因此这里只拒绝负数与越界。
func (s *QuotaStore) UpdateConfig(refreshInterval int, warningAt float64) (*quota.Config, error) {
	if refreshInterval < 0 {
		return nil, fmt.Errorf("刷新间隔不能为负")
	}
	if warningAt < 0 || warningAt > 100 {
		return nil, fmt.Errorf("告警阈值应在 0 到 100 之间")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.Load()
	if err != nil {
		return nil, err
	}
	cfg.RefreshInterval = refreshInterval
	cfg.WarningAt = warningAt
	if err := s.persistLocked(cfg, ""); err != nil {
		return nil, err
	}
	return quota.MaskConfig(cfg), nil
}

// Invalidate 清缓存。id 为空时清空全部。
func (s *QuotaStore) Invalidate(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.invalidateLocked(id)
}

func (s *QuotaStore) invalidateLocked(id string) {
	s.invalidated = s.sequence
	if id == "" {
		clear(s.cache)
		return
	}
	delete(s.cache, id)
}

func (s *QuotaStore) cacheTTL(cfg *quota.Config) time.Duration {
	return max(MinCacheTTL, time.Duration(cfg.RefreshInterval)*time.Second)
}

func savedSource(cfg *quota.Config, id string) *quota.Source {
	for i := range cfg.Sources {
		if cfg.Sources[i].ID == id {
			return &cfg.Sources[i]
		}
	}
	return nil
}

// 先归一 id，再回填密钥和落盘。空 id 在 Invalidate 中表示清空全部。
func (s *QuotaStore) UpsertSource(incoming quota.Source, isNew bool) (quota.Source, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.Load()
	if err != nil {
		return quota.Source{}, err
	}
	incoming.ID = strings.TrimSpace(incoming.ID)
	if incoming.ID == "" {
		var suffix [4]byte
		if _, err := rand.Read(suffix[:]); err != nil {
			suffix = [4]byte{}
		}
		incoming.ID = quota.NewSourceID(fmt.Sprintf("%x", suffix))
	}
	saved := savedSource(cfg, incoming.ID)
	if isNew && saved != nil {
		return quota.Source{}, fmt.Errorf("数据源 id 已存在：%s", incoming.ID)
	}
	merged := quota.ResolveSourceSecrets(incoming, saved)
	if err := quota.ValidateSource(merged); err != nil {
		return quota.Source{}, err
	}
	if saved != nil {
		*saved = merged
	} else {
		cfg.Sources = append(cfg.Sources, merged)
	}
	if err := s.persistLocked(cfg, merged.ID); err != nil {
		return quota.Source{}, err
	}
	return quota.MaskSource(merged), nil
}

func (s *QuotaStore) RemoveSource(id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.Load()
	if err != nil {
		return false, err
	}
	before := len(cfg.Sources)
	cfg.Sources = slices.DeleteFunc(cfg.Sources, func(src quota.Source) bool {
		return src.ID == id
	})
	if len(cfg.Sources) == before {
		return false, nil
	}
	err = s.persistLocked(cfg, id)
	return err == nil, err
}

// RunAll 并发跑全部启用源（或指定 id），非 force 时复用未过期的缓存。
func (s *QuotaStore) RunAll(ctx context.Context, force bool, ids []string) (*RunAllResult, error) {
	batch, err := s.collect(ctx, force, ids)
	if err != nil {
		return nil, err
	}
	SortSourceResults(batch.Sources)
	batch.Summary = BuildSummary(batch.Sources)
	return batch, nil
}

func (s *QuotaStore) collect(ctx context.Context, force bool, ids []string) (*RunAllResult, error) {
	s.mu.Lock()
	cfg, err := s.Load()
	s.sequence++
	seq := s.sequence
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	ttl := s.cacheTTL(cfg)
	now := time.Now()
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	targets := slices.DeleteFunc(cfg.Sources, func(src quota.Source) bool {
		return !src.Enabled || len(ids) > 0 && !want[src.ID]
	})
	results := make([]SourceResult, len(targets))
	var wg sync.WaitGroup
	for i, src := range targets {
		wg.Go(func() {
			if hit, ok := s.cached(src.ID, ttl, now, force); ok {
				results[i] = hit
				return
			}
			res, _ := s.runSource(ctx, src, cfg.WarningAt)
			s.store(seq, res)
			results[i] = res
		})
	}
	wg.Wait()
	return &RunAllResult{
		GeneratedAt:     now.UnixMilli(),
		RefreshInterval: cfg.RefreshInterval,
		WarningAt:       cfg.WarningAt,
		Sources:         results,
	}, nil
}

func (s *QuotaStore) cached(id string, ttl time.Duration, now time.Time, force bool) (SourceResult, bool) {
	if force {
		return SourceResult{}, false
	}
	s.mu.Lock()
	hit, ok := s.cache[id]
	s.mu.Unlock()
	if !ok || now.Sub(hit.ts) >= ttl {
		return SourceResult{}, false
	}
	hit.data.Cached = true
	return hit.data, true
}

func (s *QuotaStore) store(seq uint64, res SourceResult) {
	if !res.OK {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// 旧配置的结果和晚于新一轮成功刷新才返回的结果都不能回写。
	if seq <= s.invalidated || seq < s.cache[res.ID].sequence {
		return
	}
	s.cache[res.ID] = cachedResult{ts: time.Now(), data: res, sequence: seq}
}

// RefreshSource 先强刷单源，再按当前配置汇总。失败不覆盖旧值：有效则命中，否则重试。
func (s *QuotaStore) RefreshSource(ctx context.Context, id string) (*RunAllResult, error) {
	if _, err := s.collect(ctx, true, []string{id}); err != nil {
		return nil, err
	}
	return s.RunAll(ctx, false, nil)
}

// 原始产出只给试跑回显，归一失败也保留，不进入缓存或常规响应。
func (s *QuotaStore) runSource(ctx context.Context, src quota.Source, warningAt float64) (SourceResult, any) {
	started := time.Now()
	res := SourceResult{
		ID: src.ID, Name: src.Name, Type: src.Type, Enabled: src.Enabled, Note: src.Note,
		Status: quota.StatusUnknown, UpdatedAt: started.UnixMilli(),
	}
	if src.WarningAt > 0 {
		warningAt = src.WarningAt
	}
	raw, warning, err := s.fetchRows(ctx, src)
	res.LatencyMs = time.Since(started).Milliseconds()
	if err != nil {
		res.Error = err.Error()
		return res, nil
	}
	res.Warning = warning
	items, err := quota.Normalize(raw, quota.NormalizeOptions{WarningAt: warningAt, IDPrefix: src.ID + ":"})
	if err != nil {
		res.Error = err.Error()
		return res, raw
	}
	res.OK = true
	res.Items = items
	res.Status = quota.WorstStatus(items)
	res.UpdatedAt = time.Now().UnixMilli()
	return res, raw
}

func (s *QuotaStore) fetchRows(ctx context.Context, src quota.Source) (any, string, error) {
	var res *quota.HTTPAdapterResult
	var err error
	switch src.Type {
	case quota.TypeBuiltin:
		res, err = quota.RunBuiltin(toBuiltinConfig(src), nil)
	case quota.TypeHTTP:
		client := &http.Client{Timeout: quota.SourceTimeout(src, defaultHTTPTimeout)}
		res, err = quota.RunHTTP(toHTTPConfig(src), quota.HTTPAdapterVars{
			APIKey: src.APIKey, BaseURL: src.BaseURL, ID: src.ID, Name: src.Name,
		}, client)
	case quota.TypeScript:
		result, err := quota.RunScript(ctx, quota.ScriptRequest{
			Source:         src.ScriptSource,
			Env:            src.Env,
			TimeoutMs:      int(quota.SourceTimeout(src, defaultScriptTimeout) / time.Millisecond),
			AllowFetch:     src.AllowFetch,
			MaxOutputBytes: quota.DefaultMaxOutputBytes,
		})
		if err != nil {
			return nil, "", err
		}
		return result.Value, "取值来自 output()", nil
	default:
		return nil, "", fmt.Errorf("未知数据源类型：%s", src.Type)
	}
	if err != nil {
		return nil, "", err
	}
	return res.Items, "", nil
}

func toBuiltinConfig(src quota.Source) quota.BuiltinConfig {
	return quota.BuiltinConfig{
		BuiltinID: src.Builtin,
		BaseURL:   src.BaseURL,
		APIKey:    src.APIKey,
		Path:      src.Path,
		Method:    src.Method,
		Query:     src.Query,
		Headers:   src.Headers,
		ItemsPath: src.ItemsPath,
		Map:       src.Map,
		TimeoutMs: src.Timeout * 1000,
		Env:       src.Env,
		ID:        src.ID,
		Name:      src.Name,
	}
}

func toHTTPConfig(src quota.Source) quota.HTTPAdapterConfig {
	cfg := quota.HTTPAdapterConfig{
		ID:        src.ID,
		Name:      src.Name,
		URL:       src.URL,
		Method:    src.Method,
		Query:     src.Query,
		Headers:   src.Headers,
		Body:      src.Body,
		ItemsPath: src.ItemsPath,
		Map:       src.Map,
		Constants: src.Constants,
		TimeoutMs: src.Timeout * 1000,
	}
	if src.Auth != nil {
		cfg.Auth = *src.Auth
	}
	return cfg
}

func builtinLoginEnvKeys(id string) ([]string, bool) {
	for _, b := range quota.ListBuiltins() {
		if b.ID == id {
			return b.EnvKeys, b.NeedsLogin
		}
	}
	return nil, false
}

// TestSource 试跑未保存的源，不落盘、不写缓存。耗时包含校验、读配置和归一。
func (s *QuotaStore) TestSource(ctx context.Context, src quota.Source) *TestResult {
	started := time.Now()
	fail := func(err error) *TestResult {
		return &TestResult{
			Status: quota.StatusUnknown, Error: err.Error(), DurationMs: time.Since(started).Milliseconds(),
		}
	}
	if src.Type == quota.TypeBuiltin && src.Env == nil {
		if keys, needsLogin := builtinLoginEnvKeys(src.Builtin); needsLogin {
			src.Env = map[string]string{}
			for _, k := range keys {
				src.Env[k] = ""
			}
		}
	}
	if err := quota.ValidateSource(src); err != nil {
		return fail(err)
	}
	cfg, err := s.Load()
	if err != nil {
		return fail(err)
	}
	src = quota.ResolveSourceSecrets(src, savedSource(cfg, src.ID))
	res, raw := s.runSource(ctx, src, cfg.WarningAt)
	return &TestResult{
		OK: res.OK, Items: res.Items, Status: res.Status, Error: res.Error,
		Warning: res.Warning, RawValue: raw, DurationMs: time.Since(started).Milliseconds(),
	}
}

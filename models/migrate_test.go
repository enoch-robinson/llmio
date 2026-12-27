package models

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"gorm.io/gorm"
)

// 本文件验证从上游旧库升级到本分支的路径。新库上 AutoMigrate 总能建对，
// 证明不了升级可用；真实风险是表重建丢数据、索引没建上、回填覆盖用户值。
// 这里搭一个上游形态的旧库（结构抄自 testdata/upstream_schema.sql，上游建库导出）
// 跑一遍 Init，再逐项断言；比上游更老、缺列的库由 init_test.go 覆盖。

// legacyCreated 用 time.Time 直接写入，让驱动自己序列化，与上游实际写入形态一致。
var legacyCreated = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// upstreamSchemaPath 上游建库语句，文件头有它的来历与重导方法。
const upstreamSchemaPath = "testdata/upstream_schema.sql"

func legacyDBPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legacy.db")
	openLegacyDB(t, path)
	return path
}

func openLegacyDB(t *testing.T, path string) {
	t.Helper()
	db := openRaw(t, path)
	defer closeTestDB(db)
	statements, err := os.ReadFile(upstreamSchemaPath)
	if err != nil {
		t.Fatalf("读上游表结构失败：%v", err)
	}
	for line := range strings.Lines(string(statements)) {
		stmt := strings.TrimSpace(line)
		if stmt == "" || strings.HasPrefix(stmt, "--") {
			continue
		}
		if err := db.Exec(stmt).Error; err != nil {
			t.Fatalf("执行上游建库语句失败：%v\n语句：%s", err, stmt)
		}
	}
	seedLegacyRows(t, db)
}

func legacyRow[T any](t *testing.T, id uint) T {
	t.Helper()
	var row T
	if err := DB.First(&row, id).Error; err != nil {
		t.Fatalf("读取 %T #%d 失败：%v", row, id, err)
	}
	return row
}

func migratedPolicy[T any](t *testing.T, key string) T {
	t.Helper()
	if n := countRowsWhere(t, "configs", "key = ?", key); n != 1 {
		t.Fatalf("策略 %s 应有且只有 1 条，实得 %d 条", key, n)
	}
	value, ok := configValue(t, DB, key)
	if !ok {
		t.Fatalf("找不到策略 %s", key)
	}
	var policy T
	if err := json.Unmarshal([]byte(value), &policy); err != nil {
		t.Fatalf("解析策略 %s 失败：%v", key, err)
	}
	return policy
}

// seedLegacyRows 的数据按“升级时最容易被弄坏的地方”挑：每表有行（防表重建）、
// 各留一行空值（验回填补上）、另有一行用户填过的值（验回填不越界）、
// chat_logs 留一行软删的（验不被硬删也不被复活）。
func seedLegacyRows(t *testing.T, db *gorm.DB) {
	t.Helper()

	exec := func(what, sql string, args ...any) {
		t.Helper()
		if err := db.Exec(sql, args...).Error; err != nil {
			t.Fatalf("塞旧数据（%s）失败：%v", what, err)
		}
	}

	exec("providers", `INSERT INTO providers
		(id,created_at,updated_at,name,type,config,console,proxy,error_matcher)
		VALUES (?,?,?,?,?,?,?,?,?), (?,?,?,?,?,?,?,?,?)`,
		1, legacyCreated, legacyCreated, "prov-a", "openai",
		`{"base_url":"https://a.example","api_key":"sk-a"}`, "", "", "",
		2, legacyCreated, legacyCreated, "prov-b", "anthropic",
		`{"base_url":"https://b.example","api_key":"sk-b"}`,
		"https://console.example", "http://proxy.example:8080", "rate limit")

	exec("models", `INSERT INTO models
		(id,created_at,updated_at,name,remark,max_retry,time_out,strategy,breaker,display_order)
		VALUES (?,?,?,?,?,?,?,?,?,?), (?,?,?,?,?,?,?,?,?,?)`,
		1, legacyCreated, legacyCreated, "gpt-4o", "旧备注", 3, 600, "rotor", 1, 5,
		// 第二行是"从来没有被配过"的那种行：策略空、熔断 NULL、顺序 0，全靠兼容回填收拾
		2, legacyCreated, legacyCreated, "claude-3", "", 3, 600, "", nil, 0)

	exec("model_with_providers", `INSERT INTO model_with_providers
		(id,created_at,updated_at,model_id,provider_model,provider_id,tool_call,structured_output,image,with_header,status,customer_headers,extra_body,weight,input_price,cache_read_price,output_price,currency)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?),
		       (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?),
		       (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		1, legacyCreated, legacyCreated, 1, "gpt-4o-2024", 1, 1, 1, 1, 1, 1,
		`{"X-Trace":"1"}`, `{"temperature":0.2}`, 3, 1.5, 0.3, 6.0, "CNY",
		// 全空的一行：状态/自定义头/三个价格/币种都要靠兼容回填
		2, legacyCreated, legacyCreated, 2, "claude-3-opus", 2, 0, 0, 1, 0, nil,
		nil, "", 1, nil, nil, nil, "",
		// 用户填过的低价行：USD 不能被"币种为空则补 CNY"蹭到
		3, legacyCreated, legacyCreated, 1, "gpt-4o-mini", 2, 0, 0, 0, 0, 1,
		`{}`, "", 1, 0.1, 0.0, 0.4, "USD")

	exec("auth_keys", `INSERT INTO auth_keys
		(id,created_at,updated_at,name,key,status,io_log,allow_all,models,expires_at,usage_count,last_used_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?), (?,?,?,?,?,?,?,?,?,?,?,?)`,
		1, legacyCreated, legacyCreated, "k1", "sk-llmio-aaaa", 1, 1, 1, "", nil, 7, legacyCreated,
		2, legacyCreated, legacyCreated, "k2", "sk-llmio-bbbb", 1, nil, 0, `["gpt-4o"]`, legacyCreated, 0, nil)

	exec("chat_logs", `INSERT INTO chat_logs
		(id,created_at,updated_at,deleted_at,name,trace_id,provider_model,provider_name,status,style,user_agent,remote_ip,auth_key_id,session_id,chat_io,error,retry,proxy_time,first_chunk_time,chunk_time,tps,size,prompt_tokens,completion_tokens,total_tokens,prompt_tokens_details,input_price,cache_read_price,output_price,currency)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?),
		       (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?),
		       (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		1, legacyCreated, legacyCreated, nil, "gpt-4o", "trace-1", "gpt-4o-2024", "prov-a",
		"success", "openai", "claude-cli/1.0", "127.0.0.1", 1, "sess-1", true, "", 0,
		int64(1200*time.Millisecond), int64(300*time.Millisecond), int64(900*time.Millisecond),
		42.5, 2048, 100, 50, 150, `{"cached_tokens":20}`, 1.5, 0.3, 6.0, "CNY",
		// 失败行：auth_key_id 与 currency 是空的，走兼容回填；错误原文必须原样留着
		2, legacyCreated, legacyCreated, nil, "claude-3", "trace-2", "claude-3-opus", "prov-b",
		"error", "anthropic", "curl/8.0", "10.0.0.9", nil, "", false, "upstream 500", 1,
		int64(2000*time.Millisecond), 0, 0, 0.0, 512, 0, 0, 0, `{}`, 0, 0, 0, "",
		// 软删的行：升级不该把它硬删掉，也不该把它复活
		3, legacyCreated, legacyCreated, legacyCreated, "gpt-4o", "trace-3", "gpt-4o-mini", "prov-b",
		"success", "openai", "curl/8.0", "10.0.0.9", 2, "", true, "", 0,
		int64(900*time.Millisecond), int64(100*time.Millisecond), int64(800*time.Millisecond),
		55.0, 128, 10, 5, 15, `{}`, 0.1, 0, 0.4, "USD")

	exec("chat_ios", `INSERT INTO chat_ios
		(id,created_at,updated_at,log_id,input,of_string,of_string_array)
		VALUES (?,?,?,?,?,?,?), (?,?,?,?,?,?,?)`,
		1, legacyCreated, legacyCreated, 1, `{"model":"gpt-4o"}`, `{"id":"chatcmpl-1"}`, "",
		2, legacyCreated, legacyCreated, 2, `{"model":"claude-3"}`, "", `[]`)

	// 用户改过的清理策略（默认关闭、30 天），验升级不会按回默认
	policy, err := json.Marshal(LogCleanupPolicy{Enabled: true, RetentionDays: 7})
	if err != nil {
		t.Fatalf("序列化清理策略失败：%v", err)
	}
	exec("configs", `INSERT INTO configs (id,created_at,updated_at,key,value)
		VALUES (?,?,?,?,?), (?,?,?,?,?)`,
		1, legacyCreated, legacyCreated, KeyLogCleanupPolicy, string(policy),
		2, legacyCreated, legacyCreated, "some_user_key", `{"kept":true}`)

	exec("log_cleanup_records", `INSERT INTO log_cleanup_records
		(id,created_at,updated_at,retention_days,deleted_count,duration_ms,source,type)
		VALUES (?,?,?,?,?,?,?,?)`,
		1, legacyCreated, legacyCreated, 7, 123, 45, "schedule", "count")
}

func TestInit_UpgradesLegacySchemaInPlace(t *testing.T) {
	initModelAt(t, legacyDBPath(t))

	t.Run("每张表的历史数据都在", func(t *testing.T) {
		// 这条断言守的是最坏情况：AutoMigrate 走了表重建路径却没搬数据。
		// 在 SQLite 上 GORM 会为"列定义变化"重建表，一旦实现有变就可能丢行。
		// 行数用原生 SQL 数，软删的行也算在内——被硬删掉同样是丢数据。
		want := map[string]int64{
			"providers":            2,
			"models":               2,
			"model_with_providers": 3,
			"auth_keys":            2,
			"chat_logs":            3,
			"chat_ios":             2,
			// configs 是**唯一一张启动期会被追加行的表**：几处 ensure*Config
			// 会为缺省的策略补一行，chat_logs 兼容回填完成后也会落一个完成标记。
			// 历史那两行原样不动，这里数的是总数。
			"configs":             4,
			"log_cleanup_records": 1,
		}
		for _, name := range slices.Sorted(maps.Keys(want)) {
			if got := countRowsWhere(t, name, "1"); got != want[name] {
				t.Fatalf("%s 应有 %d 行，实得 %d 行", name, want[name], got)
			}
		}

		// 行数对不代表内容没被改写，再抽查几张非日志表的关键字段
		provider := legacyRow[Provider](t, 2)
		if provider.Name != "prov-b" || provider.Proxy != "http://proxy.example:8080" ||
			provider.ErrorMatcher != "rate limit" {
			t.Fatalf("提供商配置被改写：%+v", provider)
		}

		key := legacyRow[AuthKey](t, 2)
		if key.Name != "k2" || key.Key != "sk-llmio-bbbb" || len(key.Models) != 1 ||
			key.Models[0] != "gpt-4o" {
			t.Fatalf("密钥被改写：%+v", key)
		}

		io := legacyRow[ChatIO](t, 2)
		if string(io.Input) != `{"model":"claude-3"}` || io.LogId != 2 {
			t.Fatalf("IO 记录被改写：%+v", io)
		}

		record := legacyRow[LogCleanupRecord](t, 1)
		if record.RetentionDays != 7 || record.DeletedCount != 123 || record.Source != "schedule" {
			t.Fatalf("清理历史被改写：%+v", record)
		}
	})

	t.Run("老关联不主动加速或降级", func(t *testing.T) {
		if got := countRowsWhere(t, "model_with_providers", "tier_policy = '' AND fast_fallback = false"); got != 3 {
			t.Fatalf("expected 3 legacy routes with client defaults, got %d", got)
		}
	})

	t.Run("configs 里用户改过的策略没有被按回默认", func(t *testing.T) {
		policy := migratedPolicy[LogCleanupPolicy](t, KeyLogCleanupPolicy)
		if !policy.Enabled || policy.RetentionDays != 7 {
			t.Fatalf("既有清理策略被覆盖：%+v", policy)
		}
	})

	t.Run("老库升级时补上自动填写策略，且只补一条", func(t *testing.T) {
		policy := migratedPolicy[ModelAutofillPolicy](t, KeyModelAutofillPolicy)
		if !policy.Enabled || policy.Overwrite || policy.AllowDeprecated {
			t.Fatalf("默认策略不对：%+v", policy)
		}
		// 用户那条自己加的配置一个字都没被动过。
		if value, ok := configValue(t, DB, "some_user_key"); !ok || value != `{"kept":true}` {
			t.Fatalf("用户配置被改写：%q", value)
		}
	})

	t.Run("chat_logs 的旧字段一个没被改写", func(t *testing.T) {
		var rows []ChatLog
		if err := DB.Order("id ASC").Find(&rows).Error; err != nil {
			t.Fatalf("load: %v", err)
		}
		if len(rows) != 2 {
			// 默认作用域不含软删行，因此这里是 2 而不是 3
			t.Fatalf("应有 2 行（不含软删），实得 %d", len(rows))
		}

		row := rows[0]
		if row.Name != "gpt-4o" || row.TraceID != "trace-1" || row.ProviderName != "prov-a" {
			t.Fatalf("业务字段被改写：%+v", row)
		}
		if row.Status != "success" || row.Currency != "CNY" || row.Style != "openai" {
			t.Fatalf("状态/币种/类型被改写：%+v", row)
		}
		if row.PromptTokens != 100 || row.CompletionTokens != 50 || row.TotalTokens != 150 {
			t.Fatalf("token 字段被改写：%+v", row)
		}
		if row.PromptTokensDetails.CachedTokens != 20 {
			t.Fatalf("JSON 详情列被改写：%+v", row.PromptTokensDetails)
		}
		if row.InputPrice != 1.5 || row.OutputPrice != 6.0 {
			t.Fatalf("价格快照被改写：%+v", row)
		}
		if row.Tps != 42.5 || row.Size != 2048 ||
			row.ProxyTime != 1200*time.Millisecond || row.FirstChunkTime != 300*time.Millisecond {
			t.Fatalf("性能字段被改写：%+v", row)
		}
		if row.SessionID != "sess-1" || !row.ChatIO {
			t.Fatalf("会话/IO 标记被改写：%+v", row)
		}
		// 主键与时间戳必须保住（展开 gorm.Model 后仍是同名同义列）
		if row.ID != 1 {
			t.Fatalf("主键被改写：%d", row.ID)
		}
		if !row.CreatedAt.Equal(legacyCreated) {
			t.Fatalf("created_at 被改写：%v", row.CreatedAt)
		}
		// 错误原文是排障的凭据，升级不能动它
		if rows[1].Error != "upstream 500" || rows[1].Status != "error" || rows[1].Retry != 1 {
			t.Fatalf("错误行被改写：%+v", rows[1])
		}
	})

	t.Run("软删的行既没被硬删也没被复活", func(t *testing.T) {
		n := countRowsWhere(t, "chat_logs", "deleted_at IS NOT NULL")
		if n != 1 {
			t.Fatalf("软删行应仍是 1 行，实得 %d", n)
		}
		var row ChatLog
		if err := DB.Unscoped().First(&row, 3).Error; err != nil {
			t.Fatalf("软删行应该仍在库里：%v", err)
		}
		if !row.DeletedAt.Valid {
			t.Fatal("软删行被复活了")
		}
	})

	t.Run("新列已补齐且不对历史行编造时段", func(t *testing.T) {
		// 旧数据没有时段概念，升级后应为空（即按基础价计费），而不是被凭空赋一个时段名
		n := countRowsWhere(t, "chat_logs", "peak_period IS NOT NULL AND peak_period <> ''")
		if n != 0 {
			t.Fatalf("历史行的 peak_period 应全为空，实得 %d 行非空", n)
		}
		row := legacyRow[ChatLog](t, 1)
		if row.PeakPeriod != "" {
			t.Fatalf("历史行的 peak_period 应为空，实得 %q", row.PeakPeriod)
		}
	})

	t.Run("上游的索引还在，新增索引也建上了", func(t *testing.T) {
		for _, idx := range []string{
			"idx_chat_logs_trace_id",
			"idx_chat_logs_session_id",
		} {
			if !indexExists(t, DB, idx) {
				t.Fatalf("升级后上游索引 %s 不见了", idx)
			}
		}
		if indexExists(t, DB, "idx_chat_logs_deleted_at") {
			t.Fatal("升级后 idx_chat_logs_deleted_at 还在：它会把分析页取数逼成全表扫描")
		}
		checkChatLogIndexes(t, DB)
	})

	t.Run("兼容回填只补空值", func(t *testing.T) {
		mwp := legacyRow[ModelWithProvider](t, 2)
		if mwp.Status == nil || !*mwp.Status {
			t.Fatalf("status 应被回填为 true：%+v", mwp.Status)
		}
		if mwp.CustomerHeaders == nil {
			t.Fatal("customer_headers 应被回填为空的 JSON 对象，而不是留 NULL")
		}
		if mwp.InputPrice == nil || *mwp.InputPrice != 0 {
			t.Fatalf("input_price 应被回填为 0：%+v", mwp.InputPrice)
		}
		if mwp.CacheReadPrice == nil || *mwp.CacheReadPrice != 0 {
			t.Fatalf("cache_read_price 应被回填为 0：%+v", mwp.CacheReadPrice)
		}
		if mwp.OutputPrice == nil || *mwp.OutputPrice != 0 {
			t.Fatalf("output_price 应被回填为 0：%+v", mwp.OutputPrice)
		}
		if mwp.Currency != "CNY" {
			t.Fatalf("空币种应被回填为 CNY，实得 %q", mwp.Currency)
		}

		m := legacyRow[Model](t, 2)
		if m.Strategy != consts.BalancerDefault {
			t.Fatalf("空策略应被回填为 %q，实得 %q", consts.BalancerDefault, m.Strategy)
		}
		if m.Breaker == nil || *m.Breaker {
			t.Fatalf("breaker 应被回填为 false：%+v", m.Breaker)
		}
		// 展示顺序是 0 的那一行要被排到既有最大值之后，不能与别人并列
		if m.DisplayOrder != 6 {
			t.Fatalf("display_order 应接在最大值之后（6），实得 %d", m.DisplayOrder)
		}

		key := legacyRow[AuthKey](t, 2)
		if key.IOLog == nil || *key.IOLog {
			t.Fatalf("io_log 应被回填为 false：%+v", key.IOLog)
		}
		if key.UsageCount != 0 || key.LastUsedAt != nil {
			t.Fatalf("未用过的密钥不该被写上次数字段：%+v", key)
		}

		log := legacyRow[ChatLog](t, 2)
		if log.AuthKeyID != 0 {
			t.Fatalf("空的 auth_key_id 应被回填为 0，实得 %d", log.AuthKeyID)
		}
		// chat_logs.currency **不在**回填之列：上游的兼容更新只覆盖关联表。
		// 这一行钉的是现状而非理想——日志里的币种是当时的快照，历史空值保持为空，
		// 与上游行为一致。若哪天决定也回填它，改这条断言的同时把口径写进文档。
		if log.Currency != "" {
			t.Fatalf("chat_logs.currency 不在回填范围内，实得 %q", log.Currency)
		}
	})

	t.Run("兼容回填不碰用户填过的值", func(t *testing.T) {
		// 回填的 WHERE 条件写错（比如漏掉 IS NULL）就会把下面这些值改掉，
		// 而且改的是**用户自己的配置**，比丢日志更难被发现。
		m := legacyRow[Model](t, 1)
		if m.Strategy != "rotor" {
			t.Fatalf("用户选的轮询策略被改成了 %q", m.Strategy)
		}
		if m.Breaker == nil || !*m.Breaker {
			t.Fatalf("用户打开的熔断被关掉了：%+v", m.Breaker)
		}
		if m.DisplayOrder != 5 || m.Remark != "旧备注" {
			t.Fatalf("既有模型配置被改写：%+v", m)
		}

		mwp := legacyRow[ModelWithProvider](t, 3)
		if mwp.Currency != "USD" || mwp.InputPrice == nil || *mwp.InputPrice != 0.1 {
			t.Fatalf("用户的美元计价被改成了 %q / %+v", mwp.Currency, mwp.InputPrice)
		}

		key := legacyRow[AuthKey](t, 1)
		if key.IOLog == nil || !*key.IOLog {
			t.Fatalf("用户打开的 IO 记录被关掉了：%+v", key.IOLog)
		}
		if key.UsageCount != 7 || key.LastUsedAt == nil {
			t.Fatalf("既有用量被清零：%+v", key)
		}

		log := legacyRow[ChatLog](t, 1)
		if log.AuthKeyID != 1 {
			t.Fatalf("既有 auth_key_id 被改写为 %d", log.AuthKeyID)
		}
	})

	t.Run("旧行落在新的时间范围查询里", func(t *testing.T) {
		// 分析与日志页都按 `created_at >= ? AND created_at < ?` 取数（见 service.Stats），
		// 这也是 created_at 上那三个复合索引的用途。升级后旧行必须落在同一个查询里。
		var logs []ChatLog
		if err := DB.
			Where("created_at >= ?", legacyCreated.Add(-time.Hour)).
			Where("created_at < ?", legacyCreated.Add(time.Hour)).
			Order("created_at DESC").
			Find(&logs).Error; err != nil {
			t.Fatalf("find: %v", err)
		}
		if len(logs) != 2 {
			t.Fatalf("时间窗内应有 2 行（软删的那行不算），实得 %d", len(logs))
		}
		// 同一时刻写入的三行里，软删的那行不该出现在统计口径里
		for _, l := range logs {
			if l.ID == 3 {
				t.Fatal("软删的行不该出现在聚合查询里")
			}
		}
	})

	t.Run("升级后仍可正常写入与查询", func(t *testing.T) {
		// 用新字段写一条，确认新旧行在同表里共存且都可读
		fresh := ChatLog{
			CreatedAt:    time.Now(),
			Name:         "claude-3",
			Status:       "success",
			ProviderName: "prov-b",
			Currency:     "CNY",
			PeakPeriod:   "夜间优惠",
			Usage:        Usage{PromptTokens: 10, TotalTokens: 10},
		}
		if err := DB.Create(&fresh).Error; err != nil {
			t.Fatalf("create: %v", err)
		}

		var all []ChatLog
		if err := DB.Order("id ASC").Find(&all).Error; err != nil {
			t.Fatalf("find: %v", err)
		}
		if len(all) != 3 {
			t.Fatalf("应有 3 行（2 旧 1 新），实得 %d", len(all))
		}
		if all[0].PeakPeriod != "" || all[1].PeakPeriod != "" || all[2].PeakPeriod != "夜间优惠" {
			t.Fatalf("新旧行的 peak_period 不符：%q / %q / %q",
				all[0].PeakPeriod, all[1].PeakPeriod, all[2].PeakPeriod)
		}
	})
}

// TestInit_UpgradeIsIdempotent 重复启动不应重复建索引或改写数据。
//
// 比的是**每张表的全部内容**而不是某一列：兼容回填每次启动都会跑一遍，
// 只要 WHERE 写得不够严，第二次启动就会把第一次的结果再改一次。
func TestInit_UpgradeIsIdempotent(t *testing.T) {
	path := legacyDBPath(t)
	initModelAt(t, path)
	tables := []string{
		"auth_keys", "chat_ios", "chat_logs", "configs",
		"log_cleanup_records", "model_with_providers", "models", "providers",
	}
	strict := func(v any) string {
		return fmt.Sprintf("%T:%v", v, v)
	}
	after := snapshotTables(t, DB, tables, strict)
	restartModelAt(t, path)
	again := snapshotTables(t, DB, tables, strict)
	for _, table := range tables {
		if !reflect.DeepEqual(after.Tables[table], again.Tables[table]) {
			t.Errorf("二次启动改写了 %s：\n第一次 %v\n第二次 %v", table, after.Tables[table], again.Tables[table])
		}
	}
}

// TestInit_FreshDatabaseStillWorks 新库路径不能被升级逻辑带坏。
func TestInit_FreshDatabaseStillWorks(t *testing.T) {
	initModelAt(t, filepath.Join(t.TempDir(), "fresh.db"))
	if !indexExists(t, DB, "idx_chat_logs_status_created") {
		t.Fatal("新库也应建成复合索引")
	}
	if err := DB.Create(&ChatLog{Name: "m", Status: "success"}).Error; err != nil {
		t.Fatalf("create: %v", err)
	}
}

// countRowsWhere 带条件数行。
func countRowsWhere(t *testing.T, table, cond string, args ...any) int64 {
	t.Helper()
	var n int64
	if err := DB.Raw("SELECT COUNT(*) FROM "+table+" WHERE "+cond, args...).Scan(&n).Error; err != nil {
		t.Fatalf("数 %s 失败：%v", table, err)
	}
	return n
}

// closeCurrentDB 关闭当前包级连接。
//
// 多次调用 Init 的测试必须在两次之间调用它：Init 每次都会换一个新的
// 包级连接，前一个若不关就一直占着文件，Windows 上 t.TempDir 清理会失败。
func closeCurrentDB(t *testing.T) {
	t.Helper()
	closeTestDB(DB)
}

// closeCurrentDBOnCleanup 把 closeCurrentDB 注册为清理步骤。
func closeCurrentDBOnCleanup(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { closeCurrentDB(t) })
}

// indexExists 查询 sqlite_master 判断索引是否存在。
func indexExists(t *testing.T, db *gorm.DB, name string) bool {
	t.Helper()
	var n int64
	if err := db.Raw(
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?", name,
	).Scan(&n).Error; err != nil {
		t.Fatalf("query index %s: %v", name, err)
	}
	return n > 0
}

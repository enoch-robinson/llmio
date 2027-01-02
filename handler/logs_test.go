package handler

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"gorm.io/gorm"
)

/**
 * 请求日志列表的筛选口径。
 *
 * 这一组断言钉的是"多选"这件事的**边界**：哪几个维度可以多选（逗号即或）、
 * 维度之间是什么关系（与）、哪些维度**不能**被逗号拆开（请求标识）、
 * 以及空值不等于筛一个空串。这些判错了，接口不报错，只是返回的行不对——
 * 是最不容易被联调发现的那类错。
 */

func setupLogsHandlerDB(t *testing.T) {
	t.Helper()
	setupLogsHandlerDBWithMode(t, syntheticSQLite)
}

func setupLogsHandlerDBWithMode(t *testing.T, mode testDBMode) {
	t.Helper()
	setupHandlerDBWithMode(t, mode, &models.ChatLog{}, &models.AuthKey{})
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	seed := []models.ChatLog{
		{ID: 1, CreatedAt: base, Name: "alpha", ProviderName: "p1", ProviderModel: "gpt-4o", Status: "success", Style: "openai", AuthKeyID: 1, TraceID: "t-1", UserAgent: "ua-1", SessionID: "sess-1"},
		// 与上一行只差一个后缀：钉住 provider_model 是精确匹配而不是子串
		{ID: 2, CreatedAt: base.Add(time.Minute), Name: "beta", ProviderName: "p2", ProviderModel: "gpt-4o-mini", Status: "error", Style: "openai", AuthKeyID: 2, TraceID: "t-2", UserAgent: "ua-1-pro", SessionID: "sess-2"},
		{ID: 3, CreatedAt: base.Add(2 * time.Minute), Name: "alpha", ProviderName: "p1", ProviderModel: "gpt-4o", Status: "error", Style: "anthropic", AuthKeyID: 1, TraceID: "t-3", UserAgent: "ua-2", SessionID: "sess-1"},
		// 空的 provider_model：候选端点必须把它排除在外
		{ID: 4, CreatedAt: base.Add(3 * time.Minute), Name: "gamma", ProviderName: "p3", ProviderModel: "", Status: "success", Style: "gemini", AuthKeyID: 0, TraceID: "t-4", UserAgent: ""},
		// 假的 TraceID 里带逗号：用来验证请求标识不会被当成多值拆开
		{ID: 5, CreatedAt: base.Add(4 * time.Minute), Name: "delta", ProviderName: "p4", ProviderModel: "claude-3.5", Status: "success", Style: "openai", AuthKeyID: 0, TraceID: "a,b", UserAgent: "ua-1,ua-2", SessionID: "sess-3"},
	}
	requireNoError(t, models.DB.Create(&seed).Error)
}

type logPage struct {
	Rows []struct {
		ID      uint   `json:"ID"`
		Status  string `json:"Status"`
		KeyName string `json:"key_name"`
	} `json:"data"`
	Total         int64 `json:"total"`
	Pages         int64 `json:"pages"`
	InflightTotal int   `json:"inflight_total"`
}

func queryLogPage(t *testing.T, query string) logPage {
	t.Helper()
	var page logPage
	checkAPI(t, GetRequestLogs, http.MethodGet, "/api/logs?"+query, nil, http.StatusOK, &page)
	return page
}

func checkLogIDs(t *testing.T, query string, want []uint, total int64) {
	t.Helper()
	page := queryLogPage(t, query)
	ids := make([]uint, len(page.Rows))
	for i, row := range page.Rows {
		ids[i] = row.ID
	}
	slices.Sort(ids)
	checkHandlerValue(t, "日志 ID", ids, want)
	checkHandlerValue(t, "历史 total", page.Total, total)
}

type logFilterCase struct {
	name  string
	query string
	want  []uint
}

func runLogFilters(t *testing.T, tests []logFilterCase) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkLogIDs(t, tt.query, tt.want, int64(len(tt.want)))
		})
	}
}

func beginInflightLog(t *testing.T, id uint, log models.ChatLog) {
	t.Helper()
	requireNoError(t, service.BeginLogAt(id, log))
	t.Cleanup(func() { service.AbandonLog(id) })
}

func TestCleanLogsRetention(t *testing.T) {
	setupLogsHandlerDBWithMode(t, defaultSQLite)
	requireNoError(t, models.DB.AutoMigrate(&models.ChatIO{}, &models.LogCleanupRecord{}))
	requireNoError(t, models.DB.Exec("INSERT INTO chat_ios (log_id) SELECT id FROM chat_logs").Error)
	for _, tc := range []struct {
		body    string
		code    int
		wantIDs []uint
	}{
		{`{"type":"days","value":9007199254740991}`, 400, []uint{1, 2, 3, 4, 5}},
		{`{"type":"count","value":1000}`, 200, []uint{1, 2, 3, 4, 5}},
		{`{"type":"count","value":3}`, 200, []uint{3, 4, 5}},
		{`{"type":"count","value":1}`, 200, []uint{5}},
	} {
		checkAPI(t, CleanLogs, http.MethodPost, "/api/logs/cleanup", []byte(tc.body), tc.code, nil)
		for table, column := range map[string]string{"chat_logs": "id", "chat_ios": "log_id"} {
			var ids []uint
			requireNoError(t, models.DB.Table(table).Order(column).Pluck(column, &ids).Error)
			if !slices.Equal(ids, tc.wantIDs) {
				t.Fatalf("%s: %s=%v, want %v", tc.body, table, ids, tc.wantIDs)
			}
		}
	}
}

func TestGetRequestLogsFilters(t *testing.T) {
	setupLogsHandlerDB(t)

	runLogFilters(t, []logFilterCase{
		{name: "不带筛选时全给", query: "", want: []uint{1, 2, 3, 4, 5}},

		// 单值仍然按精确匹配走：旧调用方（与旧链接）的语义不该变
		{name: "单值精确命中", query: "provider_name=p1", want: []uint{1, 3}},
		{name: "单值查不到就是空", query: "provider_name=nope", want: []uint{}},

		// 多值：逗号即"任一命中"
		{name: "多值供应商取并集", query: "provider_name=p1,p2", want: []uint{1, 2, 3}},
		{name: "多值模型名取并集", query: "name=alpha,gamma", want: []uint{1, 3, 4}},
		{name: "单值状态精确命中", query: "status=error", want: []uint{2, 3}},
		{name: "多值状态取并集", query: "status=error,running", want: []uint{2, 3}},
		{name: "多值协议取并集", query: "style=anthropic,gemini", want: []uint{3, 4}},
		{name: "多值密钥取并集", query: "auth_key_id=1,2", want: []uint{1, 2, 3}},

		// provider_model 是上游模型名，与 name（请求名）是两列。这一组的
		// 期望值刻意排除了 ID 2（gpt-4o-mini），钉住精确匹配：若退回子串，
		// 筛 gpt-4o 会把 gpt-4o-mini 一并带出来。
		{name: "单值上游模型名精确命中", query: "provider_model=gpt-4o", want: []uint{1, 3}},
		{name: "上游模型名多值取并集", query: "provider_model=gpt-4o,claude-3.5", want: []uint{1, 3, 5}},
		{name: "空串等于没筛", query: "provider_model=", want: []uint{1, 2, 3, 4, 5}},

		// 逗号两侧的空白与多余的分隔符不算取值
		{name: "取值两侧空白被忽略", query: "provider_name=p1,+p2", want: []uint{1, 2, 3}},
		{name: "只有分隔符等于没筛", query: "provider_name=,,+", want: []uint{1, 2, 3, 4, 5}},

		// 维度之间是"与"：既是 p1 又要是 error
		{name: "维度之间取交集", query: "provider_name=p1,p2&status=error", want: []uint{2, 3}},
		{name: "上游模型与供应商取交集", query: "provider_model=gpt-4o&provider_name=p2", want: []uint{}},

		// 请求标识不拆：这一串里真有一条 TraceID 就叫 "a,b"
		{name: "trace_id 整串匹配不被拆开", query: "trace_id=a%2Cb", want: []uint{5}},
		{name: "id 仍按单值匹配", query: "id=4", want: []uint{4}},
	})
}

func TestGetRequestLogsUAFilter(t *testing.T) {
	setupLogsHandlerDB(t)

	runLogFilters(t, []logFilterCase{
		// 精确匹配：ua-1 不能把 ua-1-pro 带进来
		{name: "单值 UA 精确命中", query: "ua=ua-1", want: []uint{1}},
		// 日志里的第 5 行 UA 本身是 "ua-1,ua-2"，不能被拆分后的取值命中
		{name: "UA 多值取并集", query: "ua=ua-1,ua-2", want: []uint{1, 3}},
		{name: "空 UA 等于没筛", query: "ua=", want: []uint{1, 2, 3, 4, 5}},
		{name: "ua_exact 保留字面量逗号与空白", query: "ua_exact=ua-1%2Cua-2", want: []uint{5}},
		{name: "ua_exact 多值逐个追加取并集", query: "ua_exact=ua-1%2Cua-2&ua_exact=ua-2", want: []uint{3, 5}},
		{name: "ua_exact 不做 trim 也不拆分", query: "ua_exact=%20ua-1%20&ua_exact=ua-1", want: []uint{1}},
		{name: "ua_exact 过滤空串", query: "ua_exact=&ua_exact=", want: []uint{1, 2, 3, 4, 5}},
		{name: "ua_exact 优先于 ua", query: "ua=ua-2&ua_exact=ua-1", want: []uint{1}},
		{name: "ua_exact 全为空时回退 ua", query: "ua=ua-2&ua_exact=&ua_exact=", want: []uint{3}},
	})
}

func TestGetRequestLogsUAExactLiteral(t *testing.T) {
	setupLogsHandlerDBWithMode(t, syntheticSQLite)
	base := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	rows := []models.ChatLog{
		{ID: 6, CreatedAt: base, Name: "literal", ProviderName: "p1", ProviderModel: "m", Status: "success", Style: "openai", UserAgent: "Mozilla/5.0 (X11), Foo"},
		{ID: 7, CreatedAt: base.Add(time.Minute), Name: "padded", ProviderName: "p1", ProviderModel: "m", Status: "success", Style: "openai", UserAgent: "  UA with space  "},
		{ID: 8, CreatedAt: base.Add(2 * time.Minute), Name: "plain", ProviderName: "p1", ProviderModel: "m", Status: "success", Style: "openai", UserAgent: "UA with space"},
	}
	requireNoError(t, models.DB.Create(&rows).Error)

	for _, tc := range []logFilterCase{
		{name: "字面量含逗号命中", query: "ua_exact=" + url.QueryEscape("Mozilla/5.0 (X11), Foo"), want: []uint{6}},
		{name: "前后空格保留不命中去空白版本", query: "ua_exact=" + url.QueryEscape("  UA with space  "), want: []uint{7}},
		{name: "多选保留字面量与去空白版本", query: "ua_exact=" + url.QueryEscape("  UA with space  ") + "&ua_exact=" + url.QueryEscape("UA with space"), want: []uint{7, 8}},
		{name: "字面量多选并集", query: "ua_exact=" + url.QueryEscape("Mozilla/5.0 (X11), Foo") + "&ua_exact=" + url.QueryEscape("UA with space"), want: []uint{6, 8}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := queryLogPage(t, tc.query)
			ids := make([]uint, len(page.Rows))
			for i, row := range page.Rows {
				ids[i] = row.ID
			}
			slices.Sort(ids)
			checkHandlerValue(t, "日志 ID", ids, tc.want)
		})
	}
}

func TestGetRequestLogsTimeWindow(t *testing.T) {
	setupLogsHandlerDB(t)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

	runLogFilters(t, []logFilterCase{
		// from 含边界、to 不含边界：[base+1m, base+3m) 命中 2、3
		{name: "半开区间", query: "from=" + unixSeconds(base.Add(time.Minute)) + "&to=" + unixSeconds(base.Add(3*time.Minute)), want: []uint{2, 3}},
		{name: "只给 from", query: "from=" + unixSeconds(base.Add(time.Minute)), want: []uint{2, 3, 4, 5}},
		{name: "只给 to", query: "to=" + unixSeconds(base.Add(3*time.Minute)), want: []uint{1, 2, 3}},
		{name: "边界时刻 to 被排除", query: "to=" + unixSeconds(base.Add(time.Minute)), want: []uint{1}},
		{name: "边界时刻 from 被包含", query: "from=" + unixSeconds(base.Add(time.Minute)), want: []uint{2, 3, 4, 5}},
		{name: "不传时间窗仍然无条件", query: "", want: []uint{1, 2, 3, 4, 5}},
	})
}

func TestGetRequestLogsInvalidTimeWindow(t *testing.T) {
	setupLogsHandlerDB(t)

	tests := []struct {
		name  string
		query string
	}{
		{name: "from 非法", query: "from=garbage"},
		{name: "to 非法", query: "to=garbage"},
		{name: "from 为空", query: "from="},
		{name: "to 为空", query: "to="},
		{name: "from 晚于 to", query: "from=1700086400&to=1700000000"},
		{name: "from 等于 to", query: "from=1700000000&to=1700000000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checkAPI(t, GetRequestLogs, http.MethodGet, "/api/logs?"+tt.query, nil, http.StatusBadRequest, nil)
		})
	}
}

func unixSeconds(t time.Time) string {
	return strconv.FormatInt(t.Unix(), 10)
}

func TestGetRequestLogsInvalidAuthKeyID(t *testing.T) {
	setupLogsHandlerDB(t)

	// 密钥 id 是整型列：把 "abc" 当成字符串塞进 IN 会静默变成"查不到"，
	// 用户看到空列表而不知道自己的筛选值不合法。
	checkAPI(t, GetRequestLogs, http.MethodGet, "/api/logs?auth_key_id=abc", nil, http.StatusBadRequest, nil)
}

func TestGetRequestLogsKeyName(t *testing.T) {
	setupLogsHandlerDB(t)

	if err := models.DB.Create(&models.AuthKey{Model: gorm.Model{ID: 1}, Name: "生产"}).Error; err != nil {
		t.Fatalf("seed auth key: %v", err)
	}

	for _, tc := range []struct {
		query string
		want  string
	}{
		{"id=1", "生产"},
		{"id=2", ""},
		{"id=4", "admin"},
	} {
		page := queryLogPage(t, tc.query)
		checkHandlerValue(t, tc.query, len(page.Rows), 1)
		checkHandlerValue(t, tc.query, page.Rows[0].KeyName, tc.want)
	}
}

// 上游模型名候选：只取日志里观测到的、非空去重值，按字母序返回。
//
// 它是日志页"模型"筛选的下拉来源。空值必须排除——否则下拉里会多出一个
// 点一下查不到任何东西的空白项；去重保证同名多次出现只列一次。
func TestGetProviderModelList(t *testing.T) {
	setupLogsHandlerDB(t)

	var got []string
	checkAPI(t, GetProviderModelList, http.MethodGet, "/api/provider-models", nil, http.StatusOK, &got)
	want := []string{"claude-3.5", "gpt-4o", "gpt-4o-mini"}
	checkHandlerValue(t, "候选（去重、排除空值、字母序）", got, want)
}

// 在途请求还没落库，但必须出现在第一页：它们是最新发生的，也是用户最想看到
// "正在跑"的那几条。它们单独计数，不占用历史分页名额。
func TestGetRequestLogsIncludesInflightOnFirstPage(t *testing.T) {
	setupLogsHandlerDB(t)

	// 333 一定大于夹具里最大的历史 id(5)，模拟"比所有已落库行都新"。
	const inflightID = 333
	beginInflightLog(t, inflightID, models.ChatLog{
		Name:         "inflight-model",
		ProviderName: "p-live",
		Status:       consts.StatusRunning,
	})
	page := queryLogPage(t, "page=1&page_size=2")
	if len(page.Rows) == 0 {
		t.Fatal("第一页为空，在途请求未被并入")
	}
	if page.Rows[0].ID != inflightID {
		t.Fatalf("第一行应是 id 最大的在途请求(%d)，实得 %d", inflightID, page.Rows[0].ID)
	}
	if page.Rows[0].Status != string(consts.StatusRunning) {
		t.Fatalf("在途行状态 = %q, want running", page.Rows[0].Status)
	}
	if len(page.Rows) != 3 || page.Rows[1].ID != 5 || page.Rows[2].ID != 4 {
		t.Fatalf("第一页应包含在途行及完整历史页，实得 %v", page.Rows)
	}
	if page.Total != 5 || page.Pages != 3 || page.InflightTotal != 1 {
		t.Fatalf("历史分页与在途数量应分开统计，实得 %+v", page)
	}
	checkLogIDs(t, "page=2&page_size=2", []uint{2, 3}, 5)
}

func TestGetRequestLogsBoundsInflightPreview(t *testing.T) {
	setupLogsHandlerDB(t)
	for i := range common.MaxPageSize + 1 {
		beginInflightLog(t, uint(1000+i), models.ChatLog{})
	}
	page := queryLogPage(t, "page_size=1&status=running")
	if page.Total != 0 || page.InflightTotal != common.MaxPageSize+1 ||
		len(page.Rows) != common.MaxPageSize || page.Rows[0].ID != 1000+common.MaxPageSize {
		t.Fatalf("仅预览最新在途行，但保留精确计数：%+v", page)
	}
}

// 第二页不受在途合并影响：分页仍以持久化行为准，避免翻页时行在页间漂移。
func TestGetRequestLogsInflightOnlyOnFirstPage(t *testing.T) {
	setupLogsHandlerDB(t)
	beginInflightLog(t, 333, models.ChatLog{Name: "inflight-model", Status: consts.StatusRunning})
	page := queryLogPage(t, "page=2&page_size=2")
	for _, row := range page.Rows {
		if row.ID == 333 {
			t.Fatal("在途请求不该出现在第二页")
		}
	}
	if page.Total != 5 {
		t.Fatalf("第二页 total = %d, want 5（不含在途）", page.Total)
	}
}

// 时间窗口查询只取持久化行，口径与 /api/metrics/stats 一致；在途请求不进结果。
func TestGetRequestLogsTimeWindowExcludesInflight(t *testing.T) {
	setupLogsHandlerDB(t)
	beginInflightLog(t, 333, models.ChatLog{
		Name:         "u-inflight",
		ProviderName: "p-live",
		Status:       consts.StatusRunning,
		UserAgent:    "ua-1",
		SessionID:    "sess-1",
	})

	// from=0 覆盖所有时间（含在途行的当前时间），仍只能看到持久化行
	checkLogIDs(t, "page=1&page_size=10&from=0", []uint{1, 2, 3, 4, 5}, 5)
}

func TestGetRequestLogsInflightFilteredByAllConditions(t *testing.T) {
	setupLogsHandlerDB(t)
	const inflightID = 333
	beginInflightLog(t, inflightID, models.ChatLog{
		Name:          "inflight-model",
		ProviderName:  "p-live",
		ProviderModel: "m-live",
		TraceID:       "t-live",
		SessionID:     "sess-live",
		UserAgent:     "ua-live",
		AuthKeyID:     7,
		Style:         "live-style",
	})

	matchOnlyInflight := []struct {
		name  string
		query string
	}{
		{name: "name", query: "name=inflight-model"},
		{name: "provider_name", query: "provider_name=p-live"},
		{name: "provider_model", query: "provider_model=m-live"},
		{name: "status", query: "status=running"},
		{name: "style", query: "style=live-style"},
		{name: "auth_key_id", query: "auth_key_id=7"},
		{name: "trace_id", query: "trace_id=t-live"},
		{name: "session_id", query: "session_id=sess-live"},
		{name: "id", query: "id=333"},
		{name: "ua_live", query: "ua=ua-live"},
		{name: "ua_exact", query: "ua_exact=ua-live"},
	}
	for _, tt := range matchOnlyInflight {
		t.Run("命中在途/"+tt.name, func(t *testing.T) {
			checkLogIDs(t, "page=1&page_size=10&"+tt.query, []uint{inflightID}, 0)
		})
	}

	runLogFilters(t, []logFilterCase{
		{name: "session_id 不匹配时在途被排除", query: "page=1&page_size=10&session_id=sess-1", want: []uint{1, 3}},
		{name: "ua 不匹配时在途被排除", query: "page=1&page_size=10&ua=ua-1", want: []uint{1}},
		{name: "ua_exact 不匹配时在途被排除", query: "page=1&page_size=10&ua_exact=ua-1", want: []uint{1}},
		{name: "按 id 取单条不会错拿在途", query: "page=1&page_size=1&id=1", want: []uint{1}},
		{name: "密钥不匹配时排除在途", query: "auth_key_id=1,2", want: []uint{1, 2, 3}},
		{name: "状态不匹配时排除在途", query: "status=success", want: []uint{1, 4, 5}},
		{name: "供应商不匹配时排除在途", query: "provider_name=p1", want: []uint{1, 3}},
		{name: "上游模型不匹配时排除在途", query: "provider_model=gpt-4o", want: []uint{1, 3}},
		{name: "请求名不匹配时排除在途", query: "name=alpha", want: []uint{1, 3}},
		{name: "协议不匹配时排除在途", query: "style=anthropic", want: []uint{3}},
		{name: "trace_id 不匹配时排除在途", query: "trace_id=a%2Cb", want: []uint{5}},
	})
}

func TestGetRequestLogsPaginationQueryUsesRequestContext(t *testing.T) {
	setupLogsHandlerDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, w := handlerContext(jsonRequest(t, http.MethodGet, "/api/logs?page=1&page_size=20", nil).WithContext(ctx))
	GetRequestLogs(c)
	if w.Code == http.StatusOK {
		t.Fatalf("取消的请求上下文不应让分页查询成功: HTTP %d body=%s", w.Code, w.Body)
	}
}

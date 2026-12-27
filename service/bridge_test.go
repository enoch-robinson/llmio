package service

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/atopos31/llmio/balancers"
	"github.com/atopos31/llmio/bridge"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
)

// 接线的测试。翻译本身（逐字段映射、有损记账）在 bridge 包里测；这里只测属于本层的
// 判断：谁能进候选池、方向对不对、记账有没有被收下来。

func TestServableTypes(t *testing.T) {
	cases := []struct {
		style string
		want  []string
	}{
		// Anthropic 上游只支持 OpenAI 协议时，OpenAI 客户端的模型列表里也得有它，
		// 否则客户端根本发现不了这个模型
		{consts.StyleOpenAI, []string{consts.StyleOpenAI, consts.StyleChatGPT, consts.StyleOpenAIRes, consts.StyleAnthropic}},
		{consts.StyleAnthropic, []string{consts.StyleAnthropic, consts.StyleOpenAI}},
		// 订阅供应商原生支持 Responses，普通 Chat 上游仍不参与互转。
		{consts.StyleOpenAIRes, []string{consts.StyleOpenAIRes, consts.StyleChatGPT}},
		{consts.StyleGemini, []string{consts.StyleGemini}},
		{consts.StyleOpenAIDecisions, []string{consts.StyleOpenAIDecisions}},
	}
	for _, tc := range cases {
		t.Run(tc.style, func(t *testing.T) {
			got := ServableTypes(tc.style)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("ServableTypes(%q) = %v，期望 %v", tc.style, got, tc.want)
			}
		})
	}
}

func TestPoolFor(t *testing.T) {
	const chat, res, alt, sub = consts.StyleOpenAI, consts.StyleOpenAIRes, consts.StyleAnthropic, consts.StyleChatGPT
	for _, tc := range []struct {
		name, style string
		prefer      *bool
		input, want []string
	}{
		{"empty", chat, nil, nil, nil},
		{"legacy defaults to direct", chat, nil, []string{alt, chat}, []string{chat}},
		{"single direct", chat, new(true), []string{chat, alt}, []string{chat}},
		{"all direct providers", chat, nil, []string{alt, chat, chat}, []string{chat, chat}},
		{"conversion only", chat, new(true), []string{alt}, []string{alt}},
		{"weighted mix", chat, new(false), []string{chat, alt}, []string{chat, alt}},
		{"chat with subscription", chat, nil, []string{alt, sub, chat}, []string{sub, chat}},
		{"responses with subscription", res, nil, []string{alt, sub, res}, []string{sub, res}},
		{"subscription does not displace converter", chat, nil, []string{alt, sub}, []string{alt, sub}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var providers []models.Provider
			for _, style := range tc.input {
				providers = append(providers, models.Provider{Type: style})
			}
			var got []string
			for _, p := range poolFor(providers, tc.style, tc.prefer) {
				got = append(got, p.Type)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("pool=%v want=%v", got, tc.want)
			}
		})
	}
}

func TestRestrictRoutesDirectPreference(t *testing.T) {
	meta := ProvidersWithMeta{
		ProviderMap: map[uint]models.Provider{
			1: {Type: consts.StyleOpenAI},
			2: {Type: consts.StyleAnthropic},
			3: {Type: consts.StyleChatGPT},
		},
		ModelWithProviderMap: map[uint]models.ModelWithProvider{
			11: {ProviderID: 1},
			12: {ProviderID: 2},
			13: {ProviderID: 3},
		},
		WeightItems:       map[uint]int{12: 4, 13: 7},
		BackupWeightItems: map[uint]int{11: 2},
	}
	for _, tc := range []struct {
		name     string
		allowed  []uint
		prefer   *bool
		noBackup bool
		primary  map[uint]int
		backup   map[uint]int
	}{
		{
			name:    "direct backup retains subscription",
			allowed: []uint{11, 12, 13},
			primary: map[uint]int{13: 7},
			backup:  map[uint]int{11: 2},
		},
		{
			name:     "inactive direct cannot displace converter",
			allowed:  []uint{11, 12, 13},
			noBackup: true,
			primary:  map[uint]int{12: 4, 13: 7},
		},
		{
			name:    "denied direct cannot displace converter",
			allowed: []uint{12, 13},
			prefer:  new(true),
			primary: map[uint]int{12: 4, 13: 7},
		},
		{
			name:    "weighted mix still respects permissions",
			allowed: []uint{11, 12},
			prefer:  new(false),
			primary: map[uint]int{12: 4},
			backup:  map[uint]int{11: 2},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := privacy.Default()
			cfg.Policies[0].Mode = "enforce"
			cfg.Policies[0].Associations = tc.allowed
			engine, err := privacy.Compile(cfg, 1)
			requireNoError(t, err)
			routes := deepCopyProvidersWithMeta(&meta)
			routes.preferDirect = tc.prefer
			if tc.noBackup {
				routes.BackupWeightItems = nil
			}
			requireNoError(t, restrictRoutes(routes, engine.MatchRequest(1, "m"), consts.StyleOpenAI))
			if !maps.Equal(routes.WeightItems, tc.primary) || !maps.Equal(routes.BackupWeightItems, tc.backup) {
				t.Fatalf("primary=%v backup=%v", routes.WeightItems, routes.BackupWeightItems)
			}
		})
	}
}

func TestBalanceChatBridgeUnsupported(t *testing.T) {
	setupBalanceTestDB(t)
	primary, primaryCalls := newUpstream(t, http.StatusOK, `{"type":"message","role":"assistant","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
	backup, backupCalls := newUpstream(t, http.StatusOK, `{"choices":[]}`)
	const primaryID = 90101
	meta := balanceTestMeta(primary.URL, backup.URL)
	link := meta.ModelWithProviderMap[101]
	delete(meta.ModelWithProviderMap, 101)
	link.ID = primaryID
	meta.ModelWithProviderMap[primaryID] = link
	meta.WeightItems = map[uint]int{primaryID: 1}
	provider := meta.ProviderMap[1]
	provider.Type = consts.StyleAnthropic
	meta.ProviderMap[1] = provider
	meta.Breaker = true
	meta.MaxRetry = 1
	unsupported := Before{Model: "bridge-skip", raw: []byte(`{"model":"bridge-skip","n":4,"messages":[{"role":"user","content":"hi"}]}`)}
	run := func(t *testing.T, before Before, routes ProvidersWithMeta) (*models.ChatLog, error) {
		t.Helper()
		res, log, id, cancel, err := BalanceChat(t.Context(), time.Now(), consts.StyleOpenAI, before, routes, models.ReqMeta{}, NewBridgeNotes())
		if err == nil {
			res.Body.Close()
			cancel(nil)
			AbandonLog(id)
		}
		return log, err
	}
	t.Run("one POST budget", func(t *testing.T) {
		log, err := run(t, unsupported, *deepCopyProvidersWithMeta(&meta))
		if err != nil || !log.Backup || log.Retry != 0 || log.BridgeNotes != "" ||
			log.ProviderName != "backup-provider" || atomic.LoadInt32(backupCalls) != 1 {
			t.Fatalf("expected clean first dispatch to backup, log=%+v err=%v", log, err)
		}
		rows := waitChatLogs(t, unsupported.Model, 1)
		if len(rows) != 1 || rows[0].TraceID != log.TraceID || rows[0].ProviderName != "primary-provider" || rows[0].Backup || !strings.Contains(rows[0].Error, "cannot bridge") {
			t.Fatalf("unexpected skip logs: %+v", rows)
		}
	})
	t.Run("all incompatible", func(t *testing.T) {
		routes := deepCopyProvidersWithMeta(&meta)
		other := routes.ProviderMap[2]
		other.Type = consts.StyleAnthropic
		routes.ProviderMap = map[uint]models.Provider{1: provider, 2: other}
		routes.Breaker = false
		before := unsupported
		before.Model = "no-match"
		calls := atomic.LoadInt32(backupCalls)
		_, err := run(t, before, *routes)
		if err == nil || !strings.Contains(err.Error(), "cannot bridge") || !strings.Contains(err.Error(), "backup providers exhausted") || atomic.LoadInt32(backupCalls) != calls {
			t.Fatalf("expected bounded exhaustion without POST: %v", err)
		}
		if rows := waitChatLogs(t, before.Model, 2); len(rows) != 2 || rows[0].TraceID != rows[1].TraceID || rows[0].Retry != 0 || rows[1].Retry != 0 {
			t.Fatalf("expected one rejection per route: %+v", rows)
		}
	})
	t.Run("local skip after real rejection", func(t *testing.T) {
		up, calls := newUpstream(t, http.StatusUnprocessableEntity, `{"error":"original rejection"}`)
		routes := balanceTestMeta(up.URL, primary.URL)
		routes.MaxRetry = 2
		other := routes.ProviderMap[2]
		other.Type = consts.StyleAnthropic
		routes.ProviderMap[2] = other
		_, err := run(t, unsupported, routes)
		if relay, ok := errors.AsType[*RelayError](err); !ok || relay.Status != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "original rejection") || atomic.LoadInt32(calls) != 1 {
			t.Fatalf("lost last upstream failure: %v", err)
		}
	})
	t.Run("healthy after local rejections", func(t *testing.T) {
		for range balancers.MaxFailures {
			routes := deepCopyProvidersWithMeta(&meta)
			routes.BackupWeightItems = nil
			if _, err := run(t, unsupported, *routes); err == nil || !strings.Contains(err.Error(), "cannot bridge") {
				t.Errorf("expected local rejection: %v", err)
			}
		}
		log, err := run(t, Before{Model: "test-model", raw: []byte(balanceTestBody)}, *deepCopyProvidersWithMeta(&meta))
		if err != nil || log.Backup || atomic.LoadInt32(primaryCalls) != 1 {
			t.Fatalf("compatible request missed primary: log=%+v err=%v", log, err)
		}
	})
}

func TestTranslatorFor(t *testing.T) {
	cases := []struct {
		client, upstream string
		want             bool
	}{
		{consts.StyleOpenAI, consts.StyleAnthropic, true},
		{consts.StyleAnthropic, consts.StyleOpenAI, true},
		// 同协议一个字节都不动
		{consts.StyleOpenAI, consts.StyleOpenAI, false},
		{consts.StyleAnthropic, consts.StyleAnthropic, false},
		// 不参与互转的协议
		{consts.StyleOpenAIRes, consts.StyleAnthropic, false},
		{consts.StyleOpenAI, consts.StyleOpenAIRes, false},
		{consts.StyleGemini, consts.StyleOpenAI, false},
		{consts.StyleOpenAI, consts.StyleGemini, false},
	}
	for _, tc := range cases {
		tr := TranslatorFor(tc.client, tc.upstream)
		if (tr != nil) != tc.want {
			t.Fatalf("TranslatorFor(%q, %q) 存在性 = %v，期望 %v", tc.client, tc.upstream, tr != nil, tc.want)
		}
		if !tc.want {
			continue
		}
		// 方向不能反：翻了反方向的请求发出去就是 400
		req, _, err := tr.Request(clientSample(tc.client), bridge.Options{})
		if err != nil {
			t.Fatalf("请求转换失败: %v", err)
		}
		if !strings.Contains(string(req), `"messages"`) {
			t.Fatalf("两头都有 messages，形状认不出来: %s", req)
		}
	}
}

// clientSample 给两个方向各造一份最小的、能转过去的请求体。
func clientSample(style string) []byte {
	if style == consts.StyleAnthropic {
		return []byte(`{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`)
	}
	return []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`)
}

func TestBridgeNotes(t *testing.T) {
	t.Run("nil 接收者不炸", func(t *testing.T) {
		var notes *BridgeNotes
		notes.record([]bridge.Note{bridge.NoteDroppedSeed})
		if notes.String() != "" || notes.Notes() != nil {
			t.Fatal("nil 记账盒应当什么都不做")
		}
	})

	t.Run("去重并保持出现顺序", func(t *testing.T) {
		notes := NewBridgeNotes()
		notes.record([]bridge.Note{bridge.NoteDroppedSeed, bridge.NoteDroppedTopK})
		notes.record([]bridge.Note{bridge.NoteDroppedSeed, bridge.NoteDroppedUser})
		got := notes.String()
		if got != "dropped_seed,dropped_top_k,dropped_user" {
			t.Fatalf("记账串不对: %q", got)
		}
	})

	t.Run("空记账是空串", func(t *testing.T) {
		if got := NewBridgeNotes().String(); got != "" {
			t.Fatalf("没记下东西时应当给空串: %q", got)
		}
	})

	t.Run("取出来的列表改动不到盒子里", func(t *testing.T) {
		notes := NewBridgeNotes()
		notes.record([]bridge.Note{bridge.NoteDroppedSeed})
		notes.Notes()[0] = bridge.NoteDroppedUser
		if got := notes.String(); got != string(bridge.NoteDroppedSeed) {
			t.Fatalf("盒子被外面的改动影响了: %q", got)
		}
	})

	t.Run("换一家上游时从头计", func(t *testing.T) {
		// 重试：第一家要翻译、失败，第二家直连。第二家没丢任何东西，日志里就不能
		// 留着第一家的记账——那会读成"产出这次响应的上游丢了参数"
		notes := NewBridgeNotes()
		notes.record([]bridge.Note{bridge.NoteDroppedSeed})
		notes.reset()
		if got := notes.String(); got != "" {
			t.Fatalf("重置后应当是空的: %q", got)
		}
		// 重置之后还能接着记（第二家自己也有记账的话）
		notes.record([]bridge.Note{bridge.NoteDroppedTopK})
		if got := notes.String(); got != string(bridge.NoteDroppedTopK) {
			t.Fatalf("重置把盒子弄坏了: %q", got)
		}
	})

	t.Run("nil 盒子也能重置", func(t *testing.T) {
		var notes *BridgeNotes
		notes.reset()
	})
}

// upstreamRes 造一个上游响应。Content-Length 是照抄真上游的样子写上的：修复前它会被
// 原样复制给客户端，而翻译后的字节数对不上，net/http 直接把连接掐了。
func upstreamRes(body io.ReadCloser) *http.Response {
	return &http.Response{
		StatusCode:    http.StatusOK,
		Header:        http.Header{"Content-Length": []string{"999"}, "Content-Type": []string{"application/json"}},
		Body:          body,
		ContentLength: 999,
	}
}

func TestBridgeResponseNonStream(t *testing.T) {
	tr := TranslatorFor(consts.StyleOpenAI, consts.StyleAnthropic)
	if tr == nil {
		t.Fatal("这两端之间应当有翻译器")
	}

	t.Run("翻成客户端协议并记账", func(t *testing.T) {
		notes := NewBridgeNotes()
		res := upstreamRes(io.NopCloser(strings.NewReader(`{
			"id":"msg_1","type":"message","role":"assistant","model":"claude",
			"content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn"}`)))
		if err := bridgeResponse(tr, res, false, notes); err != nil {
			t.Fatalf("转换失败: %v", err)
		}
		raw, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatalf("读取失败: %v", err)
		}
		if !strings.Contains(string(raw), `"chat.completion"`) {
			t.Fatalf("没翻成 OpenAI 形状: %s", raw)
		}
		if notes.String() != "" {
			t.Fatalf("这次不该有记账: %s", notes.String())
		}
	})

	t.Run("作废上游的 Content-Length", func(t *testing.T) {
		res := upstreamRes(io.NopCloser(strings.NewReader(`{
			"id":"msg_1","type":"message","role":"assistant","model":"claude",
			"content":[{"type":"text","text":"你好"}],"stop_reason":"end_turn"}`)))
		if err := bridgeResponse(tr, res, false, NewBridgeNotes()); err != nil {
			t.Fatalf("转换失败: %v", err)
		}
		// 留着它的后果是 net/http 按旧长度校验写入，超了就把连接掐断，客户端拿到半截
		if got := res.Header.Get("Content-Length"); got != "" {
			t.Fatalf("Content-Length 还留着 %q：翻译后的字节数与上游那份对不上，必须删掉", got)
		}
		// 其余的头照旧
		if got := res.Header.Get("Content-Type"); got != "application/json" {
			t.Fatalf("不该顺手把别的头也删了: %q", got)
		}
		// 字段也要跟上：下游拿 res.ContentLength 当日志缓冲的预分配提示，留着上游的
		// 999 就是按错的长度分配。非流式翻译后长度已知，给精确值
		raw, _ := io.ReadAll(res.Body)
		if res.ContentLength != int64(len(raw)) {
			t.Fatalf("ContentLength = %d, want %d（翻译后的实际字节数）", res.ContentLength, len(raw))
		}
	})

	t.Run("流式也要作废 Content-Length", func(t *testing.T) {
		res := upstreamRes(io.NopCloser(strings.NewReader(
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m\",\"model\":\"c\"}}\n\n")))
		if err := bridgeResponse(tr, res, true, NewBridgeNotes()); err != nil {
			t.Fatalf("转换失败: %v", err)
		}
		if got := res.Header.Get("Content-Length"); got != "" {
			t.Fatalf("Content-Length 还留着 %q", got)
		}
		// 流式翻译后长度未知：-1 表示未知，不能留上游那个数当日志预分配提示
		if res.ContentLength != -1 {
			t.Fatalf("流式 ContentLength 应为 -1（未知），实得 %d", res.ContentLength)
		}
		io.ReadAll(res.Body)
	})

	t.Run("有损的地方记下来", func(t *testing.T) {
		notes := NewBridgeNotes()
		res := upstreamRes(io.NopCloser(strings.NewReader(`{
			"id":"msg_1","type":"message","role":"assistant","model":"claude",
			"content":[{"type":"thinking","thinking":"心里话","signature":"s"},{"type":"text","text":"答案"}],
			"stop_reason":"end_turn"}`)))
		if err := bridgeResponse(tr, res, false, notes); err != nil {
			t.Fatalf("转换失败: %v", err)
		}
		if _, err := io.ReadAll(res.Body); err != nil {
			t.Fatalf("读取失败: %v", err)
		}
		if notes.String() != string(bridge.NoteDroppedThinking) {
			t.Fatalf("思考块被丢掉这件事没记下来: %q", notes.String())
		}
	})

	t.Run("上游读挂了", func(t *testing.T) {
		res := upstreamRes(&failingBody{})
		if err := bridgeResponse(tr, res, false, NewBridgeNotes()); err == nil {
			t.Fatal("读挂了应当报错")
		}
	})

	t.Run("响应解不出来", func(t *testing.T) {
		res := upstreamRes(io.NopCloser(strings.NewReader(`{半截`)))
		if err := bridgeResponse(tr, res, false, NewBridgeNotes()); err == nil {
			t.Fatal("解不开的响应应当报错——给了客户端等于发出一份坏数据")
		}
	})
}

func TestBridgeResponseStream(t *testing.T) {
	tr := TranslatorFor(consts.StyleOpenAI, consts.StyleAnthropic)
	notes := NewBridgeNotes()
	// 上游是 Anthropic：思维链没有对应块，丢掉并记账。记账要读到末尾才完整——流跑到
	// 一半时的那份列表还会长
	upstream := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"model\":\"claude\",\"usage\":{\"input_tokens\":5,\"output_tokens\":1}}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"想\"}}\n\n" +
		"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\"}}\n\n" +
		"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"答案\"}}\n\n" +
		"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":2}}\n\n"

	res := upstreamRes(io.NopCloser(strings.NewReader(upstream)))
	if err := bridgeResponse(tr, res, true, notes); err != nil {
		t.Fatalf("转换失败: %v", err)
	}
	body := res.Body
	if notes.String() != "" {
		t.Fatalf("还没读完就不该有记账（列表还在长）: %q", notes.String())
	}
	raw, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	// 翻出来的必须是 OpenAI 的事件流：客户端是 OpenAI
	if !strings.Contains(string(raw), `"chat.completion.chunk"`) || !strings.Contains(string(raw), "[DONE]") {
		t.Fatalf("没翻成 OpenAI 的事件流: %s", raw)
	}
	if strings.Contains(string(raw), "想") {
		t.Fatalf("思考内容不该进客户端: %s", raw)
	}
	if notes.String() != string(bridge.NoteDroppedThinking) {
		t.Fatalf("读完之后的记账不对: %q", notes.String())
	}
	if err := body.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}
}

// failingBody 一读就报错的上游响应体。
type failingBody struct{}

func (b *failingBody) Read([]byte) (int, error) { return 0, errors.New("上游断了") }
func (b *failingBody) Close() error             { return nil }

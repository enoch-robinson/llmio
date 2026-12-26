package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/balancers"
	"github.com/atopos31/llmio/bridge"
	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/internal/planbridge"
	"github.com/atopos31/llmio/internal/replay"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/providers"
	"github.com/samber/lo"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
	"gorm.io/gorm"
)

// 撞锁重试的三个常数。
//
// 一次 SQLITE_BUSY 至少要等满驱动的 busy_timeout（5000ms）才会返回，所以次数
// 不能多：这些重试都跑在 RecordLog 的后台 goroutine 里，不占请求的连接。
// 退避用 attempt 的线性倍数——撞锁通常是"另一笔写还没提交"，几十毫秒就够。
const (
	logUpdateAttempts  = 3
	transientRetryBase = 150 * time.Millisecond
)

const (
	errorBodyLimit          = 1 << 20
	errorMatcherSampleLimit = 64 << 10
)

// readCloser 把已读前缀与剩余流拼回转发通道，同时保留原 body 的 Close。
type readCloser struct {
	io.Reader
	io.Closer
}

// sleepBackoff 是撞锁后的退避，可被 ctx 提前打断。
func sleepBackoff(ctx context.Context, attempt int) {
	d := transientRetryBase * time.Duration(attempt)
	if d > time.Second {
		d = time.Second
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// saveFailedLog 为"未进入 BalanceChat"的失败路径（模型不存在、无可用提供商）登记一条
// error 日志，并在 ioLog 开关打开时一并写入 ChatIO.Input。返回新日志 ID。
//
// 这是"压缩过的完整请求"：没有在途阶段，终态直接进异步写入队列。
// 不在请求协程中写库；只有队列满时才需要等待空位。
func saveFailedLog(ctx context.Context, style string, before Before, errMsg string) (uint, error) {
	if before.plan != nil {
		return 0, nil
	}
	authKeyID, _ := ctx.Value(consts.ContextKeyAuthKeyID).(uint)
	authKeyIOLog, _ := ctx.Value(consts.ContextKeyAuthKeyIOLog).(bool)
	id, err := allocLogID(ctx)
	if err != nil {
		return 0, err
	}
	log := models.ChatLog{
		ID:        id,
		CreatedAt: time.Now(),
		Name:      before.Model,
		Status:    consts.StatusError,
		Style:     style,
		SessionID: before.SessionID,
		AuthKeyID: authKeyID,
		ChatIO:    authKeyIOLog,
		Error:     errMsg,
	}
	if ferr := enqueueLog(ctx, log, authKeyIOLog, before.raw, nil); ferr != nil {
		return 0, ferr
	}
	return id, nil
}

// errResponseHeaderTimeout 表示在预算时间内未收到上游响应头,
// 用于区分主动的头阶段超时与客户端断开(context.Canceled)。
var errResponseHeaderTimeout = errors.New("timeout waiting for response headers")
var errAdmissionTimeout = fmt.Errorf("before dispatch: %w", errResponseHeaderTimeout)

// doWithHeaderTimeout 包装 client.Do,仅在响应头阶段施加超时:
// 计时器到点前收到响应头则停止计时,后续 body 传输不受影响。
// headerTimeout<=0 表示不限制头等待时间(与原 ResponseHeaderTimeout=0 语义一致)。
// 成功时返回的 cancel 与响应体生命周期一致,调用方在响应体消费完毕后必须调用。
func doWithHeaderTimeout(ctx context.Context, client *http.Client, req *http.Request, headerTimeout time.Duration) (*http.Response, context.CancelCauseFunc, error) {
	attemptCtx, cancelAttempt := context.WithCancelCause(ctx)
	req = req.WithContext(attemptCtx)

	var headerTimer *time.Timer
	if headerTimeout > 0 {
		headerTimer = time.AfterFunc(headerTimeout, func() {
			cancelAttempt(errResponseHeaderTimeout)
		})
	}

	res, err := client.Do(req)
	if err != nil {
		if headerTimer != nil {
			headerTimer.Stop()
			if context.Cause(attemptCtx) == errResponseHeaderTimeout {
				if chatgpt.AdmissionDenied(err) {
					err = errAdmissionTimeout
				} else {
					err = errResponseHeaderTimeout
				}
			}
		}
		cancelAttempt(nil)
		return nil, nil, err
	}
	if headerTimer != nil {
		headerTimer.Stop()
	}
	// 成功路径不 cancelAttempt:cancel 会中断后续 body 读取。
	return res, cancelAttempt, nil
}

// DecisionInputError retains the upstream validation status and JSON diagnostic.
type DecisionInputError struct {
	Status int
	Body   []byte
}

func (e *DecisionInputError) Error() string {
	return fmt.Sprintf("status: %d, body: %s", e.Status, e.Body)
}

// BalanceChat 按负载均衡策略转发请求。
// 返回的 cancel 与响应体生命周期一致,调用方在响应体消费完毕后必须调用,
// 以释放按请求包装的上游 context。
func BalanceChat(ctx context.Context, start time.Time, style string, before Before, providersWithMeta ProvidersWithMeta, reqMeta models.ReqMeta, bridgeNotes *BridgeNotes) (*http.Response, *models.ChatLog, uint, context.CancelCauseFunc, error) {
	// 每请求明细（本行与下面的 using provider / bridging protocols）都在 Debug 级：
	// 生产默认看不见，排查路由问题时设 LOG_LEVEL=debug 临时打开，不必改代码重编。
	slog.Debug("request", "model", before.Model, "stream", before.Stream, "tool_call", before.toolCall, "structured_output", before.structuredOutput, "image", before.image)

	providerMap := providersWithMeta.ProviderMap

	// 候选池的重试轮数。MaxRetry<=0（历史行或绕过校验写入的 0）按一轮算：
	// range 0 一次都不迭代，整条请求会以 "All retry failed" 秒挂。
	maxRetry := max(providersWithMeta.MaxRetry, 1)

	// 自愈策略在重试循环外读一次；删参预算决定内层最多降级几次。
	selfHeal := GetSelfHealPolicy(ctx)
	// Decision questions and evidence must never be removed to make a retry pass.
	canHeal := selfHeal.Enabled && style != consts.StyleOpenAIDecisions
	healDrops := selfHeal.MaxDrops
	if healDrops <= 0 {
		healDrops = SelfHealMaxDrops
	}

	// 主池与备用池各自独立构建：备用关联不参与日常轮询，
	// 只有主池在本请求内被清空（所有主关联都失败出局）后才会接管，且只降不升。
	newBalancer := func(items map[uint]int) balancers.Balancer {
		var b balancers.Balancer
		switch providersWithMeta.Strategy {
		case consts.BalancerRotor:
			b = balancers.NewRotor(items)
		default:
			b = balancers.NewLottery(items)
		}
		// 是否开启熔断
		if providersWithMeta.Breaker {
			b = balancers.BalancerWrapperBreaker(b)
		}
		return b
	}

	// balancer 在本请求内可变：主池耗尽后指向备用池
	balancer := newBalancer(providersWithMeta.WeightItems)
	backupBalancer := newBalancer(providersWithMeta.BackupWeightItems)
	hasBackup := len(providersWithMeta.BackupWeightItems) > 0
	usingBackup := false

	// 降级状态提示：终态错误与候选池中途清空都要带上它，
	// 便于区分「主关联本身就不够用」和「连备用也挂了」
	backupHint := func() string {
		if usingBackup {
			return " (backup providers exhausted)"
		}
		return ""
	}

	// 响应头阶段超时:仅约束等待响应头的时间,收到响应头即停止计时,
	// 不限制流式 body 的传输时长;首字延迟高的推理模型也能在预算内建立流。
	responseHeaderTimeout := time.Second * time.Duration(providersWithMeta.TimeOut)

	authKeyID, _ := ctx.Value(consts.ContextKeyAuthKeyID).(uint)
	authKeyIOLog, _ := ctx.Value(consts.ContextKeyAuthKeyIOLog).(bool)

	plan := before.plan
	base := plan
	var restorePreflight func()
	if base != nil && base.HasRoutes() {
		// Publish only the terminal attempt's grants and counters back to
		// the handler, including on a pre-dispatch rejection.
		defer func() { *base = *plan }()
	}
	var traceID string
	if plan == nil {
		traceID = NewLogTrace()
	} else {
		traceID = plan.Trace
		authKeyIOLog = false
		reqMeta = models.ReqMeta{Header: reqMeta.Header}
	}

	// 最后一次失败的真实原因（由 fail 闭包在每轮失败时刷新）。轮询池空或
	// 重试耗尽时跟着收尾错误一起透给客户端——没有它，客户端只看得到一句
	// 无从下手的 "All retry failed"，真实原因要进库翻 chat_logs.error 才有。
	lastErr := error(nil)
	// 最后一轮失败的分类信息：上游状态码与安全的 Retry-After，用于在重试耗尽
	// 或候选池为空时构造有意义的 *RelayError。
	var lastFailure relayFailure
	lastSubscription := false
	var subscriptionErr error

	// fail 在重试循环外声明一次（闭包逐轮重建是无谓的分配）。当轮的 log 以值
	// 传入：失败记录要按"这一家"快照——下一轮开头 bridgeNotes 会被清空，
	// 而"这一家失败时我们丢了什么"正是排查重试时要看的东西。
	// lastErr 一并收下：全部尝试耗尽后客户端只拿得到一句 "All retry failed"，
	// 真实原因（预检拒绝的原文、上游的 400 报文）必须跟着透出去，否则排查
	// 只能进库里翻 chat_logs.error。
	// fail 只入队、不直接写库；持续过载时入队也会等待。
	// 入队失败（记录器关闭）只记一条错误；客户端的真实失败原因仍由
	// lastErr 透出，不依赖日志是否写成功。
	fail := func(err error, currentLog models.ChatLog) {
		if plan != nil {
			// Keep only a fixed attribution, never a URL or nested error.
			if context.Cause(ctx) == privacy.Unavailable {
				err = privacy.Unavailable
			} else if providersWithMeta.mixed && IsClientCancel(ctx, err) {
				err = errors.New(errClientCancelReason)
			} else {
				err = errors.New("protected upstream attempt failed")
			}
		} else {
			currentLog.BridgeNotes = bridgeNotes.String()
		}
		if currentLog.UpstreamStyle == consts.StyleChatGPT {
			currentLog.BridgeNotes = bridgeNotes.subscriptionResult().tierNotes(currentLog.BridgeNotes)
		}
		lastErr = err
		if qerr := enqueueLog(context.Background(), currentLog.WithError(err), currentLog.ChatIO, before.raw, nil); qerr != nil {
			slog.Error("enqueue retry log error", "log_id", currentLog.ID, "error", qerr)
		}
	}
	stopError := func(stage ErrStage) error {
		if context.Cause(ctx) == privacy.Unavailable {
			return privacy.Unavailable
		}
		return MarkStage(stage, ctx, ctx.Err())
	}
	// Mixed routes may terminate without another pass through the retry
	// loop. Check the original request, not the per-attempt timeout, before
	// classifying a canceled operation as an upstream or breaker failure.
	requestStopped := func(stage ErrStage, log models.ChatLog) error {
		if !providersWithMeta.mixed || ctx.Err() == nil {
			return nil
		}
		err := stopError(stage)
		fail(err, log)
		return err
	}

	// 会话键在重试循环外解析一次：同一次请求的各次重试共用同一会话��，
	// 避免重试期间会话漂移（随机兜底分支尤其需要）
	sessionKey := ""
	if plan == nil {
		sessionKey = ResolveSessionKey(reqMeta.Header, before.SessionID, before.Model, authKeyID, before.raw)
	}

	// 重试预算：TimeOut<=0 视为不限时。time.NewTimer(0) 会立即到点，整条请求
	// 1ms 内就以 "retry time out" 失败——那不是"不限时"的意思。
	var timerC <-chan time.Time
	var retryDeadline time.Time
	if providersWithMeta.TimeOut > 0 {
		retryDeadline = time.Now().Add(responseHeaderTimeout)
		timer := time.NewTimer(time.Until(retryDeadline))
		defer timer.Stop()
		timerC = timer.C
	}
	// Local admission refusals remove a candidate but do not spend a POST.
	// Every such skip shrinks the current pool, so the loop remains bounded.
	for retry := 0; retry < maxRetry; retry++ {
		select {
		case <-ctx.Done():
			return nil, nil, 0, nil, stopError(StageUpstreamRequest)
		case <-timerC:
			return nil, nil, 0, nil, makeTerminalError("retry time out", relayFailure{timedOut: true}, true, plan == nil && !lastSubscription)
		default:
			// 熔断器在 Pop 时才剔除已熔断的节点，取完再判断主池是否耗尽。
			// 跳过节点不消耗派发次数。仅降权的 429 仍留在主池。
			id, err := balancer.Pop()
			if err != nil && hasBackup && !usingBackup && balancer.Empty() {
				balancer = backupBalancer
				usingBackup = true
				slog.Warn("all primary providers exhausted, falling back to backup providers",
					"model", before.Model, "retry", retry, "traceID", traceID)
				id, err = balancer.Pop()
			}
			if err != nil {
				if subscriptionErr != nil {
					return nil, nil, 0, nil, subscriptionErr
				}
				msg := fmt.Sprintf("balancer pop err: %v, traceID: %s%s", err, traceID, lastErrorSuffix(lastErr)+backupHint())
				if _, lerr := saveFailedLog(ctx, style, before, msg); lerr != nil {
					slog.Error("save failed log error", "error", lerr)
				}
				return nil, nil, 0, nil, makeTerminalError(msg, lastFailure, lastErr != nil, plan == nil && !lastSubscription)
			}

			modelWithProvider, ok := providersWithMeta.ModelWithProviderMap[id]
			if !ok {
				// 数据不一致，移除该模型避免下次重复命中
				balancer.Delete(id)
				continue
			}

			provider := providerMap[modelWithProvider.ProviderID]
			if base != nil && base.HasRoutes() {
				err = before.prepareRoute(ctx, base, provider.ID, id)
				plan = before.plan
				if err != nil {
					return nil, nil, 0, nil, err
				}
			} else if restorePreflight != nil {
				restorePreflight()
				restorePreflight = nil
			}

			// 解析后的 provider 随路由缓存一起复用：配置 JSON 只在缓存填充时解一次，
			// 而不是每请求（含每次重试）都 json.Unmarshal 一遍。
			chatModel, ok := providersWithMeta.ParsedProviders[provider.ID]
			subscription := provider.Type == consts.StyleChatGPT
			lastSubscription = subscription
			subscriptionErr = nil
			lastFailure = relayFailure{}
			var client *http.Client
			var subscriptionStart time.Time
			if subscription {
				if !subscriptionAllowed(ctx, before.Model) {
					return nil, nil, 0, nil, chatgpt.ErrForbidden
				}
				// Attribute even slow/failed calls to the authorization at dispatch,
				// not to a replacement account connected while waiting for the body.
				transport, boundAt, bindErr := chatgpt.Default.BindForLog(provider.ID, authKeyID, modelWithProvider.ProviderModel, style == consts.StyleOpenAI, before.Stream)
				if bindErr != nil {
					// The grant may have changed since the per-request pool was built.
					if providersWithMeta.mixed {
						subscriptionErr = bindErr
						balancers.Skip(balancer, id)
						retry--
						continue
					}
					return nil, nil, 0, nil, bindErr
				}
				subscriptionStart = boundAt
				client = &http.Client{Transport: transport}
				chatModel = &providers.OpenAIRes{BaseURL: chatgpt.Base}
			} else if !ok {
				chatModel, err = providers.New(provider.Type, provider.Config, provider.Proxy)
				if err != nil {
					return nil, nil, 0, nil, err
				}
			}

			if !subscription {
				if plan != nil {
					client = providers.ProtectedClient(provider.Proxy)
				} else {
					client = providers.GetClient(provider.Proxy)
					if providersWithMeta.mixed {
						// A redirected POST may already have run. Do not replay it
						// or mistake a second-hop dial failure for a first-hop one.
						local := *client
						local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
						client = &local
					}
				}
			}

			slog.Debug("using provider", "provider", provider.Name, "model", modelWithProvider.ProviderModel)

			// 每换一家上游，记账从头计：上一家的记账若留着，最终那条日志就会记着
			// 产出这次响应的那家**没做过**的改写
			bridgeNotes.reset()

			// 客户端协议与上游协议不同时插一层翻译。候选池里可能混着两种协议的上游
			// （见 ProvidersWithMetaBymodelsName），所以每次 Pop 之后重新判一次方向
			translator := TranslatorFor(style, provider.Type)
			if translator != nil {
				slog.Debug("bridging protocols", "from", style, "to", provider.Type, "provider", provider.Name)
			}

			// 分时段计价：按请求发起时刻 + **这一条关联的**峰谷条款解析出
			// 生效单价并快照进日志。快照的是实际生效价，因此历史成本不会被
			// 后来的时段配置改动所改写。
			inputPrice, cacheReadPrice, outputPrice, peakPeriod := ResolvePricingFor(
				ctx, start, modelWithProvider.Peak,
				lo.FromPtrOr(modelWithProvider.InputPrice, 0),
				lo.FromPtrOr(modelWithProvider.CacheReadPrice, 0),
				lo.FromPtrOr(modelWithProvider.OutputPrice, 0),
			)

			if subscription {
				inputPrice, cacheReadPrice, outputPrice = 0, 0, 0
			}
			log := models.ChatLog{
				CreatedAt:      subscriptionStart,
				Name:           before.Model,
				TraceID:        traceID,
				ProviderModel:  modelWithProvider.ProviderModel,
				ProviderName:   provider.Name,
				Backup:         usingBackup,
				Status:         consts.StatusRunning,
				Style:          style,
				UpstreamStyle:  provider.Type,
				UserAgent:      reqMeta.UserAgent,
				RemoteIP:       reqMeta.RemoteIP,
				AuthKeyID:      authKeyID,
				SessionID:      before.SessionID,
				ChatIO:         authKeyIOLog,
				Retry:          retry,
				ProxyTime:      time.Since(start),
				InputPrice:     inputPrice,
				CacheReadPrice: cacheReadPrice,
				OutputPrice:    outputPrice,
				Currency:       modelWithProvider.Currency,
				PeakPeriod:     peakPeriod,
			}
			// 根据请求原始请求头 是否透传请求头 自定义请求头 构建新的请求头
			withHeader := lo.FromPtrOr(modelWithProvider.WithHeader, false)
			var headers http.Header
			if plan == nil {
				headers = BuildHeaders(reqMeta.Header, withHeader, modelWithProvider.CustomerHeaders, before.Stream, HeaderVars{
					Session:       sessionKey,
					SessionID:     before.SessionID,
					Model:         before.Model,
					ProviderModel: modelWithProvider.ProviderModel,
					TraceID:       traceID,
					AuthKeyID:     authKeyID,
				})
			} else {
				headers = SafeSource(reqMeta.Header)
				// Session templates may only receive an unlinkable alias. Never
				// forward raw values or arbitrary configured identity templates.
				for key, val := range modelWithProvider.CustomerHeaders {
					switch http.CanonicalHeaderKey(key) {
					case "X-Session-Id", "Session-Id", "X-Session":
						if val == "{{session}}" || val == "{{session_id}}" {
							headers.Set(key, newRandomID())
						}
					}
				}
			}
			// 请求体：先按上游协议翻译，再套上关联行的 extra_body。
			// 顺序不能反——extra_body 挂在这一条关联上，是按**上游协议**写的；先套再翻
			// 的话，翻译层会把这些键当不认识的字段丢掉
			reqBody := before.raw
			segmented := !subscription && before.prepared != nil && translator == nil && len(modelWithProvider.ExtraBody) == 0 && !before.hasSessionID
			if before.prepared != nil {
				if segmented {
					reqBody = []byte(`{"model":""}`)
				} else {
					reqBody, err = before.prepared.Bytes()
					if err != nil {
						return nil, nil, 0, nil, err
					}
				}
			}
			if translator != nil {
				converted, notes, err := translator.Request(reqBody, bridge.Options{})
				if err != nil {
					// 翻不过去 = 这家上游服务不了。与 BuildReq 失败同一条路：记账、
					// 移出待选、换下一家
					fail(fmt.Errorf("bridge request: %w", err), log)
					balancer.Delete(id)
					continue
				}
				bridgeNotes.record(notes)
				reqBody = converted
			}

			// session_id 不能透给上游。before.hasSessionID 是解析请求体时顺手记下的，
			// 省掉每次转发/自愈重发对整包 body 的重复扫描。两个前提必须同时成立：
			//   1. 没有经过协议转换——翻译层的两个请求结构体都没有 session_id 字段，
			//      转换产物里不可能还留着它（见 bridge/openai.go 与 anthropic.go）；
			//   2. extra_body 为空——extra_body 可能把 session_id 重新加回来，此时
			//      宁可退回到"交给 buildUpstreamBodyKnown 再判断一次"。
			// 任一前提不成立都取保守值 true：多一次存在性扫描/删除，行为与旧代码一致。
			hasSessionID := (before.hasSessionID && translator == nil) || len(modelWithProvider.ExtraBody) > 0
			rawBody, err := buildUpstreamBodyKnown(reqBody, modelWithProvider.ExtraBody, hasSessionID)
			if err != nil {
				fail(err, log)
				balancer.Delete(id)
				continue
			}

			attemptCtx := ctx
			var tier string
			tierFallback := false
			if subscription {
				attemptCtx = bridgeNotes.subscriptionContext(ctx, before.clientUsage)
				if breaker, ok := balancer.(*balancers.Breaker); ok {
					// Both client modes consume upstream SSE. Only the terminal
					// event settles route health, never the initial HTTP 200.
					attemptCtx = chatgpt.WithRouteHealth(attemptCtx, func(healthy bool) {
						if healthy {
							breaker.Success(id)
						} else {
							breaker.RecordFailure(id)
						}
					})
				}
				var dropped []string
				var original []byte
				if len(modelWithProvider.ExtraBody) > 0 {
					original = reqBody
				}
				rawBody, dropped, tier, err = planbridge.PrepareWithClientTier(rawBody, original, modelWithProvider.ProviderModel, style == consts.StyleOpenAI, modelWithProvider.TierPolicy)
				if err != nil {
					fail(err, log)
					if providersWithMeta.mixed && planbridge.TierConflict(err) {
						subscriptionErr = fmt.Errorf("%w: %v", chatgpt.ErrInvalid, err)
						balancers.Skip(balancer, id)
						retry--
						continue
					}
					return nil, nil, 0, nil, fmt.Errorf("%w: %v", chatgpt.ErrInvalid, err)
				}
				attemptCtx = bridgeNotes.tierContext(attemptCtx, tier, false)
				for i, field := range dropped {
					dropped[i] = "dropped_" + field
					bridgeNotes.record([]bridge.Note{bridge.Note(dropped[i])})
				}
				if plan != nil {
					// 隐私日志只允许适配器枚举的固定短码，不写参数值或动态桥接说明。
					log.BridgeNotes = strings.Join(dropped, ",")
				}
			}

			// ---- 内层自愈闭环（计划 §3.5）：上游点名"不认识的参数"时，从实发
			// 请求体删掉该参数、同一家立即重发。改的是实发字节，不重跑翻译与
			// extra_body（同一家上游的翻译产物是确定的）；drops 随本轮外层迭代
			// 生命周期，不跨家携带——A 家不收的参数 B 家可能收，每家用一次 400
			// 换判据，代价可接受。自愈成功不触发 Delete，不污染熔断计数。
			maxDrops := healDrops
			var drops map[string]bool
			healed := 0
			downgraded := false

			var res *http.Response
			var cancelAttempt context.CancelCauseFunc
			nextProvider := false // 跳出内层后是否换下一家
			for {
				// 自愈的多发也受总超时约束：timer 是全请求预算
				select {
				case <-ctx.Done():
					return nil, nil, 0, nil, stopError(StageUpstreamRequest)
				case <-timerC:
					return nil, nil, 0, nil, makeTerminalError("retry time out", relayFailure{timedOut: true}, true, plan == nil && !subscription)
				default:
				}
				lastFailure = relayFailure{}

				// 每次都重建请求：删参改的是 rawBody，BuildReq 必须带着新字节重打
				if plan != nil {
					plan.ProviderID, plan.AssociationID = provider.ID, id
					domain := privacyDomain(plan, provider)
					if !plan.Permits(domain, id) {
						return nil, nil, 0, nil, privacy.Unavailable
					}
					if subscription || translator != nil || len(modelWithProvider.ExtraBody) > 0 || healed > 0 || downgraded {
						if !base.HasRoutes() && restorePreflight == nil && (retry+1 < maxRetry || subscription && providersWithMeta.mixed) {
							restorePreflight = plan.SnapshotPreflight()
						}
						recheck := plan.Recheck
						if subscription && style == consts.StyleOpenAI {
							recheck = plan.RecheckConvertedChat
						}
						rawBody, err = recheck(ctx, rawBody, domain, id, before.Model)
						if err != nil {
							return nil, nil, 0, nil, err
						}
					}
					plan.DomainUsed = domain
				}
				req, err := chatModel.BuildReq(ctx, headers, modelWithProvider.ProviderModel, rawBody)
				if err != nil {
					fail(err, log)
					// 构建请求失败 移除待选
					balancer.Delete(id)
					nextProvider = true
					break
				}

				if plan != nil {
					if providersWithMeta.generation != routeGeneration.Load() || plan.Engine != PrivacyEngine() || !safeEndpoint(req, provider, modelWithProvider.ProviderModel) {
						return nil, nil, 0, nil, privacy.Unavailable
					}
					if segmented {
						if err := before.prepared.Replay(req, modelWithProvider.ProviderModel); err != nil {
							return nil, nil, 0, nil, err
						}
					}
				}
				if plan == nil {
					if current := PrivacyEngine().MatchRequest(authKeyID, before.Model); current != nil && current.AppliesTo(provider.ID, id) {
						return nil, nil, 0, nil, privacy.Unavailable
					}
				}
				headerTimeout := responseHeaderTimeout
				if !retryDeadline.IsZero() {
					remaining := time.Until(retryDeadline)
					if remaining <= 0 {
						return nil, nil, 0, nil, makeTerminalError("retry time out", relayFailure{timedOut: true}, true, plan == nil && !subscription)
					}
					if headerTimeout <= 0 || remaining < headerTimeout {
						headerTimeout = remaining
					}
				}
				// Activation counts an audit attempt. Local preparation can use
				// up the deadline without any request reaching the transport.
				if plan != nil {
					if segmented {
						plan.ActivatePrepared()
					} else {
						plan.Activate(rawBody)
					}
				}
				if providersWithMeta.mixed && !subscription {
					// A forwarded Idempotency-Key must not let net/http replay
					// a POST on a stale connection outside the balancer's budget.
					req.GetBody = nil
				}
				res, cancelAttempt, err = doWithHeaderTimeout(attemptCtx, client, req, headerTimeout)
				if err != nil {
					if subscription && plan != nil && (chatgpt.AdmissionDenied(err) || errors.Is(err, errAdmissionTimeout)) {
						// Activate prepared the privacy mapping but no POST was sent.
						plan.Attempts--
					}
					if stopped := requestStopped(StageUpstreamRequest, log); stopped != nil {
						return nil, nil, 0, nil, stopped
					}
					// Retry only an explicit pre-stream HTTP tier rejection. Reuse
					// the bound grant, route, deadline and privacy checks. A failed
					// SSE event (including an aggregate) never enters this branch.
					if subscription && tier == "fast" && modelWithProvider.FastFallback && errors.Is(err, chatgpt.ErrFastRejected) {
						rawBody, err = sjson.SetBytes(rawBody, "service_tier", "default")
						if err != nil {
							fail(chatgpt.ErrInvalid, log)
							return nil, nil, 0, nil, chatgpt.ErrInvalid
						}
						tier = "default"
						tierFallback = true
						attemptCtx = bridgeNotes.tierContext(attemptCtx, tier, true)
						continue
					}
					lastFailure = relayFailure{timedOut: isTimeoutFailure(err)}
					// doWithHeaderTimeout 失败常常是裸的 "context canceled"：客户端一断开，绑定在
					// 请求 ctx 上的上游调用会被一并取消。打上阶段与归因后再落库，
					// 否则日志里只剩下六个字母，看不出是客户端跑了还是上游没连上。
					// 头阶段超时已被包装层区分为 errResponseHeaderTimeout（cancel 已在内部释放）。
					fail(MarkStage(StageUpstreamRequest, ctx, err), log)
					if subscription {
						if !providersWithMeta.mixed || !chatgpt.CanFailover(err) {
							return nil, nil, 0, nil, err
						}
						subscriptionErr = err
						// Admission and tier limits are not failures of the whole
						// association. Only a rejected upstream service counts.
						if errors.Is(err, chatgpt.ErrResponse) {
							balancer.Delete(id)
						} else {
							balancers.Skip(balancer, id)
						}
						if chatgpt.AdmissionDenied(err) && !tierFallback {
							retry--
						} else if retry+1 >= maxRetry {
							return nil, nil, 0, nil, err
						}
					} else {
						balancer.Delete(id)
						if providersWithMeta.mixed && !replay.DialFailed(err) {
							return nil, nil, 0, nil, makeTerminalError(lastErr.Error(), lastFailure, true, plan == nil)
						}
					}
					nextProvider = true
					break
				}

				if subscription && !before.Stream && res.StatusCode == http.StatusOK {
					// Upstream always streams. Wait for a valid terminal event after
					// stopping the header timer but before committing a downstream 200.
					body, aggregateErr := planbridge.CheckAggregate(res.Body)
					if aggregateErr != nil {
						res.Body.Close()
						cancelAttempt(nil)
						var failure *planbridge.AggregateError
						if errors.As(aggregateErr, &failure) && failure.Usage != nil {
							log.Usage = subscriptionUsage(*failure.Usage)
						}
						reason := bridgeNotes.subscriptionResult().failure
						if reason == nil {
							reason = chatgpt.ErrResponse
						}
						fail(MarkStage(StageResponseStream, ctx, reason), log)
						return nil, nil, 0, nil, reason
					}
					res.Body = body
				}
				if relaySuccessStatus(res.StatusCode, plan != nil, subscription, translator != nil) {
					break
				}

				lastFailure = relayFailure{status: res.StatusCode, retryAfter: res.Header.Get("Retry-After")}
				// 错误体只进日志与自愈判定，闸在 1MB 防病态上游打爆内存与日志
				byteBody, rerr := readErrorBody(res.Body, cancelAttempt, retryDeadline)
				res.Body.Close()
				// 非 200 的每一次尝试到此终结——自愈重发或换下一家都会新开 attempt,
				// 释放本次按请求包装的 context
				cancelAttempt(nil)
				if stopped := requestStopped(StageResponseStream, log); stopped != nil {
					return nil, nil, 0, nil, stopped
				}
				if rerr != nil && plan == nil {
					slog.Error("read body error", "error", rerr)
				}
				if errors.Is(rerr, errResponseBodyTimeout) {
					lastFailure.timedOut = true
				}
				contentType := res.Header.Get("Content-Type")
				complete := rerr == nil && len(byteBody) < errorBodyLimit
				safeRetry := !providersWithMeta.mixed || (res.StatusCode >= 400 && complete && replay.Rejection(res.StatusCode, contentType, byteBody))
				if style == consts.StyleOpenAIDecisions && (res.StatusCode == http.StatusBadRequest || res.StatusCode == http.StatusUnprocessableEntity) {
					err := &DecisionInputError{Status: res.StatusCode, Body: byteBody}
					fail(err, log)
					return nil, nil, 0, nil, err
				}

				if segmented && canHeal && healableStatusCodes[res.StatusCode] {
					rawBody, err = before.prepared.Bytes()
					if err != nil {
						return nil, nil, 0, nil, err
					}
					segmented = false
				}
				// 自愈判定：判据三层全过（状态码 + 短语提取 + 四道闸）才删参
				if canHeal && healed < maxDrops && healableStatusCodes[res.StatusCode] &&
					(safeRetry || complete && !strings.Contains(strings.ToLower(contentType), "text/event-stream") && plainParamComplaint(byteBody)) {
					if path, ok := DetectParamComplaint(res.StatusCode, byteBody); ok && PlanDrop(rawBody, path, drops) {
						if drops == nil {
							drops = map[string]bool{}
						}
						drops[path] = true
						healed++
						rawBody = ApplyDrop(rawBody, path)
						bridgeNotes.record([]bridge.Note{bridge.Note(SelfHealNotePrefix + path)})
						// 自愈也是一次真实上游调用，失败行与最终成功行都如实计数
						log.Retry = retry + healed
						fail(fmt.Errorf("status: %d, body: %s (self-heal: dropped %s)", res.StatusCode, string(byteBody), path), log)
						continue
					}
				}

				if !safeRetry {
					if res.StatusCode == http.StatusTooManyRequests {
						balancer.Reduce(id)
					}
					fail(fmt.Errorf("status: %d, ambiguous upstream response", res.StatusCode), log)
					return nil, nil, 0, nil, makeTerminalError(lastErr.Error(), lastFailure, true, plan == nil)
				}

				// 工具内容数组的运行时降级：搬运过去的块数组被上游以类型错点名时，
				// 压回纯文本（丢图、留文本）重发。与删参同一认识论——先发完整形状，
				// 被点名拒收才降级且留痕；一条独立于删参预算（每家最多一次）
				if canHeal && !downgraded && healableStatusCodes[res.StatusCode] &&
					toolContentArrayPattern.MatchString(complaintText(byteBody)) {
					if next, droppedImgs := FlattenToolContent(rawBody); droppedImgs >= 0 && !bytes.Equal(next, rawBody) {
						downgraded = true
						rawBody = next
						if droppedImgs > 0 {
							bridgeNotes.record([]bridge.Note{bridge.NoteDroppedToolResultImage})
						}
						log.Retry = retry + healed + 1
						fail(fmt.Errorf("status: %d, body: %s (downgrade: tool content to text, %d image(s) dropped)", res.StatusCode, string(byteBody), droppedImgs), log)
						continue
					}
				}

				fail(fmt.Errorf("status: %d, body: %s", res.StatusCode, string(byteBody)), log)

				if res.StatusCode == http.StatusTooManyRequests {
					// 达到RPM限制 降低权重
					balancer.Reduce(id)
				} else {
					// 非RPM限制 移除待选
					balancer.Delete(id)
				}
				res = nil
				nextProvider = true
				break
			}
			if nextProvider {
				continue
			}

			if provider.ErrorMatcher != "" && !strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "text/event-stream") {
				head, complete, readErr := sampleProviderResponse(res, before.Stream)
				if stopped := requestStopped(StageResponseStream, log); stopped != nil {
					res.Body.Close()
					cancelAttempt(nil)
					return nil, nil, 0, nil, stopped
				}
				if matched, sample := matchProviderBodyError(string(head), provider.ErrorMatcher); matched || readErr != nil {
					res.Body.Close()
					cancelAttempt(nil)
					balancer.Delete(id)
					if providersWithMeta.mixed && (!complete || !replay.Rejection(res.StatusCode, res.Header.Get("Content-Type"), head)) {
						fail(errors.New("ambiguous upstream response during provider error check"), log)
						return nil, nil, 0, nil, makeTerminalError(lastErr.Error(), lastFailure, true, plan == nil)
					}
					if readErr != nil {
						fail(fmt.Errorf("read body failed: %w", readErr), log)
					} else {
						fail(fmt.Errorf("response matched provider error sample %q, body: %s", sample, head), log)
					}
					continue
				}
			}

			// 响应体：翻成客户端协议之后再交出去。必须在转发与记录**之前**——
			// 客户端看到的和 ChatLog 记的都得是客户端协议（记录用的 processer 是按
			// 客户端协议选的）
			if translator != nil {
				translator.StrictResponses = plan != nil
				translator.CheckResponse = plan.ToolResponseGuard(before.Stream)
				if plan != nil && !before.Stream {
					res.Body = http.MaxBytesReader(nil, res.Body, 32<<20)
				}
				if err := bridgeResponse(translator, res, before.Stream, bridgeNotes); err != nil {
					res.Body.Close()
					cancelAttempt(nil)
					if stopped := requestStopped(StageResponseStream, log); stopped != nil {
						return nil, nil, 0, nil, stopped
					}
					fail(fmt.Errorf("bridge response: %w", err), log)
					balancer.Delete(id)
					if errors.Is(err, bridge.ErrInvalidResponse) {
						return nil, nil, 0, nil, privacy.BadResponse
					}
					if providersWithMeta.mixed {
						return nil, nil, 0, nil, makeTerminalError(lastErr.Error(), lastFailure, true, plan == nil)
					}
					continue
				}
			}

			if !subscription {
				balancer.Success(id)
			}

			// 成功返回前把累计的协议改写/自愈记账快照进 log：调用方可能
			// 在 RecordLog 之外直接消费（RecordLog 读完全流后会再覆盖一次）。
			if plan == nil {
				log.BridgeNotes = bridgeNotes.String()
			}
			// 这里就把 ID 定下来并登记在途。BeginLog 只是内存操作，不碰数据库——
			// 客户端不必再等一次 INSERT 才能开始收流（旧路径里那是唯一致 500 的写）。
			logID, berr := BeginLog(log)
			if berr != nil {
				// 记录器已关闭（进程正在退出）：不记录这条，但仍把响应交给客户端。
				// 服务正在收尾时"少一条日志"远好过"让在途请求失败"。
				slog.Warn("日志记录器已关闭，本次请求不记录", "trace_id", log.TraceID, "error", berr)
			}
			return res, &log, logID, cancelAttempt, nil
		}
	}

	msg := fmt.Sprintf("All retry failed, trace ID: %s%s", traceID, lastErrorSuffix(lastErr)+backupHint())
	return nil, nil, 0, nil, makeTerminalError(msg, lastFailure, lastErr != nil, plan == nil && !lastSubscription)
}

// lastErrorSuffix 把最后一次失败的原因拼进收尾错误。截断 500 字符，与
// ClassifyError 对 raw 的截断同款——错误体可能是整份上游报文，不截会爆破
// 客户端的 500 响应。没有失败过（首轮就池空）时返回空串。
func lastErrorSuffix(lastErr error) string {
	if lastErr == nil {
		return ""
	}
	return ", last error: " + Truncate(lastErr.Error(), 500)
}

// buildUpstreamBody 是给测试与"不知道 session_id 是否存在"的调用方用的版本：
// 套完 extra_body 后自己扫一遍 body 判断。生产热路径走 buildUpstreamBodyKnown，
// 用 Before 解析时顺手记下的 hasSessionID 省掉这次整包扫描。
func buildUpstreamBody(raw []byte, extraBody map[string]any) ([]byte, error) {
	rawBody, err := applyExtraBody(raw, extraBody)
	if err != nil {
		return nil, err
	}
	// 先判在不在：sjson.DeleteBytes 找不到键时不会重编码 body，但定位本身要扫
	// 一遍；绝大多数请求根本没有这个键，扫是白扫。键不在时返回原切片（指针都不变）。
	if !gjson.GetBytes(rawBody, "session_id").Exists() {
		return rawBody, nil
	}
	return deleteSessionID(rawBody)
}

// buildUpstreamBodyKnown 与 buildUpstreamBody 相同，但由调用方提供 session_id
// 是否存在，避免在每次重试/自愈重发时重复扫描整包 body。
//
// 正确性依据：hasSessionID 必须等于"套完 extra_body 之后 body 里是否存在
// 顶层 session_id"。生产调用方按这个语义取值（见 chat.go 的说明）；即使取错，
// 后果也只是多删一个不存在的键（无副作用）或漏删一个客户端显式传入的键——
// 后者是契约问题，所以调用方在协议转换或 extra_body 非空时取保守值 true。
func buildUpstreamBodyKnown(raw []byte, extraBody map[string]any, hasSessionID bool) ([]byte, error) {
	rawBody, err := applyExtraBody(raw, extraBody)
	if err != nil {
		return nil, err
	}
	if !hasSessionID {
		return rawBody, nil
	}
	return deleteSessionID(rawBody)
}

// applyExtraBody 把关联行配置的 extra_body 写进请求体。
//
// 旧实现每个 key 调一次 sjson.SetBytes，而 sjson 每次都会重新拼整份文档：
// k 个 key 就是 k 次 O(n) 拷贝。常见配置（temperature/top_p 这类新顶层键）
// 被合并成一次追加，只分配、复制一遍；只有已存在的键或嵌套路径才逐个退回 sjson。
//
// extra_body 为空时原样返回，**不复制** body。追加路径也不会改写传入的 raw：
// 它分配新缓冲区，日志仍记录客户端原始请求体。
func applyExtraBody(raw []byte, extraBody map[string]any) ([]byte, error) {
	if len(extraBody) == 0 {
		return raw, nil
	}

	rawBody := raw
	var appendKeys []string
	var fragment []byte
	var deferred []string
	var existing []string
	for key, value := range extraBody {
		if !isSimpleExtraBodyKey(key) {
			deferred = append(deferred, key)
			continue
		}
		if existing == nil {
			existing = topLevelKeys(rawBody)
		}
		if containsKey(existing, key) {
			deferred = append(deferred, key)
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			deferred = append(deferred, key)
			continue
		}
		if len(fragment) > 0 {
			fragment = append(fragment, ',')
		}
		keyJSON, _ := json.Marshal(key)
		fragment = append(fragment, keyJSON...)
		fragment = append(fragment, ':')
		fragment = append(fragment, encoded...)
		appendKeys = append(appendKeys, key)
	}

	if len(fragment) > 0 {
		if out, ok := appendTopLevelObject(rawBody, fragment); ok {
			rawBody = out
		} else {
			// body 不是普通对象：把这一批也退回到 sjson，保持旧行为。
			deferred = append(deferred, appendKeys...)
		}
	}

	for _, key := range deferred {
		var err error
		rawBody, err = sjson.SetBytes(rawBody, key, extraBody[key])
		if err != nil {
			slog.Warn("failed to set extra body key", "key", key, "error", err)
		}
	}
	return rawBody, nil
}

// isSimpleExtraBodyKey 判断 key 是否是 sjson/gjson 的普通顶层字段名。
// 含路径/通配/转义字符的一律交给 sjson，避免把嵌套路径误当成新顶层键。
func isSimpleExtraBodyKey(key string) bool {
	if key == "" || key[0] == '@' || key[0] == '!' {
		return false
	}
	return !strings.ContainsAny(key, ".:|\\#*?")
}

// topLevelKeys 一次扫描取回对象顶层出现过的键。
//
// 旧实现每个 extra_body key 都调一次 gjson.GetBytes，每次都要把整份 body
// （最大 32 MB）扫一遍；键一多就成了 k 次全量扫描。这里只扫一遍。
//
// 不能用 Exists() 判断存在性：值为 null 时 Exists()==false，但 sjson.SetBytes
// 会替换它，这里若当成"不存在"就会追加出重复键。顶层成员一定会被 ForEach
// 枚举出来，包括 null。
func topLevelKeys(raw []byte) []string {
	var keys []string
	// @keys 由 gjson 直接给出顶层键数组，不会像 ParseBytes 那样把整份 body
	// 复制成 string（8 MB 请求那一次复制就是 8 MB 垃圾）。
	gjson.GetBytes(raw, "@keys").ForEach(func(_, k gjson.Result) bool {
		keys = append(keys, k.String())
		return true
	})
	return keys
}

func containsKey(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

func isJSONSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// appendTopLevelObject 在 JSON 对象的 `}` 之前插入 fragment（形如 `"k":v`）。
// 只读 raw，返回新切片；不是带成员的对象时返回 ok=false。
func appendTopLevelObject(raw, fragment []byte) (out []byte, ok bool) {
	end := len(raw)
	for end > 0 && isJSONSpace(raw[end-1]) {
		end--
	}
	if end == 0 || raw[end-1] != '}' {
		return nil, false
	}
	head := 0
	for head < end && isJSONSpace(raw[head]) {
		head++
	}
	if head >= end-1 || raw[head] != '{' {
		return nil, false
	}
	empty := true
	for i := head + 1; i < end-1; i++ {
		if !isJSONSpace(raw[i]) {
			empty = false
			break
		}
	}

	extra := len(fragment)
	if !empty {
		extra++ // 逗号
	}
	out = make([]byte, 0, len(raw)+extra)
	out = append(out, raw[:end-1]...)
	if !empty {
		out = append(out, ',')
	}
	out = append(out, fragment...)
	out = append(out, raw[end-1:]...)
	return out, true
}

// deleteSessionID 从上游请求体删掉 session_id。
func deleteSessionID(raw []byte) ([]byte, error) {
	deleted, err := sjson.DeleteBytes(raw, "session_id")
	if err != nil {
		return nil, fmt.Errorf("delete session_id from upstream body: %w", err)
	}
	return deleted, nil
}

// RecordLog 是请求的**记录路径**：读完响应、把终态交给异步写入器。
//
// 它跑在 handler 起的后台 goroutine 里（context.Background），所以这里的任何失败
// 都不该反过来影响已经发给客户端的响应。2026-10-17 线上教训：数据库被锁住时，
// 这里把错误抛给"把请求标成 error"的分支，于是**成功的聊天全被记成失败**。
//
// 终态与 IO 一起入队，由 logWriter 放进同一个事务。请求协程只负责把响应读完
// 并把记录交出去，不在自己的栈上等数据库。
//
// IO 记录失败只降级（写入器的重试轮次会退回明文），不改请求结论。
func RecordLog(ctx context.Context, reqStart time.Time, reader io.ReadCloser, processer Processer, logId uint, before Before, ioLog bool, bridgeNotes *BridgeNotes) {
	defer reader.Close()

	// 先取出在途记录：它带着 BeginLog 分配的 ID、CreatedAt 与路由快照。
	inflight, ok := theRecorder.get(logId)
	if !ok {
		slog.Warn("请求日志已不在在途表（可能已被 shutdown 清理）", "log_id", logId)
		inflight = models.ChatLog{ID: logId}
	}
	// CreatedAt/ID 正常都来自 BeginLog。极端情况下（记录器已关闭、BeginLog 没成功）
	// 补一个时间，免得列表按 id/时间排序时出现零值行。
	if inflight.CreatedAt.IsZero() {
		inflight.CreatedAt = reqStart
	}

	if before.protected {
		inflight.ChatIO = ioLog
	}
	// keepOutput 跟 ioLog 走：ioLog 关闭时（auth key 默认不记 IO）不需要累积响应体，
	// 省掉每个 chunk 的 string(chunk) 分配；ioLog 打开时保留下来，与日志在同一次事务里落库，
	// 不再有"先建 IO 行、再把 output 回填"那一步。
	log, output, err := processer(ctx, reader, before.Stream, reqStart, ioLog)

	// processer 可能提前返回：非流式只解析首行（pretty-print 的响应、或单行
	// 超过 64 MB 被 Scanner 截断时）、流式遇到 error 帧时都会 break/return。
	// 它一停止读取，转发侧抄送进日志管道的字节就没人消费，攒满缓冲后 Write 阻塞。
	// 因此在这里（落库之前）把剩余字节读完丢弃：日志写库不拖住正在传输的响应。
	// 日志内容仍只包含 processer 已消费的部分，与之前一致。
	_, _ = io.Copy(io.Discard, reader)

	outcome := bridgeNotes.subscriptionResult()
	if !before.protected {
		inflight.BridgeNotes = bridgeNotes.String()
	}
	inflight.BridgeNotes = outcome.tierNotes(inflight.BridgeNotes)
	if outcome.failure != nil {
		err = outcome.failure
	}
	if err != nil {
		inflight.Status = consts.StatusError
		if log != nil {
			mergeProcessedLog(&inflight, log)
		}
		outcome.meter(&inflight, reqStart)
		if before.protected {
			ioLog = false
			inflight.ChatIO = false
			inflight.Error = "[response_stream] protected response failed"
		} else {
			inflight.Error = MarkStage(StageResponseStream, ctx, err).Error()
		}
		if ferr := enqueueLog(ctx, inflight, ioLog, before.raw, nil); ferr != nil {
			AbandonLog(logId)
			slog.Error("enqueue log error", "log_id", logId, "error", ferr)
		}
		return
	}

	inflight.Status = consts.StatusSuccess
	// processer 返回的是"这次的用量与体量"；把它覆盖进在途快照后再落库。
	// 不能直接把 *log 整个赋过去：那会把 BeginLog 里定下的 ID、CreatedAt、
	// 路由与计价快照冲掉——那些都是"请求开始那一刻"的事实。
	mergeProcessedLog(&inflight, log)
	outcome.meter(&inflight, reqStart)
	if outcome.incomplete != "" {
		// Keep the partial result and usage without counting it as a success.
		inflight.Status = consts.StatusError
		inflight.Error = "[response_stream] response.incomplete: " + outcome.incomplete
	}

	if ferr := enqueueLog(ctx, inflight, ioLog, before.raw, output); ferr != nil {
		AbandonLog(logId)
		slog.Error("enqueue log error", "log_id", logId, "error", ferr)
	}
}

// mergeProcessedLog 把 processer 算出的用量/时延/体量合并进请求开始时的快照。
//
// 只合并"响应读完后才知道"的字段；ID、CreatedAt、路由、计价等属于请求开始时的事实，
// 必须保留 BeginLog 里的值。
func mergeProcessedLog(dst *models.ChatLog, processed *models.ChatLog) {
	dst.FirstChunkTime = processed.FirstChunkTime
	dst.ChunkTime = processed.ChunkTime
	dst.Usage = processed.Usage
	dst.Tps = processed.Tps
	dst.Size = processed.Size
}

// get 取出在途记录（副本）。
func (r *logRecorder) get(id uint) (models.ChatLog, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	log, ok := r.inflight[id]
	return log, ok
}

func BuildHeaders(source http.Header, withHeader bool, customHeaders map[string]string, stream bool, vars HeaderVars) http.Header {
	header := http.Header{}
	if withHeader {
		header = source.Clone()
	}

	if stream {
		header.Set("X-Accel-Buffering", "no")
	}

	header.Del("Authorization")
	header.Del("X-Api-Key")
	header.Del("X-Goog-Api-Key")

	for key, value := range customHeaders {
		// 支持 {{...}} 占位符动态求值（如会话键）；字面量值行为不变
		rendered := renderHeaderValue(value, vars)
		if rendered == "" {
			// 已配置的自定义头必须给出非空值：部分上游（如 opencode）缺少该头
			// 或值为空都会直接返回 400，空值等同于未配置
			rendered = newRandomID()
		}
		header.Set(key, rendered)
	}

	// Accept-Encoding 必须留给 Go Transport 自行协商：一旦该头被显式设置（透传客户端头或自定义头），
	// Transport 就不再透明解压上游响应，压缩后的字节会被原样记录进 ChatIO（乱码），
	// 同时 usage 解析失败导致 token 统计为 0。放在自定义头之后删除，避免配置重新引入该问题。
	header.Del("Accept-Encoding")
	// 管理专用头也不能由自定义请求头重新引入。
	header.Del("X-LLMIO-Admin-Token")

	return header
}

type ProvidersWithMeta struct {
	generation           uint64
	preferDirect         *bool
	mixed                bool
	ModelWithProviderMap map[uint]models.ModelWithProvider
	WeightItems          map[uint]int
	// BackupWeightItems 是备用关联的独立权重池：不参与日常轮询，
	// 仅当主池（WeightItems）在本请求内被清空后接管。可为空。
	BackupWeightItems map[uint]int
	ProviderMap       map[uint]models.Provider
	// ParsedProviders 是 ProviderMap 中每一条配置解析后的实例，随路由缓存共享。
	// 实例在转发路径上只读；解析失败的行不放入，调用方回退到 providers.New 以保留
	// 原来的报错时机。
	ParsedProviders map[uint]providers.Provider
	MaxRetry        int
	TimeOut         int
	Strategy        string
	Breaker         bool
}

// splitWeightItems 把过滤后的关联按主/备用拆成两个独立权重池。
// 备用关联不参与日常轮询，只有主池在本请求内被清空后才会被启用；
// 未命中 providerMap 的关联（供应商协议与入站格式不匹配）两池都不进。
func splitWeightItems(modelWithProviders []models.ModelWithProvider, providerMap map[uint]models.Provider) (map[uint]int, map[uint]int) {
	weightItems := make(map[uint]int)
	backupWeightItems := make(map[uint]int)
	for _, mp := range modelWithProviders {
		if _, ok := providerMap[mp.ProviderID]; !ok {
			continue
		}
		if lo.FromPtrOr(mp.Backup, false) {
			backupWeightItems[mp.ID] = mp.Weight
			continue
		}
		weightItems[mp.ID] = mp.Weight
	}
	return weightItems, backupWeightItems
}

// modelRouteCacheTTL 模型路由解析缓存的时效，与 peak/self-heal 对齐：
// 绕过失效钩子直接改库的变更最迟一个 TTL 后生效。
const modelRouteCacheTTL = 30 * time.Second

// modelRouteCacheKey 覆盖 ProvidersWithMetaBymodelsName 的全部查询输入，
// 缺一项就会把 A 配置解析出的路由当 B 的用。
type modelRouteCacheKey struct {
	generation       uint64
	unfiltered       bool
	style            string
	model            string
	toolCall         bool
	structuredOutput bool
	image            bool
}

type modelRouteCacheEntry struct {
	meta *ProvidersWithMeta
	at   time.Time
}

var (
	routeGeneration   atomic.Uint64
	modelRouteCacheMu sync.RWMutex
	// modelRouteCache 只存成功解析：not-found 与查库失败不落缓存，
	// 保证失败日志每请求都落、修复配置后下一次解析立即生效。
	modelRouteCache = make(map[modelRouteCacheKey]modelRouteCacheEntry)
)

// ProvidersWithMetaBymodelsName 解析某模型在某协议下的候选路由，带 30s TTL 缓存。
// 缓存存的是加载结果；命中时仅复制 WeightItems/BackupWeightItems（原因见 deepCopyProvidersWithMeta），
// ModelWithProviderMap 与 ProviderMap 是只读共享引用，不额外分配。
func ProvidersWithMetaBymodelsName(ctx context.Context, style string, before Before) (*ProvidersWithMeta, error) {
	key := modelRouteCacheKey{
		generation:       routeGeneration.Load(),
		unfiltered:       before.plan != nil,
		style:            style,
		model:            before.Model,
		toolCall:         before.toolCall,
		structuredOutput: before.structuredOutput,
		image:            before.image,
	}

	modelRouteCacheMu.RLock()
	if entry, ok := modelRouteCache[key]; ok && time.Since(entry.at) < modelRouteCacheTTL {
		modelRouteCacheMu.RUnlock()
		return routeForRequest(ctx, entry.meta, style, before)
	}
	modelRouteCacheMu.RUnlock()

	// 同 key 并发未命中只放一个进库，其余共享这一次结果
	sfKey := fmt.Sprintf("model-route:%d|%s|%s|%t|%t|%t|%t", key.generation, style, before.Model, before.toolCall, before.structuredOutput, before.image, key.unfiltered)
	ch := singleFlightGroup.DoChan(sfKey, func() (any, error) {
		meta, err := loadProvidersWithMeta(ctx, key)
		if err != nil {
			// Only the caller can attribute a failure and decide what to retain.
			return nil, err
		}
		return meta, nil
	})

	select {
	case r := <-ch:
		if r.Err != nil {
			if before.plan == nil && errors.Is(r.Err, errNoRoute) {
				if _, err := saveFailedLog(ctx, style, before, r.Err.Error()); err != nil {
					return nil, err
				}
			}
			return nil, r.Err
		}
		meta := r.Val.(*ProvidersWithMeta)
		// 缓存 key 会长期存活。before.Model 可能是请求体的子串（零拷贝解析），
		// 直接入 map 会把整份 body 钉在缓存里；复制成独立字符串再存。
		cacheKey := key
		cacheKey.model = strings.Clone(cacheKey.model)
		modelRouteCacheMu.Lock()
		if key.generation == routeGeneration.Load() {
			modelRouteCache[cacheKey] = modelRouteCacheEntry{meta: meta, at: time.Now()}
		}
		modelRouteCacheMu.Unlock()
		return routeForRequest(ctx, meta, style, before)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// InvalidateModelRouteCache 清空模型路由解析缓存，供 Model/Provider/ModelWithProvider
// 增删改成功后调用（见 handler/api.go 各写路径）。
func InvalidateModelRouteCache() {
	modelRouteCacheMu.Lock()
	routeGeneration.Add(1)
	modelRouteCache = make(map[modelRouteCacheKey]modelRouteCacheEntry)
	modelRouteCacheMu.Unlock()
	if PrivacyEngine().Active() {
		revokeDispatch()
	}
}

// deepCopyProvidersWithMeta 只复制在转发路径上会被原地改写的字段：
// balancers.NewLottery/NewRotor 按引用持有 WeightItems/BackupWeightItems，
// balancer.Delete/Reduce 会原地改写——共享缓存会永久压缩候选池。
// ModelWithProviderMap、ProviderMap 及其嵌套字段（CustomerHeaders/ExtraBody/Peak）
// 在整条转发路径上只读，直接共享缓存引用，不额外分配。
func deepCopyProvidersWithMeta(meta *ProvidersWithMeta) *ProvidersWithMeta {
	return &ProvidersWithMeta{
		generation:           meta.generation,
		preferDirect:         meta.preferDirect,
		mixed:                meta.mixed,
		ModelWithProviderMap: meta.ModelWithProviderMap,
		WeightItems:          maps.Clone(meta.WeightItems),
		BackupWeightItems:    maps.Clone(meta.BackupWeightItems),
		ProviderMap:          meta.ProviderMap,
		ParsedProviders:      meta.ParsedProviders,
		MaxRetry:             meta.MaxRetry,
		TimeOut:              meta.TimeOut,
		Strategy:             meta.Strategy,
		Breaker:              meta.Breaker,
	}
}

// loadProvidersWithMeta 是路由解析的查库本体，无缓存；缓存语义见 ProvidersWithMetaBymodelsName。
var errNoRoute = errors.New("route unavailable")

func routeForRequest(ctx context.Context, meta *ProvidersWithMeta, style string, before Before) (*ProvidersWithMeta, error) {
	m := deepCopyProvidersWithMeta(meta)
	if before.plan != nil {
		if err := restrictRoutes(m, before.plan, style); err != nil {
			return nil, err
		}
	}
	if m.mixed {
		m.filterSubscription(ctx, before.Model)
	}
	return m, nil
}

// Only filter a subscription when another eligible provider exists. This keeps
// the precise 403/429/503 for subscription-only calls. Account state and key
// permissions must never be cached with a model's shared provider maps.
func (m *ProvidersWithMeta) filterSubscription(ctx context.Context, model string) {
	var subscriptionIDs []uint
	for _, pool := range []map[uint]int{m.WeightItems, m.BackupWeightItems} {
		for id := range pool {
			if m.ProviderMap[m.ModelWithProviderMap[id].ProviderID].Type == consts.StyleChatGPT {
				subscriptionIDs = append(subscriptionIDs, id)
			}
		}
	}
	if len(subscriptionIDs) == 0 || len(subscriptionIDs) == len(m.WeightItems)+len(m.BackupWeightItems) {
		return
	}
	allowed := subscriptionAllowed(ctx, model)
	for _, id := range subscriptionIDs {
		link := m.ModelWithProviderMap[id]
		if allowed && chatgpt.Default.RouteAvailable(link.ProviderID, link.ProviderModel) {
			continue
		}
		delete(m.WeightItems, id)
		delete(m.BackupWeightItems, id)
	}
}

func loadProvidersWithMeta(ctx context.Context, key modelRouteCacheKey) (*ProvidersWithMeta, error) {
	style := key.style
	before := Before{Model: key.model, toolCall: key.toolCall, structuredOutput: key.structuredOutput, image: key.image}
	model, err := gorm.G[models.Model](models.DB).Where("name = ?", before.Model).First(ctx)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("not found model %s: %w", before.Model, errNoRoute)
		}
		return nil, err
	}

	modelWithProviderChain := gorm.G[models.ModelWithProvider](models.DB).Where("model_id = ?", model.ID).Where("status = ?", true)
	if before.toolCall {
		modelWithProviderChain = modelWithProviderChain.Where("tool_call = ?", true)
	}

	if before.structuredOutput {
		modelWithProviderChain = modelWithProviderChain.Where("structured_output = ?", true)
	}

	if before.image {
		modelWithProviderChain = modelWithProviderChain.Where("image = ?", true)
	}

	modelWithProviders, err := modelWithProviderChain.Find(ctx)
	if err != nil {
		return nil, err
	}

	if len(modelWithProviders) == 0 {
		return nil, fmt.Errorf("not provider for model %s: %w", before.Model, errNoRoute)
	}

	modelWithProviderMap := lo.KeyBy(modelWithProviders, func(mp models.ModelWithProvider) uint { return mp.ID })

	providerRows, err := gorm.G[models.Provider](models.DB).
		Where("id IN ?", lo.Map(modelWithProviders, func(mp models.ModelWithProvider, _ int) uint { return mp.ProviderID })).
		Where("type IN ?", inferenceTypes(style)).
		Find(ctx)
	if err != nil {
		return nil, err
	}

	// 直连优先不排除订阅适配器。隐私请求先按授权裁剪，再应用相同偏好。
	if !key.unfiltered {
		providerRows = poolFor(providerRows, style, model.PreferDirect)
	}

	providerMap := lo.KeyBy(providerRows, func(p models.Provider) uint { return p.ID })

	// 配置解析在这里做一次；请求路径直接复用指针。配置非法时不放入，
	// BalanceChat 会回退到 providers.New 并按旧行为把错误暴露给这一家上游。
	parsedProviders := make(map[uint]providers.Provider, len(providerRows))
	// Determine transport safety before per-request privacy and key filters.
	// Removing an ineligible route must never enable replay on the others.
	var hasSubscription, hasAPI bool
	for _, p := range providerRows {
		hasSubscription = hasSubscription || p.Type == consts.StyleChatGPT
		hasAPI = hasAPI || p.Type != consts.StyleChatGPT
		if pm, err := providers.New(p.Type, p.Config, p.Proxy); err == nil {
			parsedProviders[p.ID] = pm
		}
	}

	weightItems, backupWeightItems := splitWeightItems(modelWithProviders, providerMap)

	return &ProvidersWithMeta{
		generation:           key.generation,
		preferDirect:         model.PreferDirect,
		mixed:                hasSubscription && hasAPI,
		ModelWithProviderMap: modelWithProviderMap,
		WeightItems:          weightItems,
		BackupWeightItems:    backupWeightItems,
		ProviderMap:          providerMap,
		ParsedProviders:      parsedProviders,
		MaxRetry:             model.MaxRetry,
		TimeOut:              model.TimeOut,
		Strategy:             model.Strategy,
		Breaker:              lo.FromPtrOr(model.Breaker, false),
	}, nil
}

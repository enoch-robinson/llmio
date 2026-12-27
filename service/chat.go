package service

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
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
	timer := time.NewTimer(min(d, time.Second))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

// saveFailedLog 为模型不存在、候选池耗尽等无在途记录的错误直接入队。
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
	if err := enqueueLog(ctx, log, authKeyIOLog, before.raw, nil); err != nil {
		return 0, err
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
	if headerTimer != nil {
		headerTimer.Stop()
	}
	if err != nil {
		if headerTimer != nil && context.Cause(attemptCtx) == errResponseHeaderTimeout {
			if chatgpt.AdmissionDenied(err) {
				err = errAdmissionTimeout
			} else {
				err = errResponseHeaderTimeout
			}
		}
		cancelAttempt(nil)
		return nil, nil, err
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
func BalanceChat(ctx context.Context, start time.Time, style string, before Before, meta ProvidersWithMeta, reqMeta models.ReqMeta, notes *BridgeNotes) (*http.Response, *models.ChatLog, uint, context.CancelCauseFunc, error) {
	slog.Debug("request", "model", before.Model, "stream", before.Stream, "tool_call", before.toolCall, "structured_output", before.structuredOutput, "image", before.image)
	meta.MaxRetry = max(meta.MaxRetry, 1)
	policy := GetSelfHealPolicy(ctx)
	r := chatRequest{Before: &before, meta: &meta, notes: notes, base: before.plan}
	if policy.Enabled && style != consts.StyleOpenAIDecisions {
		r.maxDrops = policy.MaxDrops
		if r.maxDrops <= 0 {
			r.maxDrops = SelfHealMaxDrops
		}
	}
	pool := meta.balancer(meta.WeightItems)
	backup := meta.balancer(meta.BackupWeightItems)
	log := models.ChatLog{
		Name:      before.Model,
		Style:     style,
		SessionID: before.SessionID,
		Status:    consts.StatusRunning,
	}
	log.AuthKeyID, _ = ctx.Value(consts.ContextKeyAuthKeyID).(uint)
	if r.base != nil {
		log.TraceID = r.base.Trace
		if r.base.HasRoutes() {
			// 只有终态线路的授权、标签和累计次数能交还给 handler，包括派发前拒绝。
			defer func() { *r.base = *before.plan }()
		}
	} else {
		log.TraceID = NewLogTrace()
		log.ChatIO, _ = ctx.Value(consts.ContextKeyAuthKeyIOLog).(bool)
		log.UserAgent, log.RemoteIP = reqMeta.UserAgent, reqMeta.RemoteIP
		if meta.needsSession() {
			r.session = ResolveSessionKey(reqMeta.Header, before.SessionID, before.Model, log.AuthKeyID, before.raw)
		}
	}
	if meta.TimeOut > 0 {
		r.deadline = time.Now().Add(time.Duration(meta.TimeOut) * time.Second)
	}
	for r.retry < meta.MaxRetry {
		if err := r.checkBudget(ctx, r.last.subscription); err != nil {
			return nil, nil, 0, nil, err
		}
		id, err := pool.Pop()
		// Pop 才会剔除熔断节点；仍可降权重试的主路不能提前切备。
		if err != nil && !log.Backup && pool.Empty() && !backup.Empty() {
			pool, log.Backup = backup, true
			slog.Warn("all primary providers exhausted, falling back to backup providers", "model", before.Model, "retry", r.retry, "traceID", log.TraceID)
			id, err = pool.Pop()
		}
		if err != nil {
			return nil, nil, 0, nil, r.exhausted(ctx, log, err)
		}
		link, ok := meta.ModelWithProviderMap[id]
		if !ok {
			pool.Delete(id)
			r.retry++
			continue
		}
		log.Retry = r.retry
		provider := meta.ProviderMap[link.ProviderID]
		a := chatAttempt{
			chatRequest:  &r,
			id:           id,
			link:         link,
			provider:     provider,
			log:          log,
			subscription: provider.Type == consts.StyleChatGPT,
		}
		result := a.run(ctx, start, pool, reqMeta.Header)
		switch result.route {
		case skipRoute:
			balancers.Skip(pool, id)
		case removeRoute:
			pool.Delete(id)
		case reduceRoute:
			pool.Reduce(id)
		}
		if result.next == forwardResponse {
			if !a.subscription {
				pool.Success(id)
			}
			if before.plan == nil {
				a.log.BridgeNotes = notes.String()
			}
			log = a.log
			logID, logErr := BeginLog(log)
			if logErr != nil {
				slog.Warn("日志记录器已关闭，本次请求不记录", "trace_id", log.TraceID, "error", logErr)
			}
			return a.res, &log, logID, a.cancel, nil
		}
		if err := a.advance(result); err != nil {
			return nil, nil, 0, nil, err
		}
	}
	return nil, nil, 0, nil, r.exhausted(ctx, log, nil)
}

func (m *ProvidersWithMeta) balancer(items map[uint]int) balancers.Balancer {
	var b balancers.Balancer
	if m.Strategy == consts.BalancerRotor {
		b = balancers.NewRotor(items)
	} else {
		b = balancers.NewLottery(items)
	}
	if m.Breaker {
		return balancers.BalancerWrapperBreaker(b)
	}
	return b
}

// 线路健康和重放许可相互独立。例如含糊的 429 仍要降权，但不能再发一次。
type chatAction uint8
type routeAction uint8

const (
	stopChat chatAction = iota
	rejectLocal
	retryChat
	sendRequest
	forwardResponse
)

const (
	keepRoute routeAction = iota
	skipRoute
	removeRoute
	reduceRoute
)

type chatResult struct {
	next  chatAction
	route routeAction
	relayFailure
	cause        error // 记录后只保留可公开的诊断
	direct       error // 订阅、隐私等协议要求原样返回的错误
	subscription bool
}

func stopWith(err error) chatResult {
	return chatResult{direct: err}
}

func retryWithoutRoute(err error) chatResult {
	return chatResult{next: retryChat, route: removeRoute, cause: err}
}

// 同路自愈和 Fast 回退在 run 内完成。重新选路时只对 retryChat 扣预算；
// 本地拒绝不能覆盖之前实发的失败，也不能重置上一条线路的超时归因。
func (a *chatAttempt) advance(result chatResult) error {
	switch result.next {
	case rejectLocal:
		a.local = cmp.Or(result.direct, result.cause)
		if a.subscription && a.last.cause == nil {
			a.last.direct = a.local
		}
	case retryChat:
		result.subscription = a.subscription
		a.last, a.local = result, nil
		a.retry++
	case stopChat:
		if result.direct != nil {
			return result.direct
		}
		return makeTerminalError(result.cause.Error(), result.relayFailure, true, a.plan == nil)
	}
	return nil
}

func (r *chatRequest) exhausted(ctx context.Context, log models.ChatLog, popErr error) error {
	f := r.last
	if f.direct != nil {
		return f.direct
	}
	cause := f.cause
	if popErr != nil {
		cause = cmp.Or(cause, r.local)
	}
	// 错误体可能是整份上游报文，沿用 ClassifyError 的 500 字符上限。
	var suffix string
	if cause != nil {
		suffix = ", last error: " + Truncate(cause.Error(), 500)
	}
	if log.Backup {
		suffix += " (backup providers exhausted)"
	}
	msg := "All retry failed, trace ID: " + log.TraceID + suffix
	if popErr != nil {
		msg = fmt.Sprintf("balancer pop err: %v, traceID: %s%s", popErr, log.TraceID, suffix)
	}
	if popErr != nil && r.local == nil {
		if _, err := saveFailedLog(ctx, log.Style, *r.Before, msg); err != nil {
			slog.Error("save failed log error", "error", err)
		}
	}
	return makeTerminalError(msg, f.relayFailure, cause != nil, r.plan == nil && !f.subscription)
}

type chatRequest struct {
	*Before
	meta     *ProvidersWithMeta
	notes    *BridgeNotes
	base     *privacy.Plan
	restore  func()
	deadline time.Time
	session  string
	maxDrops int
	retry    int
	last     chatResult
	local    error
}

type chatAttempt struct {
	*chatRequest
	id           uint
	link         models.ModelWithProvider
	provider     models.Provider
	subscription bool
	translator   *bridge.Translator
	log          models.ChatLog
	body         []byte
	segmented    bool
	tier         string
	fallback     bool
	drops        map[string]bool
	downgraded   bool
	res          *http.Response
	cancel       context.CancelCauseFunc
}

func canceledChat(ctx context.Context, stage ErrStage) chatResult {
	err := MarkStage(stage, ctx, ctx.Err())
	if context.Cause(ctx) == privacy.Unavailable {
		err = privacy.Unavailable
	}
	return chatResult{cause: err, direct: err}
}

func (r *chatRequest) checkBudget(ctx context.Context, subscription bool) error {
	if ctx.Err() != nil {
		return canceledChat(ctx, StageUpstreamRequest).direct
	}
	_, err := r.remaining(subscription)
	return err
}

func (r *chatRequest) remaining(subscription bool) (time.Duration, error) {
	if r.deadline.IsZero() {
		return 0, nil
	}
	left := time.Until(r.deadline)
	if left <= 0 {
		return 0, makeTerminalError("retry time out", relayFailure{timedOut: true}, true, r.plan == nil && !subscription)
	}
	return left, nil
}

func (a *chatAttempt) record(ctx context.Context, result chatResult) chatResult {
	if result.cause == nil {
		return result
	}
	log := a.log
	switch {
	case a.plan == nil:
		log.BridgeNotes = a.notes.String()
	case context.Cause(ctx) == privacy.Unavailable:
		result.cause = privacy.Unavailable
	case a.meta.mixed && IsClientCancel(ctx, result.cause):
		result.cause = errors.New(errClientCancelReason)
	default:
		result.cause = errors.New("protected upstream attempt failed")
	}
	if a.subscription {
		log.BridgeNotes = a.notes.subscriptionResult().tierNotes(log.BridgeNotes)
	}
	if qerr := enqueueLog(context.Background(), log.WithError(result.cause), log.ChatIO, a.raw, nil); qerr != nil {
		slog.Error("enqueue retry log error", "log_id", log.ID, "error", qerr)
	}
	return result
}

func (a *chatAttempt) run(ctx context.Context, start time.Time, pool balancers.Balancer, source http.Header) chatResult {
	p, link := a.provider, a.link
	if a.base != nil && a.base.HasRoutes() {
		if err := a.prepareRoute(ctx, a.base, p.ID, a.id); err != nil {
			return stopWith(err)
		}
	} else if a.restore != nil {
		a.restore()
		a.restore = nil
	}
	model, ok := a.meta.ParsedProviders[p.ID]
	var client *http.Client
	if a.subscription {
		if !subscriptionAllowed(ctx, a.Model) {
			return stopWith(chatgpt.ErrForbidden)
		}
		transport, boundAt, err := chatgpt.Default.BindForLog(p.ID, a.log.AuthKeyID, link.ProviderModel, a.log.Style == consts.StyleOpenAI, a.Stream)
		if err != nil {
			if a.meta.mixed {
				return chatResult{next: rejectLocal, route: skipRoute, direct: err}
			}
			return stopWith(err)
		}
		a.log.CreatedAt = boundAt
		client = &http.Client{Transport: transport}
		model = &providers.OpenAIRes{BaseURL: chatgpt.Base}
	} else {
		if !ok {
			var err error
			model, err = providers.New(p.Type, p.Config, p.Proxy)
			if err != nil {
				return stopWith(err)
			}
		}
		client = a.apiClient()
	}
	slog.Debug("using provider", "provider", p.Name, "model", link.ProviderModel)
	a.notes.reset()
	a.translator = TranslatorFor(a.log.Style, p.Type)
	a.log.ProviderName, a.log.ProviderModel = p.Name, link.ProviderModel
	a.log.UpstreamStyle, a.log.Currency = p.Type, link.Currency
	a.log.InputPrice, a.log.CacheReadPrice, a.log.OutputPrice, a.log.PeakPeriod = ResolvePricingFor(ctx, start, link.Peak,
		lo.FromPtrOr(link.InputPrice, 0), lo.FromPtrOr(link.CacheReadPrice, 0), lo.FromPtrOr(link.OutputPrice, 0))
	if a.subscription {
		a.log.InputPrice, a.log.CacheReadPrice, a.log.OutputPrice = 0, 0, 0
	}
	a.log.ProxyTime = time.Since(start)
	headers := a.headers(source)
	result := a.record(ctx, a.prepare())
	attemptCtx := ctx
	if a.subscription && result.next == sendRequest {
		attemptCtx = a.subscriptionContext(ctx, pool)
	}
	for result.next == sendRequest {
		if a.fallback {
			attemptCtx = a.notes.tierContext(attemptCtx, a.tier, true)
		}
		if err := a.checkBudget(ctx, a.subscription); err != nil {
			return stopWith(err)
		}
		result = a.record(ctx, a.send(ctx, attemptCtx, model, headers, client))
	}
	return result
}

func (a *chatAttempt) apiClient() *http.Client {
	if a.plan != nil {
		return providers.ProtectedClient(a.provider.Proxy)
	}
	client := providers.GetClient(a.provider.Proxy)
	if !a.meta.mixed {
		return client
	}
	// 重定向后的拨号失败不能证明第一跳没有执行 POST。
	local := *client
	local.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &local
}

func (a *chatAttempt) headers(source http.Header) http.Header {
	if a.plan == nil {
		return BuildHeaders(source, lo.FromPtrOr(a.link.WithHeader, false), a.link.CustomerHeaders, a.Stream, HeaderVars{
			Session:       a.session,
			SessionID:     a.SessionID,
			Model:         a.Model,
			ProviderModel: a.link.ProviderModel,
			TraceID:       a.log.TraceID,
			AuthKeyID:     a.log.AuthKeyID,
		})
	}
	h := SafeSource(source)
	for key, val := range a.link.CustomerHeaders {
		switch http.CanonicalHeaderKey(key) {
		case "X-Session-Id", "Session-Id", "X-Session":
			if val == "{{session}}" || val == "{{session_id}}" {
				h.Set(key, newRandomID())
			}
		}
	}
	return h
}

func (a *chatAttempt) prepare() chatResult {
	raw := a.raw
	extra := a.link.ExtraBody
	var err error
	if a.prepared != nil {
		a.segmented = !a.subscription && a.translator == nil && len(extra) == 0 && !a.hasSessionID
		if a.segmented {
			raw = []byte(`{"model":""}`)
		} else if raw, err = a.prepared.Bytes(); err != nil {
			return stopWith(err)
		}
	}
	if a.translator != nil {
		slog.Debug("bridging protocols", "from", a.log.Style, "to", a.provider.Type, "provider", a.provider.Name)
		var notes []bridge.Note
		raw, notes, err = a.translator.Request(raw, bridge.Options{})
		if _, unsupported := errors.AsType[*bridge.Unsupported](err); unsupported {
			return chatResult{next: rejectLocal, route: skipRoute, cause: fmt.Errorf("bridge request: %w", err)}
		}
		a.notes.record(notes)
		if err != nil {
			return retryWithoutRoute(fmt.Errorf("bridge request: %w", err))
		}
	}
	// extra_body 使用上游协议，必须在翻译后应用，且可能重新引入 session_id。
	a.body, err = buildUpstreamBodyKnown(raw, extra, a.hasSessionID && a.translator == nil || len(extra) > 0)
	if err != nil {
		return retryWithoutRoute(err)
	}
	if !a.subscription {
		return chatResult{next: sendRequest}
	}
	if len(extra) == 0 {
		raw = nil
	}
	var dropped []string
	a.body, dropped, a.tier, err = planbridge.PrepareWithClientTier(a.body, raw, a.link.ProviderModel, a.log.Style == consts.StyleOpenAI, a.link.TierPolicy)
	if err != nil {
		invalid := fmt.Errorf("%w: %v", chatgpt.ErrInvalid, err)
		if a.meta.mixed && planbridge.TierConflict(err) {
			return chatResult{next: rejectLocal, route: skipRoute, cause: err, direct: invalid}
		}
		return chatResult{cause: err, direct: invalid}
	}
	for i, field := range dropped {
		dropped[i] = "dropped_" + field
		a.notes.record([]bridge.Note{bridge.Note(dropped[i])})
	}
	if a.plan != nil {
		// 隐私日志只保留适配器枚举的固定短码。
		a.log.BridgeNotes = strings.Join(dropped, ",")
	}
	return chatResult{next: sendRequest}
}

func (a *chatAttempt) subscriptionContext(ctx context.Context, pool balancers.Balancer) context.Context {
	ctx = a.notes.subscriptionContext(ctx, a.clientUsage)
	if breaker, ok := pool.(*balancers.Breaker); ok {
		// 两种客户端模式都消费 SSE；只有终态事件能结算订阅线路健康。
		id := a.id
		ctx = chatgpt.WithRouteHealth(ctx, func(healthy bool) {
			if healthy {
				breaker.Success(id)
			} else {
				breaker.RecordFailure(id)
			}
		})
	}
	return a.notes.tierContext(ctx, a.tier, false)
}

func (a *chatAttempt) recheck(ctx context.Context) error {
	plan := a.plan
	plan.ProviderID, plan.AssociationID = a.provider.ID, a.id
	domain := privacyDomain(plan, a.provider)
	if !plan.Permits(domain, a.id) {
		return privacy.Unavailable
	}
	if a.subscription || a.translator != nil || len(a.link.ExtraBody) > 0 || len(a.drops) > 0 || a.downgraded {
		if !a.base.HasRoutes() && a.restore == nil && (a.retry+1 < a.meta.MaxRetry || a.subscription && a.meta.mixed) {
			a.restore = plan.SnapshotPreflight()
		}
		recheck := plan.Recheck
		if a.subscription && a.log.Style == consts.StyleOpenAI {
			recheck = plan.RecheckConvertedChat
		}
		body, err := recheck(ctx, a.body, domain, a.id, a.Model)
		if err != nil {
			return err
		}
		a.body = body
	}
	plan.DomainUsed = domain
	return nil
}

func (a *chatAttempt) send(ctx, attemptCtx context.Context, model providers.Provider, headers http.Header, client *http.Client) chatResult {
	plan := a.plan
	if plan != nil {
		if err := a.recheck(ctx); err != nil {
			return stopWith(err)
		}
	}
	req, err := model.BuildReq(ctx, headers, a.link.ProviderModel, a.body)
	if err != nil {
		return retryWithoutRoute(err)
	}
	if plan != nil {
		if a.meta.generation != routeGeneration.Load() || plan.Engine != PrivacyEngine() || !safeEndpoint(req, a.provider, a.link.ProviderModel) {
			return stopWith(privacy.Unavailable)
		}
		if a.segmented {
			if err := a.prepared.Replay(req, a.link.ProviderModel); err != nil {
				return stopWith(err)
			}
		}
	} else if current := PrivacyEngine().MatchRequest(a.log.AuthKeyID, a.Model); current != nil && current.AppliesTo(a.provider.ID, a.id) {
		return stopWith(privacy.Unavailable)
	}
	timeout, err := a.remaining(a.subscription)
	if err != nil {
		return stopWith(err)
	}
	// Activate 计入审计派发次数，准备阶段超时不得计数。
	if plan != nil {
		if a.segmented {
			plan.ActivatePrepared()
		} else {
			plan.Activate(a.body)
		}
	}
	if a.meta.mixed && !a.subscription {
		// 禁止 Transport 因 Idempotency-Key 在预算之外重放 POST。
		req.GetBody = nil
	}
	a.res, a.cancel, err = doWithHeaderTimeout(attemptCtx, client, req, timeout)
	if err != nil {
		return a.transportError(ctx, err)
	}
	if !relaySuccessStatus(a.res.StatusCode, plan != nil, a.subscription, a.translator != nil) {
		return a.rejection(ctx)
	}
	return a.response(ctx)
}

func (a *chatAttempt) transportError(ctx context.Context, err error) chatResult {
	denied := a.subscription && chatgpt.AdmissionDenied(err)
	if a.plan != nil && a.subscription && (denied || errors.Is(err, errAdmissionTimeout)) {
		a.plan.Attempts--
	}
	if a.meta.mixed && ctx.Err() != nil {
		return canceledChat(ctx, StageUpstreamRequest)
	}
	staged := MarkStage(StageUpstreamRequest, ctx, err)
	if !a.subscription {
		result := retryWithoutRoute(staged)
		result.timedOut = isTimeoutFailure(err)
		if a.meta.mixed && !replay.DialFailed(err) {
			result.next = stopChat
		} else if !a.meta.mixed && IsClientCancel(ctx, err) {
			result.route = skipRoute
		}
		return result
	}
	if a.tier == "fast" && a.link.FastFallback && errors.Is(err, chatgpt.ErrFastRejected) {
		body, setErr := sjson.SetBytes(a.body, "service_tier", "default")
		if setErr != nil {
			return chatResult{cause: chatgpt.ErrInvalid, direct: chatgpt.ErrInvalid}
		}
		a.body, a.tier, a.fallback = body, "default", true
		return chatResult{next: sendRequest}
	}
	result := chatResult{cause: staged, direct: err}
	if !a.meta.mixed || !chatgpt.CanFailover(err) {
		return result
	}
	result.next, result.route = retryChat, skipRoute
	if denied && !a.fallback {
		// 回退标准档时 Fast 已经实发，不能再退还选路预算。
		result.next = rejectLocal
	} else if errors.Is(err, chatgpt.ErrResponse) {
		result.route = removeRoute
	}
	return result
}

func (a *chatAttempt) release() {
	a.res.Body.Close()
	a.cancel(nil)
}

func (a *chatAttempt) rejection(ctx context.Context) chatResult {
	status, h := a.res.StatusCode, a.res.Header
	body, err := readErrorBody(a.res.Body, a.cancel, a.deadline)
	a.release()
	if a.meta.mixed && ctx.Err() != nil {
		return canceledChat(ctx, StageResponseStream)
	}
	if err != nil && a.plan == nil {
		slog.Error("read body error", "error", err)
	}
	return a.rejectionDecision(status, h, body, err)
}

func (a *chatAttempt) rejectionDecision(status int, h http.Header, body []byte, err error) chatResult {
	contentType := h.Get("Content-Type")
	complete := err == nil && len(body) < errorBodyLimit
	safe := !a.meta.mixed || status >= 400 && complete && replay.Rejection(status, contentType, body)
	if healableStatus(status) && a.log.Style == consts.StyleOpenAIDecisions {
		invalid := &DecisionInputError{Status: status, Body: body}
		return chatResult{cause: invalid, direct: invalid}
	}
	if healableStatus(status) && a.maxDrops > 0 {
		if a.segmented {
			raw, readErr := a.prepared.Bytes()
			if readErr != nil {
				return stopWith(readErr)
			}
			a.body, a.segmented = raw, false
		}
		if change := a.heal(body, contentType, safe, complete); change != "" {
			return chatResult{next: sendRequest, cause: fmt.Errorf("status: %d, body: %s (%s)", status, body, change)}
		}
	}
	var result chatResult
	if safe {
		result = retryWithoutRoute(fmt.Errorf("status: %d, body: %s", status, body))
	} else {
		result.cause = fmt.Errorf("status: %d, ambiguous upstream response", status)
	}
	result.relayFailure = relayFailure{status: status, retryAfter: h.Get("Retry-After"), timedOut: errors.Is(err, errResponseBodyTimeout)}
	if status == http.StatusTooManyRequests {
		result.route = reduceRoute
	}
	return result
}

func (a *chatAttempt) response(ctx context.Context) chatResult {
	res := a.res
	if a.subscription && !a.Stream {
		body, err := planbridge.CheckAggregate(res.Body)
		if err != nil {
			a.release()
			if failed, ok := errors.AsType[*planbridge.AggregateError](err); ok && failed.Usage != nil {
				a.log.Usage = subscriptionUsage(*failed.Usage)
			}
			reason := cmp.Or(a.notes.subscriptionResult().failure, chatgpt.ErrResponse)
			return chatResult{cause: MarkStage(StageResponseStream, ctx, reason), direct: reason}
		}
		res.Body = body
	}
	contentType := res.Header.Get("Content-Type")
	if matcher := a.provider.ErrorMatcher; matcher != "" && !strings.Contains(strings.ToLower(contentType), "text/event-stream") {
		head, complete, err := sampleProviderResponse(res, a.Stream)
		if a.meta.mixed && ctx.Err() != nil {
			a.release()
			return canceledChat(ctx, StageResponseStream)
		}
		if matched, sample := matchProviderBodyError(string(head), matcher); matched || err != nil {
			a.release()
			if a.meta.mixed && (!complete || !replay.Rejection(res.StatusCode, contentType, head)) {
				return chatResult{route: removeRoute, cause: errors.New("ambiguous upstream response during provider error check")}
			}
			if err != nil {
				return retryWithoutRoute(fmt.Errorf("read body failed: %w", err))
			}
			return retryWithoutRoute(fmt.Errorf("response matched provider error sample %q, body: %s", sample, head))
		}
	}
	if tr := a.translator; tr != nil {
		tr.StrictResponses = a.plan != nil
		tr.CheckResponse = a.plan.ToolResponseGuard(a.Stream)
		if a.plan != nil && !a.Stream {
			res.Body = http.MaxBytesReader(nil, res.Body, 32<<20)
		}
		if err := bridgeResponse(tr, res, a.Stream, a.notes); err != nil {
			// 非流式转换已经关闭原始响应体，流式转换在读取时才会报错。
			a.cancel(nil)
			if a.meta.mixed && ctx.Err() != nil {
				return canceledChat(ctx, StageResponseStream)
			}
			wrapped := fmt.Errorf("bridge response: %w", err)
			if errors.Is(err, bridge.ErrInvalidResponse) {
				return chatResult{route: removeRoute, cause: wrapped, direct: privacy.BadResponse}
			}
			if a.meta.mixed {
				return chatResult{route: removeRoute, cause: wrapped}
			}
			return retryWithoutRoute(wrapped)
		}
	}
	return chatResult{next: forwardResponse}
}

// buildUpstreamBody 是给测试与"不知道 session_id 是否存在"的调用方用的版本：
// 套完 extra_body 后自己扫一遍 body 判断。生产热路径走 buildUpstreamBodyKnown，
// 用 Before 解析时顺手记下的 hasSessionID 省掉这次整包扫描。
func buildUpstreamBody(raw []byte, extraBody map[string]any) ([]byte, error) {
	body, err := applyExtraBody(raw, extraBody)
	if err != nil || !gjson.GetBytes(body, "session_id").Exists() {
		return body, err
	}
	return deleteSessionID(body)
}

func buildUpstreamBodyKnown(raw []byte, extraBody map[string]any, hasSessionID bool) ([]byte, error) {
	rawBody, err := applyExtraBody(raw, extraBody)
	if err != nil || !hasSessionID {
		return rawBody, err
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
		if slices.Contains(existing, key) {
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

// topLevelKeys 一次扫描取回顶层键，包括值为 null 的键，避免追加出重复键。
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

// appendTopLevelObject 在 JSON 对象的 `}` 之前插入 fragment（形如 `"k":v`）。
// 只读 raw，返回新切片；不是带成员的对象时返回 ok=false。
func appendTopLevelObject(raw, fragment []byte) (out []byte, ok bool) {
	const space = " \t\r\n"
	trimmed := bytes.TrimRight(raw, space)
	object := bytes.TrimLeft(trimmed, space)
	if len(object) < 2 || object[0] != '{' || object[len(object)-1] != '}' {
		return nil, false
	}
	end := len(trimmed)
	empty := len(bytes.TrimLeft(object[1:len(object)-1], space)) == 0
	out = make([]byte, 0, len(raw)+len(fragment)+1)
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
	if log != nil {
		mergeProcessedLog(&inflight, log)
	}
	outcome.meter(&inflight, reqStart)
	switch {
	case err != nil:
		inflight.Status = consts.StatusError
		output = nil
		if before.protected {
			ioLog, inflight.ChatIO = false, false
			inflight.Error = "[response_stream] protected response failed"
		} else {
			inflight.Error = MarkStage(StageResponseStream, ctx, err).Error()
		}
	case outcome.incomplete != "":
		inflight.Status = consts.StatusError
		inflight.Error = "[response_stream] response.incomplete: " + outcome.incomplete
	default:
		inflight.Status = consts.StatusSuccess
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
		if _, ok := providerMap[mp.ProviderID]; !ok || mp.Weight <= 0 {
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
		if len(meta.ModelWithProviderMap) > 0 && key.generation == routeGeneration.Load() {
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
// Lottery 持有权重表并原地删改；请求级筛选也会删候选，不能写穿共享缓存。
// ModelWithProviderMap、ProviderMap 及其嵌套字段（CustomerHeaders/ExtraBody/Peak）
// 在整条转发路径上只读，直接共享缓存引用，不额外分配。
func deepCopyProvidersWithMeta(meta *ProvidersWithMeta) *ProvidersWithMeta {
	m := *meta
	m.WeightItems = maps.Clone(meta.WeightItems)
	m.BackupWeightItems = maps.Clone(meta.BackupWeightItems)
	return &m
}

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

func (m *ProvidersWithMeta) candidateIDs(yield func(uint) bool) {
	for _, pool := range []map[uint]int{m.WeightItems, m.BackupWeightItems} {
		for id := range pool {
			if !yield(id) {
				return
			}
		}
	}
}

func (m *ProvidersWithMeta) removeCandidate(id uint) {
	delete(m.WeightItems, id)
	delete(m.BackupWeightItems, id)
}

// Only filter a subscription when another eligible provider exists. This keeps
// the precise 403/429/503 for subscription-only calls. Account state and key
// permissions must never be cached with a model's shared provider maps.
func (m *ProvidersWithMeta) filterSubscription(ctx context.Context, model string) {
	var subscriptionIDs []uint
	for id := range m.candidateIDs {
		if m.ProviderMap[m.ModelWithProviderMap[id].ProviderID].Type == consts.StyleChatGPT {
			subscriptionIDs = append(subscriptionIDs, id)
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
		m.removeCandidate(id)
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

	modelWithProviderChain := gorm.G[models.ModelWithProvider](models.DB).
		Where("model_id = ? AND status = ?", model.ID, true)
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

	meta := &ProvidersWithMeta{
		generation:   key.generation,
		preferDirect: model.PreferDirect,
		MaxRetry:     model.MaxRetry,
		TimeOut:      model.TimeOut,
		Strategy:     model.Strategy,
		Breaker:      lo.FromPtrOr(model.Breaker, false),
	}
	modelWithProviders = slices.DeleteFunc(modelWithProviders, func(mp models.ModelWithProvider) bool { return mp.Weight <= 0 })
	if len(modelWithProviders) == 0 {
		return meta, nil
	}
	meta.ModelWithProviderMap = lo.KeyBy(modelWithProviders, func(mp models.ModelWithProvider) uint { return mp.ID })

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

	meta.ProviderMap = lo.KeyBy(providerRows, func(p models.Provider) uint { return p.ID })

	// 配置解析在这里做一次；请求路径直接复用指针。配置非法时不放入，
	// BalanceChat 会回退到 providers.New 并按旧行为把错误暴露给这一家上游。
	meta.ParsedProviders = make(map[uint]providers.Provider, len(providerRows))
	// Determine transport safety before per-request privacy and key filters.
	// Removing an ineligible route must never enable replay on the others.
	var hasSubscription, hasAPI bool
	for _, p := range providerRows {
		hasSubscription = hasSubscription || p.Type == consts.StyleChatGPT
		hasAPI = hasAPI || p.Type != consts.StyleChatGPT
		if pm, err := providers.New(p.Type, p.Config, p.Proxy); err == nil {
			meta.ParsedProviders[p.ID] = pm
		}
	}

	meta.mixed = hasSubscription && hasAPI
	meta.WeightItems, meta.BackupWeightItems = splitWeightItems(modelWithProviders, meta.ProviderMap)
	return meta, nil
}

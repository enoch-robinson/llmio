package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/internal/replay"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/tidwall/sjson"
)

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

type attemptPhase uint8

const (
	preparingAttempt attemptPhase = iota
	sendingAttempt
	reselectRoute
	responseHandedOff
	attemptStopped
)

var errInvalidChatTransition = errors.New("invalid chat attempt transition")

type chatResult struct {
	next  chatAction
	route routeAction
	chatFailure
}

func (phase attemptPhase) transition(result chatResult) (attemptPhase, error) {
	if phase != preparingAttempt && phase != sendingAttempt {
		return phase, errInvalidChatTransition
	}
	if result.route > reduceRoute {
		return attemptStopped, errInvalidChatTransition
	}
	hasFailure := result.direct != nil || result.cause != nil
	switch result.next {
	case sendRequest:
		if result.route == keepRoute {
			return sendingAttempt, nil
		}
	case forwardResponse:
		if phase == sendingAttempt && result.route == keepRoute && !hasFailure {
			return responseHandedOff, nil
		}
	case rejectLocal:
		if result.route == skipRoute && hasFailure {
			return reselectRoute, nil
		}
	case retryChat:
		if hasFailure && result.route != keepRoute {
			return reselectRoute, nil
		}
	case stopChat:
		if hasFailure {
			return attemptStopped, nil
		}
	}
	return attemptStopped, errInvalidChatTransition
}

// 跨尝试只保留错误归因。线路动作只应用一次，不能跟随错误进入下一轮。
type chatFailure struct {
	relayFailure
	cause        error // 记录后只保留可公开的诊断
	direct       error // 订阅、隐私等协议要求原样返回的错误
	subscription bool
}

func (f chatFailure) stop(route routeAction) chatResult {
	return chatResult{next: stopChat, route: route, chatFailure: f}
}

func (f chatFailure) retry(route routeAction) chatResult {
	return chatResult{next: retryChat, route: route, chatFailure: f}
}

func (f chatFailure) reject() chatResult {
	return chatResult{next: rejectLocal, route: skipRoute, chatFailure: f}
}

func stopWith(err error) chatResult {
	return chatFailure{direct: err}.stop(keepRoute)
}

func retryWithoutRoute(err error) chatResult {
	return chatFailure{cause: err}.retry(removeRoute)
}

// 同路自愈和 Fast 回退在 run 内完成。重新选路时只对 retryChat 扣预算；
// 本地拒绝不能覆盖之前实发的失败，也不能重置上一条线路的超时归因。
func (a *chatAttempt) advance(result chatResult) (routeAction, error) {
	phase, err := a.phase.transition(result)
	a.phase = phase
	if err != nil {
		return keepRoute, err
	}
	failure := result.chatFailure
	failure.subscription = a.subscription
	switch result.next {
	case rejectLocal:
		// 多条候选都不适用时保留订阅的明确拒绝，避免后续转换错误将其覆盖。
		if a.subscription || !a.local.subscription {
			a.local = failure
		}
	case retryChat:
		a.last, a.local = failure, chatFailure{}
		a.retry++
	case stopChat:
		if failure.direct != nil {
			return result.route, failure.direct
		}
		return result.route, makeTerminalError(failure.cause.Error(), failure.relayFailure, true, a.plan == nil)
	}
	return result.route, nil
}

func (r *chatRequest) exhausted(ctx context.Context, log models.ChatLog, popErr error) error {
	f := r.last
	// 只有从未产生重试错误时才采用本地诊断。预算耗尽时只保留明确的订阅拒绝。
	if f.cause == nil && (popErr != nil || r.local.direct != nil) {
		f = r.local
	}
	if f.direct != nil {
		return f.direct
	}
	cause := f.cause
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
	if popErr != nil && r.local.cause == nil && r.local.direct == nil {
		if _, err := saveFailedLog(ctx, log.Style, *r.Before, msg); err != nil {
			slog.Error("save failed log error", "error", err)
		}
	}
	return makeTerminalError(msg, f.relayFailure, cause != nil, r.plan == nil && !f.subscription)
}

func cancellationError(ctx context.Context, stage ErrStage) error {
	if context.Cause(ctx) == privacy.Unavailable {
		return privacy.Unavailable
	}
	return MarkStage(stage, ctx, ctx.Err())
}

func canceledChat(ctx context.Context, stage ErrStage) chatResult {
	err := cancellationError(ctx, stage)
	return chatFailure{cause: err, direct: err}.stop(keepRoute)
}

// 在进入重试日志和请求级失败记录前统一清理诊断，不改动协议错误和重放决定。
func (a *chatAttempt) diagnostic(ctx context.Context, err error) error {
	switch {
	case a.plan == nil:
		return err
	case context.Cause(ctx) == privacy.Unavailable:
		return privacy.Unavailable
	case a.meta.mixed && IsClientCancel(ctx, err):
		return errors.New(errClientCancelReason)
	default:
		return errors.New("protected upstream attempt failed")
	}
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
		failure := chatFailure{cause: staged, relayFailure: relayFailure{timedOut: isTimeoutFailure(err)}}
		if a.meta.mixed && !replay.DialFailed(err) {
			return failure.stop(removeRoute)
		}
		if !a.meta.mixed && IsClientCancel(ctx, err) {
			return failure.retry(skipRoute)
		}
		return failure.retry(removeRoute)
	}
	if a.tier == "fast" && a.link.FastFallback && errors.Is(err, chatgpt.ErrFastRejected) {
		body, setErr := sjson.SetBytes(a.body, "service_tier", "default")
		if setErr != nil {
			return chatFailure{cause: chatgpt.ErrInvalid, direct: chatgpt.ErrInvalid}.stop(keepRoute)
		}
		a.body, a.tier, a.fallback = body, "default", true
		return chatResult{next: sendRequest}
	}
	failure := chatFailure{cause: staged, direct: err}
	if !a.meta.mixed || !chatgpt.CanFailover(err) {
		return failure.stop(keepRoute)
	}
	switch {
	case denied && !a.fallback:
		// 回退标准档时 Fast 已经实发，不能再退还选路预算。
		return failure.reject()
	case errors.Is(err, chatgpt.ErrResponse):
		return failure.retry(removeRoute)
	default:
		return failure.retry(skipRoute)
	}
}

func (a *chatAttempt) rejectionDecision(status int, h http.Header, body []byte, err error) chatResult {
	contentType := h.Get("Content-Type")
	complete := err == nil && len(body) < errorBodyLimit
	safe := !a.meta.mixed || status >= 400 && complete && replay.Rejection(status, contentType, body)
	if healableStatus(status) && a.log.Style == consts.StyleOpenAIDecisions {
		invalid := &DecisionInputError{Status: status, Body: body}
		return chatFailure{cause: invalid, direct: invalid}.stop(keepRoute)
	}
	if healableStatus(status) && a.maxDrops > 0 {
		if change := a.heal(body, contentType, safe, complete); change != "" {
			cause := fmt.Errorf("status: %d, body: %s (%s)", status, body, change)
			return chatResult{next: sendRequest, chatFailure: chatFailure{cause: cause}}
		}
	}
	failure := relayFailure{
		status: status, retryAfter: h.Get("Retry-After"),
		timedOut: errors.Is(err, errResponseBodyTimeout),
	}
	return failure.rejection(body, safe)
}

func (f relayFailure) rejection(body []byte, safe bool) chatResult {
	route := keepRoute
	switch {
	case f.status == http.StatusTooManyRequests:
		route = reduceRoute
	case safe:
		route = removeRoute
	}
	if !safe {
		err := fmt.Errorf("status: %d, ambiguous upstream response", f.status)
		return chatFailure{cause: err, relayFailure: f}.stop(route)
	}
	err := fmt.Errorf("status: %d, body: %s", f.status, body)
	return chatFailure{cause: err, relayFailure: f}.retry(route)
}

package modelmeta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/atopos31/llmio/providers"
)

const (
	fetchTimeout      = 30 * time.Second
	fetchTotalTimeout = 90 * time.Second
)

type endpoint struct {
	url     string
	timeout time.Duration
	decode  func([]byte) (*Catalog, error)
}

var endpoints = map[string]endpoint{
	SourceModelsDev: {modelsDevURL, fetchTotalTimeout, decodeMap(SourceModelsDev, parseModelsDev)},
	SourceLiteLLM:   {liteLLMURL, fetchTotalTimeout, decodeMap(SourceLiteLLM, parseLiteLLM)},
	SourceVercel:    {vercelURL, fetchTimeout, parseVercel},
	SourceHuggingFace: {huggingFaceURL, fetchTimeout, func(body []byte) (*Catalog, error) {
		return parseHuggingFace(body, time.Now())
	}},
}

func decodeMap[T any](name string, parse func(map[string]T, time.Time) *Catalog) func([]byte) (*Catalog, error) {
	return func(body []byte) (*Catalog, error) {
		var raw map[string]T
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, fmt.Errorf("%s: decode: %w", name, err)
		}
		cat := parse(raw, time.Now())
		if len(cat.entries) == 0 {
			return nil, fmt.Errorf("%s: empty model catalog", name)
		}
		return cat, nil
	}
}

type remoteSource struct {
	name   string
	client httpDoer
}

func (s remoteSource) Name() string { return s.name }

func (s remoteSource) Fetch(ctx context.Context) (*Catalog, error) {
	ep := endpoints[s.name]
	ctx, cancel := context.WithTimeout(ctx, ep.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ep.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	if res == nil {
		return nil, fmt.Errorf("%s: empty response", s.name)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: status code %d", s.name, res.StatusCode)
	}
	body, err := readBoundedBody(res.Body, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("%s: read body: %w", s.name, err)
	}
	return ep.decode(body)
}

// errFetchHeaderTimeout 表示在预算内未等到响应头，与上游断开（context.Canceled）
// 区分开，避免后台刷新把网络抖动误判成别的原因。
var errFetchHeaderTimeout = errors.New("timeout waiting for response headers")

// maxResponseBytes 是单个上游目录响应的上限。当前最大的一份约 5.3 MB，
// 16 MiB 留了增长余量，同时不让异常上游把内存吃穿。读取时多读一个字节，
// 用来区分"刚好达到上限"与"确实超限"。
const maxResponseBytes = 16 << 20

var errResponseTooLarge = errors.New("response body too large")

func readBoundedBody(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errResponseTooLarge
	}
	return body, nil
}

type httpDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// 共享连接池不设响应头超时，收到响应头后停止计时，读完或关闭响应体再释放 context。
type timeoutDoer struct {
	doer  httpDoer
	limit time.Duration
}

func (d timeoutDoer) Do(req *http.Request) (*http.Response, error) {
	attemptCtx, cancel := context.WithCancelCause(req.Context())
	req = req.WithContext(attemptCtx)

	timer := time.AfterFunc(d.limit, func() { cancel(errFetchHeaderTimeout) })
	res, err := d.doer.Do(req)
	timer.Stop()
	if err != nil || res == nil {
		if context.Cause(attemptCtx) == errFetchHeaderTimeout {
			err = errFetchHeaderTimeout
		}
		cancel(nil)
		return nil, err
	}
	res.Body = &cancelBody{ReadCloser: res.Body, cancel: cancel}
	return res, nil
}

// cancelBody 在响应体读完或关闭时释放按请求包装的 attempt context。
// cancel 幂等，EOF / 读错误 / Close 多次触发都安全。
type cancelBody struct {
	io.ReadCloser
	cancel context.CancelCauseFunc
}

func (b *cancelBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.cancel(nil)
	}
	return n, err
}

func (b *cancelBody) Close() error {
	b.cancel(nil)
	return b.ReadCloser.Close()
}

// 复用环境代理和连接池，保留 Transport 自动协商、解压 gzip 的行为。
func defaultHTTPClient() httpDoer {
	return timeoutDoer{doer: providers.GetClient(""), limit: fetchTimeout}
}

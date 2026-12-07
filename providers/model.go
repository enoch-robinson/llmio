package providers

import (
	"bytes"
	"encoding/json"
	"io"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// setModelIfChanged 只在请求体顶层的 model 与目标值**不同**时才重编码。
//
// sjson.SetBytes 无论新旧值是否相同都会重建整个文档：把原 body 的前缀、新值、
// 后缀重新 append 进新切片。对 32 MB 的请求体，这一次就是一次整包拷贝（实测
// 约 17 ms、33.5 MB 分配），而绝大多数直连场景里客户端请求的模型名与上游模型名
// 本来就相同。
//
// 正确性依据：
//   - sjson.SetBytes(raw, "model", model) 的语义是"让顶层 model 等于 model"；
//     该路径同样用 gjson.Get(raw, "model") 定位**第一个**顶层 model 并替换。
//   - 当 gjson 读出的是字符串且解码值已经等于 model 时，替换后的 JSON 语义
//     完全相同（可能只是字符串转义/空白的字节表示不同），所以跳过不改变行为。
//   - model 缺失、类型不是字符串（数字/null/对象）时一律走 sjson，与旧行为一致。
//   - raw 只读；gjson.GetBytes 不会修改它，也不会整包复制（只复制命中的小串）。
func setModelIfChanged(rawBody []byte, model string) ([]byte, error) {
	cur := gjson.GetBytes(rawBody, "model")
	if cur.Type == gjson.String && cur.Str == model {
		return rawBody, nil
	}
	return sjson.SetBytes(rawBody, "model", model)
}

// modelBody 构造发往上游的请求体，且**不复制整份 body**。
//
// 同协议转发时唯一必须改写的是顶层 model；因为公开模型名与上游模型名经常不同，
// setModelIfChanged 会退回 sjson.SetBytes，把整包 body 重新拼一遍。32 MB 的请求
// 一次就是 33 MB 分配 + 6~7 ms（本机实测）。这里改为三段视图：
//
//	raw[:Index] + json.Marshal(model) + raw[Index+len(Raw):]
//
// 总长度和 GetBody 重放函数一起返回，交给 http.Request 直接作为 Body。
// rawBody 本身保持只读——ChatIO 日志记录的仍是客户端原始请求体。
func modelBody(rawBody []byte, model string) (io.Reader, int64, func() (io.ReadCloser, error), error) {
	cur := gjson.GetBytes(rawBody, "model")
	if cur.Type == gjson.String && cur.Str == model {
		n := int64(len(rawBody))
		open := func() io.Reader { return bytes.NewReader(rawBody) }
		return open(), n, func() (io.ReadCloser, error) { return io.NopCloser(open()), nil }, nil
	}

	// Get 才能拿到 Index；Index/Raw 越界时退回 sjson，行为与旧实现一致。
	if cur.Type == gjson.String && cur.Index >= 0 && cur.Index+len(cur.Raw) <= len(rawBody) && len(cur.Raw) > 0 {
		repl, err := json.Marshal(model)
		if err != nil {
			return nil, 0, nil, err
		}
		prefix := rawBody[:cur.Index]
		suffix := rawBody[cur.Index+len(cur.Raw):]
		open := func() io.Reader {
			return &segmentedReader{segments: [3][]byte{prefix, repl, suffix}}
		}
		total := int64(len(prefix) + len(repl) + len(suffix))
		return open(), total, func() (io.ReadCloser, error) { return io.NopCloser(open()), nil }, nil
	}

	body, err := sjson.SetBytes(rawBody, "model", model)
	if err != nil {
		return nil, 0, nil, err
	}
	n := int64(len(body))
	open := func() io.Reader { return bytes.NewReader(body) }
	return open(), n, func() (io.ReadCloser, error) { return io.NopCloser(open()), nil }, nil
}

// segmentedReader 顺序读出若干部件，用于把"原前缀 + 新 model + 原后缀"当成
// 一个连续 Body，而不把它们拼进新切片。
type segmentedReader struct {
	segments [3][]byte
	index    int
	offset   int
}

func (r *segmentedReader) Read(p []byte) (int, error) {
	for r.index < len(r.segments) && r.offset >= len(r.segments[r.index]) {
		r.index++
		r.offset = 0
	}
	if r.index >= len(r.segments) {
		return 0, io.EOF
	}
	n := copy(p, r.segments[r.index][r.offset:])
	r.offset += n
	return n, nil
}

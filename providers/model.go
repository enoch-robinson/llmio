package providers

import (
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

package bridge

import (
	"strconv"
	"unicode/utf8"
)

// 手写 JSON 输出。
//
// 流式互转的**每个 token** 都要编码一次事件，而 json.Marshal 走的是反射 + encodeState
// 池 + 结果拷贝，一次 5~6 个分配；一个 4000 chunk 的流因此是 2 万多次分配。热路径上
// 那些事件的形状是**编译期固定**的（字段名、字段序、嵌套层数都不随输入变），所以这里
// 直接按字节拼：buf 复用时每个 token 零分配。
//
// 字段序与原来的 struct 版本逐字节一致（struct 声明顺序 = JSON key 字母序，见
// stream.go 里那批类型上的注释），所以下游与测试看到的字节没变。

const hexDigits = "0123456789abcdef"

// jsonSafe 标出 json.Marshal（默认 escapeHTML=true）不会转义的 ASCII 字节。
//
// 与 encoding/json 的 htmlSafeSet 逐项对齐：不安全的是 `"` `\` `&` `<` `>` 与全部
// C0 控制字符；0x7F（DEL）是安全的。控制字符里 \n \r \t \b \f 用短转义
// （实测 encoding/json 对这五个都用短形式），其余 C0 一律 \u00XX。
var jsonSafe = func() (t [utf8.RuneSelf]bool) {
	for c := 0x20; c < utf8.RuneSelf; c++ {
		t[c] = true
	}
	for _, c := range []byte{'"', '\\', '&', '<', '>'} {
		t[c] = false
	}
	return t
}()

// appendJSONString 把 s 按 encoding/json 的规则编码成一个 JSON 字符串字面量（含引号）。
//
// 逐字节复刻 encodeState.string(escapeHTML=true)：C0 控制字符与 <>&"\\ 转义、
// 非法 UTF-8 落成 \ufffd、U+2028/U+2029 落成 \u2028/\u2029。测试用 payloads() 与
// 原 json.Marshal 的输出比对过。
func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	start := 0
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if jsonSafe[b] {
				i++
				continue
			}
			dst = append(dst, s[start:i]...)
			dst = append(dst, '\\')
			switch b {
			case '\\', '"':
				dst = append(dst, b)
			case '\n':
				dst = append(dst, 'n')
			case '\r':
				dst = append(dst, 'r')
			case '\t':
				dst = append(dst, 't')
			case '\b':
				dst = append(dst, 'b')
			case '\f':
				dst = append(dst, 'f')
			default:
				dst = append(dst, 'u', '0', '0', hexDigits[b>>4], hexDigits[b&0xF])
			}
			i++
			start = i
			continue
		}
		c, size := utf8.DecodeRuneInString(s[i:])
		if c == utf8.RuneError && size == 1 {
			dst = append(dst, s[start:i]...)
			dst = append(dst, `\ufffd`...)
			i += size
			start = i
			continue
		}
		// U+2028 / U+2029 在 JSON 里合法，但会在 JSONP 里出事，encoding/json 无条件转义
		if c == '\u2028' || c == '\u2029' {
			dst = append(dst, s[start:i]...)
			dst = append(dst, `\u202`...)
			dst = append(dst, hexDigits[c&0xF])
			i += size
			start = i
			continue
		}
		i += size
	}
	dst = append(dst, s[start:]...)
	return append(dst, '"')
}

// appendInt 追加一个十进制整数。
func appendInt(dst []byte, v int64) []byte {
	return strconv.AppendInt(dst, v, 10)
}

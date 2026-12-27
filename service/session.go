package service

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/atopos31/llmio/pkg/token"
	"github.com/tidwall/gjson"
)

// sessionKeyPrefix 派生会话键的统一前缀，便于在日志与上游侧识别来源。
const sessionKeyPrefix = "llmio-"

// sessionHeaderKeys 会话线索请求头，按优先级排列。
// http.Header.Get 对键大小写不敏感，因此 X-Session-Id 等写法同样命中。
var sessionHeaderKeys = []string{"x-opencode-session", "x-session-id", "session_id"}

func headerPlaceholder(name string) *regexp.Regexp {
	return regexp.MustCompile(`\{\{\s*` + name + `\s*\}\}`)
}

var placeholderRe = headerPlaceholder(`[a-zA-Z0-9_]+`)
var sessionPlaceholderRe = headerPlaceholder("session")

// randomChars 可替换的随机串生成函数，便于测试覆盖随机源异常分支。
var randomChars = token.GenerateRandomChars

// HeaderVars 提供自定义请求头模板（{{...}}）的求值来源。
type HeaderVars struct {
	Session       string // {{session}}    会话键，由 ResolveSessionKey 派生
	SessionID     string // {{session_id}} 仅请求体中显式传入的 session_id
	Model         string // {{model}}      客户端请求的模型名
	ProviderModel string // {{provider_model}} 上游模型名
	TraceID       string // {{trace_id}}   LLMIO 本次请求的 traceID
	AuthKeyID     uint   // {{auth_key_id}} 调用方 AuthKey ID
}

func (m *ProvidersWithMeta) needsSession() bool {
	for id := range m.candidateIDs {
		for _, value := range m.ModelWithProviderMap[id].CustomerHeaders {
			if sessionPlaceholderRe.MatchString(value) {
				return true
			}
		}
	}
	return false
}

// ResolveSessionKey 按优先级派生会话键，并保证返回值非空：
//
//	请求体 session_id → 入站会话请求头 → 对话根哈希 → 随机 ID
//
// 部分上游（如 opencode）强制要求会话请求头，缺失或为空都会直接返回 400，
// 因此最后一级兜底必须给出有效值。
//
// 同一对话的各轮请求应得到相同的值：前两级由客户端保证，第三级以对话的
// 首条 user 消息为指纹计算哈希，使客户端零配合时依然保持会话内稳定。
func ResolveSessionKey(header http.Header, sessionID, model string, authKeyID uint, raw []byte) string {
	// 1. 请求体中显式声明的会话（最权威，客户端可通过 extra_body 传入）
	if sessionID != "" {
		return sessionID
	}

	// 2. 入站请求头中的会话线索（客户端已自带同名头时直接沿用）
	for _, key := range sessionHeaderKeys {
		if value := strings.TrimSpace(header.Get(key)); value != "" {
			return value
		}
	}

	// 3. 对话根哈希：以首条 user 消息为对话指纹，客户端零配合也能获得稳定值
	if root := conversationRoot(raw); root != "" {
		return conversationSessionKey(authKeyID, model, root)
	}

	// 4. 兜底：保证非空，避免强制会话头的上游拒绝请求
	return newRandomID()
}

// sessionKeySeparator 是会话键哈希的字段分隔符。包级字节切片，避免每次请求
// 都为 `[]byte("|")` 做一次转换（编译器大多能静态化，这里只是把意图写明）。
var sessionKeySeparator = []byte("|")

// conversationSessionKey 由 authKeyID、模型名与对话根派生会话键。
//
// 旧实现是 `sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%s", ...)))`：fmt.Sprintf
// 会把整段 root 复制进新建字符串，`[]byte(...)` 再复制一次。对话根可能是一段
// 几十 MB 的粘贴内容，于是每个没有会话头的请求要多付两份整包内存。
//
// 现在把三段直接写进同一个 sha256：SHA-256 是流式哈希，
// H("a" || "b" || "c") 与分三次 Write 的结果**逐字节相同**；数字用
// strconv.AppendUint 生成的十进制表示与 `%d` 也完全一致。因此新实现与旧实现
// 对任意输入产生同一个会话键，历史会话键不会漂移（见 session_test.go 的等价性
// 用例）。root 用 stringToBytes 零拷贝喂给哈希，不再复制。
func conversationSessionKey(authKeyID uint, model, root string) string {
	h := sha256.New()
	var num [20]byte
	h.Write(strconv.AppendUint(num[:0], uint64(authKeyID), 10))
	h.Write(sessionKeySeparator)
	h.Write(stringToBytes(model))
	h.Write(sessionKeySeparator)
	h.Write(stringToBytes(root))
	sum := h.Sum(nil)
	return sessionKeyPrefix + hex.EncodeToString(sum[:8])
}

// newRandomID 生成带前缀的随机会话键。随机源异常时退化为时间戳，仍然保证非空。
func newRandomID() string {
	chars, err := randomChars(16)
	if err != nil {
		return sessionKeyPrefix + strconv.FormatInt(time.Now().UnixNano(), 36)
	}
	return sessionKeyPrefix + chars
}

// conversationRoot 尽力从请求体中提取"对话根"文本，作为会话指纹。
// 依次尝试四种协议的载荷结构，取首条 user 消息的文本内容；无法提取时返回空串。
//
// 没有显式会话线索的每一轮请求都可能走到这里。避免用 GetBytes 或 Array 复制整段对话；
// 返回的文本可能引用请求体，只用于即时派生会话键。
func conversationRoot(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}

	root := gjson.Parse(bytesToString(raw))
	var messages, input, contents gjson.Result

	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "messages":
			messages = value
		case "input":
			input = value
		case "contents":
			contents = value
		}
		return true
	})

	// openai / anthropic: messages[].content（content 可以是字符串或 content block 数组）
	if text := firstUserMessageText(messages, "content"); text != "" {
		return text
	}

	// openai-res: input[]，也可能直接是字符串
	if input.Type == gjson.String {
		if text := strings.TrimSpace(input.String()); text != "" {
			return text
		}
	} else if text := firstUserMessageText(input, "content"); text != "" {
		return text
	}

	// gemini: contents[].parts[].text（模型侧角色为 model，用户侧为 user 或省略）
	return firstUserMessageText(contents, "parts")
}

// firstUserMessageText 遍历消息数组，返回首条 user 消息在 contentField 上的文本。
// role 缺省时视为 user，以兼容部分客户端省略角色字段的写法。
//
// 用 ForEach 惰性遍历并在命中时停下，不用 Array()——后者会为每条消息分配一个
// gjson.Result，而这里通常只需要读第一条。
func firstUserMessageText(messages gjson.Result, contentField string) string {
	if !messages.IsArray() {
		return ""
	}
	var found string
	messages.ForEach(func(_, message gjson.Result) bool {
		role := message.Get("role").String()
		if role != "" && role != "user" {
			return true
		}
		found = contentText(message.Get(contentField))
		return found == ""
	})
	return found
}

// contentText 把 content 归一化为纯文本：
// 字符串原样返回；content block 数组则拼接其中的 text / input_text 字段。
func contentText(content gjson.Result) string {
	if content.Type == gjson.String {
		return strings.TrimSpace(content.String())
	}
	if !content.IsArray() {
		return ""
	}
	var builder strings.Builder
	content.ForEach(func(_, block gjson.Result) bool {
		text := block.Get("text").String()
		if text == "" {
			text = block.Get("input_text").String()
		}
		builder.WriteString(text)
		return true
	})
	return strings.TrimSpace(builder.String())
}

// renderHeaderValue 对自定义请求头的值做模板求值。
//
//   - 不含 "{{" 的值按字面量原样返回，保证既有配置行为不变；
//   - 未识别的占位符原样保留，便于暴露拼写错误而非静默丢值；
//   - 识别到占位符但求值结果为空时回落到随机值，避免上游因空值拒绝请求。
func renderHeaderValue(value string, vars HeaderVars) string {
	if !strings.Contains(value, "{{") {
		return value
	}

	rendered := placeholderRe.ReplaceAllStringFunc(value, func(match string) string {
		switch strings.TrimSpace(match[2 : len(match)-2]) {
		case "session":
			return vars.Session
		case "session_id":
			return vars.SessionID
		case "model":
			return vars.Model
		case "provider_model":
			return vars.ProviderModel
		case "trace_id":
			return vars.TraceID
		case "auth_key_id":
			return strconv.FormatUint(uint64(vars.AuthKeyID), 10)
		case "uuid":
			return newRandomID()
		default:
			return match
		}
	})
	if strings.TrimSpace(rendered) == "" {
		return newRandomID()
	}
	return rendered
}

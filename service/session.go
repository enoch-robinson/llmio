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

// placeholderRe 匹配自定义请求头值中的 {{占位符}}。
var placeholderRe = regexp.MustCompile(`\{\{\s*([a-zA-Z0-9_]+)\s*\}\}`)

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
	if header != nil {
		for _, key := range sessionHeaderKeys {
			if value := strings.TrimSpace(header.Get(key)); value != "" {
				return value
			}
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
// 只剩**首次**对话才会走到这里：客户端带了会话头 / session_id 时在更前面就返回了。
// 这一条是客户端零配合时的兜底，一个客户端一天可能只付一次钱——但单次成本不该
// 离谱：旧实现用 gjson.GetBytes 取 messages，会把**整个 messages 数组**复制成字符
// 串（长对话 180KB 就是 290KB 分配），再用 Array() 把每条消息都物化出来，最后还
// 要独立解析一遍 input 与 contents。这里改成一次零拷贝解析 + 顶层 ForEach，messages
// 数组惰性遍历、命中首条 user 就停，实测 4x 加速、294KB → 0B。
func conversationRoot(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}

	root := gjson.Parse(bytesToString(raw))
	var messages, input, contents gjson.Result
	var hasMessages, hasInput, hasContents bool
	root.ForEach(func(key, value gjson.Result) bool {
		switch key.Str {
		case "messages":
			messages, hasMessages = value, true
		case "input":
			input, hasInput = value, true
		case "contents":
			contents, hasContents = value, true
		}
		return true
	})

	// openai / anthropic: messages[].content（content 可以是字符串或 content block 数组）
	if hasMessages {
		if root := firstUserMessageText(messages, "content"); root != "" {
			return root
		}
	}

	// openai-res: input[]，也可能直接是字符串
	if hasInput {
		if input.Type == gjson.String {
			if text := strings.TrimSpace(input.String()); text != "" {
				return text
			}
		}
		if root := firstUserMessageText(input, "content"); root != "" {
			return root
		}
	}

	// gemini: contents[].parts[].text（模型侧角色为 model，用户侧为 user 或省略）
	if hasContents && contents.IsArray() {
		var found string
		contents.ForEach(func(_, content gjson.Result) bool {
			role := content.Get("role").String()
			if role != "" && role != "user" {
				return true
			}
			if text := contentText(content.Get("parts")); text != "" {
				found = text
				return false
			}
			return true
		})
		return found
	}

	return ""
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
		content := message.Get(contentField)
		if !content.Exists() {
			return true
		}
		if text := contentText(content); text != "" {
			found = text
			return false
		}
		return true
	})
	return found
}

// contentText 把 content 归一化为纯文本：
// 字符串原样返回；content block 数组则拼接其中的 text / input_text 字段。
func contentText(content gjson.Result) string {
	if content.Type == gjson.String {
		return strings.TrimSpace(content.String())
	}
	if content.IsArray() {
		var builder strings.Builder
		for _, block := range content.Array() {
			text := block.Get("text").String()
			if text == "" {
				text = block.Get("input_text").String()
			}
			builder.WriteString(text)
		}
		return strings.TrimSpace(builder.String())
	}
	return ""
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

	recognized := false
	rendered := placeholderRe.ReplaceAllStringFunc(value, func(match string) string {
		name := strings.TrimSpace(match[2 : len(match)-2])
		replacement, ok := placeholderValue(name, vars)
		if !ok {
			return match
		}
		recognized = true
		return replacement
	})

	if recognized && strings.TrimSpace(rendered) == "" {
		return newRandomID()
	}
	return rendered
}

// placeholderValue 解析单个占位符。第二个返回值表示是否为已识别的占位符。
func placeholderValue(name string, vars HeaderVars) (string, bool) {
	switch name {
	case "session":
		return vars.Session, true
	case "session_id":
		return vars.SessionID, true
	case "model":
		return vars.Model, true
	case "provider_model":
		return vars.ProviderModel, true
	case "trace_id":
		return vars.TraceID, true
	case "auth_key_id":
		return strconv.FormatUint(uint64(vars.AuthKeyID), 10), true
	case "uuid":
		return newRandomID(), true
	}
	return "", false
}

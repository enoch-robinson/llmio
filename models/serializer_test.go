package models

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/atopos31/llmio/pkg/compress"
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// bigText 造一份有代表性的响应体：真实 SSE 那种高度重复的 JSON 骨架。
// 不可压的数据测不出压缩有没有生效，所以要"像真的一样的"内容。
func bigText(n int) string {
	chunk := `{"id":"chatcmpl-abc","object":"chat.completion.chunk","created":1730000000,"model":"gpt-4o","choices":[{"index":0,"delta":{"content":"这是一段中文回复，夹杂 ASCII 与 emoji 🚀"}}]}`
	return strings.Repeat(chunk, n)
}

func bigChunks(n int) []string {
	one := `data: {"choices":[{"delta":{"content":"分片内容 with ASCII"}}]}`
	out := make([]string, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, one)
	}
	return out
}

// rawColumn 读一列的**原始字节**，绕过模型层的任何解码。
// 这是"库里到底存了什么"的唯一可信视角。
func rawColumn(t *testing.T, db *gorm.DB, id uint, col string) []byte {
	t.Helper()
	var b []byte
	if err := db.Raw("SELECT "+col+" FROM chat_ios WHERE id = ?", id).Row().Scan(&b); err != nil {
		t.Fatalf("读 %s 原始字节失败：%v", col, err)
	}
	return b
}

func columnType(t *testing.T, db *gorm.DB, id uint, col string) string {
	t.Helper()
	var v string
	if err := db.Raw("SELECT typeof("+col+") FROM chat_ios WHERE id = ?", id).Row().Scan(&v); err != nil {
		t.Fatalf("读 %s 的 typeof 失败：%v", col, err)
	}
	return v
}

// 写进去是帧、读回来是原文，而且原始字节确实是**未经 JSON 转义**的帧。
func TestChatIOCompress_RoundTripThroughFrames(t *testing.T) {
	db := openCompressDB(t)

	ofString := bigText(2000)
	ofArray := bigChunks(2000)
	io := ChatIO{
		LogId: 1,
		Input: BodyBytes(`{"model":"gpt-4o"}`),
		OutputUnion: OutputUnion{
			OfString:      ofString,
			OfStringArray: ofArray,
		},
	}
	if err := gorm.G[ChatIO](db).Create(t.Context(), &io); err != nil {
		t.Fatalf("写入失败：%v", err)
	}

	arrayJSON, err := json.Marshal(ofArray)
	if err != nil {
		t.Fatalf("算期望值失败：%v", err)
	}
	for col, want := range map[string][]byte{
		"of_string":       []byte(ofString),
		"of_string_array": arrayJSON,
	} {
		if got := columnType(t, db, io.ID, col); got != "blob" {
			t.Errorf("%s 应当以 BLOB 形态落库（blob 即帧），得到 %s", col, got)
		}
		raw := rawColumn(t, db, io.ID, col)
		if !bytes.HasPrefix(raw, compress.Magic[:]) {
			t.Fatalf("%s 的原始字节不是帧：%x", col, raw[:min(16, len(raw))])
		}
		// 帧本身必须能原样解开。若它中途过了 json.Marshal，非法 UTF-8 会变成
		// U+FFFD，这一行就会在这里报错——这就是陷阱 B 的回归护栏。
		plain, wasFrame, err := compress.DecompressBytes(raw)
		if err != nil {
			t.Fatalf("%s 的帧解不开（很可能经过了 json.Marshal）：%v", col, err)
		}
		if !wasFrame {
			t.Fatalf("%s 存的不是帧", col)
		}
		if !bytes.Equal(plain, want) {
			t.Fatalf("%s 解开后的内容与写入的不一致", col)
		}
	}

	// 模型层读回来必须是原本的 Go 值（前端契约：OfStringArray 是真数组）
	got := readChatIO(t, db, io.ID)
	if got.OfString != ofString {
		t.Error("of_string 往返后内容变了")
	}
	if !slices.Equal(got.OfStringArray, ofArray) {
		t.Fatalf("of_string_array 往返后内容变了：%d 项 vs %d 项", len(got.OfStringArray), len(ofArray))
	}
	if string(got.Input) != `{"model":"gpt-4o"}` {
		t.Errorf("input 读回来变了，得到 %q", got.Input)
	}
	if got := columnType(t, db, io.ID, "input"); got != "text" {
		t.Errorf("压不动的短 body 应当留明文 text，得到 %s", got)
	}
}

// 历史行是明文，没有任何标记。同一列混装两种形态，靠帧头区分。
func TestChatIOCompress_LegacyPlaintextStillReadable(t *testing.T) {
	initModelAt(t, legacyDBPath(t))
	cases := []struct {
		id       uint
		input    string
		ofString string
		ofArray  []string
	}{
		// 上游形态：of_string_array 是空文本而不是 NULL
		{1, `{"model":"gpt-4o"}`, `{"id":"chatcmpl-1"}`, nil},
		// of_string 空、of_string_array 是 "[]"
		{2, `{"model":"claude-3"}`, "", []string{}},
	}
	for _, c := range cases {
		got := readChatIO(t, DB, c.id)
		if string(got.Input) != c.input {
			t.Errorf("行 %d 的 input 变了：%q", c.id, got.Input)
		}
		if got.OfString != c.ofString {
			t.Errorf("行 %d 的 of_string 变了：%q", c.id, got.OfString)
		}
		if !reflect.DeepEqual(got.OfStringArray, c.ofArray) {
			t.Errorf("行 %d 的 of_string_array 变了：%v", c.id, got.OfStringArray)
		}
	}
}

func chatIOsShape(t *testing.T, path string) string {
	t.Helper()
	db := openRaw(t, path)
	defer closeTestDB(db)

	var b strings.Builder
	var ddl string
	if err := db.Raw(`SELECT sql FROM sqlite_master WHERE type='table' AND name='chat_ios'`).Row().Scan(&ddl); err != nil {
		t.Fatalf("读建表语句失败：%v", err)
	}
	b.WriteString(ddl)

	for _, col := range compatColumns(t, db, "chat_ios") {
		b.WriteString("\n")
		b.WriteString(strings.Join([]string{col.Name, col.Type, col.Default}, "|"))
	}

	var indexes []string
	if err := db.Raw(`SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='chat_ios' AND sql IS NOT NULL ORDER BY name`).
		Scan(&indexes).Error; err != nil {
		t.Fatalf("读索引失败：%v", err)
	}
	for _, name := range indexes {
		// 只放行启动路径新增的这一条；其余索引仍是形态的一部分。
		if name == chatIOLogIDIndexName {
			continue
		}
		b.WriteString("\nindex:" + name)
	}
	return b.String()
}

// C1：给两列加序列化器**不许**改变 chat_ios 的表结构。
func TestChatIOCompress_AutoMigrateLeavesChatIOsAlone(t *testing.T) {
	path := legacyDBPath(t)
	before := chatIOsShape(t, path)
	initModelAt(t, path)
	after := chatIOsShape(t, path)

	if before != after {
		t.Fatalf("AutoMigrate 改动了 chat_ios：\n之前：\n%s\n之后：\n%s", before, after)
	}
}

// 陷阱 A 的守卫：Updates 只带 OutputUnion 时，input 必须一个字节都不动。
func TestChatIOCompress_UpdatesOutputDoesNotTouchInput(t *testing.T) {
	db := openCompressDB(t)
	input := largeInput()
	id := createInput(t, db, 7, input)
	blocksBefore := blockCount(t, db)
	checkOutputUpdate(t, db, id, "log_id = ?", 7, input, bigText(500))
	if after := blockCount(t, db); after != blocksBefore {
		t.Fatalf("更新响应体让块表从 %d 涨到 %d：钩子跑到更新路径上去了", blocksBefore, after)
	}
}

func checkOutputUpdate(t *testing.T, db *gorm.DB, id uint, where string, key uint, input []byte, output string) {
	t.Helper()
	before := rawColumn(t, db, id, "input")
	if !compress.LooksLikeFrame(before) {
		t.Fatalf("行 %d input 没有落成帧", id)
	}
	patch := ChatIO{OutputUnion: OutputUnion{OfString: output}}
	if _, err := gorm.G[ChatIO](db).Where(where, key).Updates(t.Context(), patch); err != nil {
		t.Fatalf("行 %d 更新响应体失败：%v", id, err)
	}
	if after := rawColumn(t, db, id, "input"); !bytes.Equal(before, after) {
		t.Fatalf("行 %d 原始 input 被覆盖：%s", id, firstDiff(before, after))
	}
	got := readChatIO(t, db, id)
	if !bytes.Equal(got.Input, input) {
		t.Errorf("行 %d 请求体变了：%s", id, firstDiff(input, got.Input))
	}
	if got.OfString != output {
		t.Errorf("行 %d 响应体没写进去", id)
	}
}

func TestCompressSerializer_ValueIsIdempotent(t *testing.T) {
	ser, ofString, dst := parseChatIOField(t, "of_string")
	ctx := context.Background()
	plain := bigText(300)

	encode := func(value string) []byte {
		t.Helper()
		result, err := ser.Value(ctx, ofString, dst, value)
		if err != nil {
			t.Fatalf("编码失败：%v", err)
		}
		return result.([]byte)
	}
	first := encode(plain)
	if !bytes.Equal(first, encode(plain)) {
		t.Fatal("同一份输入两次编码结果不同")
	}
	if !bytes.Equal(first, encode(string(first))) {
		t.Fatal("已经压过的值被二次压缩了")
	}
}

// parseChatIOField 解析出真实的 ChatIO schema 字段，用它直接驱动序列化器。
// 手搓 reflect 结构测不出真问题，用真模型的字段才有意义。
func parseChatIOField(t *testing.T, name string) (compressSerializer, *schema.Field, reflect.Value) {
	t.Helper()
	sch, err := schema.Parse(&ChatIO{}, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		t.Fatalf("解析 ChatIO 失败：%v", err)
	}
	field := sch.LookUpField(name)
	if field == nil {
		t.Fatalf("找不到字段 %s", name)
	}
	return compressSerializer{}, field, reflect.ValueOf(&ChatIO{}).Elem()
}

func TestCompressSerializer_DefensiveBranches(t *testing.T) {
	ctx := context.Background()
	ser, ofString, _ := parseChatIOField(t, "of_string")
	_, ofArray, _ := parseChatIOField(t, "of_string_array")
	_, idField, _ := parseChatIOField(t, "id")

	fresh := func() reflect.Value { return reflect.ValueOf(&ChatIO{}).Elem() }

	if v, err := ser.Value(ctx, ofString, fresh(), ""); err != nil || v != nil {
		t.Errorf("空字符串应当存 NULL，得到 %#v / %v", v, err)
	}
	if v, err := ser.Value(ctx, ofArray, fresh(), []string(nil)); err != nil || v != nil {
		t.Errorf("nil 切片应当存 NULL，得到 %#v / %v", v, err)
	}
	// 空切片不是 nil，今天存的是 "[]"，压缩后读回来也应当是它。
	if v, err := ser.Value(ctx, ofArray, fresh(), []string{}); err != nil {
		t.Errorf("空切片编码失败：%v", err)
	} else if raw, berr := storedBytes(v); berr != nil {
		t.Errorf("空切片的存值取不出字节：%v", berr)
	} else if plain, _, derr := compress.DecompressBytes(raw); derr != nil || string(plain) != "[]" {
		t.Errorf("空切片应当存成 []，得到 %q / %v", plain, derr)
	}

	// 不认识 Go 类型：宁可报错，也不猜着存
	if _, err := ser.Value(ctx, ofString, fresh(), int64(1)); err == nil {
		t.Error("不支持的类型必须报错")
	}

	// NULL → 字段归零
	dst := fresh()
	if err := ser.Scan(ctx, ofString, dst, nil); err != nil {
		t.Fatalf("扫描 NULL 失败：%v", err)
	}
	if got := dst.Interface().(ChatIO); got.OfString != "" || got.OfStringArray != nil {
		t.Errorf("NULL 应当把字段归零，得到 %+v", got.OutputUnion)
	}

	// 非常规驱动类型：按 JSON 文本兜底，而不是直接失败
	dst = fresh()
	if err := ser.Scan(ctx, ofString, dst, int64(7)); err != nil {
		t.Fatalf("非常规类型兜底失败：%v", err)
	}
	if got := dst.Interface().(ChatIO).OfString; got != "7" {
		t.Errorf("非常规类型应当兜底成 %q，得到 %q", "7", got)
	}

	// 字段类型不受支持：报错，而不是硬塞进去
	if err := ser.Scan(ctx, idField, fresh(), "x"); err == nil {
		t.Error("不受支持的字段类型必须报错")
	}

	// 明文不是合法 JSON 数组
	dst = fresh()
	if err := ser.Scan(ctx, ofArray, dst, `{"a":1}`); err == nil {
		t.Error("不是 JSON 数组的明文必须报错")
	}

	// 是帧、但解不开：必须报错。退回明文等于把二进制垃圾当用户数据吐出去
	frame, err := compress.Compress([]byte("目标内容"), compress.TypeRowFrame)
	if err != nil {
		t.Fatalf("造帧失败：%v", err)
	}
	head, err := compress.Unmarshal(frame)
	if err != nil {
		t.Fatalf("解帧失败：%v", err)
	}
	head.RawLen++ // 帧头仍合法，载荷对不上
	dst = fresh()
	if err := ser.Scan(ctx, ofString, dst, compress.Marshal(head)); err == nil {
		t.Error("坏帧必须报错，绝不能静默当明文")
	}
}

func TestPackColumnValue(t *testing.T) {
	plain := []byte(bigText(5))
	frame := mustFrame(t, plain)

	cases := []struct {
		name  string
		plain []byte
		want  bool // true = 应当产出帧
	}{
		{"空值不动", nil, false},
		{"空串不动", []byte{}, false},
		{"已经是帧就原样不动", frame, false},
		{"压完更大就存明文", []byte("x"), false},
		{"有代表性的响应体产出帧", plain, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := PackColumnValue(c.plain)
			if (got != nil) != c.want {
				t.Fatalf("返回 %d 字节（非 nil=%v），期望 want=%v", len(got), got != nil, c.want)
			}
			if got != nil && !compress.LooksLikeFrame(got) {
				t.Fatal("产出不是帧")
			}
			if got != nil && len(got) >= len(c.plain) {
				t.Fatalf("产出的帧（%d）不比原文（%d）小——这正是那条判据要挡的", len(got), len(c.plain))
			}
		})
	}
}

func TestUnpackColumnValue(t *testing.T) {
	plain := []byte(bigText(5))
	frame := mustFrame(t, plain)

	got, err := UnpackColumnValue(frame)
	if err != nil {
		t.Fatalf("解帧失败：%v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("往返不一致：%d 字节 vs %d 字节", len(got), len(plain))
	}

	// 明文**不是错误**：nil 表示"这一列不用动"，迁移据此跳过它。
	// 回滚路径上这一条尤其要紧——历史明文行是常态，不是异常。
	got, err = UnpackColumnValue([]byte(bigText(1)))
	if err != nil {
		t.Fatalf("历史明文不该报错：%v", err)
	}
	if got != nil {
		t.Fatalf("明文应当返回 nil（不用动），实得 %d 字节", len(got))
	}

	if got, err := UnpackColumnValue(nil); err != nil || got != nil {
		t.Fatalf("空值应当给 (nil, nil)，实得 (%v, %v)", got, err)
	}

	// 是我们造的帧、但载荷坏了：必须报错。退回明文等于把二进制垃圾当用户数据
	// 吐出去，而且迁移下一轮还会把它当成"已经压过的行"。
	broken := append([]byte(nil), frame[:len(frame)-3]...)
	if _, err := UnpackColumnValue(broken); err == nil {
		t.Fatal("被截断的帧应当报错")
	}
}

// mustFrame 造一个合法的逐行帧。
func mustFrame(t *testing.T, plain []byte) []byte {
	t.Helper()
	frame, ok := compress.EncodeVerified(plain, compress.TypeRowFrame, compress.LevelWrite)
	if !ok {
		t.Fatal("造帧失败")
	}
	return frame
}

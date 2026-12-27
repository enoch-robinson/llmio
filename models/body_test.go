package models

import (
	"bytes"
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/atopos31/llmio/pkg/compress"
	"gorm.io/gorm"
)

func largeInput() BodyBytes {
	return BodyBytes(bigText(1200))
}

func createInput(t *testing.T, db *gorm.DB, logID uint, body []byte) uint {
	t.Helper()
	io := ChatIO{LogId: logID, Input: bytes.Clone(body)}
	if err := gorm.G[ChatIO](db).Create(t.Context(), &io); err != nil {
		t.Fatalf("写入日志 %d 失败：%v", logID, err)
	}
	return io.ID
}

func readChatIO(t *testing.T, db *gorm.DB, id uint) ChatIO {
	t.Helper()
	row, err := gorm.G[ChatIO](db).Where("id = ?", id).First(t.Context())
	if err != nil {
		t.Fatalf("行 %d 读回失败：%v", id, err)
	}
	return row
}

func checkInput(t *testing.T, db *gorm.DB, id uint, want []byte) {
	t.Helper()
	got := readChatIO(t, db, id).Input
	if !bytes.Equal(got, want) {
		t.Fatalf("行 %d 还原不一致：%d 字节 vs %d 字节，%s", id, len(got), len(want), firstDiff(want, got))
	}
}

func checkInputType(t *testing.T, db *gorm.DB, id uint, want string) {
	t.Helper()
	if got := columnType(t, db, id, "input"); got != want {
		t.Fatalf("行 %d input 存为 %s，期望 %s", id, got, want)
	}
}

func inputFrameType(t *testing.T, db *gorm.DB, id uint) (compress.Type, bool) {
	t.Helper()
	raw := rawColumn(t, db, id, "input")
	f, err := compress.Unmarshal(raw)
	if err != nil {
		return 0, false
	}
	return f.Type, true
}

func TestChatIOInput_LargeBodyGoesToBlockTable(t *testing.T) {
	db := openCompressDB(t)
	body := largeInput()
	id := createInput(t, db, 1, body)
	raw := rawColumn(t, db, id, "input")
	f, err := compress.Unmarshal(raw)
	if err != nil || f.Type != compress.TypeBlockRefs {
		t.Fatalf("大 body 应落成引用帧，实际 %s / %v", f.Type, err)
	}
	checkInputType(t, db, id, "blob")
	if bytes.Contains(raw, []byte("chatcmpl-abc")) {
		t.Fatal("input 列里还能直接搜到正文，压缩没生效")
	}
	if n := blockCount(t, db); n == 0 {
		t.Fatal("走了块表却没有块")
	}
	checkInput(t, db, id, body)
}

func TestChatIOInput_SmallBodyStaysOutOfBlockTable(t *testing.T) {
	db := openCompressDB(t)
	body := BodyBytes(strings.Repeat(`{"role":"user","content":"你好"}`, 40))
	if len(body) >= inputBlockMin {
		t.Fatalf("这条用例的前提是 body 小于 %d 字节，实际 %d", inputBlockMin, len(body))
	}
	id := createInput(t, db, 2, body)
	if n := blockCount(t, db); n != 0 {
		t.Fatalf("小 body 不该产生块，块表有 %d 行", n)
	}
	if typ, ok := inputFrameType(t, db, id); ok && typ != compress.TypeRowFrame {
		t.Fatalf("小 body 落的是 %s 帧，只该是逐行帧或明文", typ)
	}
	checkInput(t, db, id, body)
}

func TestChatIOInput_HooksFireOnBothAPIs(t *testing.T) {
	db := openCompressDB(t)
	ctx := context.Background()
	body := largeInput()
	classic := ChatIO{LogId: 1, Input: bytes.Clone(body)}
	if err := db.Create(&classic).Error; err != nil {
		t.Fatalf("经典 API 写入失败：%v", err)
	}
	genericID := createInput(t, db, 2, body)
	for _, id := range []uint{classic.ID, genericID} {
		if typ, ok := inputFrameType(t, db, id); !ok || typ != compress.TypeBlockRefs {
			t.Fatalf("行 %d 的 input 没被 BeforeCreate 处理（typ=%v ok=%v）", id, typ, ok)
		}
	}
	checkInput(t, db, genericID, body)
	many, err := gorm.G[ChatIO](db).Where("id IN ?", []uint{genericID, classic.ID}).Find(ctx)
	if err != nil {
		t.Fatalf("泛型 Find 失败：%v", err)
	}
	if len(many) != 2 {
		t.Fatalf("Find 出了 %d 行", len(many))
	}
	for _, r := range many {
		if !bytes.Equal(r.Input, body) {
			t.Fatalf("Find 读回的行 %d 内容不对", r.ID)
		}
	}
	var viaClassic ChatIO
	if err := db.First(&viaClassic, genericID).Error; err != nil {
		t.Fatalf("经典 First 失败：%v", err)
	}
	if !bytes.Equal(viaClassic.Input, body) {
		t.Fatal("经典 First 读回的内容不对")
	}
}

func TestChatIOInput_HooksAreIdempotent(t *testing.T) {
	db := openCompressDB(t)
	ctx := context.Background()
	body := largeInput()

	io := ChatIO{LogId: 1, Input: append(BodyBytes(nil), body...)}
	if err := io.BeforeCreate(db.WithContext(ctx)); err != nil {
		t.Fatalf("第一次 BeforeCreate 失败：%v", err)
	}
	packed := append(BodyBytes(nil), io.Input...)
	if err := io.BeforeCreate(db.WithContext(ctx)); err != nil {
		t.Fatalf("第二次 BeforeCreate 失败：%v", err)
	}
	if !bytes.Equal(packed, io.Input) {
		t.Fatal("BeforeCreate 不幂等：第二次把已经压好的值又动了一遍")
	}
	if err := io.AfterFind(db.WithContext(ctx)); err != nil {
		t.Fatalf("AfterFind 失败：%v", err)
	}
	if !bytes.Equal(io.Input, body) {
		t.Fatal("AfterFind 没还原出原文")
	}
	// 再跑一遍 AfterFind：此时 Input 已是明文，必须原样放行
	if err := io.AfterFind(db.WithContext(ctx)); err != nil {
		t.Fatalf("对明文再跑一次 AfterFind 失败：%v", err)
	}
	if !bytes.Equal(io.Input, body) {
		t.Fatal("对明文再跑一次 AfterFind 把内容改了")
	}
}

func TestChatIOInput_KillSwitchStopsNewWritesOnly(t *testing.T) {
	db := openCompressDB(t)
	body := largeInput()
	before := createInput(t, db, 1, body)
	if typ, ok := inputFrameType(t, db, before); !ok || typ != compress.TypeBlockRefs {
		t.Fatal("开关打开时没有走块表")
	}

	t.Setenv("DB_COMPRESS", "false")
	after := createInput(t, db, 2, body)
	if _, ok := inputFrameType(t, db, after); ok {
		t.Fatal("开关关掉后新行仍被压了")
	}
	checkInputType(t, db, after, "text")
	checkInput(t, db, before, body)
	checkInput(t, db, after, body)
}

// 历史明文行 + 新压缩行混在同一张表里，两种都要读对。
// 这是迁移可以分批、可以中断的前提。
func TestChatIOInput_MixedOldAndNewRows(t *testing.T) {
	db := openCompressDB(t)
	body := largeInput()

	// 造一条"历史行"：绕过钩子直接写原文（迁移前的库就是这个样子）
	if err := db.Exec(`INSERT INTO chat_ios (log_id, input, created_at, updated_at) VALUES (?, ?, datetime('now'), datetime('now'))`,
		1, string(body)).Error; err != nil {
		t.Fatalf("写历史行失败：%v", err)
	}
	checkInputType(t, db, 1, "text")
	fresh := createInput(t, db, 2, body)
	checkInputType(t, db, fresh, "blob")
	checkInput(t, db, 1, body)
	checkInput(t, db, fresh, body)
}

func TestChatIOInput_EdgeCases(t *testing.T) {
	db := openCompressDB(t)

	cases := []struct {
		name string
		body BodyBytes
	}{
		{"空", BodyBytes("")},
		{"单字节", BodyBytes("x")},
		{"非法 UTF-8", BodyBytes(strings.Repeat("\xff\xfe 坏字节 ", 500))},
		{"内嵌 NUL", BodyBytes(fmt.Sprintf("头\x00%s\x00尾", strings.Repeat("正文", 3000)))},
		{"以帧 magic 开头但版本不符", BodyBytes("\x00LCZ\x09" + strings.Repeat("x", 9000))},
		{"以帧 magic 开头但类型未知", BodyBytes("\x00LCZ\x01\x01\x7f" + strings.Repeat("x", 9000))},
		{"纯随机二进制", randomBytes(70 << 10)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			id := createInput(t, db, 1, c.body)
			checkInput(t, db, id, c.body)
		})
	}
}

func TestChatIOInput_MagicLookalikesAreNotMistakenForFrames(t *testing.T) {
	db := openCompressDB(t)
	bodies := []BodyBytes{
		append(BodyBytes("\x00LCZ"), []byte(" 只是碰巧长这样")...),
		BodyBytes("\x00LCZ\x09 版本号对不上" + strings.Repeat("x", 9000)),
		BodyBytes("\x00LCZ\x01\x01\x7f 类型不认识" + strings.Repeat("x", 9000)),
	}
	for i, body := range bodies {
		if compress.LooksLikeFrame(body) {
			t.Fatalf("第 %d 条被误判成帧了", i)
		}
	}
	for i, body := range bodies {
		id := createInput(t, db, uint(i+1), body)
		checkInput(t, db, id, body)
	}
}

func TestChatIOInput_CorruptFrameFailsLoudly(t *testing.T) {
	db := openCompressDB(t)
	ctx := context.Background()
	bad := compress.Marshal(compress.Frame{
		Codec: 99, Type: compress.TypeRowFrame, RawLen: 4, Payload: []byte("data"),
	})
	id := createInput(t, db, 1, bad)
	checkInputType(t, db, id, "blob")
	if _, err := gorm.G[ChatIO](db).Where("id = ?", id).First(ctx); err == nil {
		t.Fatal("未知编解码器的帧必须报错，绝不能退回明文")
	}
}

func TestBodyBytes_ValuePicksType(t *testing.T) {
	frame := EncodeRefs([]uint32{1, 2, 3})
	cases := []struct {
		name string
		in   BodyBytes
		want any
	}{
		{"nil → NULL", nil, nil},
		{"空 → NULL", BodyBytes(""), nil},
		{"明文 → TEXT", BodyBytes(`{"model":"gpt-4o"}`), `{"model":"gpt-4o"}`},
		{"帧 → BLOB", BodyBytes(frame), []byte(frame)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := c.in.Value()
			if err != nil {
				t.Fatalf("Value 失败：%v", err)
			}
			if !reflect.DeepEqual(got, c.want) {
				t.Fatalf("Value = %#v，期望 %#v", got, c.want)
			}
		})
	}
}

// Scan 要认齐三种驱动类型，并且不能与已有内容共享底层数组。
func TestBodyBytes_Scan(t *testing.T) {
	var b BodyBytes
	if err := b.Scan(nil); err != nil || b != nil {
		t.Fatalf("扫 NULL：%v %v", b, err)
	}
	if err := b.Scan("文本"); err != nil || string(b) != "文本" {
		t.Fatalf("扫 TEXT：%q %v", b, err)
	}
	src := []byte{0x00, 0xff, 0x10}
	if err := b.Scan(src); err != nil || !bytes.Equal(b, src) {
		t.Fatalf("扫 BLOB：%x %v", b, err)
	}
	src[0] = 0xAA
	if b[0] == 0xAA {
		t.Fatal("Scan 与驱动给的切片共享了底层数组")
	}
	if err := b.Scan(int64(7)); err == nil {
		t.Fatal("整数驱动值应当报错，而不是被悄悄转成别的东西")
	}
}

func TestChatIOInput_WorksWithoutGroupCache(t *testing.T) {
	db := openCompressDB(t)
	body := largeInput()
	id := createInput(t, db, 1, body)
	original := blockStore
	blockStore = NewBlockStore(0)
	t.Cleanup(func() { blockStore = original })

	checkInput(t, db, id, body)
}

// PrepareHotPathBody + Commit 是 PackBodies 的"事务外 CPU / 事务内 SQL"拆分。
// 两条路必须写出完全相同的字节：大 body 走块表引用序列，小 body 走逐行帧。
func TestPrepareHotPathBodyMatchesPackBodies(t *testing.T) {
	db := openCompressDB(t)
	ctx := context.Background()

	cases := []struct {
		name string
		body []byte
	}{
		{"large-block-refs", largeInput()},
		{"small-row-frame", []byte(strings.Repeat(`{"role":"user","content":"你好"}`, 40))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			want, err := PackBodies(ctx, db, [][]byte{tc.body})
			if err != nil {
				t.Fatalf("PackBodies: %v", err)
			}
			plan, err := PrepareHotPathBody(ctx, db, tc.body)
			if err != nil {
				t.Fatalf("PrepareHotPathBody: %v", err)
			}
			if plan == nil {
				t.Fatal("非空明文不应返回 nil plan")
			}
			got, err := plan.Commit(ctx, db)
			if err != nil {
				t.Fatalf("Commit: %v", err)
			}
			if !bytes.Equal(got[0], want[0]) {
				t.Fatalf("拆分路径写出的字节与 PackBodies 不一致：got %d bytes, want %d bytes",
					len(got[0]), len(want[0]))
			}
			if len(got[0]) == 0 {
				t.Fatal("可压缩的 body 应当产出帧")
			}
		})
	}
}

func TestPrepareBodiesMixedRows(t *testing.T) {
	db := openCompressDB(t)
	t.Setenv("DB_COMPRESS", "false")
	large, small := largeInput(), []byte(bigText(6))
	plains := [][]byte{nil, large, {}, small, mustFrame(t, small), []byte("x"), large}
	plan, err := PrepareBodies(t.Context(), db, plains)
	if err != nil {
		t.Fatal(err)
	}
	if blockCount(t, db) != 0 || groupCount(t, db) != 0 {
		t.Fatal("准备阶段写入了块或组")
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		packed, err := plan.Commit(t.Context(), tx)
		if err != nil {
			return err
		}
		if len(packed) != len(plains) {
			t.Fatalf("返回 %d 行，输入 %d 行", len(packed), len(plains))
		}
		for _, i := range []int{0, 2, 4, 5} {
			if packed[i] != nil {
				t.Errorf("第 %d 行应保持原值", i)
			}
		}
		for _, i := range []int{1, 3, 6} {
			plain, err := UnpackBody(t.Context(), tx, packed[i])
			if err != nil || !bytes.Equal(plain, plains[i]) {
				t.Errorf("第 %d 行事务内读回失败：%v", i, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPrepareHotPathBodySkipsEmptyAndFrames(t *testing.T) {
	db := openCompressDB(t)
	ctx := context.Background()

	frame := mustFrame(t, []byte(strings.Repeat("x", 4096)))
	for _, body := range [][]byte{nil, {}, frame} {
		if plan, err := PrepareHotPathBody(ctx, db, body); err != nil || plan != nil {
			t.Fatalf("%d 字节：plan=%v err=%v", len(body), plan, err)
		}
	}
}

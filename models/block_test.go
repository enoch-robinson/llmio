package models

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/atopos31/llmio/pkg/compress"
	"gorm.io/gorm"
)

// blockCount / groupCount 直接数表，绕过任何缓存与模型层。
func blockCount(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	n, err := gorm.G[Block](db).Count(context.Background(), "*")
	if err != nil {
		t.Fatalf("数块表失败：%v", err)
	}
	return n
}

func groupCount(t *testing.T, db *gorm.DB) int64 {
	t.Helper()
	n, err := gorm.G[BlockGroup](db).Count(context.Background(), "*")
	if err != nil {
		t.Fatalf("数组表失败：%v", err)
	}
	return n
}

func checkBlockRead(t *testing.T, db *gorm.DB, s *BlockStore, refs []uint32, want []byte) {
	t.Helper()
	got, err := s.Get(t.Context(), db, refs)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("还原不一致：%d 字节 vs %d 字节，%s", len(got), len(want), firstDiff(want, got))
	}
}

func putGet(t *testing.T, db *gorm.DB, s *BlockStore, plain []byte) []uint32 {
	t.Helper()
	refs, err := s.Put(t.Context(), db, plain)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if len(plain) == 0 && refs != nil {
		t.Fatalf("空 body 应当没有引用，得到 %v", refs)
	}
	if len(plain) > 0 && len(refs) == 0 {
		t.Fatal("非空 body 没有引用")
	}
	checkBlockRead(t, db, s, refs, plain)
	return refs
}

func putBatchGet(t *testing.T, db *gorm.DB, s *BlockStore, input [][]byte) [][]uint32 {
	t.Helper()
	refs, err := s.PutBatch(t.Context(), db, input)
	if err != nil {
		t.Fatalf("PutBatch: %v", err)
	}
	if len(refs) != len(input) {
		t.Fatalf("返回 %d 条，输入 %d 条", len(refs), len(input))
	}
	for i, want := range input {
		if (len(refs[i]) == 0) != (len(want) == 0) {
			t.Fatalf("第 %d 行 %d 字节，引用数 %d", i, len(want), len(refs[i]))
		}
		checkBlockRead(t, db, s, refs[i], want)
	}
	return refs
}

func checkRefs(t *testing.T, got, want []uint32) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("引用序列 = %v，want %v", got, want)
	}
}

func TestBlockStore_RoundTrip(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(1 << 20)
	payloads := [][]byte{
		[]byte(""),
		[]byte("x"),
		[]byte(strings.Repeat("hello world ", 100)),
		[]byte(fmt.Sprintf("%s\x00\xff\xfe%s", bigText(20), strings.Repeat("尾巴", 900))),
		[]byte(bigText(1500)),
	}
	for _, p := range payloads {
		putGet(t, db, s, p)
	}
}

// 去重：第 N 轮请求体 = 第 N−1 轮 + 尾部增量，多存几轮，块表不该跟着线性涨。
func TestBlockStore_DedupsAcrossRows(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0) // 关缓存：这条测的是块表，不是缓存
	distinct := map[uint32]bool{}
	total := 0
	last := strings.Repeat(`{"role":"user","content":"请解释这段代码的行为与边界条件。"}`, 400)
	for i := range 8 {
		last += fmt.Sprintf("\n{\"turn\":%d, \"content\":\"第 %d 轮的增量\"}", i, i)
		refs := putGet(t, db, s, []byte(last))
		if i == 7 {
			fresh := 0
			for _, id := range refs {
				if !distinct[id] {
					fresh++
				}
			}
			if fresh > 4 {
				t.Fatalf("最后一轮新增了 %d 个块（共 %d 条引用）", fresh, len(refs))
			}
		}
		for _, id := range refs {
			distinct[id] = true
		}
		total += len(refs)
	}
	if len(distinct) >= total {
		t.Fatalf("引用 %d 条、唯一块 %d 个：完全没有去重", total, len(distinct))
	}
	if got := blockCount(t, db); int(got) != len(distinct) {
		t.Fatalf("块表 %d 行，引用中出现 %d 个不同块", got, len(distinct))
	}
}

func TestBlockStore_PutIsIdempotent(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	body := []byte(bigText(600))

	first := putGet(t, db, s, body)
	before := blockCount(t, db)
	second := putGet(t, db, s, body)
	if after := blockCount(t, db); after != before {
		t.Fatalf("重复写入让块表从 %d 涨到 %d", before, after)
	}
	checkRefs(t, second, first)
}

func checkBlockRollback(t *testing.T, db *gorm.DB, write func(*gorm.DB) error) {
	t.Helper()
	boom := errors.New("行插入失败")
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := write(tx); err != nil {
			return err
		}
		if blockCount(t, tx) == 0 {
			t.Fatal("事务内应当已经写进了块")
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("期望事务因 %v 回滚，实际 %v", boom, err)
	}
	if n := blockCount(t, db); n != 0 {
		t.Fatalf("事务回滚后块表还剩 %d 行——块没有跟行同事务（INV-1 破了）", n)
	}
	if n := groupCount(t, db); n != 0 {
		t.Fatalf("事务回滚后组表还剩 %d 行", n)
	}
}

func TestBlockStore_RollsBackWithTransaction(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	checkBlockRollback(t, db, func(tx *gorm.DB) error {
		_, err := s.Put(t.Context(), tx, []byte(bigText(600)))
		return err
	})
}

// 落库的组必须是**真帧**，不是被 JSON 转义过的文本（陷阱 B）。
func TestBlockStore_GroupsAreFramesInDB(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	putGet(t, db, s, []byte(bigText(1000)))

	// 字段名要能被 GORM 映射回列名（RawLen → raw_len），否则扫出来恒为零。
	var rows []BlockGroup
	if err := db.Raw(`SELECT id, data, raw_len FROM block_groups`).Scan(&rows).Error; err != nil {
		t.Fatalf("读组表失败：%v", err)
	}
	if len(rows) == 0 {
		t.Fatal("组表是空的")
	}
	for _, r := range rows {
		if !compress.LooksLikeFrame(r.Data) {
			t.Fatalf("组 %d 落库的不是帧（前 4 字节 %x）", r.ID, r.Data[:min(4, len(r.Data))])
		}
		if got := compress.Type(r.Data[6]); got != compress.TypeGroup {
			t.Fatalf("组 %d 的类型是 %s，应为 group", r.ID, got)
		}
		plain, wasFrame, err := compress.DecompressBytes(r.Data)
		if err != nil || !wasFrame {
			t.Fatalf("组 %d 解不开：%v", r.ID, err)
		}
		if len(plain) != r.RawLen {
			t.Fatalf("组 %d 解出 %d 字节，raw_len 记的是 %d", r.ID, len(plain), r.RawLen)
		}
	}
}

// 组超过 BlockGroupTarget 要拆开，别攒成一个巨大的 BLOB——
// 那会让"随机读只解一组"的代价失去上界。
func TestBlockStore_SplitsLargeGroups(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	// 随机内容不可压，能确保原始字节真的超过一个组的目标。
	body := randomBytes(3 * BlockGroupTarget)
	putGet(t, db, s, body)
	if n := groupCount(t, db); n < 2 {
		t.Fatalf("3×目标大小的 body 只写了 %d 组，没有按 BlockGroupTarget 拆开", n)
	}
	var maxRaw int
	if err := db.Raw(`SELECT COALESCE(MAX(raw_len),0) FROM block_groups`).Scan(&maxRaw).Error; err != nil {
		t.Fatalf("读组大小失败：%v", err)
	}
	// 一块最大 avg*4 = 16 KiB，所以一组的原始字节不会超过目标 + 一块。
	if maxRaw > BlockGroupTarget+BlockChunkAvg*4 {
		t.Fatalf("最大的组有 %d 原始字节，超出目标 %d 太多", maxRaw, BlockGroupTarget)
	}
}

// 引用指向不存在的块必须**明确报错**，不能悄悄返回半截数据。
func TestBlockStore_DanglingRefErrors(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	ctx := context.Background()
	if _, err := s.Get(ctx, db, []uint32{999999}); err == nil {
		t.Fatal("引用指向不存在的块，Get 却成功了")
	}
	// 组被删掉（GC 出错）也要报错，而不是拼出短一截的 body。
	refs := putGet(t, db, s, []byte(bigText(600)))
	if err := db.Exec(`DELETE FROM block_groups`).Error; err != nil {
		t.Fatalf("删组失败：%v", err)
	}
	fresh := NewBlockStore(0) // 换个没缓存的实例，避免旧缓存把删掉的组挡住
	if _, err := fresh.Get(ctx, db, refs); err == nil {
		t.Fatal("组已被删，Get 却成功了")
	}
}

// ── 引用序列编码 ──────────────────────────────────────────────────────────

func TestEncodeRefs_RoundTrip(t *testing.T) {
	for _, refs := range [][]uint32{
		nil,
		{},
		{0},
		{1, 2, 3},
		{0xFFFFFFFF, 0, 1 << 31},
	} {
		frame := EncodeRefs(refs)
		if len(refs) == 0 && frame == nil {
			continue
		}
		got, err := DecodeRefs(frame)
		if err != nil {
			t.Fatalf("解引用失败：%v", err)
		}
		checkRefs(t, got, refs)
	}
}

// 明文（历史行）不能被当成引用序列；坏帧必须报错而不是回退。
func TestDecodeRefs_RejectsPlaintextAndCorrupt(t *testing.T) {
	if _, err := DecodeRefs([]byte(`{"model":"claude-3-5-sonnet"}`)); !errors.Is(err, compress.ErrNotFrame) {
		t.Fatalf("明文应当报 ErrNotFrame，得到 %v", err)
	}
	frame := EncodeRefs([]uint32{1, 2, 3})
	broken := append([]byte(nil), frame...)
	broken[5] = 99 // 未知编解码器：这是"我们的帧但解不了"，必须报错
	if _, err := DecodeRefs(broken); !errors.Is(err, compress.ErrCorrupt) {
		t.Fatalf("未知编解码器应当报 ErrCorrupt，得到 %v", err)
	}
	// 引用序列的长度必须是 4 的倍数，否则会解出一串错位的 id 去查一堆不相干的块。
	// 手搓一个长度 5 的载荷来喂这条检查（正常的编码器产不出这种帧）。
	odd := compress.Marshal(compress.Frame{
		Codec: compress.CodecRaw, Type: compress.TypeBlockRefs, RawLen: 5, Payload: []byte("abcde"),
	})
	if _, err := DecodeRefs(odd); !errors.Is(err, compress.ErrCorrupt) {
		t.Fatalf("长度不是 4 的倍数的引用序列应当报 ErrCorrupt，得到 %v", err)
	}
}

// ── 组缓存 ────────────────────────────────────────────────────────────────

func TestGroupCache_LRUAndStats(t *testing.T) {
	c := newGroupCache(250)
	data := func(n int, b byte) []byte { return bytes.Repeat([]byte{b}, n) }
	c.put(1, data(100, 'a'))
	c.put(2, data(100, 'b'))
	if _, ok := c.get(1); !ok {
		t.Fatal("刚放进去的组取不到")
	}
	c.put(3, data(100, 'c')) // 300 字节超过 250 的容量，触发淘汰
	if _, ok := c.get(2); ok {
		t.Fatal("最久未用的组没有被淘汰")
	}
	if _, ok := c.get(1); !ok {
		t.Fatal("刚访问过的组被误淘汰")
	}
	hits, misses := c.stats()
	if hits != 2 || misses != 1 {
		t.Fatalf("命中 %d 次 / 未命中 %d 次，期望 2 / 1", hits, misses)
	}
}

func TestGroupCache_Disabled(t *testing.T) {
	for _, c := range []*groupCache{nil, newGroupCache(0), newGroupCache(-1)} {
		c.put(1, []byte("x"))
		if _, ok := c.get(1); ok {
			t.Fatal("关掉的缓存不该命中")
		}
		if hits, misses := c.stats(); hits != 0 || misses != 0 {
			t.Fatalf("关掉的缓存不该计数：%d / %d", hits, misses)
		}
	}
}

// 单个组比容量还大时不能死循环，也不能把缓存撑爆。
func TestGroupCache_OversizeEntryDoesNotLoop(t *testing.T) {
	c := newGroupCache(10)
	c.put(1, bytes.Repeat([]byte{'x'}, 100))
	if c.cur > c.cap {
		t.Fatalf("缓存占用 %d 超过容量 %d", c.cur, c.cap)
	}
}

// 缓存反复读同一个组，必须拿到同一份字节（不是被谁改写过的）。
func TestGroupCache_StableUnderConcurrency(t *testing.T) {
	c := newGroupCache(1 << 20)
	want := []byte("块组内容")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				id := uint32((i + j) % 4)
				c.put(id, want)
				if got, ok := c.get(id); ok && !bytes.Equal(got, want) {
					t.Errorf("组 %d 的内容被改写了", id)
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

// randomBytes 造不可压的字节。用固定种子的 LCG 而不是 math/rand——
// 这里要的是"内容不重复以便块真的切得开"，不需要统计性质。
func randomBytes(n int) []byte {
	out := make([]byte, n)
	var x uint64 = 0x2545F4914F6CDD1D
	for i := range out {
		x = x*6364136223846793005 + 1442695040888963407
		out[i] = byte(x >> 33)
	}
	return out
}

// ── 批量写入（历史行迁移走的就是这条路）────────────────────────────────────

// distinctRow 造第 i 行的内容：n 字节不可压数据，掺上序号。
//
// 必须每行都不一样：randomBytes 是固定种子的，同一个 n 调两次拿到的是**同一份
// 内容**，那样多行会互相去重成一块，"一行一个组"就测不出来了。差异散布在整行上
// （步长取质数，避免跟分块节奏共振），保证每一块都不同。
func distinctRow(i, n int) []byte {
	out := randomBytes(n)
	for j := 0; j < n; j += 977 {
		out[j] ^= byte(i*31 + j)
	}
	return out
}

func TestBlockStore_PutBatchPacksInsteadOfPerRow(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	const rows, each = 8, 100 << 10

	// 逐行写：每行各封各的组
	for i := range rows {
		putGet(t, db, s, distinctRow(i, each))
	}
	perRow := groupCount(t, db)
	if perRow != rows {
		t.Fatalf("逐行写 %d 行应当是 %d 个组，得到 %d——分组规则变了？", rows, rows, perRow)
	}

	putBatchGet(t, db, s, distinctRows(100, rows, each))
	batched := groupCount(t, db) - perRow
	// 8 × 100 KiB = 800 KiB，按 256 KiB 封口至少 4 个、最多 5 个
	if batched > int64(rows*each/BlockGroupTarget)+1 {
		t.Fatalf("批量写 %d 行用了 %d 个组，按 %s 封口不该超过 %d 个",
			rows, batched, humanBytes(BlockGroupTarget), rows*each/BlockGroupTarget+1)
	}
	if batched >= perRow {
		t.Fatalf("批量 %d 个组、逐行 %d 个组——批量没有起到打包作用", batched, perRow)
	}
}

func TestBlockStore_PutBatchKeepsAlignment(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	a := distinctRow(21, 64<<10)
	b := distinctRow(22, 40<<10)
	plains := [][]byte{nil, a, {}, b, nil}
	putBatchGet(t, db, s, plains)
}

func TestBlockStore_PutBatchDedupsWithinBatch(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	one := distinctRow(3, 80<<10)
	refs := putBatchGet(t, db, s, [][]byte{one, one, distinctRow(4, 80<<10)})
	checkRefs(t, refs[1], refs[0])
	seen := map[uint32]bool{}
	for _, row := range refs {
		for _, id := range row {
			seen[id] = true
		}
	}
	want := int64(len(seen))
	if got := blockCount(t, db); got != want {
		t.Fatalf("块表 %d 行，引用里只出现 %d 个不同块——批内没有去重", got, want)
	}
}

func TestBlockStore_PutBatchRollsBackWithTransaction(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	batch := distinctRows(200, 6, 60<<10)
	checkBlockRollback(t, db, func(tx *gorm.DB) error {
		_, err := s.PutBatch(t.Context(), tx, batch)
		return err
	})
}

func distinctRows(start, count, size int) [][]byte {
	rows := make([][]byte, count)
	for i := range rows {
		rows[i] = distinctRow(start+i, size)
	}
	return rows
}

func TestBlockStore_PutMatchesPutBatchOfOne(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)

	body := distinctRow(9, 120<<10)
	putRefs := putGet(t, db, s, body)
	batchRefs := putBatchGet(t, db, s, [][]byte{body})
	checkRefs(t, batchRefs[0], putRefs)
}

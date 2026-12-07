package models

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"

	"github.com/atopos31/llmio/pkg/compress"
	"github.com/atopos31/llmio/pkg/env"
	"gorm.io/gorm"
)

// 本文件是 `chat_ios.input` 这一列的接入层：写的时候分块进块表、留一串引用，
// 读的时候按引用还原。它和 `of_string` / `of_string_array` 那两列走的是
// **两条不同的路**，这一点是刻意的：
//
//   - 那两列是纯值变换，GORM 的 serializer 就够（`serializer.go`）。
//   - `input` 要额外读写块表，**必须拿到 DB 句柄**才能把块写进同一个事务。
//     serializer 的接口里没有句柄，另开连接会撞事务锁——实测卡满 5 秒的
//     `BUSY_TIMEOUT` 才报错，`maxOpen=1` 时直接自死锁。所以只能走模型钩子。
//
// 三条硬规则与 serializer 一致，顺序即优先级：
//  1. **压不了就存明文**。压缩是纯优化，丢一个字节就是失败。
//  2. 明文写成 TEXT（string），只有帧写成 BLOB（[]byte）。
//  3. 读只认帧头：不是帧就当明文，是帧但解不开就**报错**。

// DefaultBlockCacheBytes 是组缓存的默认容量。
//
// 32 MiB 是 Phase 0 实测选的：顺序浏览（日志界面真正在做的事）命中率 98.7%、
// P50 延迟归零。但要清楚它保的是顺序浏览——随机访问时组表本身就有 57–64 MiB，
// 32 MiB 只覆盖得了一半。
const DefaultBlockCacheBytes = 32 << 20

// inputBlockMin 是走块表的最小 body。
//
// 低于它的 body 直接逐行压成一个帧：分块器对 4 KiB 以下的输入本来也只切出
// 一块，走块表要多付一条引用序列的固定开销加一行块表记录，比它省下来的还多。
// 阈值取 BlockChunkAvg 是同一件事的两面——比平均块还小的 body 分不出块来。
const inputBlockMin = BlockChunkAvg

// blockStore 是包级单例。
//
// 必须是单例：组缓存的价值全在**跨请求复用**上。每个请求各建一个，
// 缓存就永远命中不了，等于白解压一遍。
var blockStore = NewBlockStore(DefaultBlockCacheBytes)

// compressionEnabled 是总开关。默认开。
//
// 关掉它**只影响新写入的行**：已经压过的行照常读得回来，因为读路径只认
// 帧头，不认任何配置。这正是"帧自描述"换来的回退能力——运维事故当场把开关
// 关掉即可，不需要反向迁移，也不需要重建库。
func compressionEnabled() bool {
	return env.GetWithDefault("DB_COMPRESS", true)
}

// BodyBytes 是 body 列的存储形态。
//
// 它存在的唯一理由是**让"库里是 TEXT 还是 BLOB"由内容自己决定**：明文写成
// TEXT、帧写成 BLOB。这条不变量很值钱——迁移时一句 `WHERE typeof(input)='text'`
// 就能挑出还没迁的行，而 typeof 只读记录的类型头、不读载荷，全表扫也很便宜。
// 丢掉它的话，就只能把每一行的载荷前几个字节都读出来比对。
type BodyBytes []byte

var (
	_ driver.Valuer = BodyBytes(nil)
	_ sql.Scanner   = (*BodyBytes)(nil)
)

// Value 把内存里的字节按"是帧还是明文"分别落成 BLOB / TEXT，空值落 NULL。
//
// 注意它**不做压缩**：压不压、怎么压是钩子的决定，这里只管按已经定好的形态
// 落库。两件事混在一起的话，"值可能被取两次"就不再是幂等的了。
//
// 空值写 NULL（而不是零长度的字符串）与 `serializer.go` 是同一条不变量：**这三列里
// TEXT 只表示"非空明文"**，`typeof` 因此成为形态的完整判据。
// 顺带一个用处：迁移的 patch 用 `nil` 表示"这一列不动"，于是"写成 NULL"
// 正好落在空切片上（见 service/log_compress.go 的 columnValue）。
func (b BodyBytes) Value() (driver.Value, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if compress.LooksLikeFrame(b) {
		return []byte(b), nil
	}
	return string(b), nil
}

// Scan 收驱动给的字节。三种形态都要认：BLOB（帧）、TEXT（历史明文）、NULL。
func (b *BodyBytes) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*b = nil
	case []byte:
		*b = append((*b)[:0], v...)
	case string:
		*b = append((*b)[:0], v...)
	default:
		return fmt.Errorf("compress: input 列拿到驱动类型 %T，只认 text / blob / null", src)
	}
	return nil
}

// String 只为日志与调试。它不参与任何存储决策。
func (b BodyBytes) String() string { return string(b) }

// ── 钩子 ──────────────────────────────────────────────────────────────────

// BeforeCreate 在插入前把 body 换成"引用序列"或"逐行帧"。
//
// **必须是 BeforeCreate，不能是 BeforeSave。** 写路径的第二半是
// `service/chat.go` 里的
//
//	Updates(ctx, models.ChatIO{OutputUnion: *output})
//
// 它只为补上响应体。BeforeSave 在这里也会触发，而钩子拿到的 Input 是零值——
// 若把"零值"当成"这份 body 没有可去重的内容"写回去，就会**把已经存好的请求体
// 覆盖掉**。GORM 的 Updates(struct) 靠零值跳过恰好挡住了这一下，但那是
// GORM 的实现细节，不该拿来做数据安全的前提。BeforeCreate 只在插入时触发，
// 这一类问题从定义上就不存在。
func (c *ChatIO) BeforeCreate(tx *gorm.DB) error {
	return c.packBody(tx)
}

// AfterFind 在查出后把引用还原成原始 body。
//
// 历史明文行不经任何处理直接放行，所以迁移可以随时中断、分批做，不需要
// 一次性切换。
func (c *ChatIO) AfterFind(tx *gorm.DB) error {
	return c.unpackBody(tx)
}

// packBody 是写路径。
func (c *ChatIO) packBody(tx *gorm.DB) error {
	plain := c.Input
	// 空值不动：`Value` 会把它落成 NULL（见那条不变量），已经是帧也不动——
	// Value 可能被调第二次（GORM 的慢查询日志会对 driver.Valuer 再取一次值），
	// 幂等要求"同一份输入必得同一份输出"。
	if len(plain) == 0 || compress.LooksLikeFrame(plain) {
		return nil
	}
	if !compressionEnabled() || c.SkipCompress {
		return nil
	}
	packed, err := PackBodies(tx.Statement.Context, tx, [][]byte{plain})
	if err != nil {
		return err
	}
	if packed[0] != nil {
		c.Input = packed[0]
	}
	return nil
}

// unpackBody 是读路径。
func (c *ChatIO) unpackBody(tx *gorm.DB) error {
	plain, err := UnpackBody(tx.Statement.Context, tx, c.Input)
	if err != nil {
		return err
	}
	c.Input = plain
	return nil
}

// ── 供迁移与回滚调用的无模型接口 ──────────────────────────────────────────
//
// 迁移与回滚**必须绕开模型**：它们要读的是列里**此刻真实存着**的字节，不是
// 模型层解出来的明文——拿模型读，AfterFind 会先把帧解成明文，于是"这一行迁没迁过"
// 这件事就看不出来了；拿模型写，BeforeCreate 又会在回滚路径上把明文再压回去。
// 所以两条路径都直接操作列，而把"编解码"这件事委托给下面这两个函数，
// 保证**它们与生产钩子走的是同一份代码**（同一份代码 = 同一份正确性）。

// PackBodies 把一批 body 逐个变成"该落库的字节"，与输入一一对应。
//
// 返回的每一项有三种可能：
//   - nil      原样存明文（空、已是帧、压不动、压完不比原文小）
//   - 引用帧   走了块表
//   - 逐行帧   body 小于 inputBlockMin，或分不出块
//
// 判定与 packBody 完全一致，所以**迁移写出来的形态与线上写路径逐字节同形**：
// 迁完之后库里不该出现任何"线上永远写不出来"的形态。
//
// 与 packBody 唯一的区别是分组：这一批新产生的块攒在一起按 BlockGroupTarget
// 封口，而不是每行各封各的。这不是优化，是迁移能不能达到设计容量的前提——
// 线上每行各封各，组平均只有 7.70 KiB（阶段 3 真机实测），远低于 flate 的
// 32 KiB 窗口，白省 35.9%。详见 BlockStore.PutBatch。
//
// **不受 compressionEnabled() 影响**：那个开关管的是"新写入的行压不压"，
// 而迁移是运维动作（L1 降级后仍然要能把历史行迁完、或者反过来还原），
// 拿写路径的开关去管它，会让"关掉压缩"和"无法收尾"捆在一起。
func PackBodies(ctx context.Context, tx *gorm.DB, plains [][]byte) ([][]byte, error) {
	p, err := PrepareBodies(ctx, tx, plains)
	if err != nil {
		return nil, err
	}
	return p.Commit(ctx, tx)
}

// PrepareHotPathBody 把写路径上 chat_ios.input 的压缩 CPU 前置到事务之外。
//
// 背景：FinishLog 原来在事务里 tx.Create(&ChatIO{...})，BeforeCreate 钩子
// （packBody）再调 PackBodies。分块、SHA-256、组压缩与解压自检全在写事务内，
// 32 MB 的 body 会把 SQLite 的唯一写锁占住上百毫秒。现在调用方在**开事务之前**
// 调本函数完成 CPU 与只读查库，拿到 PreparedBodies 后在事务内只做 Commit
// （SQL）。这与迁移路径"PrepareBodies 在事务外、Commit 在事务内"是同一条拆分，
// 写出的字节与 PackBodies 完全一致（见 block.PrepareBatch 的并发安全性说明：
// CommitBatch 会在事务内重新查一次块表，期间别人插入同一批块也不会写坏）。
//
// 返回 nil 表示"没有需要提前准备的内容"：空 body、已经是帧、或压缩总开关关闭。
// 调用方此时应把 SkipCompress 交回钩子按原逻辑处理（空/帧/关闭都不会重编码）。
//
// 调用方必须保证：
//   - 只调一次 Commit，且在同一个写事务里；
//   - 使用该计划时把 ChatIO.SkipCompress 置为 true，避免钩子在事务内再压一遍；
//   - 若 Commit 失败，事务回滚后重试轮次应退回明文（与旧策略一致）。
func PrepareHotPathBody(ctx context.Context, q *gorm.DB, plain []byte) (*PreparedBodies, error) {
	if len(plain) == 0 || compress.LooksLikeFrame(plain) || !compressionEnabled() {
		return nil, nil
	}
	return PrepareBodies(ctx, q, [][]byte{plain})
}

// PreparedBodies 是 PackBodies 的前半程产物：CPU 已算完，SQL 还没动。
//
// 它存在的理由只有一个：让迁移把分块、摘要、level-9 压帧与解压自检放到
// **事务外**，写锁只覆 SQL。所以 PrepareBodies 对块表只发只读查询，
// 写入全在 Commit 里。
type PreparedBodies struct {
	plains  [][]byte
	inBatch []bool     // 每行是否属于"走块表"的那一批
	block   *BatchPlan // 块表那部分的分块/摘要/组帧
	frames  [][]byte   // 非批行的逐行帧（nil = 存明文）
}

// PrepareBodies 是 PackBodies 的前半程：分块、摘要、组帧、自检与逐行帧全部在
// 这里完成，对块表只发只读查询。q 可以是事务也可以是普通句柄——迁移在事务外
// 调用它（CPU 不进写锁窗口），写路径在插入事务内调用它。
//
// 与 PackBodies 走同一份判定与编码代码，所以两条路写出的形态逐字节同形。
func PrepareBodies(ctx context.Context, q *gorm.DB, plains [][]byte) (*PreparedBodies, error) {
	p := &PreparedBodies{
		plains:  plains,
		inBatch: make([]bool, len(plains)),
		frames:  make([][]byte, len(plains)),
	}

	// 先挑出该走块表的行。太小的行不进批：分块器对它们本来也只切出一块，
	// 走块表要多付一条引用加一行块表记录，比它省下来的还多。
	var batch [][]byte
	for i, b := range plains {
		if len(b) >= inputBlockMin && !compress.LooksLikeFrame(b) {
			p.inBatch[i] = true
			batch = append(batch, b)
		}
	}
	if len(batch) > 0 {
		plan, err := blockStore.PrepareBatch(ctx, q, batch)
		if err != nil {
			return nil, fmt.Errorf("compress: input 预处理失败: %w", err)
		}
		p.block = plan
	}

	// 非批行（太小或已经是帧）的逐行帧在事务外压好。
	// 批行理论上不会返回空引用（分不出块的行进不了批），真发生了在 Commit 里
	// 现场兜底——与改造前的事务内回退是同一份代码。
	for i, b := range plains {
		if len(b) == 0 || p.inBatch[i] || compress.LooksLikeFrame(b) {
			continue
		}
		frame, ok := compress.EncodeVerified(b, compress.TypeRowFrame, compress.LevelWrite)
		if !ok || len(frame) >= len(b) {
			continue // 压不动就存明文
		}
		p.frames[i] = frame
	}
	return p, nil
}

// Commit 是 PackBodies 的后半程：只在调用方的事务里做 SQL 与按 id 拼引用。
func (p *PreparedBodies) Commit(ctx context.Context, tx *gorm.DB) ([][]byte, error) {
	out := make([][]byte, len(p.plains))

	if p.block != nil {
		rowRefs, err := blockStore.CommitBatch(ctx, tx, p.block)
		if err != nil {
			return nil, fmt.Errorf("compress: input 入块表失败: %w", err)
		}
		j := 0
		for i := range p.plains {
			if !p.inBatch[i] {
				continue
			}
			refs := rowRefs[j]
			j++
			if len(refs) == 0 {
				continue
			}
			// 引用序列过不了自检就退回逐行帧（下面的循环兜）。此时块已经写进
			// 本事务了，但这一行仍要存下来——丢 body 比留几个孤儿块严重得多，
			// 孤儿由块表 GC 兜底回收。真走到这里说明压缩代码本身有问题。
			out[i] = EncodeRefs(refs)
		}
	}

	for i, b := range p.plains {
		if len(b) == 0 || out[i] != nil || compress.LooksLikeFrame(b) {
			continue
		}
		if p.frames[i] != nil {
			out[i] = p.frames[i]
			continue
		}
		// 批行出现空引用的理论角（分不出块）：现场兜底，与改造前同一份代码。
		frame, ok := compress.EncodeVerified(b, compress.TypeRowFrame, compress.LevelWrite)
		if !ok || len(frame) >= len(b) {
			continue // 压不动就存明文
		}
		out[i] = frame
	}
	return out, nil
}

// UnpackBody 把库里存的字节还原成明文，是读路径的无模型版本。
//
// 明文原样返回（历史行、以及压不动而留了明文的行），空值返回 nil。
// 是帧但解不开则**明确报错**，绝不退回明文——把帧字节当明文交给调用方，
// 就是一次静默的数据损坏。
func UnpackBody(ctx context.Context, db *gorm.DB, stored []byte) ([]byte, error) {
	if len(stored) == 0 {
		return nil, nil
	}
	f, err := compress.Unmarshal(stored)
	if errors.Is(err, compress.ErrNotFrame) {
		return stored, nil // 历史明文，原样放行
	}
	if err != nil {
		// 帧头合法但我们解不了（未知编解码器）——报错，绝不退回明文。
		return nil, fmt.Errorf("compress: chat_ios.input 的帧头不可信: %w", err)
	}
	// 块表查询要用一个**干净的 statement**：调用方的 statement 可能正在飞行中
	// （读路径上就是如此），直接复用会把它冲掉。Session(NewDB) 保留同一个
	// ConnPool 与 context（所以事务里读得到自己的未提交数据），只换 statement。
	clean := db.Session(&gorm.Session{NewDB: true})

	switch f.Type {
	case compress.TypeBlockRefs:
		refs, err := DecodeRefsFrame(f)
		if err != nil {
			return nil, fmt.Errorf("compress: chat_ios.input 的引用序列坏了: %w", err)
		}
		plain, err := blockStore.Get(ctx, clean, refs)
		if err != nil {
			return nil, err
		}
		return plain, nil
	case compress.TypeRowFrame:
		plain, err := compress.Decompress(f)
		if err != nil {
			return nil, fmt.Errorf("compress: chat_ios.input 解压失败: %w", err)
		}
		return plain, nil
	default:
		return nil, fmt.Errorf("compress: chat_ios.input 里装着 %s 帧，这一列不装这种", f.Type)
	}
}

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

// 32 MiB 用于跨请求复用解压后的组，主要覆盖日志顺序浏览。
const DefaultBlockCacheBytes = 32 << 20

// 小于平均块的 body 走逐行帧，避免单块引用和块表记录的开销。
const inputBlockMin = BlockChunkAvg

var blockStore = NewBlockStore(DefaultBlockCacheBytes)

type BodyBytes []byte

var (
	_ driver.Valuer = BodyBytes(nil)
	_ sql.Scanner   = (*BodyBytes)(nil)
)

// Value 不压缩。三列都以 NULL 表示空值，迁移只查 typeof 即可区分明文和帧。
func (b BodyBytes) Value() (driver.Value, error) {
	if len(b) == 0 {
		return nil, nil
	}
	if compress.LooksLikeFrame(b) {
		return []byte(b), nil
	}
	return string(b), nil
}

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

func (b BodyBytes) String() string { return string(b) }

func shouldCompressInput(b []byte) bool {
	return isPlainBody(b) && env.GetWithDefault("DB_COMPRESS", true)
}

// BeforeCreate 不能换成 BeforeSave：补写响应的 Updates 不得改写已有 input。
// 块与行要同事务，不能在没有事务句柄的 serializer 里另开连接。
func (c *ChatIO) BeforeCreate(tx *gorm.DB) error {
	if !shouldCompressInput(c.Input) || c.SkipCompress {
		return nil
	}
	packed, err := PackBodies(tx.Statement.Context, tx, [][]byte{c.Input})
	if err != nil {
		return err
	}
	if packed[0] != nil {
		c.Input = packed[0]
	}
	return nil
}

func (c *ChatIO) AfterFind(tx *gorm.DB) error {
	plain, err := UnpackBody(tx.Statement.Context, tx, c.Input)
	if err != nil {
		return err
	}
	c.Input = plain
	return nil
}

// PackBodies 与输入逐行对齐，nil 表示原值不动。迁移绕过模型钩子，不受新写入开关影响。
func PackBodies(ctx context.Context, tx *gorm.DB, plains [][]byte) ([][]byte, error) {
	p, err := PrepareBodies(ctx, tx, plains)
	if err != nil {
		return nil, err
	}
	return p.Commit(ctx, tx)
}

// PrepareHotPathBody 在写事务外准备；返回 nil 表示无需处理。使用计划时只在
// 写事务中 Commit 一次并设置 SkipCompress，失败回滚后重试退回明文。
func PrepareHotPathBody(ctx context.Context, q *gorm.DB, plain []byte) (*PreparedBodies, error) {
	if !shouldCompressInput(plain) {
		return nil, nil
	}
	return PrepareBodies(ctx, q, [][]byte{plain})
}

type PreparedBodies struct {
	frames [][]byte
	block  *BatchPlan
	batch  [][]byte
}

// PrepareBodies 在写锁外完成逐行压缩、分块和组帧自检，只读查库。
func PrepareBodies(ctx context.Context, q *gorm.DB, plains [][]byte) (*PreparedBodies, error) {
	p := &PreparedBodies{frames: make([][]byte, len(plains))}
	for i, b := range plains {
		if len(b) < inputBlockMin {
			p.frames[i] = PackColumnValue(b)
		} else if isPlainBody(b) {
			if p.batch == nil {
				p.batch = make([][]byte, len(plains))
			}
			p.batch[i] = b
		}
	}
	if len(p.batch) > 0 {
		plan, err := blockStore.PrepareBatch(ctx, q, p.batch)
		if err != nil {
			return nil, fmt.Errorf("compress: input 预处理失败: %w", err)
		}
		p.block = plan
	}
	return p, nil
}

func (p *PreparedBodies) Commit(ctx context.Context, tx *gorm.DB) ([][]byte, error) {
	out := make([][]byte, len(p.frames))
	copy(out, p.frames)
	if p.block == nil {
		return out, nil
	}
	rows, err := blockStore.CommitBatch(ctx, tx, p.block)
	if err != nil {
		return nil, fmt.Errorf("compress: input 入块表失败: %w", err)
	}
	for i, refs := range rows {
		if p.batch[i] == nil {
			continue
		}
		if len(refs) > 0 {
			out[i] = EncodeRefs(refs)
		}
		// 空引用或引用自检失败仍须保存正文，已写入的孤儿块交由 GC 回收。
		if out[i] == nil {
			out[i] = PackColumnValue(p.batch[i])
		}
	}
	return out, nil
}

// UnpackBody 只放行历史明文，帧损坏不能回退成明文。
func UnpackBody(ctx context.Context, db *gorm.DB, stored []byte) ([]byte, error) {
	if len(stored) == 0 {
		return nil, nil
	}
	f, err := compress.Unmarshal(stored)
	if errors.Is(err, compress.ErrNotFrame) {
		return stored, nil
	}
	if err != nil {
		return nil, fmt.Errorf("compress: chat_ios.input 的帧头不可信: %w", err)
	}
	switch f.Type {
	case compress.TypeBlockRefs:
		refs, err := DecodeRefsFrame(f)
		if err != nil {
			return nil, fmt.Errorf("compress: chat_ios.input 的引用序列坏了: %w", err)
		}
		return blockStore.Get(ctx, db, refs)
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

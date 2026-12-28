package models

import (
	"container/list"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/atopos31/llmio/pkg/compress"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	// 256 KiB 比 64 KiB 省 11% 的体积，比 1 MiB 读起来快 73%（见 docs/db-compression-phase0.md）。
	BlockGroupTarget = 256 << 10
	// 落库后不能改变分块切点，否则新旧内容无法去重。
	BlockChunkAvg = compress.DefaultChunkAvg
)

// Block 是一个唯一块。并发插入靠摘要唯一索引去重，回查得到最终 ID。
type Block struct {
	ID      uint   `gorm:"primarykey"`
	Digest  []byte `gorm:"uniqueIndex;size:16"`
	Size    int
	GroupID uint `gorm:"index"`
	Off     int
}

// BlockGroup 是不可变的；压实另建新组，旧组留到 GC 确认没人引用为止。
type BlockGroup struct {
	ID     uint `gorm:"primarykey"`
	Data   []byte
	RawLen int
}

func (BlockGroup) TableName() string { return "block_groups" }

// EncodeRefs 存库内的 4 字节块 ID 而非 16 字节摘要，自检不过返回 nil。
func EncodeRefs(refs []uint32) []byte {
	buf := make([]byte, 4*len(refs))
	for i, r := range refs {
		binary.LittleEndian.PutUint32(buf[4*i:], r)
	}
	frame, ok := compress.EncodeVerified(buf, compress.TypeBlockRefs, compress.LevelWrite)
	if !ok {
		return nil
	}
	return frame
}

func DecodeRefs(frame []byte) ([]uint32, error) {
	f, err := compress.Unmarshal(frame)
	if err != nil {
		return nil, err
	}
	return DecodeRefsFrame(f)
}

func DecodeRefsFrame(f compress.Frame) ([]uint32, error) {
	if f.Type != compress.TypeBlockRefs {
		return nil, fmt.Errorf("%w: 拿 %s 帧当引用序列解", compress.ErrCorrupt, f.Type)
	}
	plain, err := compress.Decompress(f)
	if err != nil {
		return nil, err
	}
	if len(plain)%4 != 0 {
		return nil, fmt.Errorf("%w: 引用序列长度 %d 不是 4 的倍数", compress.ErrCorrupt, len(plain))
	}
	refs := make([]uint32, len(plain)/4)
	for i := range refs {
		refs[i] = binary.LittleEndian.Uint32(plain[4*i:])
	}
	return refs, nil
}

type groupCache struct {
	mu     sync.Mutex
	cap    int
	cur    int
	items  map[uint32]*list.Element
	order  list.List
	hits   int64
	misses int64
}

type groupCacheEnt struct {
	id   uint32
	data []byte
}

func newGroupCache(capBytes int) *groupCache {
	if capBytes <= 0 {
		return nil
	}
	return &groupCache{cap: capBytes, items: make(map[uint32]*list.Element)}
}

func (c *groupCache) get(id uint32) ([]byte, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.items[id]
	if e == nil {
		c.misses++
		return nil, false
	}
	c.hits++
	c.order.MoveToFront(e)
	return e.Value.(groupCacheEnt).data, true
}

func (c *groupCache) put(id uint32, data []byte) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items[id] != nil {
		return
	}
	c.items[id] = c.order.PushFront(groupCacheEnt{id, data})
	c.cur += len(data)
	for c.cur > c.cap {
		old := c.order.Remove(c.order.Back()).(groupCacheEnt)
		delete(c.items, old.id)
		c.cur -= len(old.data)
	}
}

func (c *groupCache) stats() (hits, misses int64) {
	if c == nil {
		return 0, 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits, c.misses
}

type BlockStore struct {
	cacheBytes int
	cache      *groupCache
}

func NewBlockStore(cacheBytes int) *BlockStore {
	return &BlockStore{cacheBytes: cacheBytes, cache: newGroupCache(cacheBytes)}
}

// Reset 换库时必须调用：组 ID 只在单个库文件内有意义。
func (s *BlockStore) Reset() {
	s.cache = newGroupCache(s.cacheBytes)
}

func (s *BlockStore) Put(ctx context.Context, tx *gorm.DB, plain []byte) ([]uint32, error) {
	refs, err := s.PutBatch(ctx, tx, [][]byte{plain})
	if err != nil {
		return nil, err
	}
	return refs[0], nil
}

// PutBatch 只在本批内跨行攒组。块与引用必须在调用方的同一个事务中写入。
func (s *BlockStore) PutBatch(ctx context.Context, tx *gorm.DB, plains [][]byte) ([][]uint32, error) {
	plan, err := s.PrepareBatch(ctx, tx, plains)
	if err != nil {
		return nil, err
	}
	return s.CommitBatch(ctx, tx, plan)
}

type BatchPlan struct {
	rows   [][][16]byte
	unique [][]byte
	groups []groupPlan
}

type groupPlan struct {
	group  BlockGroup
	blocks []Block
}

// 钩子的 statement 已绑定 chat_ios。只换 statement，保留连接、事务与上下文。
func freshDB(tx *gorm.DB, ctx context.Context) *gorm.DB {
	return tx.Session(&gorm.Session{NewDB: true, Context: ctx})
}

type blockIDs map[[16]byte]uint32

func (ids blockIDs) lookup(db *gorm.DB, digests [][]byte) error {
	for batch := range slices.Chunk(digests, 256) {
		var rows []Block
		if err := db.Where("digest IN ?", batch).Find(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			if len(r.Digest) != 16 {
				return fmt.Errorf("compress: 块 %d 的摘要长度是 %d，应为 16", r.ID, len(r.Digest))
			}
			ids[[16]byte(r.Digest)] = uint32(r.ID)
		}
	}
	return nil
}

// PrepareBatch 可在事务外执行，只读查库，按首次出现顺序攒组、压帧和自检。
func (s *BlockStore) PrepareBatch(ctx context.Context, q *gorm.DB, plains [][]byte) (*BatchPlan, error) {
	plan := &BatchPlan{rows: make([][][16]byte, len(plains))}
	chunks := make(map[[16]byte][]byte)
	for i, plain := range plains {
		for _, chunk := range compress.Chunk(plain, BlockChunkAvg) {
			d := compress.Digest(chunk)
			plan.rows[i] = append(plan.rows[i], d)
			if _, seen := chunks[d]; !seen {
				chunks[d] = chunk
				plan.unique = append(plan.unique, d[:])
			}
		}
	}
	if len(plan.unique) == 0 {
		return plan, nil
	}
	known := make(blockIDs)
	if err := known.lookup(freshDB(q, ctx), plan.unique); err != nil {
		return nil, err
	}
	var buf []byte
	var blocks []Block
	flush := func() error {
		if len(blocks) == 0 {
			return nil
		}
		frame, ok := compress.EncodeVerified(buf, compress.TypeGroup, compress.LevelGroup)
		if !ok {
			return errors.New("compress: 块组自检没过，拒绝写入")
		}
		group := BlockGroup{Data: frame, RawLen: len(buf)}
		plan.groups = append(plan.groups, groupPlan{group, blocks})
		buf, blocks = buf[:0], nil
		return nil
	}
	for _, digest := range plan.unique {
		d := [16]byte(digest)
		if _, ok := known[d]; ok {
			continue
		}
		chunk := chunks[d]
		if len(buf)+len(chunk) > BlockGroupTarget {
			if err := flush(); err != nil {
				return nil, err
			}
		}
		blocks = append(blocks, Block{Digest: digest, Off: len(buf), Size: len(chunk)})
		buf = append(buf, chunk...)
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return plan, nil
}

// 事务外预判缺块之后可能有并发写入。整组已存在时跳过，部分重复靠唯一索引忽略。
func (g groupPlan) insert(db *gorm.DB, known blockIDs) error {
	missing := slices.ContainsFunc(g.blocks, func(b Block) bool {
		_, ok := known[[16]byte(b.Digest)]
		return !ok
	})
	if !missing {
		return nil
	}
	if err := db.Create(&g.group).Error; err != nil {
		return err
	}
	blocks := slices.Clone(g.blocks)
	for i := range blocks {
		blocks[i].GroupID = g.group.ID
	}
	return db.Clauses(clause.OnConflict{DoNothing: true}).Create(&blocks).Error
}

func (s *BlockStore) CommitBatch(ctx context.Context, tx *gorm.DB, plan *BatchPlan) ([][]uint32, error) {
	rows := make([][]uint32, len(plan.rows))
	if len(plan.unique) == 0 {
		return rows, nil
	}
	db := freshDB(tx, ctx)
	ids := make(blockIDs, len(plan.unique))
	if err := ids.lookup(db, plan.unique); err != nil {
		return nil, err
	}
	var recheck [][]byte
	for _, g := range plan.groups {
		if err := g.insert(db, ids); err != nil {
			return nil, err
		}
		for _, b := range g.blocks {
			recheck = append(recheck, b.Digest)
		}
	}
	if err := ids.lookup(db, recheck); err != nil {
		return nil, err
	}
	for i, digests := range plan.rows {
		for _, d := range digests {
			id, ok := ids[d]
			if !ok {
				return nil, fmt.Errorf("compress: 块 %x 写完后仍查不到，拒绝写入悬空引用", d[:4])
			}
			rows[i] = append(rows[i], id)
		}
	}
	return rows, nil
}

func (s *BlockStore) loadGroups(db *gorm.DB, groups []uint32) (map[uint32][]byte, error) {
	resolved := make(map[uint32][]byte, len(groups))
	var missing []uint32
	for _, id := range groups {
		if data, ok := s.cache.get(id); ok {
			resolved[id] = data
		} else {
			missing = append(missing, id)
		}
	}
	if len(missing) == 0 {
		return resolved, nil
	}
	slices.Sort(missing)
	var rows []BlockGroup
	if err := db.Where("id IN ?", missing).Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		plain, wasFrame, err := compress.DecompressBytes(r.Data)
		if err != nil {
			return nil, fmt.Errorf("compress: 组 %d 解压失败: %w", r.ID, err)
		}
		if !wasFrame {
			return nil, fmt.Errorf("compress: 组 %d 存的不是帧", r.ID)
		}
		if len(plain) != r.RawLen {
			return nil, fmt.Errorf("compress: 组 %d 解出 %d 字节，记录的是 %d", r.ID, len(plain), r.RawLen)
		}
		resolved[uint32(r.ID)] = plain
		s.cache.put(uint32(r.ID), plain)
	}
	for _, id := range missing {
		if _, ok := resolved[id]; !ok {
			return nil, fmt.Errorf("compress: 组 %d 不存在（块表指向了已删的组）", id)
		}
	}
	return resolved, nil
}

func (s *BlockStore) Get(ctx context.Context, db *gorm.DB, refs []uint32) ([]byte, error) {
	if len(refs) == 0 {
		return nil, nil
	}
	src := freshDB(db, ctx)
	var blocks []Block
	if err := src.Where("id IN ?", refs).Find(&blocks).Error; err != nil {
		return nil, err
	}
	byID := make(map[uint32]Block, len(blocks))
	for _, b := range blocks {
		byID[uint32(b.ID)] = b
	}
	var groups []uint32
	seen := make(map[uint32]bool)
	for _, r := range refs {
		b, ok := byID[r]
		if !ok {
			return nil, fmt.Errorf("compress: 引用 %d 指向的块不存在（块表被删过？）", r)
		}
		gid := uint32(b.GroupID)
		if !seen[gid] {
			seen[gid] = true
			groups = append(groups, gid)
		}
	}
	resolved, err := s.loadGroups(src, groups)
	if err != nil {
		return nil, err
	}
	var out []byte
	for _, r := range refs {
		b := byID[r]
		grp, ok := resolved[uint32(b.GroupID)]
		if !ok {
			return nil, fmt.Errorf("compress: 组 %d 没取到（引用与组表不一致）", uint32(b.GroupID))
		}
		if b.Off < 0 || b.Size < 0 || b.Off > len(grp)-b.Size {
			return nil, fmt.Errorf("compress: 块 %d 落在组 %d 的 %d..%d 之外（组长 %d）",
				b.ID, b.GroupID, b.Off, b.Off+b.Size, len(grp))
		}
		out = append(out, grp[b.Off:b.Off+b.Size]...)
	}
	return out, nil
}

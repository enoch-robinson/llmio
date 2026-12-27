package models

import (
	"context"
	"strings"
	"testing"

	"gorm.io/gorm"
)

func TestBlockStore_CommitBatchToleratesConcurrentInsert(t *testing.T) {
	body := distinctRow(31, 96<<10)
	for _, tc := range []struct {
		name string
		rows [][]byte
	}{
		{"整组已写入", [][]byte{body}},
		{"部分已写入", [][]byte{body, distinctRow(32, 48<<10)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openCompressDB(t)
			s := NewBlockStore(0)
			plan, err := s.PrepareBatch(t.Context(), db, tc.rows)
			if err != nil {
				t.Fatalf("PrepareBatch: %v", err)
			}
			want := putBatchGet(t, db, NewBlockStore(0), [][]byte{body})
			groups := groupCount(t, db)
			blocks := blockCount(t, db)
			var refs [][]uint32
			err = db.Transaction(func(tx *gorm.DB) error {
				var err error
				refs, err = s.CommitBatch(t.Context(), tx, plan)
				return err
			})
			if err != nil || len(refs) != len(tc.rows) {
				t.Fatalf("CommitBatch: %d 行，%v", len(refs), err)
			}
			if len(tc.rows) == 1 {
				if got := groupCount(t, db); got != groups {
					t.Errorf("整组已存在，组数 %d → %d", groups, got)
				}
				if got := blockCount(t, db); got != blocks {
					t.Errorf("整组已存在，块数 %d → %d", blocks, got)
				}
			}
			checkRefs(t, refs[0], want[0])
			for i, row := range tc.rows {
				checkBlockRead(t, db, s, refs[i], row)
			}
		})
	}
}

func TestBlockStore_CommitBatchRejectsLostBlock(t *testing.T) {
	db := openCompressDB(t)
	s := NewBlockStore(0)
	body := []byte("已存在")
	putGet(t, db, s, body)
	plan, err := s.PrepareBatch(t.Context(), db, [][]byte{body, []byte("新块")})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("DELETE FROM blocks").Error; err != nil {
		t.Fatal(err)
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		refs, err := s.CommitBatch(t.Context(), tx, plan)
		if refs != nil {
			t.Errorf("块已丢失却返回引用：%v", refs)
		}
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "拒绝写入悬空引用") {
		t.Fatalf("未拒绝悬空引用：%v", err)
	}
	if blockCount(t, db) != 0 || groupCount(t, db) != 1 {
		t.Fatal("新块或组未随事务回滚")
	}
}

// BenchmarkPrepareBatch 量迁移路径在事务外做掉的 CPU：分块、SHA-256、
// level-9 组帧与解压自检（这些在 H4 之前全在写事务里）。
//
// 8 行 × 512 KiB，约默认一批（32 MiB）的 1/8，CPU 与字节数成正比。
// distinctRow 是不可压数据，每组都会真的走一遍 level-9 压缩与自检，是上界。
func BenchmarkPrepareBatch(b *testing.B) {
	db := openCompressDB(b)
	const (
		rows  = 8
		each  = 512 << 10
		total = rows * each
	)
	plains := distinctRows(100, rows, each)
	b.SetBytes(int64(total))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := blockStore.PrepareBatch(context.Background(), db, plains); err != nil {
			b.Fatalf("PrepareBatch: %v", err)
		}
	}
}

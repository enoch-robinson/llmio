package service

import (
	"os"
	"strings"
	"testing"

	"github.com/atopos31/llmio/quota"
)

func newUnwritableStore(t *testing.T) *QuotaStore {
	t.Helper()
	s := newTestStore(t, quota.Source{ID: "a", Name: "A", Type: quota.TypeHTTP, URL: "https://a"})
	// 占住临时文件的位置，确保能读到原配置、只在写回时失败。
	requireNoError(t, os.Mkdir(s.Path()+".tmp", 0o755))
	return s
}

func TestStoreSaveFailuresSurface(t *testing.T) {
	t.Run("Save", func(t *testing.T) {
		err := newUnwritableStore(t).Save(&quota.Config{
			Sources: []quota.Source{{ID: "z", Type: quota.TypeHTTP, URL: "https://z"}},
		})
		checkQuotaError(t, err, "写入配额配置失败")
	})
	t.Run("UpsertSource 更新已有项", func(t *testing.T) {
		s := newUnwritableStore(t)
		s.store("a", SourceResult{ID: "a", OK: true})
		_, err := s.UpsertSource(quota.Source{ID: "a", Name: "A2", Type: quota.TypeHTTP, URL: "https://a2"}, false)
		checkQuotaError(t, err, "写入配额配置失败")
		if _, ok := s.cache["a"]; !ok {
			t.Fatal("写盘失败不能清除缓存")
		}
	})
	t.Run("RemoveSource 命中但写不回", func(t *testing.T) {
		ok, err := newUnwritableStore(t).RemoveSource("a")
		checkQuotaError(t, err, "写入配额配置失败")
		quotaEqual(t, "写盘失败时不能报删除成功", ok, false)
	})
}

func TestStoreUpsertFirstWithEmptyIDThenAgain(t *testing.T) {
	s := newTestStore(t)
	first, err := s.UpsertSource(quota.Source{Type: quota.TypeHTTP, URL: "https://a"}, true)
	requireNoError(t, err)
	if !strings.HasPrefix(first.ID, "src-") {
		t.Fatalf("应生成 src- 前缀的 id: %q", first.ID)
	}
	second, err := s.UpsertSource(quota.Source{
		ID: first.ID, Name: "改名", Type: quota.TypeHTTP, URL: "https://b",
	}, false)
	requireNoError(t, err)
	quotaEqual(t, "更新名称", second.Name, "改名")
	quotaEqual(t, "更新后的源数", len(loadQuota(t, s).Sources), 1)
}

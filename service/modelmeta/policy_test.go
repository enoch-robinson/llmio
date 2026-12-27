package modelmeta

import (
	"path/filepath"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

func tempMetaDBPath(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "meta.db")
	prev, prevPath := models.DB, models.DBPath
	mode, checkpoint := models.JournalMode, models.WALAutoCheckpoint
	t.Cleanup(func() {
		if models.DB != nil && models.DB != prev {
			// 先关连接再让 t.TempDir 清理（Windows 上文件被占用会导致清理失败）
			if sqlDB, err := models.DB.DB(); err == nil {
				_ = sqlDB.Close()
			}
		}
		models.DB, models.DBPath = prev, prevPath
		models.JournalMode, models.WALAutoCheckpoint = mode, checkpoint
	})
	return path
}

func setupPolicyDB(t *testing.T) {
	t.Helper()
	path := tempMetaDBPath(t)
	db, err := models.OpenSQLite(path+"?_pragma=synchronous(OFF)", false)
	if err != nil {
		t.Fatal(err)
	}
	models.DB, models.DBPath = db, path
	if err := db.AutoMigrate(&models.Config{}); err != nil {
		t.Fatal(err)
	}
	if err := models.EnsureConfigIfMissing(t.Context(), models.KeyModelAutofillPolicy, DefaultPolicy()); err != nil {
		t.Fatal(err)
	}
}

func putPolicy(t *testing.T, value string) {
	t.Helper()
	n, err := gorm.G[models.Config](models.DB).
		Where("key = ?", models.KeyModelAutofillPolicy).
		Update(t.Context(), "value", value)
	if err != nil || n != 1 {
		t.Fatalf("写策略: 影响行数 = %d，期望 1，err = %v", n, err)
	}
}

func TestDefaultPolicy(t *testing.T) {
	p := DefaultPolicy()

	// Enabled=true 是**刻意的产品选择**：自动填写是纯前端、幂等、可在表单里
	// 逐项复核的动作。它成立的前提是另外三条同时成立。
	check(t, "p.Enabled", p.Enabled, true)
	// 这三条是"默认启用"的前置条件，改任何一个都是在改产品的风险画像。
	check(t, "p.Overwrite", p.Overwrite, false)
	check(t, "p.AllowDeprecated", p.AllowDeprecated, false)
	checkStrings(t, "p.Sources", p.Sources, consts.ModelMetaDefaultSources)

	// 返回的必须是副本。共用一个底层数组意味着某处一次 `p.Sources[0] = ...`
	// 会改掉包级默认值，而症状是"另一个请求的来源顺序莫名其妙变了"。
	p.Sources[0] = "mutated"
	if DefaultSources[0] == "mutated" {
		t.Error("DefaultPolicy 返回的 Sources 与包级默认值共用底层数组")
	}
	if DefaultPolicy().Sources[0] == "mutated" {
		t.Error("改一份策略污染了后续的默认值")
	}
}

func TestLoadPolicyAfterInit(t *testing.T) {
	// 默认策略行必须由真实启动流程写入，不能用 setupPolicyDB 预置。
	models.Init(t.Context(), tempMetaDBPath(t))

	p := LoadPolicy(t.Context())
	check(t, "p.Enabled", p.Enabled, true)
	check(t, "p.Overwrite", p.Overwrite, false)
	check(t, "p.AllowDeprecated", p.AllowDeprecated, false)
	checkStrings(t, "p.Sources", p.Sources, consts.ModelMetaDefaultSources)

	// 库里确实落了这一行。"没配过"与"配成开"在数据库里长得一样，
	// 配置页要显示"当前状态：已启用"，那句话必须有出处。
	var count int64
	if err := models.DB.Model(&models.Config{}).
		Where("key = ?", models.KeyModelAutofillPolicy).Count(&count).Error; err != nil {
		t.Fatalf("查配置行: %v", err)
	}
	if count != 1 {
		t.Errorf("配置行数 = %d，期望 1", count)
	}
}

func TestLoadPolicyNeverFails(t *testing.T) {
	setupPolicyDB(t)

	for _, tc := range []struct {
		name  string
		value string
	}{
		{"空值", ``},
		{"只有空白", `   `},
		{"不是 JSON", `not json`},
		{"JSON 但不是对象", `[1,2,3]`},
		{"字段类型不对", `{"enabled":"yes"}`},
		{"sources 是 null", `{"enabled":true,"sources":null}`},
		{"sources 是空数组", `{"enabled":true,"sources":[]}`},
		{"来源全是没见过的", `{"enabled":true,"sources":["nope","also-nope"]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putPolicy(t, tc.value)

			p := LoadPolicy(t.Context())
			// 坏值不该把 Sources 留空——留空会让建议循环一次都不跑，
			// 用户看到的是"数据还没准备好"，而真正的原因在日志里。
			checkStrings(t, "p.Sources", p.Sources, consts.ModelMetaDefaultSources)
		})
	}
}

func TestLoadPolicyReadsValues(t *testing.T) {
	setupPolicyDB(t)

	putPolicy(t, `{"enabled":false,"overwrite":true,"allow_deprecated":true,"sources":["litellm"]}`)

	p := LoadPolicy(t.Context())
	check(t, "p.Enabled", p.Enabled, false)
	check(t, "p.Overwrite", p.Overwrite, true)
	check(t, "p.AllowDeprecated", p.AllowDeprecated, true)
	checkStrings(t, "p.Sources", p.Sources, []string{SourceLiteLLM})
}

func TestLoadPolicyMissingRow(t *testing.T) {
	setupPolicyDB(t)

	result := models.DB.Where("key = ?", models.KeyModelAutofillPolicy).Delete(&models.Config{})
	if result.Error != nil || result.RowsAffected != 1 {
		t.Fatalf("删配置行: 影响行数 = %d，期望 1，err = %v", result.RowsAffected, result.Error)
	}

	p := LoadPolicy(t.Context())
	check(t, "p.Enabled", p.Enabled, true)
	checkStrings(t, "p.Sources", p.Sources, consts.ModelMetaDefaultSources)
}

func TestNormalizePolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   []string
		want []string
	}{
		{"空列表退回默认", nil, consts.ModelMetaDefaultSources},
		{"去重", []string{"models.dev", "models.dev", "litellm"}, []string{"models.dev", "litellm"}},
		{"丢掉不认识的名字", []string{"models.dev", "openrouter", "litellm"}, []string{"models.dev", "litellm"}},
		{"去掉空白", []string{"  models.dev  "}, []string{"models.dev"}},
		{"丢掉空串", []string{"", "litellm", "   "}, []string{"litellm"}},
		// 顺序是**语义**：按序尝试，第一个命中的就是结论。归一化不能排序。
		{"保持顺序", []string{"litellm", "models.dev"}, []string{"litellm", "models.dev"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := normalizePolicy(models.ModelAutofillPolicy{Sources: tc.in})
			checkStrings(t, "p.Sources", p.Sources, tc.want)
		})
	}
}

func TestNormalizePolicyDoesNotAliasDefaults(t *testing.T) {
	p := normalizePolicy(models.ModelAutofillPolicy{})
	p.Sources[0] = "mutated"
	if DefaultSources[0] == "mutated" {
		t.Error("归一化结果与 DefaultSources 共用底层数组")
	}
}

func TestNormalizePolicyKeepsOtherFields(t *testing.T) {
	p := normalizePolicy(models.ModelAutofillPolicy{
		Enabled: true, Overwrite: true, AllowDeprecated: true,
		Sources: []string{"litellm"},
	})
	check(t, "p.Enabled", p.Enabled, true)
	check(t, "p.Overwrite", p.Overwrite, true)
	check(t, "p.AllowDeprecated", p.AllowDeprecated, true)
}

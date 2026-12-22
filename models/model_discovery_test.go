package models

import (
	"encoding/json"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

type legacyModelForDiscoveryTest struct {
	gorm.Model
	Name         string
	Remark       string
	MaxRetry     int
	TimeOut      int
	Strategy     string
	Breaker      *bool
	DisplayOrder int
	PreferDirect *bool
}

func (legacyModelForDiscoveryTest) TableName() string { return "models" }

func TestModelDiscoveryJSONContract(t *testing.T) {
	full := ModelDiscovery{
		DisplayName:    "Public Name",
		Description:    "description",
		ContextLimit:   128000,
		OutputLimit:    8192,
		Reasoning:      new(false),
		InputPrice:     new(0.0),
		OutputPrice:    new(15.5),
		CacheReadPrice: new(0.75),
	}
	raw, err := json.Marshal(full)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"display_name", "description", "context_limit", "output_limit",
		"reasoning", "input_price", "output_price", "cache_read_price",
	} {
		if _, ok := got[key]; !ok {
			t.Fatalf("缺少 snake_case 字段 %s: %s", key, raw)
		}
	}
	if got["reasoning"] != false {
		t.Fatalf("显式 false 不应被省略: %s", raw)
	}
	if got["input_price"] != float64(0) {
		t.Fatalf("显式 0 不应被省略: %s", raw)
	}

	unknownRaw, err := json.Marshal(ModelDiscovery{DisplayName: "Only"})
	if err != nil {
		t.Fatal(err)
	}
	var unknown map[string]any
	if err := json.Unmarshal(unknownRaw, &unknown); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"reasoning", "input_price", "output_price", "cache_read_price"} {
		if _, ok := unknown[key]; ok {
			t.Fatalf("未知字段 %s 不应序列化: %s", key, unknownRaw)
		}
	}
}

func TestModelAutoMigrateAddsDiscoveryWithoutChangingOldRows(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/legacy.db"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&legacyModelForDiscoveryTest{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&legacyModelForDiscoveryTest{
		Name:     "legacy",
		MaxRetry: 3,
		TimeOut:  60,
		Strategy: consts.BalancerDefault,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&Model{}); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&Model{}, "Discovery") {
		t.Fatal("AutoMigrate 应新增 discovery 列")
	}
	var got Model
	if err := db.First(&got, 1).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "legacy" || got.Discovery != nil {
		t.Fatalf("旧行迁移后应保留原字段且 discovery 为 nil: %+v", got)
	}

	// 显式空对象与未配置可区分：前者落库为 {}，后者保持 NULL。
	empty := Model{Name: "empty", MaxRetry: 3, TimeOut: 60, Strategy: consts.BalancerDefault, Discovery: &ModelDiscovery{}}
	if err := db.Create(&empty).Error; err != nil {
		t.Fatal(err)
	}
	var rawEmpty string
	if err := db.Raw("SELECT discovery FROM models WHERE id = ?", empty.ID).Scan(&rawEmpty).Error; err != nil {
		t.Fatal(err)
	}
	if rawEmpty != "{}" {
		t.Fatalf("显式 {} 应序列化为 {}，实得 %q", rawEmpty)
	}
	var nullCount int64
	if err := db.Raw("SELECT COUNT(*) FROM models WHERE id = 1 AND discovery IS NULL").Scan(&nullCount).Error; err != nil {
		t.Fatal(err)
	}
	if nullCount != 1 {
		t.Fatalf("未配置 discovery 的旧行应保持 NULL，count=%d", nullCount)
	}

	// 旧管理台只更新其他字段时不覆盖已有 discovery。
	if err := db.Model(&Model{}).Where("id = ?", empty.ID).Updates(Model{Name: "empty", Remark: "old console"}).Error; err != nil {
		t.Fatal(err)
	}
	var reloaded Model
	if err := db.First(&reloaded, empty.ID).Error; err != nil {
		t.Fatal(err)
	}
	if reloaded.Discovery == nil {
		t.Fatal("省略 discovery 的更新不应清空原值")
	}
}

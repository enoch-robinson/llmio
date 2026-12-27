package models

import (
	"encoding/json"
	"testing"
)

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

func TestModelDiscoveryStorage(t *testing.T) {
	db := openTestDB(t)
	rows := []Model{{Name: "unset"}, {Name: "empty", Discovery: &ModelDiscovery{}}}
	mustDB(t, db.Create(&rows).Error)
	mustDB(t, db.Model(&rows[1]).Updates(Model{Remark: "edited"}).Error)
	var ok bool
	mustDB(t, db.Raw(`SELECT a.discovery IS NULL AND b.discovery = '{}' FROM models a, models b
		WHERE a.name='unset' AND b.name='empty'`).Row().Scan(&ok))
	if !ok {
		t.Fatal("未配置和显式空对象应分别保留为 NULL 和 {}")
	}
}

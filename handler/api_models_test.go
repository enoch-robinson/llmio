package handler

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
)

func setupModelsDB(t *testing.T) {
	t.Helper()
	setupHandlerDB(t, &models.Model{}, &models.ModelWithProvider{})
}

func TestModelProviderRecentStatus(t *testing.T) {
	setupHandlerDB(t, &models.Model{}, &models.Provider{}, &models.ModelWithProvider{}, &models.ChatLog{})
	seedDiscoveryModel(t, "m", nil)
	for _, name := range []string{"p", "p", "other"} {
		insertFixture(t, &models.Provider{Name: name})
	}
	for _, id := range []uint{1, 2, 3, 4, 1} {
		insertFixture(t, &models.ModelWithProvider{ModelID: 1, ProviderID: id, ProviderModel: "up"})
	}
	requireNoError(t, models.DB.Delete(&models.ModelWithProvider{}, 5).Error)
	insertFixture(t, &models.ModelWithProvider{ModelID: 2, ProviderID: 1, ProviderModel: "up"})
	for i := 12; i >= 0; i-- {
		log := models.ChatLog{Name: "m", ProviderName: "p", ProviderModel: "up", CreatedAt: time.Unix(int64(i), 0), Status: "error"}
		if i%4 == 0 {
			log.Status = "success"
		}
		insertFixture(t, &log)
	}
	for _, log := range []models.ChatLog{
		{Name: "m", ProviderName: "p", ProviderModel: "up", Status: "running"},
		{Name: "m", ProviderName: "p", ProviderModel: "different", Status: "success"},
		{Name: "different", ProviderName: "p", ProviderModel: "up", Status: "success"},
	} {
		insertFixture(t, &log)
	}
	read := func(query string, code int, dst any) {
		t.Helper()
		checkAPI(t, GetModelProviderStatus, "GET", associationsPath+"/status?"+query, nil, code, dst)
	}
	want := []bool{false, true, false, false, false, true, false, false, false, true}
	var single []bool
	read("provider_id=1&model_name=m&provider_model=up", 200, &single)
	if !reflect.DeepEqual(single, want) {
		t.Fatalf("single: %v", single)
	}
	queries := traceModelQueries()
	var batch map[uint][]bool
	read("model_id=1", 200, &batch)
	if len(queries.queries) != 1 {
		t.Fatalf("expected one status query: %v", queries.queries)
	}
	if !reflect.DeepEqual(batch, map[uint][]bool{1: want, 2: want, 3: {}, 4: {}}) {
		t.Fatalf("batch: %v", batch)
	}
	var empty map[uint][]bool
	read("model_id=999", 200, &empty)
	if empty == nil || len(empty) != 0 {
		t.Fatalf("missing model: %v", empty)
	}
	read("model_id=invalid", 400, nil)
	read("provider_id=99&model_name=m&provider_model=up", 500, nil)
}

func writeModel(t *testing.T, id, body string, code int) string {
	t.Helper()
	method, path, handler := "POST", "/api/models", CreateModel
	var params gin.Params
	if id != "" {
		method, path, handler = "PUT", path+"/"+id, UpdateModel
		params = gin.Params{idParam(id)}
	}
	w := callHandler(handler, jsonRequest(t, method, path, []byte(body)), params...)
	checkEnvelope(t, method+" "+path+" body="+body, w, 200, code, nil)
	return w.Body.String()
}

// MaxRetry=0 / TimeOut=0 会让每个请求秒挂（见 service.BalanceChat），API 必须拒收。
func TestCreateModelRejectsZeroLimits(t *testing.T) {
	setupModelsDB(t)
	for _, body := range []string{
		`{"name":"m","max_retry":0,"time_out":60}`,
		`{"name":"m","max_retry":3,"time_out":0}`,
		`{"name":"m","max_retry":-1,"time_out":60}`,
	} {
		writeModel(t, "", body, 400)
	}
	writeModel(t, "", `{"name":"m","max_retry":1,"time_out":1}`, 200)
}

func TestUpdateModelRejectsZeroLimits(t *testing.T) {
	setupModelsDB(t)
	seedDiscoveryModel(t, "m", nil)
	writeModel(t, "1", `{"name":"m","max_retry":0,"time_out":60}`, 400)
	writeModel(t, "1", `{"name":"m","max_retry":3,"time_out":60}`, 200)
}

func seedDiscoveryModel(t *testing.T, name string, discovery *models.ModelDiscovery) {
	t.Helper()
	insertFixture(t, &models.Model{
		Name: name, MaxRetry: 3, TimeOut: 60, Strategy: consts.BalancerDefault,
		Discovery: discovery,
	})
}

func loadModelDiscovery(t *testing.T, id uint) *models.ModelDiscovery {
	t.Helper()
	var got models.Model
	if err := models.DB.First(&got, id).Error; err != nil {
		t.Fatal(err)
	}
	return got.Discovery
}

func TestModelDiscoveryPersistence(t *testing.T) {
	setupModelsDB(t)
	body := `{"name":"m","max_retry":3,"time_out":60,"discovery":{"display_name":"Public Name","description":"公开说明","context_limit":128000,"output_limit":8192,"reasoning":false,"input_price":0,"output_price":15.5,"cache_read_price":0.75}}`
	response := writeModel(t, "", body, 200)
	d := loadModelDiscovery(t, 1)
	if d == nil {
		t.Fatal("discovery 应持久化")
	}
	if d.DisplayName != "Public Name" || d.Description != "公开说明" || d.ContextLimit != 128000 || d.OutputLimit != 8192 {
		t.Fatalf("discovery 字段回读不符: %+v", d)
	}
	if d.Reasoning == nil || *d.Reasoning != false {
		t.Fatalf("reasoning=false 应保留为显式 false: %+v", d.Reasoning)
	}
	if d.InputPrice == nil || *d.InputPrice != 0 {
		t.Fatalf("input_price=0 应保留为显式 0: %+v", d.InputPrice)
	}
	if d.OutputPrice == nil || *d.OutputPrice != 15.5 {
		t.Fatalf("output_price 不符: %+v", d.OutputPrice)
	}
	if d.CacheReadPrice == nil || *d.CacheReadPrice != 0.75 {
		t.Fatalf("cache_read_price 不符: %+v", d.CacheReadPrice)
	}
	for _, want := range []string{`"reasoning":false`, `"input_price":0`, `"output_price":15.5`, `"cache_read_price":0.75`} {
		if !strings.Contains(response, want) {
			t.Fatalf("响应 JSON 应保留 %s，body=%s", want, response)
		}
	}
}

func TestModelDiscoveryUpdatePreservesWhenOmittedOrNull(t *testing.T) {
	setupModelsDB(t)
	seedDiscoveryModel(t, "m", &models.ModelDiscovery{
		DisplayName:  "Kept",
		ContextLimit: 64000,
		Reasoning:    new(false),
		InputPrice:   new(0.0),
	})
	for _, body := range []string{
		`{"name":"m","remark":"changed","max_retry":3,"time_out":60}`,
		`{"name":"m","remark":"changed","max_retry":3,"time_out":60,"discovery":null}`,
	} {
		writeModel(t, "1", body, 200)
		d := loadModelDiscovery(t, 1)
		if d == nil || d.DisplayName != "Kept" || d.ContextLimit != 64000 {
			t.Fatalf("省略或 null 不应覆盖原值，body=%s got=%+v", body, d)
		}
		if d.Reasoning == nil || *d.Reasoning != false || d.InputPrice == nil || *d.InputPrice != 0 {
			t.Fatalf("原显式 false/0 应保持不变，body=%s got=%+v", body, d)
		}
	}
}

func TestModelDiscoveryUpdateExplicitEmptyObjectClears(t *testing.T) {
	setupModelsDB(t)
	seedDiscoveryModel(t, "m", &models.ModelDiscovery{
		DisplayName:  "Old",
		Description:  "old description",
		ContextLimit: 128000,
		Reasoning:    new(true),
		InputPrice:   new(1.0),
	})
	response := writeModel(t, "1", `{"name":"m","max_retry":3,"time_out":60,"discovery":{}}`, 200)
	d := loadModelDiscovery(t, 1)
	if d == nil {
		t.Fatal("显式 {} 应清空可选项并保留空 discovery 对象")
	}
	if d.DisplayName != "" || d.Description != "" || d.ContextLimit != 0 || d.OutputLimit != 0 ||
		d.Reasoning != nil || d.InputPrice != nil || d.OutputPrice != nil || d.CacheReadPrice != nil {
		t.Fatalf("显式 {} 后应无可选项，got=%+v", d)
	}
	if !strings.Contains(response, `"discovery":{}`) {
		t.Fatalf("响应应包含空 discovery 对象，body=%s", response)
	}
}

func TestModelDiscoveryDistinguishesUnknownFromExplicitFalseAndZero(t *testing.T) {
	setupModelsDB(t)
	response := writeModel(t, "", `{"name":"unknown","max_retry":3,"time_out":60,"discovery":{"display_name":"Only"}}`, 200)
	unknown := loadModelDiscovery(t, 1)
	if unknown == nil || unknown.DisplayName != "Only" {
		t.Fatalf("discovery 未保存: %+v", unknown)
	}
	if unknown.Reasoning != nil || unknown.InputPrice != nil || unknown.OutputPrice != nil || unknown.CacheReadPrice != nil {
		t.Fatalf("未提供的三态字段应为 nil: %+v", unknown)
	}
	for _, key := range []string{"reasoning", "input_price", "output_price", "cache_read_price"} {
		if strings.Contains(response, `"`+key+`"`) {
			t.Fatalf("未知字段 %s 不应出现在响应中: %s", key, response)
		}
	}

	response = writeModel(t, "", `{"name":"explicit","max_retry":3,"time_out":60,"discovery":{"reasoning":false,"input_price":0,"output_price":0,"cache_read_price":0}}`, 200)
	explicit := loadModelDiscovery(t, 2)
	if explicit == nil || explicit.Reasoning == nil || *explicit.Reasoning != false {
		t.Fatalf("显式 reasoning=false 未保存: %+v", explicit)
	}
	for name, p := range map[string]*float64{
		"input_price":      explicit.InputPrice,
		"output_price":     explicit.OutputPrice,
		"cache_read_price": explicit.CacheReadPrice,
	} {
		if p == nil || *p != 0 {
			t.Fatalf("显式 %s=0 未保存: %v", name, p)
		}
	}
	for _, want := range []string{`"reasoning":false`, `"input_price":0`, `"output_price":0`, `"cache_read_price":0`} {
		if !strings.Contains(response, want) {
			t.Fatalf("显式值 %s 应出现在响应: %s", want, response)
		}
	}
}

func TestModelDiscoveryValidation(t *testing.T) {
	setupModelsDB(t)
	tooLongName := strings.Repeat("说", 101)
	tooLongDescription := strings.Repeat("a", 2001)
	invalidDiscoveries := []struct {
		name      string
		discovery string
	}{
		{"display_name exceeds 100 runes", `{"display_name":"` + tooLongName + `"}`},
		{"description exceeds 2000 runes", `{"description":"` + tooLongDescription + `"}`},
		{"negative context_limit", `{"context_limit":-1}`},
		{"negative output_limit", `{"output_limit":-1}`},
		{"context_limit above cap", `{"context_limit":100000001}`},
		{"output_limit above cap", `{"output_limit":100000001}`},
		{"negative input_price", `{"input_price":-0.01}`},
		{"output_price above cap", `{"output_price":1000000.01}`},
		{"negative cache_read_price", `{"cache_read_price":-1}`},
		{"unknown effort", `{"reasoning_efforts":["surprise"]}`},
		{"duplicate effort", `{"reasoning_efforts":["high","high"]}`},
		{"inconsistent effort", `{"reasoning":false,"reasoning_efforts":["medium"]}`},
		{"unavailable default", `{"reasoning_efforts":["low"],"default_reasoning_effort":"high"}`},
	}
	for i, tc := range invalidDiscoveries {
		body := fmt.Sprintf(`{"name":"bad-%d","max_retry":3,"time_out":60,"discovery":%s}`, i, tc.discovery)
		t.Run(tc.name, func(t *testing.T) {
			writeModel(t, "", body, 400)
		})
	}

	validName := strings.Repeat("说", 100)
	validDescription := strings.Repeat("b", 2000)
	validBody := `{"name":"boundary","max_retry":3,"time_out":60,"discovery":{"display_name":"` + validName + `","description":"` + validDescription + `","context_limit":100000000,"output_limit":100000000,"reasoning":false,"input_price":0,"output_price":1000000,"cache_read_price":0}}`
	writeModel(t, "", validBody, 200)

	seedDiscoveryModel(t, "keep", &models.ModelDiscovery{
		DisplayName:  "Original",
		ContextLimit: 8192,
	})
	badUpdate := `{"name":"keep","max_retry":3,"time_out":60,"discovery":{"context_limit":-1}}`
	writeModel(t, "2", badUpdate, 400)
	kept := loadModelDiscovery(t, 2)
	if kept == nil || kept.DisplayName != "Original" || kept.ContextLimit != 8192 {
		t.Fatalf("非法更新不应改写原值，got=%+v", kept)
	}
}

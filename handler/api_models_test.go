package handler

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func setupModelsDB(t *testing.T) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/models.db"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.Model{}, &models.ModelWithProvider{}); err != nil {
		t.Fatal(err)
	}
	prev := models.DB
	models.DB = db
	t.Cleanup(func() { models.DB = prev })
}

func postModel(t *testing.T, handler gin.HandlerFunc, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	if target == "" {
		c.Request = httptest.NewRequest("POST", "/api/models", strings.NewReader(body))
	} else {
		c.Params = gin.Params{{Key: "id", Value: strings.TrimPrefix(target, "/api/models/")}}
		c.Request = httptest.NewRequest("PUT", target, strings.NewReader(body))
	}
	c.Request.Header.Set("Content-Type", "application/json")
	handler(c)
	return w
}

// MaxRetry=0 / TimeOut=0 会让每个请求秒挂（见 service.BalanceChat），API 必须拒收。
func TestCreateModelRejectsZeroLimits(t *testing.T) {
	setupModelsDB(t)
	for _, body := range []string{
		`{"name":"m","max_retry":0,"time_out":60}`,
		`{"name":"m","max_retry":3,"time_out":0}`,
		`{"name":"m","max_retry":-1,"time_out":60}`,
	} {
		w := postModel(t, CreateModel, "", body)
		// 与其它写端点一致：HTTP 200 + 信封里的 code=400
		if !strings.Contains(w.Body.String(), `"code":400`) {
			t.Fatalf("%s 应被 400 拒收，实得 %d body=%s", body, w.Code, w.Body.String())
		}
	}
	w := postModel(t, CreateModel, "", `{"name":"m","max_retry":1,"time_out":1}`)
	if !strings.Contains(w.Body.String(), `"code":200`) {
		t.Fatalf("1/1 是合法下限，实得 %d body=%s", w.Code, w.Body.String())
	}
}

func TestUpdateModelRejectsZeroLimits(t *testing.T) {
	setupModelsDB(t)
	if err := models.DB.Create(&models.Model{Name: "m", MaxRetry: 3, TimeOut: 60, Strategy: consts.BalancerDefault}).Error; err != nil {
		t.Fatal(err)
	}
	w := postModel(t, UpdateModel, "/api/models/1", `{"name":"m","max_retry":0,"time_out":60}`)
	if !strings.Contains(w.Body.String(), `"code":400`) {
		t.Fatalf("max_retry=0 应被 400 拒收，实得 %d body=%s", w.Code, w.Body.String())
	}
	w = postModel(t, UpdateModel, "/api/models/1", `{"name":"m","max_retry":3,"time_out":60}`)
	if !strings.Contains(w.Body.String(), `"code":200`) {
		t.Fatalf("合法更新应 200，实得 %d body=%s", w.Code, w.Body.String())
	}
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
	w := postModel(t, CreateModel, "", body)
	if !strings.Contains(w.Body.String(), `"code":200`) {
		t.Fatalf("创建带 discovery 的模型应成功，实得 %d body=%s", w.Code, w.Body.String())
	}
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
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("响应 JSON 应保留 %s，body=%s", want, w.Body.String())
		}
	}
}

func TestModelDiscoveryUpdatePreservesWhenOmittedOrNull(t *testing.T) {
	setupModelsDB(t)
	seed := models.Model{
		Name:     "m",
		MaxRetry: 3,
		TimeOut:  60,
		Strategy: consts.BalancerDefault,
		Discovery: &models.ModelDiscovery{
			DisplayName:  "Kept",
			ContextLimit: 64000,
			Reasoning:    new(false),
			InputPrice:   new(0.0),
		},
	}
	if err := models.DB.Create(&seed).Error; err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"name":"m","remark":"changed","max_retry":3,"time_out":60}`,
		`{"name":"m","remark":"changed","max_retry":3,"time_out":60,"discovery":null}`,
	} {
		w := postModel(t, UpdateModel, "/api/models/1", body)
		if !strings.Contains(w.Body.String(), `"code":200`) {
			t.Fatalf("更新应成功，body=%s resp=%s", body, w.Body.String())
		}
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
	seed := models.Model{
		Name:     "m",
		MaxRetry: 3,
		TimeOut:  60,
		Strategy: consts.BalancerDefault,
		Discovery: &models.ModelDiscovery{
			DisplayName:  "Old",
			Description:  "old description",
			ContextLimit: 128000,
			Reasoning:    new(true),
			InputPrice:   new(1.0),
		},
	}
	if err := models.DB.Create(&seed).Error; err != nil {
		t.Fatal(err)
	}
	w := postModel(t, UpdateModel, "/api/models/1", `{"name":"m","max_retry":3,"time_out":60,"discovery":{}}`)
	if !strings.Contains(w.Body.String(), `"code":200`) {
		t.Fatalf("显式 {} 应成功，实得 %d body=%s", w.Code, w.Body.String())
	}
	d := loadModelDiscovery(t, 1)
	if d == nil {
		t.Fatal("显式 {} 应清空可选项并保留空 discovery 对象")
	}
	if d.DisplayName != "" || d.Description != "" || d.ContextLimit != 0 || d.OutputLimit != 0 ||
		d.Reasoning != nil || d.InputPrice != nil || d.OutputPrice != nil || d.CacheReadPrice != nil {
		t.Fatalf("显式 {} 后应无可选项，got=%+v", d)
	}
	if !strings.Contains(w.Body.String(), `"discovery":{}`) {
		t.Fatalf("响应应包含空 discovery 对象，body=%s", w.Body.String())
	}
}

func TestModelDiscoveryDistinguishesUnknownFromExplicitFalseAndZero(t *testing.T) {
	setupModelsDB(t)
	w := postModel(t, CreateModel, "", `{"name":"unknown","max_retry":3,"time_out":60,"discovery":{"display_name":"Only"}}`)
	if !strings.Contains(w.Body.String(), `"code":200`) {
		t.Fatalf("创建应成功，body=%s", w.Body.String())
	}
	unknown := loadModelDiscovery(t, 1)
	if unknown == nil || unknown.DisplayName != "Only" {
		t.Fatalf("discovery 未保存: %+v", unknown)
	}
	if unknown.Reasoning != nil || unknown.InputPrice != nil || unknown.OutputPrice != nil || unknown.CacheReadPrice != nil {
		t.Fatalf("未提供的三态字段应为 nil: %+v", unknown)
	}
	for _, key := range []string{"reasoning", "input_price", "output_price", "cache_read_price"} {
		if strings.Contains(w.Body.String(), `"`+key+`"`) {
			t.Fatalf("未知字段 %s 不应出现在响应中: %s", key, w.Body.String())
		}
	}

	w = postModel(t, CreateModel, "", `{"name":"explicit","max_retry":3,"time_out":60,"discovery":{"reasoning":false,"input_price":0,"output_price":0,"cache_read_price":0}}`)
	if !strings.Contains(w.Body.String(), `"code":200`) {
		t.Fatalf("创建显式 false/0 应成功，body=%s", w.Body.String())
	}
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
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("显式值 %s 应出现在响应: %s", want, w.Body.String())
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
		w := postModel(t, CreateModel, "", body)
		if !strings.Contains(w.Body.String(), `"code":400`) {
			t.Fatalf("%s 应被 400 拒收，body=%s resp=%s", tc.name, body, w.Body.String())
		}
	}

	validName := strings.Repeat("说", 100)
	validDescription := strings.Repeat("b", 2000)
	validBody := `{"name":"boundary","max_retry":3,"time_out":60,"discovery":{"display_name":"` + validName + `","description":"` + validDescription + `","context_limit":100000000,"output_limit":100000000,"reasoning":false,"input_price":0,"output_price":1000000,"cache_read_price":0}}`
	w := postModel(t, CreateModel, "", validBody)
	if !strings.Contains(w.Body.String(), `"code":200`) {
		t.Fatalf("边界值应合法，实得 %d body=%s", w.Code, w.Body.String())
	}

	seed := models.Model{
		Name:     "keep",
		MaxRetry: 3,
		TimeOut:  60,
		Strategy: consts.BalancerDefault,
		Discovery: &models.ModelDiscovery{
			DisplayName:  "Original",
			ContextLimit: 8192,
		},
	}
	if err := models.DB.Create(&seed).Error; err != nil {
		t.Fatal(err)
	}
	badUpdate := `{"name":"keep","max_retry":3,"time_out":60,"discovery":{"context_limit":-1}}`
	w = postModel(t, UpdateModel, "/api/models/2", badUpdate)
	if !strings.Contains(w.Body.String(), `"code":400`) {
		t.Fatalf("非法更新应被 400 拒收，body=%s", w.Body.String())
	}
	kept := loadModelDiscovery(t, 2)
	if kept == nil || kept.DisplayName != "Original" || kept.ContextLimit != 8192 {
		t.Fatalf("非法更新不应改写原值，got=%+v", kept)
	}
}

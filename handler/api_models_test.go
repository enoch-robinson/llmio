package handler

import (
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
	c.Params = gin.Params{{Key: "id", Value: "1"}}
	c.Request = httptest.NewRequest("POST", "/api/models", strings.NewReader(body))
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

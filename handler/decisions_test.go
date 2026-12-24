package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
)

func TestDecisionsGateway(t *testing.T) {
	const request = `{"model":"m-test","input":"ticket","questions":[{"type":"predicate","instructions":"Refund?"},{"type":"predicate","instructions":"Urgent?"}]}`
	const response = `{"model":"test-model","answers":[{"type":"predicate","probability":0.87},{"type":"refusal"}],"usage":{"input_tokens":12,"input_tokens_details":{"cached_tokens":4},"output_tokens":2,"total_tokens":14}}`
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.URL.Path != "/v1/decisions" || r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("unexpected upstream request: %s, %v", r.URL.Path, err)
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(body), `"invalid_type"`) {
			w.WriteHeader(http.StatusBadRequest)
			io.WriteString(w, `{"error":{"message":"invalid question type"}}`)
			return
		}
		if string(body) != strings.Replace(request, `"m-test"`, `"test-model"`, 1) {
			t.Errorf("unexpected body: %s", body)
		}
		io.WriteString(w, response)
	}))
	defer upstream.Close()
	setupErrstageDB(t, upstream.URL+"/v1")
	if err := models.DB.Model(&models.Provider{}).Where("type = ?", consts.StyleOpenAI).Update("type", consts.StyleOpenAIDecisions).Error; err != nil {
		t.Fatal(err)
	}
	router := gin.New()
	auth := middleware.AuthOpenAI(middleware.AuthConfig{AdminToken: "gateway", AllowAdminTokenInference: true})
	router.GET("/v1/models", auth, OpenAIModelsHandler)
	listRequest := httptest.NewRequest("GET", "/v1/models", nil)
	listRequest.Header.Set("Authorization", "Bearer gateway")
	list := httptest.NewRecorder()
	router.ServeHTTP(list, listRequest)
	if list.Code != http.StatusOK || strings.Contains(list.Body.String(), "m-test") {
		t.Fatalf("chat discovery returned decision-only model: %d %s", list.Code, list.Body)
	}
	router.POST("/v1/decisions", auth, DecisionsHandler)
	for _, tc := range []struct {
		key, body string
		code      int
		want      string
	}{
		{"", request, 401, ""},
		{"gateway", `{"model":"m-test","input":"x","questions":[]}`, 400, "questions"},
		{"gateway", strings.Replace(request, `"model"`, `"stream":true,"model"`, 1), 400, "stream"},
		{"gateway", strings.Replace(request, `"predicate"`, `"invalid_type"`, 1), 400, `{"error":{"message":"invalid question type"}}`},
		{"gateway", request, 200, response},
	} {
		r := httptest.NewRequest("POST", "/v1/decisions", strings.NewReader(tc.body))
		if tc.key != "" {
			r.Header.Set("Authorization", "Bearer "+tc.key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) {
			t.Fatalf("got %d %s; want %d %s", w.Code, w.Body, tc.code, tc.want)
		}
	}
	waitFor(t, "decision usage", func() bool {
		var log models.ChatLog
		return models.DB.Where("style = ? AND status = ?", consts.StyleOpenAIDecisions, consts.StatusSuccess).First(&log).Error == nil &&
			log.TotalTokens == 14 && log.PromptTokensDetails.CachedTokens == 4
	})
}

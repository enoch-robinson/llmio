package handler

import (
	"strings"
	"testing"

	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestPrivacyAnalyzeStoredInput(t *testing.T) {
	setupHandlerDB(t, &models.ChatLog{}, &models.ChatIO{})
	r := gin.New()
	RegisterPrivacy(r.Group("/api", middleware.Auth("admin")), true)
	if routes := r.Routes(); len(routes) != 1 || routes[0].Method != "POST" || routes[0].Path != "/api/privacy/analyze/:id" {
		t.Fatalf("unexpected routes: %v", routes)
	}
	log := models.ChatLog{ChatIO: true}
	insertFixture(t, &log)
	path := "/api/privacy/analyze/" + uintString(log.ID)
	unconfigured := gin.New()
	RegisterPrivacy(unconfigured.Group("/api"), false)
	if w := serveRequest(unconfigured, jsonRequest(t, "POST", path, nil)); w.Code != 403 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("analysis without configured TOKEN: HTTP %d", w.Code)
	}
	run := func(token string, status int) gjson.Result {
		t.Helper()
		req := jsonRequest(t, "POST", path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := serveRequest(r, req)
		if w.Code != status || status != 401 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("HTTP %d, want %d; Cache-Control=%q", w.Code, status, w.Header().Get("Cache-Control"))
		}
		body := w.Body.String()
		for _, marker := range []string{"private-key-name", "demo-only", "person@example.org", "response-only", "preview", `context"`} {
			if strings.Contains(body, marker) {
				t.Fatal("analysis exposed request or response content")
			}
		}
		return gjson.Get(body, "data")
	}
	run("admin", 404)
	const input = `{"private-key-name":{"password":"demo-only"},"messages":[{"role":"user","content":"person@example.org person@example.org"}]}`
	row := models.ChatIO{LogId: log.ID, Input: models.BodyBytes(input)}
	row.OfString = `{"password":"response-only"}`
	insertFixture(t, &row)
	run("guest", 401)
	data := run("admin", 200)
	if data.Get("findings.#").Int() != 2 || data.Get("findings.0.path").Str != "/*/password" || data.Get("findings.1.count").Int() != 2 || data.Get("partial").Bool() {
		t.Fatal("expected one credential and a repeated mailbox")
	}
	var stored models.ChatIO
	requireNoError(t, models.DB.First(&stored, row.ID).Error)
	if string(stored.Input) != input {
		t.Fatal("analysis modified input")
	}
	requireNoError(t, models.DB.Delete(&log).Error)
	run("admin", 404)
}

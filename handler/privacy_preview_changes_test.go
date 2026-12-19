package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

func TestPrivacyPreviewChanges(t *testing.T) {
	cfg := setupPrivacy(t, "http://localhost:1234")
	preview := func(sample string) gjson.Result {
		t.Helper()
		raw, err := json.Marshal(gin.H{"config": cfg, "document": true, "sample": sample})
		if err != nil {
			t.Fatal(err)
		}
		w := gatewayRequest(previewPrivacy, string(raw))
		if w.Code != 200 {
			t.Fatalf("preview HTTP %d", w.Code)
		}
		return gjson.Get(w.Body.String(), "data")
	}
	data := preview(`{"messages":[{"content":"Authorization: Bearer abc"}],"hidden-field":"abc"}`)
	if data.Get("changes.0.path").Str != "/messages/0/content" || data.Get("changes.0.kind").Str != "TOKEN" ||
		data.Get("changes.0.origin").Str != "parsed" || data.Get("changes.1.path").Str != "/*" ||
		data.Get("changes.1.origin").Str != "copy" || data.Get("changes.1.count").Int() != 1 ||
		data.Get("changes_omitted").Exists() || strings.Contains(data.Get("changes").Raw, "abc") {
		t.Fatal(data)
	}
	data = preview(`{"messages":[` + strings.Repeat(`{"content":"a@example.org"},`, 33) + `{}]}`)
	if data.Get("changes.#").Int() != 32 || data.Get("changes_omitted").Int() != 1 {
		t.Fatal(data)
	}
	data = preview(`{"password":"xyz","previous_response_id":"opaque"}`)
	if data.Get("action").Str != "unavailable" || data.Get("changes").Exists() || data.Get("changes_omitted").Exists() {
		t.Fatal(data)
	}
}

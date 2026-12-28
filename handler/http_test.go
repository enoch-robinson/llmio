package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestMain(m *testing.M) {
	gin.SetMode(gin.TestMode)
	m.Run()
}

func relayServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func marshalJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("marshal %T: %v", value, err)
	}
	return raw
}

func jsonRequest(t *testing.T, method, target string, body any) *http.Request {
	t.Helper()
	raw, ok := body.([]byte)
	if !ok && body != nil {
		raw = marshalJSON(t, body)
	}
	req := httptest.NewRequest(method, target, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	return req
}

func handlerContext(req *http.Request) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	return c, w
}

func callHandler(h gin.HandlerFunc, req *http.Request, params ...gin.Param) *httptest.ResponseRecorder {
	c, w := handlerContext(req)
	c.Params = params
	h(c)
	return w
}

func serveRequest(router http.Handler, req *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func uintString(v uint) string {
	return strconv.FormatUint(uint64(v), 10)
}

func idParam(id string) gin.Param {
	return gin.Param{Key: "id", Value: id}
}

func checkEnvelope(t *testing.T, where string, w *httptest.ResponseRecorder, status, code int, data any) string {
	t.Helper()
	var env map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("%s: HTTP %d, decode response: %v, body=%s", where, w.Code, err, w.Body)
	}
	if w.Code != status || string(env["code"]) != strconv.Itoa(code) {
		t.Fatalf("%s: want HTTP %d code %d, got HTTP %d code %s, body=%s", where, status, code, w.Code, env["code"], w.Body)
	}
	decode := func(key string, dst any) {
		t.Helper()
		if raw, ok := env[key]; ok {
			if err := json.Unmarshal(raw, dst); err != nil {
				t.Fatalf("%s: HTTP %d, decode %s: %v, body=%s", where, w.Code, key, err, w.Body)
			}
		}
	}
	var message string
	decode("message", &message)
	decode("error", new(string))
	if data != nil {
		if raw := env["data"]; code == http.StatusOK && (raw == nil || string(raw) == "null") {
			t.Fatalf("%s: missing or null data, body=%s", where, w.Body)
		}
		decode("data", data)
	}
	return message
}

func apiStatus(code int) int {
	if code == http.StatusBadRequest || code == http.StatusNotFound {
		return http.StatusOK
	}
	return code
}

func checkAPI(t *testing.T, h gin.HandlerFunc, method, path string, body any, code int, data any) string {
	t.Helper()
	w := callHandler(h, jsonRequest(t, method, path, body))
	return checkEnvelope(t, method+" "+path, w, apiStatus(code), code, data)
}

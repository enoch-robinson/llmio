package main

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/atopos31/llmio/models"
)

func TestNoStartupDatabaseInTests(t *testing.T) {
	if models.DB != nil || models.DBPath != "" {
		t.Fatal("root package initialization opened the application database")
	}
}

func TestNewHTTPServerTimeouts(t *testing.T) {
	h := http.NewServeMux()
	srv := newHTTPServer(":0", h)
	if srv.Handler != h {
		t.Fatal("Handler 未透传")
	}
	if srv.ReadHeaderTimeout <= 0 {
		t.Fatal("ReadHeaderTimeout 必须大于 0，避免慢头攻击")
	}
	if srv.ReadTimeout <= 0 {
		t.Fatal("ReadTimeout 必须大于 0，避免慢 body 无限占住请求")
	}
	if srv.WriteTimeout != 0 {
		t.Fatalf("WriteTimeout=%v，流式响应需要保持 0", srv.WriteTimeout)
	}
	if srv.IdleTimeout <= 0 {
		t.Fatal("IdleTimeout 必须大于 0")
	}
	if srv.ReadTimeout <= srv.ReadHeaderTimeout {
		t.Fatal("ReadTimeout 应覆盖整个请求体读取，需大于 ReadHeaderTimeout")
	}
}

func TestLogLevelFromEnv(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  slog.Level
	}{
		{name: "未设置为空串回 info", value: "", want: slog.LevelInfo},
		{name: "debug", value: "debug", want: slog.LevelDebug},
		{name: "大小写与首尾空白不敏感", value: "  DEBUG ", want: slog.LevelDebug},
		{name: "info", value: "info", want: slog.LevelInfo},
		{name: "warning 别名归 warn", value: "warning", want: slog.LevelWarn},
		{name: "warn", value: "warn", want: slog.LevelWarn},
		{name: "error", value: "error", want: slog.LevelError},
		{name: "认不出回 info", value: "verbose", want: slog.LevelInfo},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := logLevelFromEnv(tc.value); got != tc.want {
				t.Fatalf("LOG_LEVEL=%q 解析成 %v，想要 %v", tc.value, got, tc.want)
			}
		})
	}
}

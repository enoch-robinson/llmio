package middleware

import (
	"bytes"
	"log/slog"
	"os"
	"strings"
	"testing"
)

// captureSlog 把默认 slog 输出重定向到内存缓冲，测试结束后恢复。
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
	})
	return &buf
}

type configCase[T any] struct {
	name        string
	value       *string
	want        T
	wantInvalid bool
}

// withEnv 设置或取消一个环境变量，测试结束后恢复原值。
func withEnv(t *testing.T, key string, value *string) {
	t.Helper()
	previous, ok := os.LookupEnv(key)
	t.Cleanup(func() {
		if ok {
			_ = os.Setenv(key, previous)
		} else {
			_ = os.Unsetenv(key)
		}
	})
	if value == nil {
		_ = os.Unsetenv(key)
		return
	}
	_ = os.Setenv(key, *value)
}

func assertConfigLog(t *testing.T, output, variable, effective string, invalid bool) {
	t.Helper()
	if !invalid {
		if output != "" {
			t.Errorf("合法配置不应记录错误日志：%q", output)
		}
		return
	}
	for _, field := range []string{variable, "value_length=", "effective=" + effective} {
		if !strings.Contains(output, field) {
			t.Errorf("错误日志缺少 %q：%q", field, output)
		}
	}
	if strings.Contains(output, "value=") || strings.Contains(output, "error=") {
		t.Errorf("错误日志不应包含原始值或解析错误原文：%q", output)
	}
}

func TestLoadAllowAdminTokenInference(t *testing.T) {
	cases := []configCase[bool]{
		{"未设置时默认开启", nil, true, false},
		{"true", new("true"), true, false},
		{"1", new("1"), true, false},
		{"TRUE 按合法布尔值解析", new("TRUE"), true, false},
		{"false", new("false"), false, false},
		{"0", new("0"), false, false},
		{"显式空值按关闭并记录错误", new(""), false, true},
		{"无法解析的值按关闭并记录错误", new("yes"), false, true},
		{"误填敏感值不回显原文", new("secret-token-value"), false, true},
		{"数字 2 无法解析", new("2"), false, true},
		{"空白无法解析", new(" "), false, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withEnv(t, EnvAllowAdminTokenInference, tc.value)
			logs := captureSlog(t)

			got := LoadAllowAdminTokenInference()
			if got != tc.want {
				t.Fatalf("LoadAllowAdminTokenInference() = %v, want %v", got, tc.want)
			}

			output := logs.String()
			assertConfigLog(t, output, EnvAllowAdminTokenInference, "false", tc.wantInvalid)
			if tc.wantInvalid && tc.value != nil && len(*tc.value) > 1 && strings.Contains(output, *tc.value) {
				t.Errorf("错误日志不应回显原始值 %q：%q", *tc.value, output)
			}
		})
	}
}

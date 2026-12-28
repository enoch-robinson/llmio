package quota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// 让 RunScript 用当前测试二进制启动真实的沙箱子进程。
func TestMain(m *testing.M) {
	for _, arg := range os.Args {
		if arg == SandboxCommand {
			os.Exit(SandboxMain())
		}
	}
	os.Exit(m.Run())
}

func TestRunScript(t *testing.T) {
	t.Setenv("SECRET_FROM_PARENT", "should-not-leak")
	res, err := RunScript(t.Context(), ScriptRequest{
		Env: map[string]string{"PROVIDED_KEY": "hello"},
		Source: `
			console.log("a", 1, true); console.warn("b"); console.error("c")
			output({used: 3, total: 10, provided: env.PROVIDED_KEY, leaked: env.SECRET_FROM_PARENT || null,
				globals: [typeof process, typeof globalThis.process, typeof require, typeof fs,
					typeof setTimeout, typeof setInterval, typeof XMLHttpRequest, typeof fetch]})
		`,
	})
	requireNoError(t, err)
	requireEqual(t, res.Logs, []string{"a 1 true", "warn: b", "error: c"})
	got := res.Value.(map[string]any)
	requireEqual(t, got["provided"], "hello")
	requireEqual(t, got["leaked"], nil)
	globals := got["globals"].([]any)
	requireEqual(t, len(globals), 8)
	for _, typ := range globals {
		requireEqual(t, typ, "undefined")
	}
	items, err := Normalize(res.Value, NormalizeOptions{})
	requireNoError(t, err)
	requireEqual(t, len(items), 1)
	approx(t, items[0].Used, 3, "used")
	approx(t, items[0].Total, 10, "total")
}

func TestRunScriptLimits(t *testing.T) {
	res, err := RunScript(t.Context(), ScriptRequest{
		Source: `for (let i = 0; i < 5000; i++) console.log("line-" + i); output(1)`,
	})
	requireNoError(t, err)
	requireEqual(t, len(res.Logs), maxLogLines)
	requireEqual(t, res.Truncated, true)

	start := time.Now()
	_, err = RunScript(t.Context(), ScriptRequest{Source: `while(true){}`, TimeoutMs: 700})
	requireErrorContains(t, err, "超时")
	if time.Since(start) > 15*time.Second {
		t.Fatal("未及时终止子进程")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = RunScript(ctx, ScriptRequest{Source: `output(1)`})
	requireErrorContains(t, err)
}

func TestRunScriptErrors(t *testing.T) {
	for _, tc := range []struct {
		source string
		want   string
	}{
		{"   ", "为空"},
		{"this is not javascript", "SyntaxError"},
		{"output(undefinedVariable.foo)", "ReferenceError"},
		{`throw new Error("业务失败")`, "业务失败"},
		{`console.log('{"used":1,"total":2}')`, "output("},
		{`output("x".repeat(2048))`, "超过上限"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			_, err := RunScript(t.Context(), ScriptRequest{Source: tc.source, MaxOutputBytes: 1024})
			requireErrorContains(t, err, tc.want)
		})
	}
}

func TestInterpretSubprocessResult(t *testing.T) {
	exit := errors.New("exit status 3")
	for _, tc := range []struct {
		out, stderr string
		err         error
		want        []string
	}{
		{"bad", "panic: 起不来了", exit, []string{"异常退出", "panic: 起不来了"}},
		{"", " ", exit, []string{exit.Error()}},
		{"", "", nil, []string{"未产出任何结果"}},
		{`{"ok":false}`, "", nil, []string{"未提供原因"}},
		{`{"ok":true,"output":null}`, "", nil, []string{"output("}},
	} {
		_, err := interpretSubprocessResult([]byte(tc.out), tc.stderr, tc.err, time.Second)
		requireErrorContains(t, err, tc.want...)
	}
	_, err := interpretSubprocessResult([]byte(`{"error":"业务失败"}`), "", exit, 0)
	requireEqual(t, err.Error(), "业务失败")
	res, err := interpretSubprocessResult([]byte(` {"ok":true,"output":1} `), "", nil, time.Second)
	requireNoError(t, err)
	requireEqual(t, res.Value, float64(1))
	requireEqual(t, res.Duration, time.Second)
}

func TestTruncateForError(t *testing.T) {
	requireEqual(t, truncateForError("   "), "(空)")
	requireEqual(t, truncateForError("short"), "short")
	requireEqual(t, truncateForError(strings.Repeat("x", 500)), strings.Repeat("x", 300)+"…")
}

// 进程内直接使用生产协议，验证子进程退出码和信封，避免接管全局标准流。
func sandboxResponse(t *testing.T, req ScriptRequest, success bool) ScriptResponse {
	t.Helper()
	raw, err := json.Marshal(req)
	requireNoError(t, err)
	var out bytes.Buffer
	code := RunSandbox(bytes.NewReader(raw), &out)
	var resp ScriptResponse
	requireNoError(t, json.Unmarshal(out.Bytes(), &resp))
	if (code == 0) != success || resp.OK != success || (resp.Error == "") != success {
		t.Fatalf("沙箱退出码 %d，错误 %q，期望成功=%t", code, resp.Error, success)
	}
	return resp
}

func TestSandboxProtocol(t *testing.T) {
	var bad bytes.Buffer
	requireEqual(t, RunSandbox(strings.NewReader("{"), &bad), 1)
	var resp ScriptResponse
	requireNoError(t, json.Unmarshal(bad.Bytes(), &resp))
	if resp.OK || resp.Error == "" {
		t.Fatal("无效请求没有返回错误")
	}
	req, err := decodeRequest(strings.NewReader(`{"source":"output(1)","env":{"K":"v"},"timeoutMs":5000,"allowFetch":true}`))
	requireNoError(t, err)
	requireEqual(t, req, ScriptRequest{Source: "output(1)", Env: map[string]string{"K": "v"}, TimeoutMs: 5000, AllowFetch: true})
	resp = sandboxResponse(t, ScriptRequest{
		Source: `console.log(undefined, null, "hi", 42, {a:1}, [1,2]); output({used:1})`,
	}, true)
	requireEqual(t, resp.Logs, []string{`null null hi 42 {"a":1} [1,2]`})
	requireEqual(t, string(resp.Output), `{"used":1}`)
	requireEqual(t, len(sandboxResponse(t, ScriptRequest{Source: "1+1"}, true).Output), 0)
	for source, reason := range map[string]string{
		`throw new Error("业务失败")`:           "业务失败",
		`let a = {}; a.self = a; output(a)`: "无法序列化",
		`while(true){}`:                     "终止",
	} {
		resp := sandboxResponse(t, ScriptRequest{Source: source, TimeoutMs: 500}, false)
		if !strings.Contains(resp.Error, reason) {
			t.Errorf("期望 %q，实得 %q", reason, resp.Error)
		}
	}
}

func TestSandboxLogByteCap(t *testing.T) {
	sb := &sandbox{}
	line := strings.Repeat("x", 4096)
	for range maxLogBytes/len(line) + 2 {
		sb.appendLog(line)
	}
	requireEqual(t, sb.capped, true)
	if sb.logBytes > maxLogBytes+len(line) {
		t.Fatalf("日志字节超限：%d", sb.logBytes)
	}
}

func TestGuardHost(t *testing.T) {
	for _, h := range []string{
		"localhost", "LOCALHOST", "localhost.", "localhost.localdomain", "metadata.google.internal", "metadata",
		"instance-data", "foo.localhost", "svc.local", "api.internal", "printer.lan", "x.home.arpa",
	} {
		if !isBlockedName(h) {
			t.Errorf("未拦截 %q", h)
		}
	}
	for _, h := range []string{"api.deepseek.com", "example.com", "cdn.example.org", "127.0.0.1"} {
		if isBlockedName(h) {
			t.Errorf("主机名规则误拦 %q", h)
		}
	}
	for _, h := range []string{"", "localhost", "127.0.0.1", "::1", "0.0.0.0"} {
		if guardHost(h) == nil {
			t.Errorf("放行了 %q", h)
		}
	}
	for blocked, addresses := range map[bool][]string{
		true:  {"127.0.0.1", "10.0.0.1", "192.168.1.1", "172.16.0.1", "169.254.1.1", "::1", "fe80::1", "0.0.0.0", "224.0.0.1"},
		false: {"1.1.1.1", "8.8.8.8", "2606:4700:4700::1111"},
	} {
		for _, address := range addresses {
			if ip := net.ParseIP(address); ip == nil || isBlockedIP(ip) != blocked {
				t.Errorf("%s 应拦截=%t", address, blocked)
			}
		}
	}
}

func TestFetchGuards(t *testing.T) {
	for _, url := range []string{
		"", "file:///etc/passwd", "ftp://example.com/x", "gopher://x",
		"http://127.0.0.1:1/x", "http://localhost:1/x", "http://169.254.169.254/latest/meta-data/", "http://10.0.0.1/x",
	} {
		source := "fetch()"
		if url != "" {
			source = fmt.Sprintf("fetch(%q)", url)
		}
		sandboxResponse(t, ScriptRequest{Source: source, AllowFetch: true}, false)
	}
	client := newGuardedClient(time.Second)
	redirect := func(url string, hops int) error {
		req, err := http.NewRequest("GET", url, nil)
		requireNoError(t, err)
		return client.CheckRedirect(req, make([]*http.Request, hops))
	}
	requireErrorContains(t, redirect("http://127.0.0.1/x", 0), "内网")
	allowLocalhost(t)
	requireNoError(t, redirect("http://example.com/x", 0))
	requireErrorContains(t, redirect("http://example.com/x", 5), "过多")
	requireErrorContains(t, redirect("ftp://example.com/x", 0), "拒绝")
}

func allowLocalhost(t *testing.T) {
	t.Helper()
	previous := fetchHostGuard
	fetchHostGuard = func(string) error { return nil }
	t.Cleanup(func() { fetchHostGuard = previous })
}

func TestSandboxFetch(t *testing.T) {
	allowLocalhost(t)
	limit := maxFetchBytes
	maxFetchBytes = 1024
	t.Cleanup(func() { maxFetchBytes = limit })
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/json":
			body, err := io.ReadAll(r.Body)
			if err != nil || r.Method != "POST" || r.Header.Get("X-Test") != "yes" || string(body) != `{"q":1}` {
				t.Errorf("请求不同：%s %q %q %v", r.Method, r.Header.Get("X-Test"), body, err)
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"items":[{"used":1,"total":2}]}`)
		case "/large":
			io.WriteString(w, strings.Repeat("x", 1025))
		default:
			w.WriteHeader(http.StatusTeapot)
			io.WriteString(w, "nope")
		}
	}))
	defer server.Close()
	resp := sandboxResponse(t, ScriptRequest{
		AllowFetch: true, Env: map[string]string{"URL": server.URL},
		Source: `
			const ok = fetch(env.URL + "/json", {method:"post", headers:{"X-Test":"yes"}, body:'{"q":1}'})
			const fail = fetch(env.URL)
			const big = fetch(env.URL + "/large")
			output([ok.status, ok.ok, ok.truncated, ok.text, ok.json.items[0].used,
				fail.status, fail.ok, fail.json, fail.text, big.truncated, big.text.length])
		`,
	}, true)
	requireEqual(t, string(resp.Output), `[200,true,false,"{\"items\":[{\"used\":1,\"total\":2}]}",1,418,false,null,"nope",true,1024]`)
}

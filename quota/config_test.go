package quota

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoadConfigMissingFileReturnsDefaults(t *testing.T) {
	// 首次部署没有配置文件是正常的，不该报错
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), "nope.json"))
	requireNoError(t, err)
	requireEqual(t, cfg.RefreshInterval, DefaultRefreshInterval)
	requireEqual(t, cfg.WarningAt, float64(DefaultWarningAt))
	if cfg.Sources == nil {
		t.Fatal("Sources 应为空切片而非 nil（前端不用判空）")
	}
}

func TestLoadConfigInvalidJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bad.json")
	requireNoError(t, os.WriteFile(path, []byte("{not json"), 0o600))
	_, err := LoadConfig(path)
	requireErrorContains(t, err, "不是合法 JSON")
}

func TestLoadConfigReadError(t *testing.T) {
	// 传一个目录当文件：ReadFile 会报非 ENOENT 的错误
	if _, err := LoadConfig(t.TempDir()); err == nil {
		t.Fatal("读目录应报错")
	}
}

func TestSaveAndLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "quota.config.json")
	in := &Config{
		RefreshInterval: 60,
		WarningAt:       90,
		Sources: []Source{
			{ID: "s1", Name: "DeepSeek", Type: TypeBuiltin, Builtin: "deepseek", Enabled: true, APIKey: "sk-secret"},
			{ID: "s2", Name: "自定义", Type: TypeHTTP, URL: "https://x/y"},
		},
	}
	requireNoError(t, SaveConfig(path, in))
	out, err := LoadConfig(path)
	requireNoError(t, err)
	if out.RefreshInterval != 60 || out.WarningAt != 90 {
		t.Fatalf("全局字段不符: %+v", out)
	}
	requireEqual(t, len(out.Sources), 2)
	requireEqual(t, out.Sources[0].APIKey, "sk-secret")
}

func TestSaveConfigCreatesDirAndUses0600(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deep", "nested", "c.json")
	requireNoError(t, SaveConfig(path, &Config{}))
	fi, err := os.Stat(path)
	requireNoError(t, err)
	// 配置里可能有明文密钥（R5），代码里收紧到 0600。
	// 但 Windows 用 ACL 而不是 Unix mode 位，os.WriteFile 的权限参数基本被忽略
	// （实测落成 0666），因此只在 Unix 上断言这一点。
	if runtime.GOOS == "windows" {
		t.Skip("Windows 以 ACL 取代 Unix mode 位，权限断言无意义")
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("权限应为 0600，实得 %o", perm)
	}
}

func TestSaveConfigLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "c.json")
	requireNoError(t, SaveConfig(path, &Config{}))
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("原子写完成后不应残留 .tmp")
	}
}

func TestNormalizeSourceFillsDefaults(t *testing.T) {
	cfg := &Config{Sources: []Source{{Type: "奇奇怪怪"}}}
	normalizeConfig(cfg)
	s := cfg.Sources[0]
	if s.ID == "" || !strings.HasPrefix(s.ID, "src-") {
		t.Fatalf("应生成 id，实得 %q", s.ID)
	}
	requireEqual(t, s.Name, s.ID)
	requireEqual(t, s.Type, TypeBuiltin)
	requireEqual(t, s.Builtin, "deepseek")
}

func TestNormalizeSourceUppercasesMethod(t *testing.T) {
	s := Source{Type: TypeHTTP, Method: " post "}
	normalizeSource(&s)
	requireEqual(t, s.Method, "POST")
}

func TestNormalizeConfigGlobalDefaults(t *testing.T) {
	cfg := &Config{RefreshInterval: -5, WarningAt: -1}
	normalizeConfig(cfg)
	if cfg.RefreshInterval != DefaultRefreshInterval || cfg.WarningAt != DefaultWarningAt {
		t.Fatalf("非法值应退回默认，实得 %+v", cfg)
	}
}

func TestNewSourceIDUnique(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		id := newSourceID()
		if seen[id] {
			t.Fatalf("id 重复: %s", id)
		}
		seen[id] = true
	}
}

func TestMaskSecret(t *testing.T) {
	checkExamples(t, MaskSecret, []example[string, string]{
		{"空", "", ""},
		{"短值只留 2 位", "abc", "ab****"},
		{"正好 10 位", "0123456789", "01****"},
		{"长值留头 6 尾 4", "sk-abcdefghijklmn", "sk-abc****klmn"},
	})
}

func TestIsMasked(t *testing.T) {
	if !IsMasked("sk-abc****klmn") {
		t.Fatal("含 **** 应判为掩码")
	}
	if IsMasked("sk-real-key") {
		t.Fatal("真实值不应判为掩码")
	}
}

func TestMaskSource(t *testing.T) {
	s := MaskSource(Source{
		APIKey: "sk-abcdefghijklmn",
		Env: map[string]string{
			"SCNET_USER":   "alice",            // 不像密钥 -> 原样
			"SCNET_PASS":   "hunter2hunter2",   // pass -> 打码
			"OPENCODE_KEY": "xxxxxxxxxxxx",     // key -> 打码
			"COOKIE_JAR":   "session=abcdefgh", // cookie -> 打码
			"SOME_TOKEN":   "t0k3n0k3n0k3n0k",  // token -> 打码
		},
		Auth:         &HTTPAuth{Type: "header", Header: "X-Token", Token: "static-token-abcdef"},
		ScriptSource: "output({used:1})",
	})
	if !IsMasked(s.APIKey) {
		t.Fatalf("apiKey 应被打码，实得 %q", s.APIKey)
	}
	requireEqual(t, s.Env["SCNET_USER"], "alice")
	for _, k := range []string{"SCNET_PASS", "OPENCODE_KEY", "COOKIE_JAR", "SOME_TOKEN"} {
		if !IsMasked(s.Env[k]) {
			t.Fatalf("变量 %s 应被打码，实得 %q", k, s.Env[k])
		}
	}
	// auth.token 可以写死字面量令牌（留空才回落到 {{apiKey}}），也是一处凭据
	if s.Auth == nil || !IsMasked(s.Auth.Token) {
		t.Fatalf("auth.token 应被打码，实得 %#v", s.Auth)
	}
	// 非凭据字段原样带下去：编辑器要回显它们
	if s.Auth.Type != "header" || s.Auth.Header != "X-Token" {
		t.Fatalf("auth 的非凭据字段不应改动，实得 %#v", s.Auth)
	}
	// scriptSource 是例外：编辑器必须能显示它
	requireEqual(t, s.ScriptSource, "output({used:1})")
}

// Auth 是指针，脱敏时若直接改 *out.Auth 就会连带改掉调用方那份配置。
// MaskConfig 的不变量是"只读副本"，这里单独钉住。
func TestMaskSourceDoesNotMutateAuthPointer(t *testing.T) {
	orig := Source{Auth: &HTTPAuth{Type: "bearer", Token: "static-token-abcdef"}}
	out := MaskSource(orig)
	if !IsMasked(out.Auth.Token) {
		t.Fatalf("副本应已脱敏，实得 %q", out.Auth.Token)
	}
	requireEqual(t, orig.Auth.Token, "static-token-abcdef")
}

func TestMaskSourceKeepsAuthWithoutToken(t *testing.T) {
	// 未写死令牌时 token 为空，不该被换成 "****"——空有明确含义：
	// 回落到 {{apiKey}}。写成掩码会让"空"与"改过"分不清。
	out := MaskSource(Source{Auth: &HTTPAuth{Type: "bearer"}})
	requireEqual(t, out.Auth.Token, "")
}

func TestMaskSourceKeepsEmptyKeyEmpty(t *testing.T) {
	s := MaskSource(Source{APIKey: ""})
	requireEqual(t, s.APIKey, "")
}

func TestMaskConfigDoesNotMutateOriginal(t *testing.T) {
	orig := &Config{Sources: []Source{{ID: "s1", APIKey: "sk-abcdefghijklmn"}}}
	masked := MaskConfig(orig)
	if !IsMasked(masked.Sources[0].APIKey) {
		t.Fatal("返回的副本应已脱敏")
	}
	requireEqual(t, orig.Sources[0].APIKey, "sk-abcdefghijklmn")
}

func TestHasSecret(t *testing.T) {
	if HasSecret(Source{APIKey: "  "}) {
		t.Fatal("空白密钥不算已配置")
	}
	if !HasSecret(Source{APIKey: "k"}) {
		t.Fatal("有密钥应返回 true")
	}
}

func TestResolveSourceSecrets(t *testing.T) {
	saved := &Source{
		APIKey: "sk-real",
		Auth:   &HTTPAuth{Type: "header", Header: "X-Token", Token: "static-token-abcdef"},
		Env:    map[string]string{"SCNET_USER": "alice", "SCNET_PASS": "realpass"},
	}

	for _, tc := range []struct {
		name string
		key  string
		want string
	}{
		{"apiKey 留空时还原", "", "sk-real"},
		{"apiKey 是掩码时还原", "sk-re****real", "sk-real"},
		{"apiKey 是新值时采用", "sk-new", "sk-new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := ResolveSourceSecrets(Source{APIKey: tc.key}, saved)
			requireEqual(t, out.APIKey, tc.want)
		})
	}

	t.Run("env 掩码还原、留空保持留空", func(t *testing.T) {
		out := ResolveSourceSecrets(Source{Env: map[string]string{
			"SCNET_USER": "alice",        // 没变
			"SCNET_PASS": "real****pass", // 掩码 -> 还原
		}}, saved)
		requireEqual(t, out.Env["SCNET_USER"], "alice")
		requireEqual(t, out.Env["SCNET_PASS"], "realpass")

		// 真正留空表示用户就是想清掉
		out2 := ResolveSourceSecrets(Source{Env: map[string]string{"SCNET_PASS": ""}}, saved)
		requireEqual(t, out2.Env["SCNET_PASS"], "")
	})

	for _, tc := range []struct {
		name   string
		header string
		token  string
		want   string
	}{
		{"auth.token 掩码时还原", "X-New", "stat****cdef", "static-token-abcdef"},
		{"auth.token 留空时还原（编辑器不回显明文）", "", "", "static-token-abcdef"},
		{"auth.token 是新值时采用", "", "new-token", "new-token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			auth := &HTTPAuth{Type: "header", Header: tc.header, Token: tc.token}
			out := ResolveSourceSecrets(Source{Auth: auth}, saved)
			requireEqual(t, out.Auth.Token, tc.want)
			requireEqual(t, out.Auth.Header, tc.header)
		})
	}

	t.Run("本次没带 auth 时不凭空造一个", func(t *testing.T) {
		// auth 为 nil 表示这次请求压根不用鉴权（切到 none），
		// 这里不该把它还原回来——那会让"改成 none"永远生效不了。
		out := ResolveSourceSecrets(Source{}, saved)
		if out.Auth != nil {
			t.Fatalf("auth 为 nil 应保持 nil，实得 %#v", out.Auth)
		}
	})

	t.Run("saved 无 auth 时保持原样", func(t *testing.T) {
		out := ResolveSourceSecrets(
			Source{Auth: &HTTPAuth{Type: "bearer", Token: ""}}, &Source{APIKey: "k"})
		requireEqual(t, out.Auth.Token, "")
	})

	t.Run("无已保存配置时原样返回", func(t *testing.T) {
		in := Source{APIKey: "k"}
		out := ResolveSourceSecrets(in, nil)
		requireEqual(t, out.APIKey, "k")
	})

	t.Run("saved 的 env 缺该键时还原成空", func(t *testing.T) {
		out := ResolveSourceSecrets(Source{Env: map[string]string{"OTHER": "x****y"}},
			&Source{Env: map[string]string{}})
		requireEqual(t, out.Env["OTHER"], "")
	})
}

func TestValidateSource(t *testing.T) {
	cases := []struct {
		name    string
		src     Source
		wantErr string
	}{
		{"builtin 正常", Source{Type: TypeBuiltin, Builtin: "deepseek"}, ""},
		{"builtin 未知适配器", Source{Type: TypeBuiltin, Builtin: "nope"}, "未知内置适配器"},
		{"custom 缺 path", Source{Type: TypeBuiltin, Builtin: "custom"}, "请求路径"},
		{"custom 有 path", Source{Type: TypeBuiltin, Builtin: "custom", Path: "/x"}, ""},
		{"登录型缺 env", Source{Type: TypeBuiltin, Builtin: "scnet"}, "SCNET_USER"},
		{"登录型有 env", Source{Type: TypeBuiltin, Builtin: "scnet",
			Env: map[string]string{"SCNET_USER": "u"}}, ""},
		{"http 缺 url", Source{Type: TypeHTTP}, "需要填写 url"},
		{"http 正常", Source{Type: TypeHTTP, URL: "https://x"}, ""},
		{"script 缺内容", Source{Type: TypeScript}, "需要填写脚本内容"},
		{"script 正常", Source{Type: TypeScript, ScriptSource: "output({})"}, ""},
		{"未知类型", Source{Type: "???"}, "未知数据源类型"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateSource(c.src)
			if c.wantErr == "" {
				requireNoError(t, err)
			} else {
				requireErrorContains(t, err, c.wantErr)
			}
		})
	}
}

func TestValidateConfig(t *testing.T) {
	t.Run("负刷新间隔", func(t *testing.T) {
		if err := ValidateConfig(&Config{RefreshInterval: -1}); err == nil {
			t.Fatal("负间隔应报错")
		}
	})

	t.Run("id 重复", func(t *testing.T) {
		cfg := &Config{Sources: []Source{
			{ID: "same", Type: TypeHTTP, URL: "https://a"},
			{ID: "same", Type: TypeHTTP, URL: "https://b"},
		}}
		requireErrorContains(t, ValidateConfig(cfg), "重复")
	})

	t.Run("带出源名称与序号", func(t *testing.T) {
		cfg := &Config{Sources: []Source{{ID: "s", Name: "我的源", Type: TypeHTTP}}}
		requireErrorContains(t, ValidateConfig(cfg), "我的源", "第 1 个")
	})

	t.Run("全部合法", func(t *testing.T) {
		cfg := &Config{Sources: []Source{{ID: "a", Type: TypeHTTP, URL: "https://x"}}}
		requireNoError(t, ValidateConfig(cfg))
	})
}

func TestSourceLabel(t *testing.T) {
	requireEqual(t, sourceLabel(Source{Name: "N", ID: "I"}), "N")
	requireEqual(t, sourceLabel(Source{ID: "I"}), "I")
	requireEqual(t, sourceLabel(Source{}), "未命名")
}

func TestSourceTimeout(t *testing.T) {
	def := 20 * time.Second
	requireEqual(t, SourceTimeout(Source{}, def), def)
	requireEqual(t, SourceTimeout(Source{Timeout: 7}, def), 7*time.Second)
}

func TestConfigPathOverride(t *testing.T) {
	t.Setenv("LLMIO_QUOTA_CONFIG", "/tmp/custom.json")
	requireEqual(t, ConfigPath(), "/tmp/custom.json")
	t.Setenv("LLMIO_QUOTA_CONFIG", "   ")
	requireEqual(t, ConfigPath(), DefaultConfigPath)
}

func TestWriteAllowed(t *testing.T) {
	for _, tc := range []struct {
		value   string
		allowed bool
	}{
		{"", true},
		{"false", false},
		{"true", true},
	} {
		t.Setenv("LLMIO_QUOTA_ALLOW_WRITE", tc.value)
		requireEqual(t, WriteAllowed(), tc.allowed)
	}
}

func TestLoadConfigAcceptsLegacyProvidersField(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.json")
	// 旧 dashboard 的配置用 providers 这个字段名，应当能直接读进来
	legacy := `{"refreshInterval":30,"warningAt":70,"providers":[
		{"id":"old-1","name":"老数据源","type":"builtin","builtin":"deepseek"}]}`
	requireNoError(t, os.WriteFile(path, []byte(legacy), 0o600))
	cfg, err := LoadConfig(path)
	requireNoError(t, err)
	if len(cfg.Sources) != 1 || cfg.Sources[0].ID != "old-1" {
		t.Fatalf("旧 providers 字段应被接住: %#v", cfg.Sources)
	}
	requireEqual(t, cfg.RefreshInterval, 30)
}

func TestConfigUnmarshalPrefersSourcesOverProviders(t *testing.T) {
	// 两个字段都在时应以新的 sources 为准
	var c Config
	requireNoError(t, json.Unmarshal([]byte(`{"sources":[{"id":"new"}],"providers":[{"id":"old"}]}`), &c))
	if len(c.Sources) != 1 || c.Sources[0].ID != "new" {
		t.Fatalf("应以 sources 为准: %#v", c.Sources)
	}
}

func TestConfigUnmarshalInvalidJSON(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte("{oops"), &c); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
}

func TestSaveConfigErrors(t *testing.T) {
	t.Run("写入失败", func(t *testing.T) {
		// 拿一个文件当"目录"，它下面的路径必然写不进去
		dir := t.TempDir()
		blocker := filepath.Join(dir, "blocker")
		requireNoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
		err := SaveConfig(filepath.Join(blocker, "sub", "c.json"), &Config{})
		if err == nil {
			t.Fatal("父路径是文件时应报错")
		}
	})

	t.Run("改名失败", func(t *testing.T) {
		// 目标路径已存在同名目录 -> Rename 失败，且不该留下 .tmp
		dir := t.TempDir()
		target := filepath.Join(dir, "c.json")
		requireNoError(t, os.Mkdir(target, 0o755))
		err := SaveConfig(target, &Config{})
		if err == nil {
			t.Fatal("目标是目录时改名应失败")
		}
		if _, statErr := os.Stat(target + ".tmp"); !os.IsNotExist(statErr) {
			t.Fatal("失败后不应残留 .tmp")
		}
	})
}

func TestConfigUnmarshalElementTypeError(t *testing.T) {
	// 数组元素类型不对时 UnmarshalJSON 应把错误抛出来，而不是静默吞掉
	var c Config
	err := json.Unmarshal([]byte(`{"sources":[123]}`), &c)
	if err == nil {
		t.Fatal("元素类型错误应报错")
	}
}

func TestSaveConfigMarshalError(t *testing.T) {
	// Query 是 any，塞进不可 JSON 序列化的值（channel）时应当明确报错，
	// 而不是写出半个文件
	path := filepath.Join(t.TempDir(), "c.json")
	err := SaveConfig(path, &Config{Sources: []Source{
		{ID: "s", Type: TypeHTTP, URL: "https://x", Query: make(chan int)},
	}})
	requireErrorContains(t, err, "序列化")
	if _, statErr := os.Stat(path); statErr == nil {
		t.Fatal("序列化失败时不应留下文件")
	}
}

func TestMaskSecretShortValues(t *testing.T) {
	// 回归：曾经 len(s)==1 时 s[:2] 会越界 panic，把整个请求打崩。
	// 1~2 位的值一律整体打码（本来也不该露出任何一位）。
	for _, in := range []string{"a", "ab"} {
		if got := MaskSecret(in); got != maskedMarker {
			t.Fatalf("MaskSecret(%q) = %q，期望整体打码 %q", in, got, maskedMarker)
		}
	}
	requireEqual(t, MaskSecret("abc"), "ab****")
}

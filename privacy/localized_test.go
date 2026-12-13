package privacy

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestLocalizedPasswordEvidence(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ prefix, value, suffix string }{
		{"临时密码是", "abc314159", "，请更新。"},
		{"Your password was reset to ", "Zebra4918", "."},
		{"我的登录密码是", "Alpha7!xyz", "，请保密。"},
		{"临时密码为： “", "a9 secret word", "”。"},
		{"資料庫密碼：", "Test!93x", "；連線後請更新"},
		{"登录口令为「", "Case4 words", "」"},
		{"パスワードは", "Alpha7!xyz", "。"},
		{"비밀번호는 ", "Alpha7!xyz", " 입니다."},
		{"The password has been reset to ", "Alpha7!xyz", ". Please rotate."},
		{"Your password is now '", "a9 secret word", "'."},
		{"PASSWORD WAS SET TO ", "Alpha7!xyz", ", log in."},
		{"Your password is “", "Demo!73p", "”."},
		{"密码是", "Alpha7!xyz", "。密码策略要求复杂度。"},
		{"密码是", "Alpha7!xyz", ", 请保密"},
	} {
		for _, prefix := range []string{tc.prefix, " " + tc.prefix, strings.Repeat("正常文本 ", 600) + tc.prefix, strings.Repeat("x", 4097) + " " + tc.prefix} {
			raw, _ := json.Marshal(map[string]string{"content": prefix + tc.value + tc.suffix})
			p := e.Match(1, "m")
			out := inspect(t, p, string(raw))
			tag := p.known[tc.value]
			if tag == "" || p.values[tag].Kind != "SECRET" || gjson.GetBytes(out, "content").Str != prefix+tag+tc.suffix {
				t.Errorf("incorrect boundary or category for %q (%d bytes): %v", tc.prefix, len(raw), p.Counts)
				break
			}
		}
	}
	for _, text := range []string{
		"密码是2026年12月有效", "密码是12345678", "密码是8characters", "密码是“至少8位”", "password was set to https://example.org/help_v2", "密码是必填项。", "临时密码为：请联系管理员", "口令为“登录密码”", "密码是2026-12-13",
		"密码是 https://example.org/help2", "密碼：${DB_PASSWORD}", "密码长度为 Alpha7!xyz",
		"The password is now required.", "password was set to expire in 3 days",
		"password is “required”", "パスワードは未設定です。", "비밀번호는 필수입니다.",
	} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		if out := inspect(t, e.Match(1, "m"), string(raw)); !bytes.Equal(out, raw) {
			t.Errorf("false positive: %s", text)
		}
	}
}

func TestLocalizedPasswordFields(t *testing.T) {
	e := engineFor(t, policy())
	for _, name := range []string{"登录密码", "密碼", "パスワード", "비밀번호"} {
		raw, _ := json.Marshal(map[string]string{name: "demo-value", "密码提示": "hint"})
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if p.known["demo-value"] == "" || gjson.GetBytes(out, "密码提示").Str != "hint" {
			t.Errorf("wrong field coverage for %s", name)
		}
	}
}

func TestLocalizedPasswordPolicy(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"SECRET": {Action: "block"}}
	raw := []byte(`{"content":"密码是Alpha7!xyz。"}`)
	if _, err := engineFor(t, cfg).Match(1, "m").Inspect(context.Background(), raw); err != Blocked {
		t.Fatalf("SECRET block: %v", err)
	}
	cfg.Mode = "observe"
	p := engineFor(t, cfg).Match(1, "m")
	if out := inspect(t, p, string(raw)); !bytes.Equal(raw, out) || p.Counts["SECRET"] != 1 {
		t.Fatal("observe must count once and keep the original")
	}
}

func BenchmarkLocalizedText(b *testing.B) {
	e := engineFor(b, policy())
	for name, line := range map[string]string{
		"zh":    "这是一段普通的中文文档，描述如何运行本地程序。",
		"mixed": "运行服务的节点编号为 7，使用以下命令查看状态。",
		"en":    "This is an ordinary example of a short document. ",
	} {
		raw, _ := json.Marshal(map[string]string{"content": strings.Repeat(line, 65536/len(line))})
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := e.Match(1, "m").Prepare(context.Background(), raw); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestLocalizedPersonalFields(t *testing.T) {
	e := engineFor(t, policy())
	for _, tc := range []struct{ key, value, kind string }{
		{"护照号码", "EC3810274", "PASSPORT"},
		{"護照號碼", "N1673928", "PASSPORT"},
		{"passportNo", "T3492178", "PASSPORT"},
		{"street_address", "509 Rosedale Parkway", "ADDRESS"},
		{"地址", "西城区测试胡同27号", "ADDRESS"},
		{"家庭住址", "杭州市西湖区示例路12号3幢401室", "ADDRESS"},
		{"收貨地址", "臺北市信義區範例街52號", "ADDRESS"},
		{"shipping_address", "23 West Example Road, Unit 4", "ADDRESS"},
		{"homeAddress", "184 Test Ave.", "ADDRESS"},
		{"address", "10.0.0.1", ""},
		{"address", "https://site.test/12/road", ""},
		{"address", "Room 4", ""},
		{"address", "Please enter 3 words", ""},
		{"地址", "收货地址至少12个字符", ""},
		{"护照号码", "pending", ""},
		{"订单号", "EC3810274", ""},
	} {
		raw, _ := json.Marshal(map[string]string{tc.key: "  " + tc.value + " "})
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if tc.kind == "" {
			if !bytes.Equal(raw, out) {
				t.Errorf("%s %q: false positive %v", tc.key, tc.value, p.Counts)
			}
			continue
		}
		tag := p.known[tc.value]
		if tag == "" || p.values[tag].Kind != tc.kind || gjson.GetBytes(out, tc.key).Str != "  "+tag+" " || p.Counts[tc.kind] != 1 {
			t.Errorf("%s: wrong span or category %v", tc.key, p.Counts)
		}
	}
}

func TestLocalizedTablesAndLimits(t *testing.T) {
	e := engineFor(t, policy())
	for _, text := range []string{"姓名,密码,护照号码\n甲,example-word,EC3810274\n", "姓名\t密碼\t護照號碼\n乙\texample-word\tEC3810274\n"} {
		raw, _ := json.Marshal(map[string]string{"content": text})
		p := e.Match(1, "m")
		masked := inspect(t, p, string(raw))
		if bytes.Contains(masked, []byte("example-word")) || bytes.Contains(masked, []byte("EC3810274")) || p.Counts["SECRET"] != 1 || p.Counts["PASSPORT"] != 1 {
			t.Fatal(p.Counts)
		}
	}
	// Repeated labels in a single bare value must not rescan every suffix.
	raw, _ := json.Marshal(map[string]string{"content": strings.Repeat("密码是", 4096) + "7"})
	if _, err := e.Match(1, "m").Inspect(context.Background(), raw); err != Limit {
		t.Fatalf("overlapping work: %v", err)
	}
}

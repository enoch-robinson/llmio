package privacy

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/tidwall/gjson"
)

func TestLocalizedPasswordFields(t *testing.T) {
	e := engineFor(t, policy())
	for _, name := range []string{"登录密码", "密碼", "パスワード", "비밀번호"} {
		raw, _ := json.Marshal(map[string]string{name: "demo-value", "密码提示": "hint"})
		p := e.Match(1, "m")
		out := inspect(t, p, string(raw))
		if p.copies["demo-value"].tag == "" || gjson.GetBytes(out, "密码提示").Str != "hint" {
			t.Errorf("wrong field coverage for %s", name)
		}
	}
}

func TestLocalizedPasswordPolicy(t *testing.T) {
	cfg := policy()
	cfg.Actions = map[string]Action{"SECRET": {Action: "block"}}
	checkCredentialRequestUnchanged(t, engineFor(t, cfg).Match(1, "m"), []byte(`{"content":"密码是Alpha7!xyz。"}`))
	raw := []byte(`{"登录密码":"Alpha7!xyz"}`)
	if _, err := engineFor(t, cfg).Match(1, "m").Inspect(context.Background(), raw); err != Blocked {
		t.Fatalf("SECRET block: %v", err)
	}
	cfg.Mode = "observe"
	p := engineFor(t, cfg).Match(1, "m")
	if out := inspect(t, p, string(raw)); !bytes.Equal(raw, out) || p.Counts["SECRET"] != 1 {
		t.Fatal("observe must count once and keep the original")
	}
}

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestBuildInfo(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const platform = runtime.GOOS + "/" + runtime.GOARCH
	vcs := func(modified string) []debug.BuildSetting {
		return []debug.BuildSetting{{Key: "vcs.revision", Value: sha}, {Key: "vcs.modified", Value: modified}}
	}
	devUI := append(vcs("true"), debug.BuildSetting{Key: "-tags", Value: "nomsgpack,devui"})
	for _, tc := range []struct {
		name string
		got  buildInfo
		want buildInfo
	}{
		{"no vcs", resolveBuildInfo("dev", "", "", "", nil),
			buildInfo{"dev", "unknown", platform, nil, "local"}},
		{"clean", resolveBuildInfo("dev", "", "", "", vcs("false")),
			buildInfo{"dev-0123456789ab", sha, platform, new(false), "local"}},
		{"dirty", resolveBuildInfo("dev", "", "", "", devUI),
			buildInfo{"dev-0123456789ab-dirty", sha, platform, new(true), "devui"}},
		{"unknown state", resolveBuildInfo("dev", "", "", "ci", vcs("invalid")),
			buildInfo{"dev-0123456789ab", sha, platform, nil, "ci"}},
		{"different revision", resolveBuildInfo("dev", "abc", "", "", vcs("false")),
			buildInfo{"dev-abc", "abc", platform, nil, "local"}},
		{"release", resolveBuildInfo("v1.2.3-rc.1", sha, "false", "goreleaser", vcs("true")),
			buildInfo{"v1.2.3-rc.1", sha, platform, new(false), "goreleaser"}},
		{"sha image", resolveBuildInfo("sha-0123456789ab", sha, "true", "docker", nil),
			buildInfo{"sha-0123456789ab", sha, platform, new(true), "docker"}},
	} {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s: got %+v, want %+v", tc.name, tc.got, tc.want)
		}
	}
}

func TestVersionBeforeStartup(t *testing.T) {
	if len(os.Args) > 3 && os.Args[2] == "--" && os.Args[3] == "--version" {
		os.Args = append(os.Args[:1], os.Args[3:]...)
		main()
		os.Exit(0)
	}
	dir := t.TempDir()
	run := func(args ...string) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestVersionBeforeStartup$", "--", "--version"}, args...)...)
		cmd.Dir = dir
		cmd.Env = []string{
			"GOCOVERDIR=" + t.TempDir(),
			"LLMIO_DB_PATH=" + filepath.Join(dir, "test.db"),
			"LLMIO_SERVER_PORT=invalid",
		}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	text, err := run()
	if err != nil || !strings.HasPrefix(text, "llmio version=") {
		t.Fatalf("--version: %v: %s", err, text)
	}
	raw, err := run("--format=json")
	var info map[string]any
	if err != nil || json.Unmarshal([]byte(raw), &info) != nil {
		t.Fatalf("--format=json: %v: %s", err, raw)
	}
	for _, key := range []string{"version", "commit", "platform", "dirty", "build_mode"} {
		if _, ok := info[key]; !ok || !strings.Contains(text, key+"=") {
			t.Errorf("missing %s in %s or %s", key, text, raw)
		}
	}
	if out, err := run("--format=bad"); err == nil || !strings.Contains(out, "usage:") {
		t.Fatalf("bad format: %v: %s", err, out)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("unexpected startup files: %v, %v", files, err)
	}
}

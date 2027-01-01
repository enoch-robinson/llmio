package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"

	"github.com/atopos31/llmio/consts"
)

type buildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Platform  string `json:"platform"`
	Dirty     *bool  `json:"dirty"`
	BuildMode string `json:"build_mode"`
}

func resolveBuildInfo(version, commit, dirty, mode string, settings []debug.BuildSetting) buildInfo {
	var revision, modified string
	for _, s := range settings {
		switch s.Key {
		case "vcs.revision":
			revision = s.Value
		case "vcs.modified":
			modified = s.Value
		case "-tags":
			if slices.Contains(strings.Split(s.Value, ","), "devui") {
				mode = cmp.Or(mode, "devui")
			}
		}
	}
	if commit == "" || commit == revision {
		commit = revision
		dirty = cmp.Or(dirty, modified)
	}
	info := buildInfo{
		Version:   version,
		Commit:    cmp.Or(commit, "unknown"),
		Platform:  runtime.GOOS + "/" + runtime.GOARCH,
		BuildMode: cmp.Or(mode, "local"),
	}
	if dirty == "true" || dirty == "false" {
		info.Dirty = new(dirty == "true")
	}
	if version == "dev" && info.Commit != "unknown" {
		info.Version += "-" + commit[:min(12, len(commit))]
		if dirty == "true" {
			info.Version += "-dirty"
		}
	}
	return info
}

func printBuildInfo(w io.Writer, args []string) error {
	var settings []debug.BuildSetting
	if b, ok := debug.ReadBuildInfo(); ok {
		settings = b.Settings
	}
	info := resolveBuildInfo(consts.Version, consts.Commit, consts.Dirty, consts.BuildMode, settings)
	switch {
	case len(args) == 0 || slices.Equal(args, []string{"--format=text"}):
		dirty := "unknown"
		if info.Dirty != nil {
			dirty = strconv.FormatBool(*info.Dirty)
		}
		_, err := fmt.Fprintf(w, "llmio version=%s commit=%s platform=%s dirty=%s build_mode=%s\n",
			info.Version, info.Commit, info.Platform, dirty, info.BuildMode)
		return err
	case slices.Equal(args, []string{"--format=json"}):
		return json.NewEncoder(w).Encode(info)
	default:
		return fmt.Errorf("usage: llmio --version [--format=text|json]")
	}
}

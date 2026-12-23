//go:build windows

package chatgpt

import "os"

func checkKeyFileMode(os.FileMode) error { return nil }

func openKeyFile(path string) (*os.File, error) { return os.Open(path) }

func restrictKeyFile(*os.File) error { return nil }

func syncKeyDir(string) {}

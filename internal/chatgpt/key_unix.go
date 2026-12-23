//go:build unix

package chatgpt

import (
	"errors"
	"os"
	"syscall"
)

func checkKeyFileMode(mode os.FileMode) error {
	if mode.Perm()&0o077 != 0 {
		return errors.New("ChatGPT key file permissions must be 0600")
	}
	return nil
}

func openKeyFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
}

func restrictKeyFile(f *os.File) error {
	return f.Chmod(0o600)
}

func syncKeyDir(dir string) {
	if f, err := os.Open(dir); err == nil {
		_ = f.Sync()
		_ = f.Close()
	}
}

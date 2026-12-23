package chatgpt

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gorm.io/gorm"
)

const (
	credentialKeyFile = ".credential.key"
	keyModeAuto       = "auto"
	keyModeCustom     = "custom"
	maxKeyFileSize    = 4096
)

var errKeyExists = errors.New("ChatGPT key file already exists")

func validateKeyDir(dir string) error {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return errors.New("invalid ChatGPT key directory")
	}
	return nil
}

func hasCredentialRecord(db *gorm.DB) (bool, error) {
	// HasTable hides query errors. A busy or unreadable database is not proof
	// that this is a new installation.
	var exists bool
	if err := db.Raw(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, (record{}).TableName()).Scan(&exists).Error; err != nil || !exists {
		return false, err
	}
	var count int64
	err := db.Model(&record{}).Count(&count).Error
	return count > 0, err
}

// ensureAutoKey loads the instance key or creates it exclusively. It never
// replaces an existing file: any unsafe or unreadable file fails closed.
func ensureAutoKey(dir string, encryptedExists bool) ([]byte, error) {
	path := filepath.Join(dir, credentialKeyFile)
	raw, err := loadAutoKey(path)
	if err == nil {
		return raw, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if encryptedExists {
		return nil, errors.New("missing ChatGPT key file for existing encrypted credentials")
	}
	raw = make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, errors.New("cannot generate ChatGPT key")
	}
	content := []byte(base64.StdEncoding.EncodeToString(raw))
	if err := createKeyFile(dir, path, content); err != nil {
		if errors.Is(err, errKeyExists) {
			return loadAutoKey(path)
		}
		return nil, err
	}
	return loadAutoKey(path)
}

func loadAutoKey(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("cannot inspect ChatGPT key file: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("ChatGPT key file must not be a symbolic link")
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("ChatGPT key file must be a regular file")
	}
	if info.Size() > maxKeyFileSize {
		return nil, errors.New("invalid ChatGPT key file")
	}
	if err := checkKeyFileMode(info.Mode()); err != nil {
		return nil, err
	}
	f, err := openKeyFile(path)
	if err != nil {
		return nil, errors.New("cannot open ChatGPT key file")
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || !os.SameFile(info, fi) {
		return nil, errors.New("ChatGPT key file changed while opening")
	}
	if err := checkKeyFileMode(fi.Mode()); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(io.LimitReader(f, maxKeyFileSize+1))
	if err != nil {
		return nil, errors.New("cannot read ChatGPT key file")
	}
	if len(b) > maxKeyFileSize {
		return nil, errors.New("invalid ChatGPT key file")
	}
	key := strings.TrimSpace(string(b))
	raw, err := base64.StdEncoding.DecodeString(key)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("ChatGPT key file must contain 32 base64-encoded bytes")
	}
	return raw, nil
}

// createKeyFile publishes a fully written 0600 key file atomically and without
// replacing any existing path (including a dangling symlink).
func createKeyFile(dir, path string, content []byte) error {
	tmp, err := os.CreateTemp(dir, credentialKeyFile+"-*.tmp")
	if err != nil {
		return errors.New("cannot create ChatGPT key file")
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := restrictKeyFile(tmp); err != nil {
		return errors.New("cannot secure ChatGPT key file")
	}
	if _, err := tmp.Write(content); err != nil {
		return errors.New("cannot write ChatGPT key file")
	}
	if err := tmp.Sync(); err != nil {
		return errors.New("cannot persist ChatGPT key file")
	}
	if err := tmp.Close(); err != nil {
		return errors.New("cannot persist ChatGPT key file")
	}
	if err := os.Link(tmpName, path); err != nil {
		if _, statErr := os.Lstat(path); statErr == nil {
			return errKeyExists
		}
		return errors.New("cannot install ChatGPT key file")
	}
	if err := os.Remove(tmpName); err != nil {
		return errors.New("cannot finalize ChatGPT key file")
	}
	cleanup = false
	syncKeyDir(dir)
	return nil
}

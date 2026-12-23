package chatgpt

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

func managedEnv(t *testing.T) {
	t.Helper()
	t.Setenv(keyEnv, "")
	t.Setenv(keyEnv+"_FILE", "")
	t.Setenv(keyEnv+"_PREVIOUS", "")
	t.Setenv("LLMIO_CHATGPT_DISABLED", "")
	for _, name := range []string{"CONCURRENCY", "QUEUE_SIZE", "QUEUE_SECONDS", "DEVICE_CONCURRENCY"} {
		t.Setenv("LLMIO_CHATGPT_"+name, "")
	}
}

func managedDB(t *testing.T, dir string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(dir, "llmio-test.db")))
	if err != nil {
		t.Fatal(err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func managedKeyPath(dir string) string { return filepath.Join(dir, credentialKeyFile) }

func readManagedKey(t *testing.T, dir string) (string, []byte) {
	t.Helper()
	b, err := os.ReadFile(managedKeyPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	encoded := strings.TrimSpace(string(b))
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) != 32 {
		t.Fatalf("invalid generated key file: %v", err)
	}
	return encoded, raw
}

func TestOpenManagedAutoKeyLifecycle(t *testing.T) {
	managedEnv(t)
	dir := t.TempDir()
	db := managedDB(t, dir)
	m, err := OpenManaged(db, true, dir)
	if err != nil || m == nil {
		t.Fatalf("auto open failed: %v", err)
	}
	s := m.Status()
	if s.KeyMode != keyModeAuto || !s.Enabled {
		t.Fatalf("unexpected status: %+v", s)
	}
	path := managedKeyPath(dir)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("key file missing: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %o, want 600", info.Mode().Perm())
	}
	encoded, raw := readManagedKey(t, dir)
	view, _ := json.Marshal(m.Status())
	if bytes.Contains(view, raw) || strings.Contains(string(view), encoded) {
		t.Fatal("key material exposed in status")
	}
	restored, err := OpenManaged(db, true, dir)
	if err != nil || restored == nil {
		t.Fatalf("restart failed: %v", err)
	}
	encoded2, raw2 := readManagedKey(t, dir)
	if encoded != encoded2 || !bytes.Equal(raw, raw2) {
		t.Fatal("restart regenerated key file")
	}
	if restored.data.Host != m.data.Host || restored.Status().KeyMode != keyModeAuto {
		t.Fatal("restart did not reuse encrypted grant and key")
	}
}

func TestOpenManagedEmptyDirAndNoAdminDoNotWrite(t *testing.T) {
	managedEnv(t)
	dir := t.TempDir()
	db := managedDB(t, dir)
	if m, err := OpenManaged(db, true, ""); err != nil || m != nil {
		t.Fatalf("empty dir should disable auto mode: m=%v err=%v", m, err)
	}
	if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("empty dir created key file")
	}
	if m, err := OpenManaged(db, false, dir); err != nil || m != nil {
		t.Fatalf("no admin must not open: m=%v err=%v", m, err)
	}
	if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("no admin created key file")
	}
	if db.Migrator().HasTable(&record{}) {
		t.Fatal("no admin wrote schema")
	}
	valid := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	t.Setenv(keyEnv, valid)
	if m, err := OpenManaged(db, false, dir); err != nil || m != nil {
		t.Fatalf("no admin with custom key: m=%v err=%v", m, err)
	}
	if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("no admin wrote key file with custom env")
	}
}

func TestOpenManagedCustomKeyAndConfigRejection(t *testing.T) {
	managedEnv(t)
	dir := t.TempDir()
	db := managedDB(t, dir)
	key1 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	key2 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))
	key3 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	t.Setenv(keyEnv, key1)
	m, err := OpenManaged(db, true, dir)
	if err != nil || m == nil || m.Status().KeyMode != keyModeCustom {
		t.Fatalf("custom open failed: m=%v err=%v", m, err)
	}
	if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("custom key created auto key file")
	}
	host := m.data.Host
	t.Setenv(keyEnv, key2)
	t.Setenv(keyEnv+"_PREVIOUS", key1)
	rotated, err := OpenManaged(db, true, dir)
	if err != nil || rotated == nil || rotated.data.Host != host || rotated.Status().KeyMode != keyModeCustom {
		t.Fatalf("rotation failed: %v", err)
	}
	t.Setenv(keyEnv+"_PREVIOUS", "")
	if again, err := OpenManaged(db, true, dir); err != nil || again == nil || again.Status().KeyMode != keyModeCustom {
		t.Fatalf("rotation not persisted: %v", err)
	}
	t.Setenv(keyEnv, key3)
	if _, err := OpenManaged(db, true, dir); err == nil {
		t.Fatal("wrong custom key accepted")
	}
	if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed custom key fell back to auto")
	}
}

func TestOpenManagedInvalidConfigFailsClosed(t *testing.T) {
	valid := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32))
	emptyFile := filepath.Join(t.TempDir(), "empty.key")
	if err := os.WriteFile(emptyFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	badFile := filepath.Join(t.TempDir(), "bad.key")
	if err := os.WriteFile(badFile, []byte("not base64!"), 0o600); err != nil {
		t.Fatal(err)
	}
	goodFile := filepath.Join(t.TempDir(), "good.key")
	if err := os.WriteFile(goodFile, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		set  func(*testing.T)
	}{
		{"invalid env base64", func(t *testing.T) { t.Setenv(keyEnv, "not base64!") }},
		{"short env key", func(t *testing.T) { t.Setenv(keyEnv, base64.StdEncoding.EncodeToString([]byte("short"))) }},
		{"missing key file env", func(t *testing.T) { t.Setenv(keyEnv+"_FILE", filepath.Join(t.TempDir(), "missing")) }},
		{"empty key file env", func(t *testing.T) { t.Setenv(keyEnv+"_FILE", emptyFile) }},
		{"corrupt key file env", func(t *testing.T) { t.Setenv(keyEnv+"_FILE", badFile) }},
		{"env and file conflict", func(t *testing.T) {
			t.Setenv(keyEnv, valid)
			t.Setenv(keyEnv+"_FILE", goodFile)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			managedEnv(t)
			tc.set(t)
			dir := t.TempDir()
			db := managedDB(t, dir)
			if m, err := OpenManaged(db, true, dir); err == nil || m != nil {
				t.Fatalf("invalid config accepted: m=%v err=%v", m, err)
			}
			if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("invalid config fell back to auto key")
			}
		})
	}
	managedEnv(t)
	t.Setenv(keyEnv+"_FILE", goodFile)
	dir := t.TempDir()
	db := managedDB(t, dir)
	m, err := OpenManaged(db, true, dir)
	if err != nil || m == nil || m.Status().KeyMode != keyModeCustom {
		t.Fatalf("key file config failed: m=%v err=%v", m, err)
	}
	if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("key file config also created auto key")
	}
}

func TestOpenManagedAutoKeyFailClosed(t *testing.T) {
	t.Run("missing key with existing ciphertext", func(t *testing.T) {
		managedEnv(t)
		dir := t.TempDir()
		db := managedDB(t, dir)
		if _, err := OpenManaged(db, true, dir); err != nil {
			t.Fatal(err)
		}
		var before record
		if err := db.First(&before).Error; err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(managedKeyPath(dir)); err != nil {
			t.Fatal(err)
		}
		if m, err := OpenManaged(db, true, dir); err == nil || m != nil {
			t.Fatalf("missing key accepted: m=%v err=%v", m, err)
		}
		if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("missing key state was overwritten")
		}
		var after record
		if err := db.First(&after).Error; err != nil {
			t.Fatal(err)
		}
		if after.Version != before.Version || !bytes.Equal(after.Sealed, before.Sealed) {
			t.Fatal("ciphertext changed on fail-closed open")
		}
	})

	t.Run("insecure permissions", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("unix permissions")
		}
		managedEnv(t)
		dir := t.TempDir()
		db := managedDB(t, dir)
		if _, err := OpenManaged(db, true, dir); err != nil {
			t.Fatal(err)
		}
		path := managedKeyPath(dir)
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, 0o644); err != nil {
			t.Fatal(err)
		}
		if m, err := OpenManaged(db, true, dir); err == nil || m != nil {
			t.Fatalf("insecure permissions accepted: m=%v err=%v", m, err)
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode().Perm() != 0o644 {
			t.Fatal("permissions were silently repaired")
		}
		after, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(after, before) {
			t.Fatal("key file changed on permission failure")
		}
	})

	t.Run("symlink", func(t *testing.T) {
		managedEnv(t)
		dir := t.TempDir()
		db := managedDB(t, dir)
		if _, err := OpenManaged(db, true, dir); err != nil {
			t.Fatal(err)
		}
		path := managedKeyPath(dir)
		targetDir := t.TempDir()
		target := filepath.Join(targetDir, "real.key")
		before, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, before, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, path); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		if m, err := OpenManaged(db, true, dir); err == nil || m != nil {
			t.Fatalf("symlink accepted: m=%v err=%v", m, err)
		}
		info, err := os.Lstat(path)
		if err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Fatal("symlink was replaced")
		}
		after, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(after, before) {
			t.Fatal("symlink target was modified")
		}
	})

	for _, content := range []string{"not base64!", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 16))} {
		t.Run("corrupt:"+content, func(t *testing.T) {
			managedEnv(t)
			dir := t.TempDir()
			db := managedDB(t, dir)
			path := managedKeyPath(dir)
			if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if m, err := OpenManaged(db, true, dir); err == nil || m != nil {
				t.Fatalf("corrupt key accepted: m=%v err=%v", m, err)
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != content {
				t.Fatal("corrupt key file was overwritten")
			}
		})
	}

	t.Run("valid wrong key for ciphertext", func(t *testing.T) {
		managedEnv(t)
		dir := t.TempDir()
		db := managedDB(t, dir)
		if _, err := OpenManaged(db, true, dir); err != nil {
			t.Fatal(err)
		}
		var before record
		if err := db.First(&before).Error; err != nil {
			t.Fatal(err)
		}
		other := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32))
		if err := os.WriteFile(managedKeyPath(dir), []byte(other), 0o600); err != nil {
			t.Fatal(err)
		}
		if m, err := OpenManaged(db, true, dir); err == nil || m != nil {
			t.Fatalf("wrong key accepted: m=%v err=%v", m, err)
		}
		after, err := os.ReadFile(managedKeyPath(dir))
		if err != nil || string(after) != other {
			t.Fatal("wrong key file was overwritten or downgraded")
		}
		var afterRecord record
		if err := db.First(&afterRecord).Error; err != nil {
			t.Fatal(err)
		}
		if afterRecord.Version != before.Version || !bytes.Equal(afterRecord.Sealed, before.Sealed) {
			t.Fatal("ciphertext changed on wrong key")
		}
	})

	t.Run("invalid directory", func(t *testing.T) {
		managedEnv(t)
		base := t.TempDir()
		db := managedDB(t, base)
		notDir := filepath.Join(base, "not-a-dir")
		if err := os.WriteFile(notDir, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		if m, err := OpenManaged(db, true, notDir); err == nil || m != nil {
			t.Fatalf("file as key directory accepted: m=%v err=%v", m, err)
		}
		if b, err := os.ReadFile(notDir); err != nil || string(b) != "keep" {
			t.Fatal("invalid directory target was modified")
		}
		missing := filepath.Join(base, "missing")
		if m, err := OpenManaged(db, true, missing); err == nil || m != nil {
			t.Fatalf("missing key directory accepted: m=%v err=%v", m, err)
		}
		if _, err := os.Lstat(missing); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("missing key directory was created")
		}
	})
}

func TestOpenManagedDisabledAndExistingKey(t *testing.T) {
	managedEnv(t)
	dir := t.TempDir()
	db := managedDB(t, dir)
	t.Setenv("LLMIO_CHATGPT_DISABLED", "true")
	t.Setenv(keyEnv, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	if m, err := OpenManaged(db, true, dir); err != nil || m != nil {
		t.Fatalf("disabled flag ignored: m=%v err=%v", m, err)
	}
	if _, err := os.Lstat(managedKeyPath(dir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("disabled flag still created key file")
	}
	if db.Migrator().HasTable(&record{}) {
		t.Fatal("disabled flag wrote schema")
	}

	managedEnv(t)
	known := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32))
	if err := os.WriteFile(managedKeyPath(dir), []byte(known), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := OpenManaged(db, true, dir)
	if err != nil || m == nil || m.Status().KeyMode != keyModeAuto {
		t.Fatalf("existing key not used: m=%v err=%v", m, err)
	}
	after, err := os.ReadFile(managedKeyPath(dir))
	if err != nil || string(after) != known {
		t.Fatal("existing key file was overwritten")
	}
	// The same bytes must decrypt the grant when supplied as a custom key.
	t.Setenv(keyEnv, known)
	custom, err := OpenManaged(db, true, dir)
	if err != nil || custom == nil || custom.Status().KeyMode != keyModeCustom || custom.data.Host != m.data.Host {
		t.Fatalf("existing auto key did not encrypt grant: %v", err)
	}
}

func TestEnsureAutoKeyExclusiveConcurrent(t *testing.T) {
	dir := t.TempDir()
	const workers = 8
	keys := make([][]byte, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			keys[i], errs[i] = ensureAutoKey(dir, false)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := range workers {
		if errs[i] != nil || len(keys[i]) != 32 {
			t.Fatalf("worker %d: key=%d err=%v", i, len(keys[i]), errs[i])
		}
		if !bytes.Equal(keys[i], keys[0]) {
			t.Fatalf("worker %d observed a different key", i)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != credentialKeyFile {
		t.Fatalf("unexpected files after concurrent creation: %v", entries)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Lstat(managedKeyPath(dir))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("key file mode = %v err=%v", info.Mode().Perm(), err)
		}
	}
}

func TestKeyModeNotPersistedInCiphertext(t *testing.T) {
	managedEnv(t)
	dir := t.TempDir()
	db := managedDB(t, dir)
	m, err := OpenManaged(db, true, dir)
	if err != nil || m == nil {
		t.Fatal(err)
	}
	var r record
	if err := db.First(&r).Error; err != nil {
		t.Fatal(err)
	}
	plain, err := m.key.Open(nil, nil, r.Sealed, aad(r.Version))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(plain, []byte("key_mode")) || bytes.Contains(plain, []byte(`"auto"`)) {
		t.Fatal("key mode persisted into encrypted account")
	}
	view, _ := json.Marshal(m.Status())
	if !strings.Contains(string(view), `"key_mode":"auto"`) {
		t.Fatalf("status missing runtime key_mode: %s", view)
	}
}

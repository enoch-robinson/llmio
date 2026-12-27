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
	return openTestDB(t, filepath.Join(dir, "llmio-test.db"))
}

func openTestDB(t *testing.T, dsn string) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(dsn))
	checkErr(t, err)
	sqlDB, err := db.DB()
	checkErr(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func managedKeyPath(dir string) string { return filepath.Join(dir, credentialKeyFile) }

func readManagedKey(t *testing.T, dir string) (string, []byte) {
	t.Helper()
	b, err := os.ReadFile(managedKeyPath(dir))
	checkErr(t, err)
	encoded := strings.TrimSpace(string(b))
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(raw) != 32 {
		t.Fatalf("invalid generated key file: %v", err)
	}
	return encoded, raw
}

func managedFixture(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	managedEnv(t)
	dir := t.TempDir()
	return managedDB(t, dir), dir
}

func openWithMode(t *testing.T, db *gorm.DB, dir, mode string) *Manager {
	t.Helper()
	m, err := OpenManaged(db, true, dir)
	if err != nil || m == nil || m.Status().KeyMode != mode {
		t.Fatalf("expected %s key: %v", mode, err)
	}
	return m
}

func rejectManaged(t *testing.T, db *gorm.DB, dir string) {
	t.Helper()
	if m, err := OpenManaged(db, true, dir); err == nil || m != nil {
		t.Fatalf("expected closed manager and error, got open=%t err=%v", m != nil, err)
	}
}

func expectAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent: %v", path, err)
	}
}

func checkKeyFile(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	checkErr(t, err)
	if !bytes.Equal(got, want) {
		t.Fatal("key file contents changed")
	}
}

func TestOpenManagedAutoKeyLifecycle(t *testing.T) {
	db, dir := managedFixture(t)
	m := openWithMode(t, db, dir, keyModeAuto)
	s := m.Status()
	if !s.Enabled {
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
	restored := openWithMode(t, db, dir, keyModeAuto)
	encoded2, raw2 := readManagedKey(t, dir)
	if encoded != encoded2 || !bytes.Equal(raw, raw2) {
		t.Fatal("restart regenerated key file")
	}
	if restored.data.Host != m.data.Host {
		t.Fatal("restart did not reuse encrypted grant and key")
	}
}

func TestOpenManagedEmptyDirAndNoAdminDoNotWrite(t *testing.T) {
	db, dir := managedFixture(t)
	if m, err := OpenManaged(db, true, ""); err != nil || m != nil {
		t.Fatalf("empty dir should disable auto mode: m=%v err=%v", m, err)
	}
	expectAbsent(t, managedKeyPath(dir))
	if m, err := OpenManaged(db, false, dir); err != nil || m != nil {
		t.Fatalf("no admin must not open: m=%v err=%v", m, err)
	}
	expectAbsent(t, managedKeyPath(dir))
	if db.Migrator().HasTable(&record{}) {
		t.Fatal("no admin wrote schema")
	}
	valid := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	t.Setenv(keyEnv, valid)
	if m, err := OpenManaged(db, false, dir); err != nil || m != nil {
		t.Fatalf("no admin with custom key: m=%v err=%v", m, err)
	}
	expectAbsent(t, managedKeyPath(dir))
}

func TestOpenManagedCustomKeyAndConfigRejection(t *testing.T) {
	db, dir := managedFixture(t)
	key1 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	key2 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))
	key3 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	t.Setenv(keyEnv, key1)
	m := openWithMode(t, db, dir, keyModeCustom)
	expectAbsent(t, managedKeyPath(dir))
	host := m.data.Host
	t.Setenv(keyEnv, key2)
	t.Setenv(keyEnv+"_PREVIOUS", key1)
	rotated := openWithMode(t, db, dir, keyModeCustom)
	if rotated.data.Host != host {
		t.Fatal("rotation changed host")
	}
	t.Setenv(keyEnv+"_PREVIOUS", "")
	openWithMode(t, db, dir, keyModeCustom)
	t.Setenv(keyEnv, key3)
	if _, err := OpenManaged(db, true, dir); err == nil {
		t.Fatal("wrong custom key accepted")
	}
	expectAbsent(t, managedKeyPath(dir))
}

func TestOpenManagedInvalidConfigFailsClosed(t *testing.T) {
	valid := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 32))
	emptyFile := filepath.Join(t.TempDir(), "empty.key")
	checkErr(t, os.WriteFile(emptyFile, nil, 0o600))
	badFile := filepath.Join(t.TempDir(), "bad.key")
	checkErr(t, os.WriteFile(badFile, []byte("not base64!"), 0o600))
	goodFile := filepath.Join(t.TempDir(), "good.key")
	checkErr(t, os.WriteFile(goodFile, []byte(valid), 0o600))
	for _, tc := range []struct{ name, key, file string }{
		{"invalid env base64", "not base64!", ""},
		{"short env key", base64.StdEncoding.EncodeToString([]byte("short")), ""},
		{"missing key file env", "", filepath.Join(t.TempDir(), "missing")},
		{"empty key file env", "", emptyFile},
		{"corrupt key file env", "", badFile},
		{"env and file conflict", valid, goodFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, dir := managedFixture(t)
			t.Setenv(keyEnv, tc.key)
			t.Setenv(keyEnv+"_FILE", tc.file)
			rejectManaged(t, db, dir)
			expectAbsent(t, managedKeyPath(dir))
		})
	}
	db, dir := managedFixture(t)
	t.Setenv(keyEnv+"_FILE", goodFile)
	openWithMode(t, db, dir, keyModeCustom)
	expectAbsent(t, managedKeyPath(dir))
}

func TestOpenManagedAutoKeyFailClosed(t *testing.T) {
	for _, tc := range []string{"missing key with existing ciphertext", "valid wrong key for ciphertext", "insecure permissions", "symlink"} {
		t.Run(tc, func(t *testing.T) {
			db, dir := managedFixture(t)
			openWithMode(t, db, dir, keyModeAuto)
			var before, after record
			checkErr(t, db.First(&before).Error)
			path := managedKeyPath(dir)
			original, err := os.ReadFile(path)
			checkErr(t, err)
			switch tc {
			case "missing key with existing ciphertext":
				checkErr(t, os.Remove(path))
				rejectManaged(t, db, dir)
				expectAbsent(t, path)
			case "valid wrong key for ciphertext":
				other := []byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{4}, 32)))
				checkErr(t, os.WriteFile(path, other, 0o600))
				rejectManaged(t, db, dir)
				checkKeyFile(t, path, other)
			case "insecure permissions":
				if runtime.GOOS == "windows" {
					t.Skip("unix permissions")
				}
				checkErr(t, os.Chmod(path, 0o644))
				rejectManaged(t, db, dir)
				if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != 0o644 {
					t.Fatal("permissions were silently repaired")
				}
				checkKeyFile(t, path, original)
			case "symlink":
				target := filepath.Join(t.TempDir(), "real.key")
				checkErr(t, os.WriteFile(target, original, 0o600))
				checkErr(t, os.Remove(path))
				if err := os.Symlink(target, path); err != nil {
					t.Skipf("symlink unsupported: %v", err)
				}
				rejectManaged(t, db, dir)
				if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
					t.Fatal("symlink was replaced")
				}
				checkKeyFile(t, target, original)
			}
			checkErr(t, db.First(&after).Error)
			if after.Version != before.Version || !bytes.Equal(after.Sealed, before.Sealed) {
				t.Fatal("ciphertext changed on fail-closed open")
			}
		})
	}
	for _, content := range []string{"not base64!", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 16))} {
		t.Run("corrupt:"+content, func(t *testing.T) {
			db, dir := managedFixture(t)
			path := managedKeyPath(dir)
			checkErr(t, os.WriteFile(path, []byte(content), 0o600))
			rejectManaged(t, db, dir)
			checkKeyFile(t, path, []byte(content))
		})
	}
	t.Run("invalid directory", func(t *testing.T) {
		db, base := managedFixture(t)
		notDir := filepath.Join(base, "not-a-dir")
		checkErr(t, os.WriteFile(notDir, []byte("keep"), 0o600))
		rejectManaged(t, db, notDir)
		if b, err := os.ReadFile(notDir); err != nil || string(b) != "keep" {
			t.Fatal("invalid directory target was modified")
		}
		missing := filepath.Join(base, "missing")
		rejectManaged(t, db, missing)
		expectAbsent(t, missing)
	})
}

func TestOpenManagedDisabledAndExistingKey(t *testing.T) {
	db, dir := managedFixture(t)
	t.Setenv("LLMIO_CHATGPT_DISABLED", "true")
	t.Setenv(keyEnv, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{3}, 32)))
	if m, err := OpenManaged(db, true, dir); err != nil || m != nil {
		t.Fatalf("disabled flag ignored: m=%v err=%v", m, err)
	}
	expectAbsent(t, managedKeyPath(dir))
	if db.Migrator().HasTable(&record{}) {
		t.Fatal("disabled flag wrote schema")
	}

	managedEnv(t)
	known := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32))
	checkErr(t, os.WriteFile(managedKeyPath(dir), []byte(known), 0o600))
	m := openWithMode(t, db, dir, keyModeAuto)
	checkKeyFile(t, managedKeyPath(dir), []byte(known))
	// The same bytes must decrypt the grant when supplied as a custom key.
	t.Setenv(keyEnv, known)
	custom := openWithMode(t, db, dir, keyModeCustom)
	if custom.data.Host != m.data.Host {
		t.Fatal("existing auto key did not encrypt grant")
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
	checkErr(t, err)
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
	db, dir := managedFixture(t)
	m := openWithMode(t, db, dir, keyModeAuto)
	var r record
	checkErr(t, db.First(&r).Error)
	plain, err := m.key.Open(nil, nil, r.Sealed, aad(r.Version))
	checkErr(t, err)
	if bytes.Contains(plain, []byte("key_mode")) || bytes.Contains(plain, []byte(`"auto"`)) {
		t.Fatal("key mode persisted into encrypted account")
	}
	view, _ := json.Marshal(m.Status())
	if !strings.Contains(string(view), `"key_mode":"auto"`) {
		t.Fatalf("status missing runtime key_mode: %s", view)
	}
}

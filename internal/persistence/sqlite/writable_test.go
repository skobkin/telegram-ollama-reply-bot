package sqlite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// stubSeams restores the probe seams after the test.
func stubSeams(t *testing.T) {
	t.Helper()
	oldUID, oldMkdir, oldTemp, oldOpen := geteuid, mkdirAll, createTemp, openRW
	t.Cleanup(func() { geteuid, mkdirAll, createTemp, openRW = oldUID, oldMkdir, oldTemp, oldOpen })
}

func assertNotWritable(t *testing.T, err error, path string, uid int, cause error) {
	t.Helper()

	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, ErrStoreNotWritable) {
		t.Fatalf("error %v is not ErrStoreNotWritable", err)
	}
	if !errors.Is(err, cause) {
		t.Fatalf("error %v does not wrap %v", err, cause)
	}
	msg := err.Error()
	for _, want := range []string{
		path,
		fmt.Sprintf("uid %d", uid),
		"chown -R 10001:10001",
		`user: "0:0"`,
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message %q lacks %q", msg, want)
		}
	}
}

func TestEnsureWritableMapsDeniedErrors(t *testing.T) {
	denied := map[string]error{
		"permission": &fs.PathError{Op: "open", Path: "x", Err: syscall.EACCES},
		"read-only":  &fs.PathError{Op: "open", Path: "x", Err: syscall.EROFS},
	}
	causes := map[string]error{"permission": fs.ErrPermission, "read-only": syscall.EROFS}

	for name, injected := range denied {
		t.Run("mkdir/"+name, func(t *testing.T) {
			stubSeams(t)
			geteuid = func() int { return 4242 }
			mkdirAll = func(string, os.FileMode) error { return injected }
			path := filepath.Join(t.TempDir(), "db.sqlite")

			assertNotWritable(t, ensureWritable(path), path, 4242, causes[name])
		})

		t.Run("probe file/"+name, func(t *testing.T) {
			stubSeams(t)
			geteuid = func() int { return 4242 }
			createTemp = func(string, string) (*os.File, error) { return nil, injected }
			path := filepath.Join(t.TempDir(), "db.sqlite")

			assertNotWritable(t, ensureWritable(path), path, 4242, causes[name])
		})

		for _, suffix := range []string{"", "-wal", "-shm"} {
			t.Run("open "+suffix+"/"+name, func(t *testing.T) {
				stubSeams(t)
				geteuid = func() int { return 4242 }
				path := filepath.Join(t.TempDir(), "db.sqlite")
				openRW = func(n string) (*os.File, error) {
					if n == path+suffix {
						return nil, injected
					}

					return nil, fs.ErrNotExist
				}

				assertNotWritable(t, ensureWritable(path), path, 4242, causes[name])
			})
		}
	}
}

func TestEnsureWritableOtherErrorsAreNotTheTypedError(t *testing.T) {
	stubSeams(t)
	createTemp = func(string, string) (*os.File, error) { return nil, syscall.ENOSPC }

	err := ensureWritable(filepath.Join(t.TempDir(), "db.sqlite"))
	if err == nil || errors.Is(err, ErrStoreNotWritable) {
		t.Fatalf("expected a plain error, got %v", err)
	}
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("error %v lost its cause", err)
	}
}

func TestEnsureWritableCreatesMissingDirectoryAndLeavesNoProbe(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "data")
	path := filepath.Join(dir, "db.sqlite")

	if err := ensureWritable(path); err != nil {
		t.Fatalf("ensureWritable: %v", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("probe left files behind: %v", entries)
	}
}

func TestEnsureWritableOpensExistingStoreFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db.sqlite")
	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		if err := os.WriteFile(name, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := ensureWritable(path); err != nil {
		t.Fatalf("ensureWritable: %v", err)
	}
}

func TestOpenRefusesReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := filepath.Join(t.TempDir(), "ro")
	if err := os.Mkdir(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) }) //nolint:gosec // G302: restore so TempDir cleanup can remove it.
	path := filepath.Join(dir, "db.sqlite")

	store, err := Open(context.Background(), path, discardLogger())
	if err == nil {
		_ = store.Close()
		t.Fatal("expected an error")
	}
	assertNotWritable(t, err, path, os.Geteuid(), fs.ErrPermission)
}

func TestOpenRefusesReadOnlyDatabaseFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file permissions")
	}
	path := filepath.Join(t.TempDir(), "db.sqlite")
	if err := os.WriteFile(path, nil, 0o400); err != nil {
		t.Fatal(err)
	}

	store, err := Open(context.Background(), path, discardLogger())
	if err == nil {
		_ = store.Close()
		t.Fatal("expected an error")
	}
	assertNotWritable(t, err, path, os.Geteuid(), fs.ErrPermission)
}

func TestOpenWritableDirectoryStillWorks(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new", "db.sqlite")

	store, err := Open(context.Background(), path, discardLogger())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	_ = store.Close()
}

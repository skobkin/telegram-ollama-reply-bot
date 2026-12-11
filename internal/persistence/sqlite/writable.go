package sqlite

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// ErrStoreNotWritable reports that the process cannot write to the persistent
// store location: the directory or the database files deny it, or the
// filesystem is read-only. It is an operator-environment problem (wrong volume
// ownership), not a bug, so the caller stops the boot with the message and does
// not report it to Sentry.
var ErrStoreNotWritable = errors.New("persistent store is not writable")

// Seams for the writability probe; tests replace them to exercise the
// permission and read-only paths when the suite itself runs as root.
var (
	geteuid    = os.Geteuid
	mkdirAll   = os.MkdirAll
	createTemp = os.CreateTemp
	// The name is the operator-configured store path plus a fixed suffix.
	openRW = func(name string) (*os.File, error) { return os.OpenFile(name, os.O_RDWR, 0) } //nolint:gosec // G304: operator-configured store path.
)

// ensureWritable creates the store directory when needed and proves that the
// process can write in it: a temp file can be created and removed, and the
// database file with its WAL and shared-memory companions (when they already
// exist) open for writing. SQLite surfaces a read-only directory or file late
// and cryptically ("attempt to write a readonly database"), so this stops the
// boot early with a message that names the fix.
//
// REBASE(#231): the historyd role does not open SQLite, so it must not run this
// check (it belongs to the bot role only). Remove this note after the rebase.
func ensureWritable(path string) error {
	dir := filepath.Dir(path)

	if err := mkdirAll(dir, 0o750); err != nil {
		if isDenied(err) {
			return notWritable(path, err)
		}

		return fmt.Errorf("create persistent store directory: %w", err)
	}

	probe, err := createTemp(dir, ".write-probe-*")
	if err != nil {
		if isDenied(err) {
			return notWritable(path, err)
		}

		return fmt.Errorf("probe persistent store directory: %w", err)
	}
	probeName := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probeName)

	for _, name := range []string{path, path + "-wal", path + "-shm"} {
		f, err := openRW(name)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if isDenied(err) {
				return notWritable(path, err)
			}

			return fmt.Errorf("probe persistent store file: %w", err)
		}
		_ = f.Close()
	}

	return nil
}

func isDenied(err error) bool {
	return errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)
}

func notWritable(path string, cause error) error {
	return fmt.Errorf("%w: %s (running as uid %d): %w. Fix: run `chown -R 10001:10001` on the data volume or "+
		"bind-mount directory (named volume: `docker run --rm -v <volume>:/data alpine chown -R 10001:10001 /data`), "+
		"or keep running as root with `user: \"0:0\"` in Compose (the bot then logs a warning recommending the migration)",
		ErrStoreNotWritable, path, geteuid(), cause)
}

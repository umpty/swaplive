package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/umpty/swaplive/internal/ignore"
)

const (
	reserveName = "reserve"
	reserveSize = 1 << 20
	filePerm    = 0o600
	dirPerm     = 0o750
)

// IsFull reports whether err says that the disk or the quota is full.
func IsFull(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	temp := path + ".tmp"

	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode) //nolint:gosec // the path is built by swaplive from names it checked
	if err != nil {
		return fmt.Errorf("create %s: %w", filepath.Base(temp), err)
	}

	if err := writeSync(file, data); err != nil {
		ignore.Err(os.Remove(temp))

		return err
	}

	if err := os.Rename(temp, path); err != nil {
		ignore.Err(os.Remove(temp))

		return fmt.Errorf("replace %s: %w", filepath.Base(path), err)
	}

	return syncDir(filepath.Dir(path))
}

func writeSync(file *os.File, data []byte) error {
	_, err := file.Write(data)
	if err == nil {
		err = file.Sync()
	}

	if closeErr := file.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Base(file.Name()), err)
	}

	return nil
}

func syncDir(dir string) error {
	handle, err := os.Open(dir) //nolint:gosec // the path is built by swaplive from names it checked
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}

	err = handle.Sync()
	if closeErr := handle.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("sync %s: %w", dir, err)
	}

	return nil
}

func (s *Store) write(path string, data []byte, mode os.FileMode, emergency bool) error { //nolint:revive // it names the one question the caller answers
	err := writeAtomic(path, data, mode)
	if err != nil && emergency && IsFull(err) && s.freeReserve() {
		err = writeAtomic(path, data, mode)
		// The reserve is set aside again at once, before anything else can take the space it gave.
		ignore.Err(s.EnsureReserve())
	}

	return err
}

// EnsureReserve places a file of 1 MiB that only an emergency write may free.
func (s *Store) EnsureReserve() error {
	path := filepath.Join(s.root, reserveName)
	if _, err := os.Stat(path); err == nil {
		return nil
	}

	return writeAtomic(path, make([]byte, reserveSize), filePerm)
}

func (s *Store) freeReserve() bool {
	return os.Remove(filepath.Join(s.root, reserveName)) == nil
}

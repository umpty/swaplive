package state

import (
	"os"
	"path/filepath"
	"syscall"
)

func (s *Store) TakeReserveAway() bool { return s.freeReserve() }

// FillDisk makes every write fail for lack of room, as long as the reserve takes up its space.
func (s *Store) FillDisk() {
	s.put = func(path string, data []byte, mode os.FileMode) error {
		if _, err := os.Stat(filepath.Join(s.root, reserveName)); err == nil {
			return &os.PathError{Op: "write", Path: path, Err: syscall.ENOSPC}
		}

		return writeAtomic(path, data, mode)
	}
}

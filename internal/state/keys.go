package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const keysOurs = "# placed by swaplive"

// DropKeys takes the keys that belong to one application out of the list of those that may connect.
func (s *Store) DropKeys(app string) error {
	path := filepath.Join(s.root, "ship", ".ssh", "authorized_keys")

	data, err := os.ReadFile(path) //nolint:gosec // the path is built by swaplive
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}

	if !strings.HasPrefix(string(data), keysOurs) {
		return nil
	}

	var kept strings.Builder

	dropped := false

	for line := range strings.SplitAfterSeq(string(data), "\n") {
		if strings.Contains(line, " --app "+app+`",`) {
			dropped = true

			continue
		}

		kept.WriteString(line)
	}

	if !dropped {
		return nil
	}

	return s.replaceKeepingOwner(path, []byte(kept.String()))
}

// replaceKeepingOwner writes a file anew and gives it to the one it belonged to, who has to be able to read it.
func (s *Store) replaceKeepingOwner(path string, data []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("look at %s: %w", path, err)
	}

	temp := path + ".tmp"
	if writeErr := os.WriteFile(temp, data, filePerm); writeErr != nil {
		return fmt.Errorf("write %s: %w", temp, writeErr)
	}

	if owner, ok := info.Sys().(*syscall.Stat_t); ok {
		err = s.chown(temp, int(owner.Uid), int(owner.Gid))
	}

	if err == nil {
		err = os.Rename(temp, path)
	}

	if err != nil {
		return errors.Join(fmt.Errorf("replace %s: %w", path, err), os.Remove(temp))
	}

	return nil
}

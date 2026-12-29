package deploy

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strconv"
	"strings"

	"github.com/umpty/swaplive/internal/ignore"
)

const (
	maxEntries  = 200000
	maxTotal    = 4 << 30
	maxName     = 1024
	exeBits     = 0o111
	modeDir     = 0o755
	modeExec    = 0o755
	modeFile    = 0o644
	modePrivate = 0o700
	gib         = 30
)

func extract(src io.Reader, dir string, uid, gid int) error {
	if err := os.Mkdir(dir, modePrivate); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}

	defer func() { ignore.Err(root.Close()) }()

	if err := unpack(tar.NewReader(src), root); err != nil {
		return err
	}

	if _, err := io.Copy(io.Discard, src); err != nil {
		return fmt.Errorf("read the end of the commit: %w", err)
	}

	return chownTree(root, uid, gid)
}

func unpack(reader *tar.Reader, root *os.Root) error {
	var entries, total int64

	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}

		if err != nil {
			return fmt.Errorf("read the archive of the commit: %w", err)
		}

		entries++

		total += max(header.Size, 0)
		if entries > maxEntries || total > maxTotal {
			return failf("the commit has more than %d files or more than %d GiB", maxEntries, maxTotal>>gib)
		}

		if err := place(reader, root, header); err != nil {
			return err
		}
	}
}

func place(reader io.Reader, root *os.Root, header *tar.Header) error { //nolint:cyclop // one switch over the kinds of entries in an archive
	name := path.Clean(header.Name)

	switch header.Typeflag {
	case tar.TypeXGlobalHeader:
		return nil
	case tar.TypeDir, tar.TypeReg, tar.TypeSymlink:
	default:
		return failf("the commit holds an entry of a kind that is not allowed (type %q), only files, directories and symbolic links are", string(header.Typeflag))
	}

	if name == "." {
		return nil
	}

	if badName(name) {
		return failf("the commit holds a path that is not allowed: %s", clip(header.Name))
	}

	if parent := path.Dir(name); parent != "." {
		if err := root.MkdirAll(parent, modeDir); err != nil {
			return fmt.Errorf("create %s: %w", parent, err)
		}
	}

	switch header.Typeflag {
	case tar.TypeDir:
		return mkdir(root, name)
	case tar.TypeSymlink:
		return symlink(root, header.Linkname, name)
	default:
		return write(reader, root, name, header)
	}
}

func badName(name string) bool {
	return path.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") || strings.ContainsRune(name, 0) || len(name) > maxName
}

func clip(s string) string {
	const limit = 60

	if len(s) > limit {
		s = s[:limit] + "..."
	}

	return strconv.Quote(s)
}

func mkdir(root *os.Root, name string) error {
	if err := root.Mkdir(name, modeDir); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create %s: %w", name, err)
	}

	return nil
}

func symlink(root *os.Root, target, name string) error {
	if err := root.Symlink(target, name); err != nil {
		return fmt.Errorf("link %s: %w", name, err)
	}

	return nil
}

func write(reader io.Reader, root *os.Root, name string, header *tar.Header) error {
	mode := os.FileMode(modeFile)
	if header.Mode&exeBits != 0 {
		mode = modeExec
	}

	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}

	_, err = io.Copy(file, io.LimitReader(reader, header.Size))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}

	return nil
}

func chownTree(root *os.Root, uid, gid int) error {
	if uid < 0 && gid < 0 {
		return nil
	}

	err := fs.WalkDir(root.FS(), ".", func(name string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		return root.Lchown(name, uid, gid)
	})
	if err != nil {
		return fmt.Errorf("give the files to the user of the app: %w", err)
	}

	if err := root.Lchown(".", uid, gid); err != nil {
		return fmt.Errorf("give the directory of the code to the user of the app: %w", err)
	}

	return nil
}

func copyTree(from, to string, uid, gid int) error {
	source, err := os.OpenRoot(from)
	if err != nil {
		return fmt.Errorf("open %s: %w", from, err)
	}

	defer func() { ignore.Err(source.Close()) }()

	if mkErr := os.Mkdir(to, modePrivate); mkErr != nil {
		return fmt.Errorf("create %s: %w", to, mkErr)
	}

	target, err := os.OpenRoot(to)
	if err != nil {
		return fmt.Errorf("open %s: %w", to, err)
	}

	defer func() { ignore.Err(target.Close()) }()

	err = fs.WalkDir(source.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		return copyEntry(source, target, name, entry)
	})
	if err != nil {
		return fmt.Errorf("copy the code: %w", err)
	}

	return chownTree(target, uid, gid)
}

func copyEntry(source, target *os.Root, name string, entry fs.DirEntry) error {
	switch {
	case name == ".":
		return nil
	case entry.IsDir():
		return mkdir(target, name)
	case entry.Type()&fs.ModeSymlink != 0:
		link, err := source.Readlink(name)
		if err != nil {
			return fmt.Errorf("read link %s: %w", name, err)
		}

		return symlink(target, link, name)
	case entry.Type().IsRegular():
		return copyFile(source, target, name)
	default:
		return nil
	}
}

func copyFile(source, target *os.Root, name string) error {
	in, err := source.Open(name)
	if err != nil {
		return fmt.Errorf("open %s: %w", name, err)
	}

	defer func() { ignore.Err(in.Close()) }()

	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", name, err)
	}

	out, err := target.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode().Perm())
	if err != nil {
		return fmt.Errorf("create %s: %w", name, err)
	}

	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		return fmt.Errorf("copy %s: %w", name, err)
	}

	return nil
}

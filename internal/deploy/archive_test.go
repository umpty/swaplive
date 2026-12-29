package deploy_test

import (
	"archive/tar"
	"bytes"
	"io"

	"github.com/umpty/swaplive/internal/ignore"
)

func bytesReader(data []byte) io.Reader { return bytes.NewReader(data) }

func tarOf(files map[string]string) []byte {
	var buf bytes.Buffer

	writer := tar.NewWriter(&buf)

	for name, content := range files {
		ignore.Err(writer.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(content)), Typeflag: tar.TypeReg}))
		_ = ignore.Val(writer.Write([]byte(content)))
	}

	ignore.Err(writer.Close())

	return buf.Bytes()
}

func tarEntries(entries ...tar.Header) []byte {
	var buf bytes.Buffer

	writer := tar.NewWriter(&buf)

	for _, entry := range entries { //nolint:gocritic // the records are small and only read
		ignore.Err(writer.WriteHeader(&entry))
		if entry.Size > 0 {
			_ = ignore.Val(writer.Write(bytes.Repeat([]byte("x"), int(entry.Size))))
		}
	}

	ignore.Err(writer.Close())

	return buf.Bytes()
}

func tarMixed(files map[string]string, dirs []string, links map[string]string) []byte {
	var buf bytes.Buffer

	writer := tar.NewWriter(&buf)

	for _, dir := range dirs {
		ignore.Err(writer.WriteHeader(&tar.Header{Name: dir, Mode: 0o755, Typeflag: tar.TypeDir}))
	}

	for name, content := range files {
		ignore.Err(writer.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(content)), Typeflag: tar.TypeReg}))
		_ = ignore.Val(writer.Write([]byte(content)))
	}

	for name, target := range links {
		ignore.Err(writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeSymlink, Linkname: target}))
	}

	ignore.Err(writer.Close())

	return buf.Bytes()
}

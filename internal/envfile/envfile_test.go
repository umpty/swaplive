package envfile_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/umpty/swaplive/internal/envfile"
	"github.com/umpty/swaplive/internal/ignore"
)

func TestLoadAndEnviron(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	path := filepath.Join(t.TempDir(), "env.json")
	if err := os.WriteFile(path, []byte(`{"A":"1","MULTI":"x\ny \"q\" $HOME"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	values, err := envfile.Load(path)
	if err != nil || values["MULTI"] != "x\ny \"q\" $HOME" {
		t.Fatalf("Load = %v, %v", values, err)
	}

	got := envfile.Environ([]string{"A=old", "B=2"}, values)
	if len(got) != 3 || got[0] != "A=1" || got[1] != "B=2" {
		t.Errorf("Environ = %q", got)
	}

	if none, err := envfile.Load(""); err != nil || len(none) != 0 {
		t.Errorf("Load of nothing = %v, %v", none, err)
	}

	for name, content := range map[string]string{"bad.json": "{", "list.json": "[]"} {
		bad := filepath.Join(t.TempDir(), name)
		ignore.Err(os.WriteFile(bad, []byte(content), 0o600))

		if _, err := envfile.Load(bad); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}

	if _, err := envfile.Load(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("a missing file was accepted")
	}
}

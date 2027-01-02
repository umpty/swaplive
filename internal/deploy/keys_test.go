package deploy_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/swaplive/internal/ignore"
)

func TestTheKeysOfARemovedAppGoWithIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.addApp("shop2", "shop2.test")

	path := filepath.Join(w.store.Root(), "ship", ".ssh", "authorized_keys")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	lines := "# placed by swaplive, keys are added below by swaplive install\n" +
		`command="/usr/local/bin/swaplive shell --root /var/lib/swaplive",restrict ssh-ed25519 AAAA all` + "\n" +
		`command="/usr/local/bin/swaplive shell --root /var/lib/swaplive --app shop",restrict ssh-ed25519 BBBB of-shop` + "\n" +
		`command="/usr/local/bin/swaplive shell --root /var/lib/swaplive --app shop2",restrict ssh-ed25519 CCCC of-shop2` + "\n"
	if err := os.WriteFile(path, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := w.engine.RemoveApp(context.Background(), "shop", "shop", &recorder{}, false); err != nil {
		t.Fatal(err)
	}

	left := string(ignore.Val(os.ReadFile(path))) //nolint:gosec // a test that reads its own files
	if strings.Contains(left, "of-shop\n") {
		t.Errorf("the key of the removed app is still there:\n%s", left)
	}

	for _, keep := range []string{"# placed by swaplive", "AAAA all", "CCCC of-shop2"} {
		if !strings.Contains(left, keep) {
			t.Errorf("%q is gone:\n%s", keep, left)
		}
	}

	if info := ignore.Val(os.Stat(path)); info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", info.Mode())
	}
}

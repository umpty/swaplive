package install_test

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/install"
	"github.com/umpty/swaplive/internal/state"
)

func TestAddingAKeyThatIsThereWithOtherRightsSaysThatNothingChanged(t *testing.T) {
	t.Parallel()

	me, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}

	o := options(t)
	o.ShipUser = me.Username
	ignore.Err(install.LayoutFor(&o))
	ignore.Err(install.SaveConfigFor(&o))
	ignore.Err(state.Open(o.Root, nil).AddApp(&state.App{Name: shopName, User: "sl-shop", UID: -1, GID: -1}))

	path := filepath.Join(o.Root, "ship", ".ssh", "authorized_keys")

	if addErr := install.AddKeysTo(o.Root, []string{key}, ""); addErr != nil {
		t.Fatal(addErr)
	}

	if againErr := install.AddKeysTo(o.Root, []string{key}, ""); againErr != nil {
		t.Errorf("the same key with the same rights again: %v", againErr)
	}

	err = install.AddKeysTo(o.Root, []string{key}, shopName)
	if !errors.Is(err, install.ErrInstall) || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("a key that is there for all, added for one app: %v", err)
	}

	if data := ignore.Val(os.ReadFile(path)); strings.Contains(string(data), "--app") { //nolint:gosec // a test that reads its own files
		t.Errorf("the file changed:\n%s", data)
	}
}

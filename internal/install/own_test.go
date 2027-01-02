package install_test

import (
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"testing"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/install"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/state"
)

func TestAUserThatSwapliveDidNotMakeIsNeverTaken(t *testing.T) {
	t.Parallel()

	o := options(t)
	ignore.Err(install.LayoutFor(&o))
	ignore.Err(install.SaveConfigFor(&o))

	theirs := func(string) (*user.User, error) {
		return &user.User{Uid: "1000", Gid: "1000", Username: shipName, Name: "A person"}, nil
	}

	if err := install.ShipUserFor(&o, theirs); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a user that was there before was taken: %v", err)
	}

	ours := func(string) (*user.User, error) {
		return &user.User{Uid: "999", Gid: "999", Username: shipName, Name: "placed by swaplive"}, nil
	}

	if err := install.ShipUserFor(&o, ours); err != nil {
		t.Errorf("our own user was refused: %v", err)
	}
}

func place(t *testing.T, path string) string {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestRemovingSwapliveLeavesWhatItDidNotPlaceAndKeepsAllData(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	root := filepath.Join(base, "root")
	store := state.Open(root, nil)

	for _, name := range []string{shopName, "broken"} {
		if err := store.AddApp(&state.App{Name: name, User: "sl-" + name, UID: -1, GID: -1}); err != nil {
			t.Fatal(err)
		}

		place(t, filepath.Join(store.DataDir(name), "customers.db"))
	}

	ignore.Err(os.WriteFile(filepath.Join(store.AppDir("broken"), "app.json"), nil, 0o600))

	earlier := place(t, filepath.Join(root, "removed", "old-1", "customers.db"))
	foreignFile := place(t, filepath.Join(root, "notes.txt"))
	foreignApp := place(t, filepath.Join(root, "apps", "manual", "data", "file"))
	neighbour := place(t, filepath.Join(base, "run", "other.sock"))
	config := server.Config{Root: root, Socket: filepath.Join(base, "run", "control.sock")}

	if err := install.RemoveAllOfRoot(root, &config, false, io.Discard); err != nil {
		t.Fatal(err)
	}

	for what, path := range map[string]string{"a file of somebody else": foreignFile, "a directory of somebody else": foreignApp, "a neighbour of the socket": neighbour} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s is gone: %v", what, err)
		}
	}

	for _, name := range []string{shopName, "broken"} {
		if kept := ignore.Val(filepath.Glob(filepath.Join(base, "swaplive-kept-*", name, "customers.db"))); len(kept) != 1 {
			t.Errorf("the data of %s was not kept", name)
		}

		if _, err := os.Stat(store.AppDir(name)); err == nil {
			t.Errorf("%s is still there", name)
		}
	}

	if kept := ignore.Val(filepath.Glob(filepath.Join(base, "swaplive-kept-*", "removed", "old-1", "customers.db"))); len(kept) != 1 {
		t.Errorf("the copy kept of an app removed earlier is gone (it was at %s)", earlier)
	}
}

func TestASocketThatIsThereAlreadyIsOnlyUsedWhenItIsOurs(t *testing.T) {
	t.Parallel()

	o := options(t)
	o.Socket = place(t, filepath.Join(t.TempDir(), "other.sock"))

	if err := install.CheckSocketFor(&o, nil); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a path of somebody else was taken for the socket: %v", err)
	}

	if err := install.CheckSocketFor(&o, &server.Config{Socket: o.Socket}); err != nil {
		t.Errorf("our own socket of the installation before was refused: %v", err)
	}

	o.Socket = filepath.Join(t.TempDir(), "new.sock")
	if err := install.CheckSocketFor(&o, nil); err != nil {
		t.Errorf("a path that is free was refused: %v", err)
	}
}

func TestASocketThatOurOwnUnitNamesIsOursAlsoWithoutAConfiguration(t *testing.T) {
	t.Parallel()

	o := options(t)
	o.Socket = place(t, filepath.Join(t.TempDir(), "control.sock"))
	unit := filepath.Join(o.UnitDir, "swaplive.socket")

	if err := os.WriteFile(unit, []byte(install.SocketUnitText(&o)), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := install.CheckSocketFor(&o, nil); err != nil {
		t.Errorf("the socket that our unit names was refused: %v", err)
	}

	if err := os.WriteFile(unit, []byte("[Socket]\nListenStream="+o.Socket+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := install.CheckSocketFor(&o, nil); !errors.Is(err, install.ErrInstall) {
		t.Errorf("a unit of somebody else made the socket ours: %v", err)
	}
}

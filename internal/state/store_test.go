package state_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/state"
)

const shopName = "shop"

func newStore(t *testing.T) *state.Store {
	t.Helper()

	store := state.Open(t.TempDir(), nil)
	if err := store.AddApp(&state.App{Name: shopName, User: "sl-shop", UID: -1, GID: -1, Domains: []string{"shop.test"}}); err != nil {
		t.Fatalf("AddApp: %v", err)
	}

	return store
}

func TestValidName(t *testing.T) {
	t.Parallel()

	for _, name := range []string{shopName, "a", "my-app-2"} {
		if err := state.ValidName(name); err != nil {
			t.Errorf("%q: %v", name, err)
		}
	}

	for _, name := range []string{"", "Shop", "1shop", "shop-", "-shop", "sh op", "shop.git", "../x", "shop/x", strings.Repeat("a", 25), "sh\x00op"} {
		if err := state.ValidName(name); !errors.Is(err, state.ErrName) {
			t.Errorf("%q was accepted", name)
		}
	}
}

func TestAddAppNeverTakesOverADirectory(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	if err := store.AddApp(&state.App{Name: shopName}); !errors.Is(err, state.ErrExists) {
		t.Errorf("second AddApp: %v", err)
	}

	foreign := filepath.Join(store.Root(), "apps", "mine")
	ignore.Err(os.MkdirAll(foreign, 0o755))                                      //nolint:gosec // a test that makes its own files in its own directory
	ignore.Err(os.WriteFile(filepath.Join(foreign, "keep"), []byte("x"), 0o644)) //nolint:gosec // a test that makes its own files in its own directory

	if err := store.AddApp(&state.App{Name: "mine"}); !errors.Is(err, state.ErrExists) {
		t.Errorf("AddApp over a foreign directory: %v", err)
	}

	if err := store.RemoveApp("mine"); !errors.Is(err, state.ErrNotOurs) {
		t.Errorf("RemoveApp of a foreign directory: %v", err)
	}

	if _, err := os.Stat(filepath.Join(foreign, "keep")); err != nil {
		t.Errorf("foreign file is gone: %v", err)
	}

	apps, err := store.Apps()
	if err != nil || len(apps) != 1 || apps[0].Name != shopName {
		t.Errorf("Apps = %v, %v: a foreign directory is not an app", apps, err)
	}

	if _, err := store.App("nope"); !errors.Is(err, state.ErrNoApp) {
		t.Errorf("App(nope): %v", err)
	}
}

func TestReleasesAreNumberedAndRemovedOnlyWhenMarked(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	store := newStore(t)

	for i := 1; i <= 3; i++ {
		release := state.Release{Rev: "abc", Created: time.Now()}
		if err := store.NewRelease(shopName, &release); err != nil || release.N != i || release.Status != state.Building {
			t.Fatalf("NewRelease %d = %+v, %v", i, release, err)
		}
	}

	if err := store.RemoveRelease(shopName, 2); err != nil {
		t.Fatalf("RemoveRelease: %v", err)
	}

	releases, err := store.Releases(shopName)
	if err != nil || len(releases) != 2 || releases[0].N != 1 || releases[1].N != 3 {
		t.Errorf("Releases = %v, %v", releases, err)
	}

	stray := filepath.Join(store.AppDir(shopName), "releases", "9")
	ignore.Err(os.MkdirAll(stray, 0o755)) //nolint:gosec // a test that makes its own files in its own directory

	if err := store.RemoveRelease(shopName, 9); !errors.Is(err, state.ErrNotOurs) {
		t.Errorf("RemoveRelease of an unmarked directory: %v", err)
	}

	if err := store.RemoveRelease(shopName, 0); !errors.Is(err, state.ErrNoRel) {
		t.Errorf("RemoveRelease 0: %v", err)
	}

	if _, err := store.Release(shopName, 77); !errors.Is(err, state.ErrNoRel) {
		t.Errorf("Release 77: %v", err)
	}
}

func TestSettingsAreKeptPrivate(t *testing.T) {
	t.Parallel()

	store := newStore(t)

	if values, err := store.Settings(shopName); err != nil || len(values) != 0 {
		t.Fatalf("Settings = %v, %v", values, err)
	}

	if err := store.SaveSettings(shopName, map[string]string{"A": "1"}); err != nil {
		t.Fatal(err)
	}

	release := state.Release{}
	ignore.Err(store.NewRelease(shopName, &release))
	if err := store.WriteEnv(shopName, release.N, map[string]string{"A": "1"}); err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{filepath.Join(store.AppDir(shopName), "settings.json"), store.EnvPath(shopName, release.N)} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s: %v %v", path, info, err)
		}
	}
}

func TestReserveIsFreedByAnEmergencyWrite(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	if err := store.EnsureReserve(); err != nil {
		t.Fatal(err)
	}

	if err := store.EnsureReserve(); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(filepath.Join(store.Root(), "reserve"))
	if err != nil || info.Size() != 1<<20 {
		t.Errorf("reserve: %v %v", info, err)
	}

	if !state.IsFull(syscall.ENOSPC) || state.IsFull(os.ErrNotExist) {
		t.Error("IsFull is wrong")
	}
}

func TestTheReserveCanBeFreedAndSetAsideAgain(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	ignore.Err(store.EnsureReserve())

	if !store.TakeReserveAway() {
		t.Fatal("the reserve was not freed")
	}

	if _, err := os.Stat(filepath.Join(store.Root(), "reserve")); err == nil {
		t.Error("the reserve is still there after it was freed")
	}

	if store.TakeReserveAway() {
		t.Error("a reserve that is gone was freed again")
	}

	if err := store.EnsureReserve(); err != nil {
		t.Fatal(err)
	}

	if info, err := os.Stat(filepath.Join(store.Root(), "reserve")); err != nil || info.Size() < 64<<10 {
		t.Errorf("reserve: %v %v", info, err)
	}
}

func TestOnAFullDiskOnlyAnEmergencyWriteMayUseTheReserve(t *testing.T) {
	t.Parallel()

	store := newStore(t)
	ignore.Err(store.EnsureReserve())
	store.FillDisk()

	app := ignore.Val(store.App(shopName))
	reserve := filepath.Join(store.Root(), "reserve")

	if err := store.SaveApp(&app, false); !state.IsFull(err) {
		t.Errorf("an ordinary write on a full disk: %v", err)
	}

	if _, err := os.Stat(reserve); err != nil {
		t.Error("an ordinary write used the reserve")
	}

	if err := store.SaveApp(&app, true); err != nil {
		t.Errorf("the emergency write did not get room: %v", err)
	}

	if _, err := os.Stat(reserve); err == nil {
		t.Error("the reserve was not freed")
	}
}

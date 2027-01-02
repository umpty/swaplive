package deploy_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/state"
)

const subFile = "sub/a.txt"

func linkedCommit(version string) []byte {
	return tarMixed(map[string]string{
		"ship.toml":   "start = \"" + runnertest.StartCommand() + "\"\ncheck_timeout = 30\ndrain = 2\n",
		"version.txt": version + "\n", "mode.txt": "ok\n", subFile: "inside",
	}, []string{"sub/", "empty/"}, map[string]string{"link": subFile, "dangling": "../../outside"})
}

func TestSettingsReleaseCopiesDirectoriesAndLinksAsTheyAre(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(linkedCommit("v1"), "1234567"); err != nil {
		t.Fatalf("push: %v", err)
	}

	value := "1"
	if err := w.engine.Change(context.Background(), "shop", "ONE", &value, "swaplive", &recorder{}); err != nil {
		t.Fatalf("set: %v", err)
	}

	app := ignore.Val(w.store.App("shop"))
	src := w.store.SrcDir("shop", app.Live.N)

	if target := ignore.Val(os.Readlink(filepath.Join(src, "link"))); target != subFile {
		t.Errorf("link = %q", target)
	}

	if target := ignore.Val(os.Readlink(filepath.Join(src, "dangling"))); target != "../../outside" {
		t.Errorf("dangling link = %q", target)
	}

	if data := ignore.Val(os.ReadFile(filepath.Join(src, "sub", "a.txt"))); string(data) != "inside" { //nolint:gosec // a test that reads its own files
		t.Errorf("file = %q", data)
	}

	if info, err := os.Stat(filepath.Join(src, "empty")); err != nil || !info.IsDir() {
		t.Errorf("empty directory: %v", err)
	}
}

func TestBackToAReleaseThatNoLongerStartsLeavesTheLiveOneAlone(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	for _, version := range []string{"v1", "v2"} {
		if _, err := w.push(runnertest.Commit(version, good), "abcdefg"); err != nil {
			t.Fatalf("push: %v", err)
		}
	}

	mode := filepath.Join(w.store.SrcDir("shop", 1), "mode.txt")
	if err := os.WriteFile(mode, []byte("exit\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := w.engine.Back(context.Background(), "shop", 0, false, "swaplive", &recorder{})
	if err == nil || !strings.Contains(err.Error(), "could not go back to release 1") || !strings.Contains(err.Error(), "release 2 still serves") {
		t.Fatalf("error = %v", err)
	}

	w.serves("v2")

	units := ignore.Val(w.run.Units(context.Background(), "swaplive-shop."))
	if len(units) != 1 {
		t.Errorf("units = %v", units)
	}
}

func TestBackWithOnlyOneReleaseSaysThereIsNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	if err := w.engine.Back(context.Background(), "shop", 0, false, "swaplive", &recorder{}); err == nil || !strings.Contains(err.Error(), "no earlier release") {
		t.Errorf("error = %v", err)
	}

	if _, err := w.engine.ListSettings("nope"); err == nil {
		t.Error("settings of an unknown app")
	}

	if _, err := w.engine.Logs(context.Background(), "nope", 5); err == nil {
		t.Error("logs of an unknown app")
	}
}

func TestListShowsAgesInWords(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	for i, age := range []time.Duration{50 * 24 * time.Hour, 5 * time.Hour, 20 * time.Minute, 30 * time.Second} {
		if _, err := w.push(runnertest.Commit("v"+string(rune('1'+i)), good), "abcdefg"); err != nil {
			t.Fatal(err)
		}

		release := ignore.Val(w.store.Release("shop", i+1))
		release.Created = time.Now().Add(-age)
		ignore.Err(w.store.SaveRelease("shop", &release))
	}

	list := ignore.Val(w.engine.Releases("shop", false))
	for _, want := range []string{"50 days", "5 hours", "20 min", "now"} {
		if !strings.Contains(list, want) {
			t.Errorf("list lacks %q:\n%s", want, list)
		}
	}
}

func TestReconcileStopsStraysAndFixesStatuses(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	for _, version := range []string{"v1", "v2"} {
		if _, err := w.push(runnertest.Commit(version, good), "abcdefg"); err != nil {
			t.Fatal(err)
		}
	}

	dir := t.TempDir()
	stray := runner.Job{Unit: "swaplive-shop.99-1", Dir: dir, Command: "sleep 30"}

	if err := w.run.Start(context.Background(), stray); err != nil {
		t.Fatal(err)
	}

	first := ignore.Val(w.store.Release("shop", 1))
	first.Status = state.Live

	ignore.Err(w.store.SaveRelease("shop", &first))

	second := ignore.Val(w.store.Release("shop", 2))
	second.Status = state.Ready

	ignore.Err(w.store.SaveRelease("shop", &second))

	w.engine.Reconcile(context.Background())

	if w.run.Active(context.Background(), stray.Unit) {
		t.Error("a unit that belongs to no release was left running")
	}

	if got := ignore.Val(w.store.Release("shop", 1)).Status; got != state.Old {
		t.Errorf("release 1 is %s, want old", got)
	}

	if got := ignore.Val(w.store.Release("shop", 2)).Status; got != state.Live {
		t.Errorf("release 2 is %s, want live", got)
	}

	w.serves("v2")
}

func TestARunningBuildIsStoppedWhenTheChangeIsCancelled(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)

	defer cancel()

	err := w.engine.Deploy(ctx, "shop", deployRequest(runnertest.Commit("v1", good, `build = "sleep 20"`)), &recorder{})
	if err == nil {
		t.Fatal("a cancelled build went live")
	}

	if releases := ignore.Val(w.store.Releases("shop")); len(releases) != 0 {
		t.Errorf("a cancelled release is still on disk: %v", releases)
	}
}

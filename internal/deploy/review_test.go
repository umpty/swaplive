package deploy_test

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/certstate"
	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/runner/runnertest"
)

func TestAMigrationThatRanIsRememberedWhenThePushFails(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	for _, version := range []string{"v1", "v2"} {
		if _, err := w.push(runnertest.Commit(version, good), "abcdefg"); err != nil {
			t.Fatal(err)
		}
	}

	_, err := w.push(runnertest.Commit("v3", "exit", `migrate = "true"`), "bcdefgh")
	if err == nil || !strings.Contains(err.Error(), "migration step did run") {
		t.Fatalf("the failure does not say that the migration ran: %v", err)
	}

	err = w.engine.Back(context.Background(), "shop", 0, false, "swaplive", &recorder{})
	if err == nil || !strings.Contains(err.Error(), "anyway") || !strings.Contains(err.Error(), "data does not go back") {
		t.Fatalf("back after a failed migrating push: %v", err)
	}

	w.serves("v2")
}

func TestBackBringsTheSettingsBackToo(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	good1, bad := "the good value", "the wrong value"
	ctx := context.Background()

	for _, value := range []*string{&good1, &bad} {
		if err := w.engine.Change(ctx, "shop", "API_KEY", value, "swaplive", &recorder{}); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.engine.Back(ctx, "shop", 0, false, "swaplive", &recorder{}); err != nil {
		t.Fatal(err)
	}

	if got := ignore.Val(w.store.Settings("shop"))["API_KEY"]; got != good1 {
		t.Errorf("settings after back: %q, want the value of the release that is live", got)
	}

	if _, err := w.push(runnertest.Commit("v2", good), "bcdefgh"); err != nil {
		t.Fatal(err)
	}

	if _, body := w.get(shopHost, "/env?name=API_KEY"); body != good1 {
		t.Errorf("a push after back brought a setting back: %q", body)
	}
}

func TestEveryValueThatWasASecretIsHidden(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	old, now := "first secret value", "second secret value"
	for _, value := range []*string{&old, &now} {
		if err := w.engine.Change(context.Background(), "shop", "TOKEN", value, "swaplive", &recorder{}); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.engine.Change(context.Background(), "shop", "TOKEN", nil, "swaplive", &recorder{}); err != nil {
		t.Fatal(err)
	}

	if got := w.engine.Hide("shop", "log: "+old+" and "+now); strings.Contains(got, "secret value") {
		t.Errorf("a value that was a secret shows: %q", got)
	}
}

func TestTheBuildHasNoSettingsInSight(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	value := "x-value"

	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	if err := w.engine.Change(context.Background(), "shop", "K", &value, "swaplive", &recorder{}); err != nil {
		t.Fatal(err)
	}

	if _, err := w.push(runnertest.Commit("v2", good, `build = "test ! -e ../env.json"`), "bcdefgh"); err != nil {
		t.Fatalf("the settings of the release lay next to the code during the build: %v", err)
	}
}

func TestOneDamagedAppDoesNotTurnTheOthersOff(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.addApp("other", "other.test")

	if err := os.WriteFile(filepath.Join(w.store.AppDir("shop"), "app.json"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	apps, err := w.store.Apps()
	if len(apps) != 1 || apps[0].Name != "other" || err == nil || !strings.Contains(err.Error(), "shop") {
		t.Fatalf("Apps = %v, %v: want the healthy one and an error that names the damaged one", apps, err)
	}

	list := ignore.Val(w.engine.ListApps())
	if !strings.Contains(list, "other") || !strings.Contains(list, "damaged") || !strings.Contains(list, "shop") {
		t.Errorf("the list hides the damage:\n%s", list)
	}
}

func TestALostReleaseIsStartedAgainAndTheListsSayWhatIsTrue(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	app := ignore.Val(w.store.App("shop"))
	ignore.Err(w.run.Stop(context.Background(), app.Live.Unit))

	list := ignore.Val(w.engine.ListApps())
	if !strings.Contains(list, "not running") {
		t.Errorf("the list of apps says the lost release runs:\n%s", list)
	}

	if !strings.Contains(ignore.Val(w.engine.Releases("shop", false)), "not running") {
		t.Error("the list of releases says the lost release runs")
	}

	w.engine.Revive(context.Background())
	w.serves("v1")
}

func TestTheLiveReleaseCanBeStartedWithBackWhenItDoesNotRun(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	app := ignore.Val(w.store.App("shop"))
	ignore.Err(w.run.Stop(context.Background(), app.Live.Unit))

	if err := w.engine.Back(context.Background(), "shop", app.Live.N, false, "swaplive", &recorder{}); err != nil {
		t.Fatalf("back to the live number while it does not run: %v", err)
	}

	w.serves("v1")
}

func TestARemovedAppKeepsACopyOfItsDataUnlessToldOtherwise(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	ignore.Err(os.WriteFile(filepath.Join(w.store.DataDir("shop"), "customers.db"), []byte("rows"), 0o600))

	if err := w.engine.RemoveApp(context.Background(), "shop", "shop", &recorder{}, false); err != nil {
		t.Fatal(err)
	}

	kept := ignore.Val(filepath.Glob(filepath.Join(w.store.Root(), "removed", "shop-*", "customers.db")))
	if len(kept) != 1 {
		t.Errorf("the data was not kept: %v", kept)
	}

	w.addApp("other", "other.test")
	ignore.Err(os.WriteFile(filepath.Join(w.store.DataDir("other"), "x.db"), []byte("rows"), 0o600))

	if err := w.engine.RemoveApp(context.Background(), "other", "other", &recorder{}, true); err != nil {
		t.Fatal(err)
	}

	if left := ignore.Val(filepath.Glob(filepath.Join(w.store.Root(), "removed", "other-*"))); len(left) != 0 {
		t.Errorf("data was kept although it was to be deleted: %v", left)
	}
}

func TestTheLiveReleaseIsNeverPruned(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.engine.Keep = 1

	for _, version := range []string{"v1", "v2", "v3"} {
		if _, err := w.push(runnertest.Commit(version, good), "abcdefg"); err != nil {
			t.Fatal(err)
		}
	}

	if err := w.engine.Back(context.Background(), "shop", 2, false, "swaplive", &recorder{}); err == nil {
		t.Skip("release 2 was kept")
	}

	w.serves("v3")

	app := ignore.Val(w.store.App("shop"))
	if _, err := w.store.Release("shop", app.Live.N); err != nil {
		t.Errorf("the live release was pruned: %v", err)
	}
}

func TestUnsettingASettingTakesItAway(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	value := "present"

	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ignore.Err(w.engine.Change(ctx, "shop", "GONE", &value, "swaplive", &recorder{}))
	ignore.Err(w.engine.Change(ctx, "shop", "GONE", nil, "swaplive", &recorder{}))

	if _, body := w.get(shopHost, "/env?name=GONE"); body != "" {
		t.Errorf("an unset setting is still there: %q", body)
	}
}

func TestAReleaseThatDoesNotComeBackIsTriedWithGrowingPausesAndAnswers503(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	app := ignore.Val(w.store.App("shop"))
	ignore.Err(w.run.Stop(context.Background(), app.Live.Unit))
	ignore.Err(os.WriteFile(filepath.Join(w.store.SrcDir("shop", app.Live.N), "mode.txt"), []byte("exit\n"), 0o600))

	w.engine.Revive(context.Background())

	if code, _ := w.get(shopHost, "/"); code != http.StatusServiceUnavailable {
		t.Errorf("a release that is down answers %d, not 503", code)
	}

	units := len(ignore.Val(w.run.Units(context.Background(), "swaplive-shop.")))
	w.engine.Revive(context.Background())

	if len(ignore.Val(w.run.Units(context.Background(), "swaplive-shop."))) != units {
		t.Error("a second try came at once, without the pause")
	}

	ignore.Err(os.WriteFile(filepath.Join(w.store.SrcDir("shop", app.Live.N), "mode.txt"), []byte("ok\n"), 0o600))

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	w.engine.Watch(ctx, 20*time.Millisecond)
	w.serves("v1")
}

func TestTwoProcessesDoNotChangeOneAppAtOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	other := deploy.New(w.store, w.run, w.router, "/bin/true")
	gate := filepath.Join(t.TempDir(), "gate")
	done := make(chan error, 1)

	go func() {
		_, err := w.push(runnertest.Commit("v1", good, `build = "while [ ! -f `+gate+` ]; do sleep 0.05; done"`), "abcdefg")
		done <- err
	}()

	for len(ignore.Val(w.store.Releases("shop"))) < 1 {
		time.Sleep(20 * time.Millisecond)
	}

	err := other.Deploy(context.Background(), "shop", deployRequest(runnertest.Commit("v2", good)), &recorder{})
	if err == nil || !strings.Contains(err.Error(), "another process") {
		t.Errorf("a second process changed the app at the same time: %v", err)
	}

	ignore.Err(os.WriteFile(gate, nil, 0o600))

	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestTheRepositoryBelongsToTheUserThatReceivesPushes(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.engine.Ship = deploy.Ship{UID: os.Getuid(), GID: os.Getgid(), Socket: "/run/x"}
	w.addApp("other", "other.test")

	hook := ignore.Val(os.ReadFile(filepath.Join(w.store.RepoDir("other"), "hooks", "pre-receive")))
	if !strings.Contains(string(hook), "--socket '/run/x'") || !strings.Contains(string(hook), "placed by swaplive") {
		t.Errorf("hook:\n%s", hook)
	}
}

func TestTheListShowsWhyACertificateFails(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	book := certstate.Open(filepath.Join(w.store.Root(), "certstate.json"), time.Now)
	ignore.Err(book.Failed(shopHost, "the name does not lead here\nyet"))

	list := ignore.Val(w.engine.ListApps())
	if !strings.Contains(list, "shop.test: certificate failing (1 tries)") || !strings.Contains(list, "the name does not lead here") {
		t.Errorf("list:\n%s", list)
	}

	ignore.Err(book.Obtained(shopHost))

	if list := ignore.Val(w.engine.ListApps()); !strings.Contains(list, "certificate ok") {
		t.Errorf("list after success:\n%s", list)
	}
}

func TestHowManyReleasesAreKeptIsASettingOfTheRepository(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	for _, version := range []string{"v1", "v2", "v3", "v4"} {
		if _, err := w.push(runnertest.Commit(version, good, "keep = 3"), "abcdefg"); err != nil {
			t.Fatal(err)
		}
	}

	if got := len(ignore.Val(w.store.Releases("shop"))); got != 3 {
		t.Errorf("%d releases kept, want 3", got)
	}
}

func TestTheDomainsOfAnAppCanBeChanged(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.addApp("other", "other.test")

	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	if err := w.engine.SetDomains("shop", []string{shopHost, "www.shop.test"}, &recorder{}); err != nil {
		t.Fatal(err)
	}

	if code, body := w.get("www.shop.test", "/"); code != http.StatusOK || body != "v1" {
		t.Errorf("the new name answers %d %q", code, body)
	}

	if err := w.engine.SetDomains("shop", []string{"other.test"}, &recorder{}); err == nil {
		t.Error("a domain of another app was taken")
	}

	if err := w.engine.SetDomains("shop", []string{"Bad Name"}, &recorder{}); err == nil {
		t.Error("a bad name was taken")
	}

	if code, _ := w.get(shopHost, "/"); code != http.StatusOK {
		t.Error("a refused change took the old name away")
	}
}

func TestTheBuildSeesOnlyTheSettingsThatAreMarkedForIt(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	token, other := "abc-token", "def-other"

	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ignore.Err(w.engine.Change(ctx, "shop", "NPM_TOKEN", &token, "swaplive", &recorder{}))
	ignore.Err(w.engine.Change(ctx, "shop", "DB_PASSWORD", &other, "swaplive", &recorder{}))

	build := `build = "test \"$NPM_TOKEN\" = abc-token && test -z \"$DB_PASSWORD\" && test -e ../build-env.json"` + "\nbuild_env = [\"NPM_TOKEN\"]"
	if rep, err := w.push(runnertest.Commit("v2", good, build), "bcdefgh"); err != nil {
		t.Fatalf("the build did not see the marked setting, or saw another: %v\n%s", err, rep.text())
	}

	app := ignore.Val(w.store.App("shop"))
	if _, err := os.Stat(filepath.Join(w.store.ReleaseDir("shop", app.Live.N), "build-env.json")); err == nil {
		t.Error("the settings for the build stay on disk after the build")
	}

	if _, err := w.push(runnertest.Commit("v3", good, `build = "test -z \"$NPM_TOKEN\""`), "cdefghi"); err != nil {
		t.Errorf("a build that marked nothing saw a setting: %v", err)
	}
}

func TestAfterAnUpdateTheNewProcessLeavesDrainingReleasesToTheOldOne(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	draining := runner.Job{Unit: "swaplive-shop.0-1", Dir: t.TempDir(), Command: sleeper}
	if err := w.run.Start(context.Background(), draining); err != nil {
		t.Fatal(err)
	}

	heir := deploy.New(w.store, w.run, proxy.NewRouter(), "/bin/true")
	heir.Heir = func() bool { return true }
	heir.Reconcile(context.Background())

	if !w.run.Active(context.Background(), draining.Unit) {
		t.Error("the new process stopped a release that the old one was still finishing")
	}
}

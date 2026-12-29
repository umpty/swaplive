package deploy_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/state"
)

const shipFile = "ship.toml"

const (
	good = "ok"
	hang = "hang"
)

func TestDeployPutsTheFirstReleaseLive(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	rep, err := w.push(runnertest.Commit("v1", good), "1111111111111111")
	if err != nil {
		t.Fatalf("push: %v\n%s", err, rep.text())
	}

	w.serves("v1")

	for _, want := range []string{"receiving 1111111 as release 1", "started on trial, GET /health 200", "switched. 0 requests failed so far. First release"} {
		if !strings.Contains(rep.text(), want) {
			t.Errorf("output lacks %q:\n%s", want, rep.text())
		}
	}
}

func TestBrokenVersionsNeverGoLive(t *testing.T) {
	t.Parallel()

	for _, mode := range []string{"exit", "500", hang, "flap"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)
			if _, err := w.push(runnertest.Commit("v1", good), "aaaaaaa"); err != nil {
				t.Fatalf("first push: %v", err)
			}

			rep, err := w.push(runnertest.Commit("v2", mode), "bbbbbbb")

			var failure *deploy.UserError
			if !errors.As(err, &failure) || !strings.Contains(failure.Msg, "release 1 still serves") {
				t.Fatalf("error = %v, want a failure that says release 1 still serves\n%s", err, rep.text())
			}

			w.serves("v1")

			units := ignore.Val(w.run.Units(context.Background(), "swaplive-shop."))
			if len(units) != 1 {
				t.Errorf("units = %v, want only the live one", units)
			}

			releases := ignore.Val(w.store.Releases("shop"))
			if len(releases) != 1 {
				t.Errorf("releases on disk = %d, want 1: the failed one is removed", len(releases))
			}
		})
	}
}

func TestFailedAttemptGivesBackItsNumber(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", "exit"), "aaaaaaa"); err == nil {
		t.Fatal("a version that exits was accepted")
	}

	rep, err := w.push(runnertest.Commit("v1", good), "bbbbbbb")
	if err != nil || !strings.Contains(rep.text(), "as release 1") {
		t.Fatalf("second try: %v\n%s", err, rep.text())
	}
}

func TestMissingOrWrongShipTomlIsExplained(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	for name, archive := range map[string][]byte{
		"missing": tarOf(map[string]string{"main.go": "x"}),
		"unknown": tarOf(map[string]string{shipFile: "start = \"x\"\nfly = 1\n"}),
		"nostart": tarOf(map[string]string{shipFile: "check = \"/x\"\n"}),
	} {
		_, err := w.push(archive, "ccccccc")
		if err == nil || !strings.Contains(err.Error(), shipFile) {
			t.Errorf("%s: error = %v, want one that names ship.toml", name, err)
		}
	}
}

func TestPushesUnderLoadLoseNoRequest(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v0", good), "0000000"); err != nil {
		t.Fatalf("first push: %v", err)
	}

	var failed, served atomic.Int64

	stop := make(chan struct{})

	var wg sync.WaitGroup

	for range 6 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}

				if code, _ := w.get("shop.test", "/slow"); code == http.StatusOK {
					served.Add(1)
				} else {
					failed.Add(1)
				}
			}
		})
	}

	for i := 1; i <= 6; i++ {
		if _, err := w.push(runnertest.Commit("w"+string(rune('0'+i)), good), "ddddddd"); err != nil {
			t.Errorf("push %d: %v", i, err)
		}
	}

	close(stop)
	wg.Wait()

	if failed.Load() != 0 || served.Load() == 0 {
		t.Errorf("served %d, failed %d", served.Load(), failed.Load())
	}
}

func TestBackGoesToTheEarlierReleaseAndForwardByNumber(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	for i, version := range []string{"v1", "v2", "v3"} {
		if _, err := w.push(runnertest.Commit(version, good), strings.Repeat(string(rune('a'+i)), 7)); err != nil {
			t.Fatalf("push %s: %v", version, err)
		}
	}

	rep := &recorder{}
	if err := w.engine.Back(context.Background(), "shop", 0, false, "swaplive", rep); err != nil {
		t.Fatalf("back: %v", err)
	}

	w.serves("v2")

	if err := w.engine.Back(context.Background(), "shop", 3, false, "swaplive", rep); err != nil {
		t.Fatalf("forward: %v", err)
	}

	w.serves("v3")

	if err := w.engine.Back(context.Background(), "shop", 99, false, "swaplive", rep); err == nil || !strings.Contains(err.Error(), "not kept") {
		t.Errorf("back to a missing release: %v", err)
	}
}

func TestBackWorksWhenTheLiveVersionIsBroken(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	for _, version := range []string{"v1", "v2"} {
		if _, err := w.push(runnertest.Commit(version, good), "eeeeeee"); err != nil {
			t.Fatalf("push: %v", err)
		}
	}

	app := ignore.Val(w.store.App("shop"))
	ignore.Err(w.run.Stop(context.Background(), app.Live.Unit))

	if code, _ := w.get("shop.test", "/"); code == http.StatusOK {
		t.Fatal("a stopped version still answers")
	}

	if err := w.engine.Back(context.Background(), "shop", 0, false, "swaplive", &recorder{}); err != nil {
		t.Fatalf("back: %v", err)
	}

	w.serves("v1")
}

func TestBackPastAMigrationNeedsASecondWord(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "fffffff"); err != nil {
		t.Fatalf("push: %v", err)
	}

	if _, err := w.push(runnertest.Commit("v2", good, `migrate = "true"`), "ggggggg"); err != nil {
		t.Fatalf("push with migration: %v", err)
	}

	err := w.engine.Back(context.Background(), "shop", 0, false, "swaplive", &recorder{})
	if err == nil || !strings.Contains(err.Error(), "swaplive back shop 1 anyway") {
		t.Fatalf("back without the word: %v", err)
	}

	w.serves("v2")

	if err := w.engine.Back(context.Background(), "shop", 0, true, "swaplive", &recorder{}); err != nil {
		t.Fatalf("back anyway: %v", err)
	}

	w.serves("v1")

	list := ignore.Val(w.engine.Releases("shop", false))
	if !strings.Contains(list, "migration") {
		t.Errorf("list does not mark the migration:\n%s", list)
	}
}

func TestAFailedMigrationStopsTheRelease(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "hhhhhhh"); err != nil {
		t.Fatalf("push: %v", err)
	}

	_, err := w.push(runnertest.Commit("v2", good, `migrate = "echo half done; false"`), "iiiiiii")
	if err == nil || !strings.Contains(err.Error(), "migration step failed") {
		t.Fatalf("error = %v", err)
	}

	w.serves("v1")
}

func TestOnlyOneChangePerAppAtATime(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "jjjjjjj"); err != nil {
		t.Fatalf("push: %v", err)
	}

	gate := filepath.Join(t.TempDir(), "gate")
	slow := runnertest.Commit("v2", good, `build = "while [ ! -f `+gate+` ]; do sleep 0.05; done"`)
	done := make(chan error, 1)

	go func() {
		_, err := w.push(slow, "kkkkkkk")
		done <- err
	}()

	for len(ignore.Val(w.store.Releases("shop"))) < 2 {
		time.Sleep(20 * time.Millisecond)
	}

	_, err := w.push(runnertest.Commit("v3", good), "lllllll")
	if err == nil || !strings.Contains(err.Error(), "is busy") {
		t.Errorf("a second push at the same time: %v", err)
	}

	if writeErr := os.WriteFile(gate, nil, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	if err := <-done; err != nil {
		t.Fatalf("slow push: %v", err)
	}

	w.serves("v2")
}

func TestInterruptionBeforeTheSwitchChangesNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "mmmmmmm"); err != nil {
		t.Fatalf("push: %v", err)
	}

	rep := &recorder{confirm: false}

	err := w.engine.Deploy(context.Background(), "shop", deploy.Request{Rev: "nnnnnnn", Tar: bytesReader(runnertest.Commit("v2", good)), Confirm: true}, rep)
	if err == nil || !strings.Contains(err.Error(), "connection was cut") {
		t.Fatalf("error = %v", err)
	}

	w.serves("v1")

	cancelled, cancel := context.WithCancel(context.Background())
	cancel()

	err = w.engine.Deploy(cancelled, "shop", deploy.Request{Rev: "ooooooo", Tar: bytesReader(runnertest.Commit("v3", good))}, &recorder{})
	if err == nil {
		t.Fatal("a cancelled push went through")
	}

	w.serves("v1")
}

func TestOldReleasesAreKeptWithinTheLimit(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	w.engine.Keep = 2

	for i := 1; i <= 4; i++ {
		if _, err := w.push(runnertest.Commit("v"+string(rune('0'+i)), good), "ppppppp"); err != nil {
			t.Fatalf("push: %v", err)
		}
	}

	releases := ignore.Val(w.store.Releases("shop"))
	if len(releases) != 2 || releases[0].N != 3 || releases[1].N != 4 {
		t.Errorf("kept %v, want releases 3 and 4", releases)
	}

	for _, release := range releases {
		if release.Status != state.Live && release.Status != state.Old {
			t.Errorf("release %d is %s", release.N, release.Status)
		}
	}
}

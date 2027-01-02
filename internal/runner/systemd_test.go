package runner_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner"
)

const toolCtl = "systemctl"

const toolRun = "systemd-run"

const exitZero = "exit 0"

type stubs struct {
	dir string
	log string
	run runner.Systemd
}

// A program that is written and started at once fails with "text file busy" when another test forks in between,
// because the child holds the open file until it executes. No fork can happen while the lock of the runtime is held.
func writeProgram(path, script string) error {
	syscall.ForkLock.Lock()
	defer syscall.ForkLock.Unlock()

	if err := os.WriteFile(path, []byte(script), 0o755); err != nil { //nolint:gosec // a stub that has to be executable
		return fmt.Errorf("write %s: %w", path, err)
	}

	return nil
}

func newStubs(t *testing.T, scripts map[string]string) *stubs {
	t.Helper()

	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	defaults := map[string]string{
		toolRun: exitZero, toolCtl: exitZero, "journalctl": "echo line1; echo line2", "id": "echo 123",
		"useradd": exitZero, "userdel": exitZero, "getent": "echo 'sl-shop:x:1:1:placed by swaplive:/h:/bin/false'",
	}

	maps.Copy(defaults, scripts)

	for name, body := range defaults {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> '" + log + "'\n" + body + "\n"
		if err := writeProgram(filepath.Join(dir, name), script); err != nil {
			t.Fatal(err)
		}
	}

	return &stubs{dir: dir, log: log, run: runner.Systemd{Self: "/usr/local/bin/swaplive", Dir: dir}}
}

func (s *stubs) logged(t *testing.T) string {
	t.Helper()

	data := ignore.Val(os.ReadFile(s.log))

	return string(data)
}

func job() runner.Job {
	return runner.Job{
		Unit: "swaplive-shop.3", Dir: "/var/lib/swaplive/apps/shop/releases/3/src", User: "sl-shop", Command: "./app",
		EnvFile: "/var/lib/swaplive/apps/shop/releases/3/env.json", Env: map[string]string{"PORT": "4000"},
		Writable: []string{"/var/lib/swaplive/apps/shop/data"}, MemoryMax: "1G", Timeout: 10 * time.Minute,
	}
}

func TestStartRunsAsTheAppUserWithHardening(t *testing.T) {
	t.Parallel()

	s := newStubs(t, nil)
	if err := s.run.Start(context.Background(), job()); err != nil {
		t.Fatal(err)
	}

	got := s.logged(t)
	for _, want := range []string{
		"--unit=swaplive-shop.3", "--collect", "--property=User=sl-shop", "--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict",
		"--property=PrivateTmp=yes", "--property=ProtectHome=yes", "--property=ReadWritePaths=/var/lib/swaplive/apps/shop/data",
		"--property=Environment=PORT=4000", "--property=Restart=always", "--property=RestartSec=2", "--property=RestartMaxDelaySec=10", "--property=StartLimitIntervalSec=0", "--expand-environment=no", "-- /usr/local/bin/swaplive run --env /var/lib/swaplive/apps/shop/releases/3/env.json -- ./app",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the start command lacks %q:\n%s", want, got)
		}
	}

	for _, banned := range []string{"MemoryMax", "--wait", "SECRET", "InaccessiblePaths"} {
		if strings.Contains(got, banned) {
			t.Errorf("a running release must not get %q:\n%s", banned, got)
		}
	}
}

func TestBuildIsLimitedAndTheRunningReleaseIsNot(t *testing.T) {
	t.Parallel()

	s := newStubs(t, map[string]string{toolRun: "echo building; exit 0"})

	var out strings.Builder

	hidden := job()
	hidden.Hidden = []string{"/var/lib/swaplive/apps/shop/releases/2/env.json"}

	if err := s.run.Build(context.Background(), hidden, &out); err != nil {
		t.Fatal(err)
	}

	got := s.logged(t)
	for _, want := range []string{"--wait", "--pipe", "--property=MemoryMax=1G", "--property=MemorySwapMax=0", "--property=RuntimeMaxSec=600", "--property=InaccessiblePaths=-/var/lib/swaplive/apps/shop/releases/2/env.json"} {
		if !strings.Contains(got, want) {
			t.Errorf("the build command lacks %q:\n%s", want, got)
		}
	}

	if !strings.Contains(out.String(), "building") {
		t.Errorf("output = %q", out.String())
	}
}

func TestBuildFailuresSaySoPlainly(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]string{"exit 7": "exit code 7", "exit 137": "memory limit of 1G"} {
		s := newStubs(t, map[string]string{toolRun: body})

		err := s.run.Build(context.Background(), job(), &strings.Builder{})
		if !errors.Is(err, runner.ErrBuild) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}

	missing := runner.Systemd{Dir: t.TempDir()}
	if err := missing.Build(context.Background(), job(), &strings.Builder{}); err == nil {
		t.Error("a missing systemd-run was not noticed")
	}

	s := newStubs(t, map[string]string{toolRun: "sleep 30"})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)

	defer cancel()

	if err := s.run.Build(ctx, job(), &strings.Builder{}); !errors.Is(err, runner.ErrBuild) || !strings.Contains(s.logged(t), "stop swaplive-shop.3.service") {
		t.Errorf("a cancelled build: %v\n%s", err, s.logged(t))
	}
}

func TestStopActiveUnitsLogsAndUsers(t *testing.T) {
	t.Parallel()

	s := newStubs(t, map[string]string{
		toolCtl: `case "$1" in list-units) echo "swaplive-shop.3-4000.service loaded active running x"; echo "swaplive-other.1.service loaded active running y";; stop) echo "Unit not loaded" >&2; exit 5;; esac`,
	})
	ctx := context.Background()

	if err := s.run.Stop(ctx, "swaplive-shop.3"); err != nil {
		t.Errorf("stopping a unit that is not there: %v", err)
	}

	if !s.run.Active(ctx, "swaplive-shop.3") {
		t.Error("Active is wrong")
	}

	units, err := s.run.Units(ctx, "swaplive-shop.")
	if err != nil || len(units) != 1 || units[0] != "swaplive-shop.3-4000" {
		t.Errorf("Units = %v, %v", units, err)
	}

	if logs, err := s.run.Logs(ctx, "swaplive-shop.3", 5); err != nil || !strings.Contains(logs, "line2") || !strings.Contains(s.logged(t), "--lines=5") {
		t.Errorf("Logs = %q, %v", logs, err)
	}

	if err := s.run.DropUser(ctx, "sl-shop"); err != nil {
		t.Error(err)
	}
}

func TestAddUserNeverTakesAnExistingName(t *testing.T) {
	t.Parallel()

	taken := newStubs(t, nil)
	if _, err := taken.run.AddUser(context.Background(), "sl-shop", "/home"); !errors.Is(err, runner.ErrBuild) {
		t.Errorf("a user that exists was taken: %v", err)
	}

	if strings.Contains(taken.logged(t), "useradd") {
		t.Error("useradd ran for a name that exists")
	}

	free := newStubs(t, map[string]string{"id": `if [ -f '` + filepath.Join(t.TempDir(), "x") + `' ]; then echo 5; else [ "$1" = "-u" ] && [ ! -e "$0.made" ] && exit 1; echo 5; fi`, "useradd": `touch "$(dirname "$0")/id.made"`})

	ident, err := free.run.AddUser(context.Background(), "sl-shop", "/home")
	if err != nil || ident.UID != 5 || ident.GID != 5 {
		t.Errorf("AddUser = %+v, %v", ident, err)
	}

	if got := free.logged(t); !strings.Contains(got, "useradd --system --user-group --no-create-home --home-dir /home --shell /usr/sbin/nologin --comment placed by swaplive sl-shop") {
		t.Errorf("useradd call:\n%s", got)
	}
}

func TestSystemdWithoutAToolSaysNotActive(t *testing.T) {
	t.Parallel()

	if (runner.Systemd{Dir: t.TempDir()}).Active(context.Background(), "swaplive-none") {
		t.Error("a missing systemctl reported an active unit")
	}

	if (runner.Systemd{}).Active(context.Background(), "swaplive-surely-not-there-9f3") {
		t.Error("a unit that does not exist is active")
	}
}

func TestAUserThatSwapliveDidNotMakeIsNotDropped(t *testing.T) {
	t.Parallel()

	s := newStubs(t, map[string]string{"getent": "echo sl-shop:x:1:1:A person:/home/x:/bin/sh"})
	if err := s.run.DropUser(context.Background(), "sl-shop"); err == nil || strings.Contains(s.logged(t), "userdel") {
		t.Errorf("a user of somebody else was removed: %v\n%s", err, s.logged(t))
	}
}

func TestTheStateOfAUnitIsWhatSystemdSays(t *testing.T) {
	t.Parallel()

	for answer, want := range map[string]runner.Condition{
		"active": runner.Up, "reloading": runner.Up, "activating": runner.Coming, "deactivating": runner.Coming,
		"inactive": runner.Gone, "failed": runner.Gone,
	} {
		got, err := newStubs(t, map[string]string{toolCtl: "echo " + answer}).run.State(context.Background(), "swaplive-shop.3")
		if err != nil || got != want {
			t.Errorf("%s: %v %v, want %v", answer, got, err, want)
		}
	}

	for name, body := range map[string]string{"no answer": exitZero, "an odd one": "echo odd", "a failure": "exit 1"} {
		if got, err := newStubs(t, map[string]string{toolCtl: body}).run.State(context.Background(), "swaplive-shop.3"); err == nil {
			t.Errorf("%s was taken for %v", name, got)
		}
	}
}

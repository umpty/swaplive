package deploy_test

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/state"
)

const shipToml = "ship.toml"

func TestHostileArchivesAreRefused(t *testing.T) {
	t.Parallel()

	ship := tar.Header{Name: shipToml, Mode: 0o644, Size: 8, Typeflag: tar.TypeReg}

	for name, archive := range map[string][]byte{
		"absolute path":  tarEntries(tar.Header{Name: "/etc/evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg}),
		"parent path":    tarEntries(tar.Header{Name: "../evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg}),
		"device":         tarEntries(tar.Header{Name: "dev", Typeflag: tar.TypeChar}),
		"hard link":      tarEntries(ship, tar.Header{Name: "l", Typeflag: tar.TypeLink, Linkname: shipToml}),
		"through a link": tarEntries(tar.Header{Name: "out", Typeflag: tar.TypeSymlink, Linkname: "/tmp"}, tar.Header{Name: "out/evil", Mode: 0o644, Size: 1, Typeflag: tar.TypeReg}),
		"cut off":        tarOf(map[string]string{shipToml: "start = \"x\""})[:300],
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			w := newWorld(t)

			if _, err := w.push(archive, "qqqqqqq"); err == nil {
				t.Error("the archive was accepted")
			}

			if _, err := os.Stat("/tmp/evil"); err == nil {
				t.Error("a file was written outside the release")
			}

			if releases := ignore.Val(w.store.Releases("shop")); len(releases) != 0 {
				t.Errorf("a failed release is still on disk: %v", releases)
			}
		})
	}
}

func TestSettingsMakeAReleaseAndGoBackWithTheCode(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "sssssss"); err != nil {
		t.Fatalf("push: %v", err)
	}

	secret := "some marker value"
	rep := &recorder{}

	if err := w.engine.Change(context.Background(), "shop", "DB_PASSWORD", &secret, "swaplive", rep); err != nil {
		t.Fatalf("set: %v\n%s", err, rep.text())
	}

	if _, body := w.get("shop.test", "/env?name=DB_PASSWORD"); body != secret {
		t.Errorf("the app sees %q", body)
	}

	names := ignore.Val(w.engine.ListSettings("shop"))
	if len(names) != 1 || names[0] != "DB_PASSWORD" {
		t.Errorf("names = %v", names)
	}

	list := ignore.Val(w.engine.Releases("shop", false))
	if strings.Contains(list, secret) || !strings.Contains(list, "settings: set DB_PASSWORD") {
		t.Errorf("list:\n%s", list)
	}

	if err := w.engine.Back(context.Background(), "shop", 0, false, "swaplive", rep); err != nil {
		t.Fatalf("back: %v", err)
	}

	if _, body := w.get("shop.test", "/env?name=DB_PASSWORD"); body != "" {
		t.Errorf("going back kept the new settings: %q", body)
	}

	if err := w.engine.Change(context.Background(), "shop", "DB_PASSWORD", nil, "swaplive", rep); err == nil {
		t.Fatal("after going back the setting is gone, so unsetting it has to say so")
	}

	if err := w.engine.Change(context.Background(), "shop", "NOPE", nil, "swaplive", rep); err == nil {
		t.Error("unsetting a setting that is not there worked")
	}
}

func TestSecretsAreHiddenInPushOutputAndLogs(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "ttttttt"); err != nil {
		t.Fatalf("push: %v", err)
	}

	secret := "hidden marker value"
	if err := w.engine.Change(context.Background(), "shop", "DB_PASSWORD", &secret, "swaplive", &recorder{}); err != nil {
		t.Fatalf("set: %v", err)
	}

	rep, err := w.push(runnertest.Commit("v2", "exit"), "uuuuuuu")
	if err == nil {
		t.Fatal("a version that exits was accepted")
	}

	if strings.Contains(rep.text()+err.Error(), secret) {
		t.Errorf("the secret is in the output:\n%s", rep.text())
	}

	if !strings.Contains(rep.text(), "***") {
		t.Errorf("the output does not show that something was hidden:\n%s", rep.text())
	}

	logs, err := w.engine.Logs(context.Background(), "shop", 50)
	if err != nil || strings.Contains(logs, secret) {
		t.Errorf("logs: %v %q", err, logs)
	}
}

func TestSettingNamesAndValuesAreChecked(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	value := "x"
	long := strings.Repeat("y", 9000)
	nul := "a\x00b"

	for name, call := range map[string]func() error{
		"lowercase": func() error {
			return w.engine.Change(context.Background(), "shop", "lower", &value, "swaplive", &recorder{})
		},
		"reserved": func() error {
			return w.engine.Change(context.Background(), "shop", "PORT", &value, "swaplive", &recorder{})
		},
		"preload": func() error {
			return w.engine.Change(context.Background(), "shop", "LD_PRELOAD", &value, "swaplive", &recorder{})
		},
		"escape": func() error {
			return w.engine.Change(context.Background(), "shop", "A\x1b[31m", &value, "swaplive", &recorder{})
		},
		"too long": func() error {
			return w.engine.Change(context.Background(), "shop", "BIG", &long, "swaplive", &recorder{})
		},
		"nul": func() error {
			return w.engine.Change(context.Background(), "shop", "NUL", &nul, "swaplive", &recorder{})
		},
		"no such app": func() error {
			return w.engine.Change(context.Background(), "nope", "A", &value, "swaplive", &recorder{})
		},
	} {
		if err := call(); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestSettingsBeforeTheFirstPushWait(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	value := "v"
	rep := &recorder{}

	if err := w.engine.Change(context.Background(), "shop", "EARLY", &value, "swaplive", rep); err != nil || !strings.Contains(rep.text(), "first push uses it") {
		t.Fatalf("set: %v\n%s", err, rep.text())
	}

	if _, err := w.push(runnertest.Commit("v1", good), "vvvvvvv"); err != nil {
		t.Fatalf("push: %v", err)
	}

	if _, body := w.get("shop.test", "/env?name=EARLY"); body != value {
		t.Errorf("the first release does not have the setting: %q", body)
	}
}

func TestReconcileClearsInterruptedWorkAndRestartsTheLiveRelease(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "wwwwwww"); err != nil {
		t.Fatalf("push: %v", err)
	}

	half := state.Release{Rev: "half", Created: time.Now()}
	if err := w.store.NewRelease("shop", &half); err != nil {
		t.Fatal(err)
	}

	app := ignore.Val(w.store.App("shop"))
	ignore.Err(w.run.Stop(context.Background(), app.Live.Unit))

	w.engine.Reconcile(context.Background())

	w.serves("v1")

	if _, err := w.store.Release("shop", half.N); err == nil {
		t.Error("the half finished release was kept")
	}

	after := ignore.Val(w.store.App("shop"))
	if after.Live.Unit == app.Live.Unit {
		t.Error("the live release was not started again")
	}
}

func TestAttachSendsRequestsToARunningRelease(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "xxxxxxx"); err != nil {
		t.Fatalf("push: %v", err)
	}

	w.router.Switch("shop", 0)

	if code, _ := w.get("shop.test", "/"); code != 503 {
		t.Fatalf("a site without a release answers %d", code)
	}

	w.engine.Attach(context.Background())
	w.serves("v1")
}

func TestAppsAreAddedAndRemovedOnlyWhenTheyAreOurs(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	w := newWorld(t)
	ctx := context.Background()

	if err := w.engine.AddApp(ctx, "shop", []string{"x.test"}, "", &recorder{}); err == nil {
		t.Error("an app was added twice")
	}

	if err := w.engine.AddApp(ctx, "two", []string{"shop.test"}, "", &recorder{}); err == nil || !strings.Contains(err.Error(), "belongs to shop") {
		t.Errorf("a domain was taken twice: %v", err)
	}

	for _, name := range []string{"Bad", "-x", "x-", "a b", strings.Repeat("a", 30)} {
		if err := w.engine.AddApp(ctx, name, []string{"y.test"}, "", &recorder{}); err == nil {
			t.Errorf("name %q was accepted", name)
		}
	}

	if err := w.engine.AddApp(ctx, "three", []string{"UPPER.test"}, "", &recorder{}); err == nil {
		t.Error("a domain with capitals was accepted")
	}

	if err := w.engine.AddApp(ctx, "four", []string{"four.test"}, "--upload-pack=x", &recorder{}); err == nil {
		t.Error("a branch that looks like an option was accepted")
	}

	foreign := filepath.Join(w.store.Root(), "apps", "foreign")
	if err := os.MkdirAll(foreign, 0o755); err != nil { //nolint:gosec // a test that makes its own files in its own directory
		t.Fatal(err)
	}

	if err := w.engine.AddApp(ctx, "foreign", []string{"f.test"}, "", &recorder{}); err == nil || !strings.Contains(err.Error(), "leaves it alone") {
		t.Errorf("a directory that is not ours was taken over: %v", err)
	}

	if _, err := os.Stat(foreign); err != nil {
		t.Errorf("the foreign directory was touched: %v", err)
	}

	if err := w.engine.RemoveApp(ctx, "shop", "", &recorder{}, false); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("an app was removed without the second word: %v", err)
	}

	if err := w.engine.RemoveApp(ctx, "shop", "shop", &recorder{}, false); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if _, err := os.Stat(w.store.RepoDir("shop")); err == nil {
		t.Error("the repository of a removed app is still there")
	}

	list := ignore.Val(w.engine.ListApps())
	if strings.Contains(list, "shop") {
		t.Errorf("the list still names it:\n%s", list)
	}
}

func TestOtherFilesInAppsAreNotTouchedByRemoval(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	stranger := filepath.Join(w.store.RepoDir("shop"), "hooks", "pre-receive")

	if err := os.WriteFile(stranger, []byte("#!/bin/sh\n# written by somebody else\n"), 0o755); err != nil { //nolint:gosec // a test that makes its own files in its own directory
		t.Fatal(err)
	}

	if err := w.engine.RemoveApp(context.Background(), "shop", "shop", &recorder{}, false); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if _, err := os.Stat(stranger); err != nil {
		t.Errorf("a repository that swaplive did not mark was removed: %v", err)
	}
}

func TestACommitThatClaimsToBeHugeIsRefusedAtOnce(t *testing.T) {
	t.Parallel()

	w := newWorld(t)

	var header bytes.Buffer

	writer := tar.NewWriter(&header)
	ignore.Err(writer.WriteHeader(&tar.Header{Name: "big", Mode: 0o644, Size: 5 << 30, Typeflag: tar.TypeReg}))

	if _, err := w.push(header.Bytes(), "hugehug"); err == nil || !strings.Contains(err.Error(), "more than") {
		t.Errorf("error = %v", err)
	}
}

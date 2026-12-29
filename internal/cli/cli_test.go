package cli_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/swaplive/internal/cli"
	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/state"
)

const envSSH = "SSH_ORIGINAL_COMMAND"

func run(t *testing.T, stdin string, env map[string]string, args ...string) (code int, out, errOut string) {
	t.Helper()

	var stdout, stderr bytes.Buffer

	code = cli.Run(args, cli.Env{
		Stdin: strings.NewReader(stdin), Stdout: &stdout, Stderr: &stderr, Version: "v9.9.9",
		Getenv: func(name string) string { return env[name] },
	})

	return code, stdout.String(), stderr.String()
}

func TestHelpAndVersion(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"--help", "-h", "help"} {
		code, stdout, _ := run(t, "", nil, flag)
		if code != 0 || !strings.Contains(stdout, "Exit codes: 0 success, 1 failure, 2 wrong usage") || !strings.Contains(stdout, "Example:") {
			t.Errorf("%s: %d %q", flag, code, stdout)
		}
	}

	if code, stdout, _ := run(t, "", nil, "--version"); code != 0 || stdout != "swaplive v9.9.9\n" {
		t.Errorf("--version: %d %q", code, stdout)
	}
}

func TestWrongUsageExitsTwo(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{},
		{"frobnicate"},
		{"releases"},
		{"serve", "extra"},
		{"serve", "--nope"},
		{"hook"},
		{"run"},
		{"install", "--nope"},
		{"shell", "x"},
		{"releases", "shop;id"},
	} {
		code, _, stderr := run(t, "", nil, args...)
		if code != 2 || !strings.Contains(stderr, "usage: swaplive") {
			t.Errorf("%v: code %d, stderr %q", args, code, stderr)
		}
	}
}

func TestServeNeedsAnInstalledServer(t *testing.T) {
	t.Parallel()

	code, _, stderr := run(t, "", nil, "serve", "--root", t.TempDir())
	if code != 1 || !strings.Contains(stderr, "run swaplive install first") {
		t.Errorf("serve: %d %q", code, stderr)
	}
}

func TestCommandsReachTheServer(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	dir, err := os.MkdirTemp("", "cl") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	socket := filepath.Join(dir, "s")

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	engine := deploy.New(state.Open(filepath.Join(dir, "st"), nil), runnertest.New(), proxy.NewRouter(), "/bin/true")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		ignore.Err((&control.Server{Engine: engine}).Serve(ctx, listener))
	}()

	t.Cleanup(func() { cancel(); <-done })

	if code, stdout, stderr := run(t, "", nil, "--socket", socket, "apps", "add", "shop", "shop.test"); code != 0 {
		t.Fatalf("apps add: %d %q %q", code, stdout, stderr)
	}

	if code, stdout, _ := run(t, "", map[string]string{"SWAPLIVE_SOCKET": socket}, "apps"); code != 0 || !strings.Contains(stdout, "shop") {
		t.Errorf("apps: %d %q", code, stdout)
	}

	if code, stdout, _ := run(t, "", nil, "--socket", socket, "releases", "shop"); code != 0 || !strings.Contains(stdout, "no releases yet") {
		t.Errorf("releases: %d %q", code, stdout)
	}

	if code, _, stderr := run(t, "x", nil, "--socket", socket, "env", "shop", "set", "A"); code != 0 {
		t.Errorf("env set: %d %q", code, stderr)
	}

	if code, _, stderr := run(t, strings.Repeat("x", 9000), nil, "--socket", socket, "env", "shop", "set", "B"); code != 1 || !strings.Contains(stderr, "longer than") {
		t.Errorf("env set of a long value: %d %q", code, stderr)
	}

	if code, _, stderr := run(t, "", nil, "--socket", socket, "back", "nope"); code != 1 || !strings.Contains(stderr, "no such app") {
		t.Errorf("back: %d %q", code, stderr)
	}

	if code, _, stderr := run(t, "", nil, "--socket", filepath.Join(dir, "none"), "apps"); code != 1 || !strings.Contains(stderr, "cannot reach") {
		t.Errorf("no server: %d %q", code, stderr)
	}
}

func TestShellOnlyDoesWhatIsAllowed(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	root := t.TempDir()
	config := `{"root":"` + root + `","socket":"` + filepath.Join(root, "none") + `","ship_user":"ship"}`

	if err := os.WriteFile(server.ConfigPath(root), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}

	code, _, stderr := run(t, "", map[string]string{}, "shell", "--root", root)
	if code != 2 || !strings.Contains(stderr, "releases APP") {
		t.Errorf("no command: %d %q", code, stderr)
	}

	for _, original := range []string{"cat /etc/passwd", "releases shop; id", "git-upload-pack 'shop'"} {
		got, _, message := run(t, "", map[string]string{envSSH: original}, "shell", "--root", root)
		if got != 2 || !strings.Contains(message, "not allowed") {
			t.Errorf("%q: %d %q", original, got, message)
		}
	}

	code, _, stderr = run(t, "", map[string]string{envSSH: "git-receive-pack 'nosuch'"}, "shell", "--root", root)
	if code != 1 || !strings.Contains(stderr, "no such app on this server: nosuch") {
		t.Errorf("push to an unknown app: %d %q", code, stderr)
	}

	code, _, stderr = run(t, "", map[string]string{envSSH: "releases shop"}, "shell", "--root", root)
	if code != 1 || !strings.Contains(stderr, "cannot reach") {
		t.Errorf("no server: %d %q", code, stderr)
	}

	code, _, stderr = run(t, "", map[string]string{envSSH: "releases shop"}, "shell", "--root", t.TempDir())
	if code != 1 || !strings.Contains(stderr, "run swaplive install first") {
		t.Errorf("no config: %d %q", code, stderr)
	}
}

func TestInstallRefusesWithoutRootAndWithBadKeys(t *testing.T) {
	t.Parallel()

	code, _, stderr := run(t, "", nil, "install", "--key", filepath.Join(t.TempDir(), "missing"))
	if code != 1 || !strings.Contains(stderr, "read the key") {
		t.Errorf("missing key file: %d %q", code, stderr)
	}

	code, _, stderr = run(t, "ssh-ed25519 AAAA key\n", nil, "install", "--key", "-", "--root", "relative")

	if code != 1 || stderr == "" {
		t.Errorf("install as a user: %d %q", code, stderr)
	}
}

func TestUninstallAndKeysAskBeforeTheyDoAnything(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{{"uninstall", "--root", "/nonexistent-root"}, {"keys", "add", "--key", "-"}, {"keys"}} {
		if code, _, stderr := run(t, "", nil, args...); code == 0 || stderr == "" {
			t.Errorf("%v: %d %q", args, code, stderr)
		}
	}

	if code, _, stderr := run(t, "", nil, "keys", "add", "--key", "-", "--app", "x", "--all"); code != 2 || !strings.Contains(stderr, "either --app") {
		t.Errorf("both: %d %q", code, stderr)
	}
}

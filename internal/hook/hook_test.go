package hook_test

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/hook"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/state"
)

const shopSite = "shop.test"

func TestMain(m *testing.M) {
	if runnertest.RunApp() {
		return
	}

	m.Run()
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()

	command := exec.CommandContext(t.Context(), "git", args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null", "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")

	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}

	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir string) (repo, rev string) {
	t.Helper()

	repo = filepath.Join(dir, "work")
	if mkErr := os.Mkdir(repo, 0o755); mkErr != nil { //nolint:gosec // a test that makes its own files in its own directory
		t.Fatal(mkErr)
	}

	git(t, repo, "init", "-q", "-b", "main")

	files := map[string]string{"ship.toml": "start = " + `"` + runnertest.StartCommand() + `"` + "\ncheck_timeout = 30\ndrain = 2\n", "version.txt": "hooked\n", "mode.txt": "ok\n"}
	for name, content := range files {
		if writeErr := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); writeErr != nil { //nolint:gosec // a test that makes its own files in its own directory
			t.Fatal(writeErr)
		}
	}

	git(t, repo, "add", "-A")
	git(t, repo, "commit", "-q", "-m", "Add a hook test\u001b[31m")

	return repo, git(t, repo, "rev-parse", "HEAD")
}

func startServer(t *testing.T, dir string) (socket string, router *proxy.Router) {
	t.Helper()

	run := runnertest.New()
	router = proxy.NewRouter()
	engine := deploy.New(state.Open(filepath.Join(dir, "state"), nil), run, router, "/bin/true")
	socket = filepath.Join(dir, "c.sock")

	listener, listenErr := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if listenErr != nil {
		t.Fatal(listenErr)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		ignore.Err((&control.Server{Engine: engine}).Serve(ctx, listener))
	}()

	t.Cleanup(func() {
		cancel()
		<-done

		units := ignore.Val(run.Units(context.Background(), "swaplive-"))
		for _, unit := range units {
			ignore.Err(run.Stop(context.Background(), unit))
		}

		engine.Wait()
	})

	if addErr := engine.AddApp(ctx, "shop", []string{shopSite}, "", &discard{}); addErr != nil {
		t.Fatal(addErr)
	}

	return socket, router
}

func TestHookSendsTheCommitAndRelaysTheAnswer(t *testing.T) {
	t.Parallel()

	dir, err := os.MkdirTemp("", "hk") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	repo, rev := commit(t, dir)
	socket, router := startServer(t, dir)
	options := hook.Options{Socket: socket, Branch: "main", App: "shop", GitDir: filepath.Join(repo, ".git"), Listening: func() bool { return true }}
	getenv := func(string) string { return "198.51.100.4 5000 192.0.2.7 22" }
	zero := strings.Repeat("0", 40)

	var stdout, stderr bytes.Buffer

	code := hook.Run(options, strings.NewReader(zero+" "+rev+" refs/heads/main\n"), &stdout, &stderr, getenv)
	if code != 0 || !strings.Contains(stderr.String(), "switched. 0 requests failed") || !strings.Contains(stderr.String(), `Add a hook test\u{1b}[31m`) {
		t.Fatalf("hook: %d\n%s", code, stderr.String())
	}

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", http.NoBody)
	request.Host = shopSite
	recorded := httptest.NewRecorder()
	router.ServeHTTP(recorded, request)

	if strings.TrimSpace(recorded.Body.String()) != "hooked" {
		t.Errorf("the site serves %q", recorded.Body.String())
	}

	refusals(t, options, rev, getenv, dir)
}

func refusals(t *testing.T, options hook.Options, rev string, getenv func(string) string, dir string) {
	t.Helper()

	zero := strings.Repeat("0", 40)

	var stdout, stderr bytes.Buffer

	if code := hook.Run(options, strings.NewReader(rev+" "+zero+" refs/heads/main\n"), &stdout, &stderr, getenv); code != 1 || !strings.Contains(stderr.String(), "refusing to delete") {
		t.Errorf("deleting the deployed branch: %d %q", code, stderr.String())
	}

	stderr.Reset()

	if code := hook.Run(options, strings.NewReader(zero+" "+rev+" refs/heads/feature\ngarbage\n"), &stdout, &stderr, getenv); code != 0 || !strings.Contains(stderr.String(), "feature is not deployed, only main is") {
		t.Errorf("another branch: %d %q", code, stderr.String())
	}

	stderr.Reset()

	bad := options
	bad.GitDir = filepath.Join(dir, "nope")

	if code := hook.Run(bad, strings.NewReader(zero+" "+rev+" refs/heads/main\n"), &stdout, &stderr, getenv); code != 1 {
		t.Errorf("a repository that does not exist: %d %q", code, stderr.String())
	}

	bad = options
	bad.Socket = filepath.Join(dir, "none")
	stderr.Reset()

	if code := hook.Run(bad, strings.NewReader(zero+" "+rev+" refs/heads/main\n"), &stdout, &stderr, getenv); code != 1 || !strings.Contains(stderr.String(), "cannot reach the swaplive server") {
		t.Errorf("no server: %d %q", code, stderr.String())
	}
}

type discard struct{}

func (discard) Say(string)    {}
func (discard) Confirm() bool { return true }

func TestAPushWhoseConnectionIsGoneIsNotSwitched(t *testing.T) {
	t.Parallel()

	dir, err := os.MkdirTemp("", "hk") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	repo, rev := commit(t, dir)
	socket, router := startServer(t, dir)
	options := hook.Options{Socket: socket, Branch: "main", App: "shop", GitDir: filepath.Join(repo, ".git"), Listening: func() bool { return false }}

	var stdout, stderr bytes.Buffer

	code := hook.Run(options, strings.NewReader(strings.Repeat("0", 40)+" "+rev+" refs/heads/main\n"), &stdout, &stderr, func(string) string { return "" })
	if code == 0 {
		t.Fatalf("the hook said yes to a push that nobody listens to:\n%s", stderr.String())
	}

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", http.NoBody)
	request.Host = shopSite
	recorded := httptest.NewRecorder()
	router.ServeHTTP(recorded, request)

	if recorded.Code == http.StatusOK {
		t.Errorf("the site is live although the pusher was gone: %q", recorded.Body.String())
	}
}

package control_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/state"
)

const revA = "aaaaaaa"

const (
	subList  = "list"
	shopApp  = "shop"
	shopHost = "shop.test"
)

const subAdd = "add"

func TestMain(m *testing.M) {
	if runnertest.RunApp() {
		return
	}

	m.Run()
}

type rig struct {
	store  *state.Store
	socket string
	router *proxy.Router
	run    *runnertest.Local
}

func start(t *testing.T) *rig {
	t.Helper()

	dir, err := os.MkdirTemp("", "sl") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	run := runnertest.New()
	router := proxy.NewRouter()
	store := state.Open(filepath.Join(dir, "state"), nil)
	engine := deploy.New(store, run, router, "/bin/true")
	socket := filepath.Join(dir, "c.sock")

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		ignore.Err((&control.Server{Engine: engine, Logf: func(string, ...any) {}}).Serve(ctx, listener))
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

	return &rig{store: store, socket: socket, router: router, run: run}
}

func (r *rig) call(t *testing.T, request control.Request, tar []byte) (code int, out, errOut string) { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	t.Helper()

	var stdout, stderr bytes.Buffer

	var body io.Reader
	if tar != nil {
		body = bytes.NewReader(tar)
		request.Tar = true
	}

	code, err := control.Call(r.socket, request, body, &stdout, &stderr)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}

	return code, stdout.String(), stderr.String()
}

func (r *rig) get(host, path string) string { //nolint:unparam // the tests of this file all ask for one site
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, http.NoBody)
	request.Host = host
	recorded := httptest.NewRecorder()
	r.router.ServeHTTP(recorded, request)

	return strings.TrimSpace(recorded.Body.String())
}

func TestEveryCommandWorksOverTheSocket(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	r := start(t)

	if code, _, stderr := r.call(t, control.Request{Cmd: control.CmdApps, Sub: subAdd, App: shopApp, Domains: []string{shopHost}}, nil); code != 0 {
		t.Fatalf("add: %d %s", code, stderr)
	}

	code, stdout, _ := r.call(t, control.Request{Cmd: control.CmdApps, Sub: subList}, nil)
	if code != 0 || !strings.Contains(stdout, shopApp) {
		t.Errorf("list: %d %q", code, stdout)
	}

	code, _, stderr := r.call(t, control.Request{Cmd: control.CmdDeploy, App: shopApp, Rev: "abcdef1234", Subject: "First", Hint: "ssh ship@192.0.2.1"}, runnertest.Commit("v1", "ok"))
	if code != 0 || !strings.Contains(stderr, "switched. 0 requests failed") {
		t.Fatalf("push: %d\n%s", code, stderr)
	}

	if got := r.get(shopHost, "/"); got != "v1" {
		t.Errorf("serves %q", got)
	}

	_, _, stderr = r.call(t, control.Request{Cmd: control.CmdDeploy, App: shopApp, Rev: "bbbbbbbbbb", Hint: "ssh ship@192.0.2.1"}, runnertest.Commit("v2", "ok"))
	if !strings.Contains(stderr, "Back with: ssh ship@192.0.2.1 back shop") {
		t.Errorf("the printed back command is wrong:\n%s", stderr)
	}

	code, stdout, _ = r.call(t, control.Request{Cmd: control.CmdReleases, App: shopApp}, nil)
	if code != 0 || strings.Count(stdout, "\n") != 3 {
		t.Errorf("releases: %d %q", code, stdout)
	}

	code, stdout, _ = r.call(t, control.Request{Cmd: control.CmdReleases, App: shopApp, JSON: true}, nil)
	if code != 0 || !strings.HasPrefix(stdout, `[{"release":2`) {
		t.Errorf("releases --json: %d %q", code, stdout)
	}

	value := "s3"
	if code, _, stderr := r.call(t, control.Request{Cmd: control.CmdEnv, App: shopApp, Sub: "set", Key: "TOKEN", Value: &value}, nil); code != 0 {
		t.Fatalf("env set: %d %s", code, stderr)
	}

	if _, stdout, _ := r.call(t, control.Request{Cmd: control.CmdEnv, App: shopApp, Sub: subList}, nil); stdout != "TOKEN\n" {
		t.Errorf("env list: %q", stdout)
	}

	if code, _, _ := r.call(t, control.Request{Cmd: control.CmdEnv, App: shopApp, Sub: "set", Key: "X"}, nil); code == 0 {
		t.Error("env set without a value worked")
	}

	if code, _, _ := r.call(t, control.Request{Cmd: control.CmdEnv, App: shopApp, Sub: "unset", Key: "TOKEN"}, nil); code != 0 {
		t.Error("env unset failed")
	}

	if code, _, _ := r.call(t, control.Request{Cmd: control.CmdBack, App: shopApp}, nil); code != 0 {
		t.Error("back failed")
	}

	if code, _, _ := r.call(t, control.Request{Cmd: control.CmdLogs, App: shopApp, N: 5}, nil); code != 0 {
		t.Error("logs failed")
	}

	if code, _, stderr := r.call(t, control.Request{Cmd: control.CmdApps, Sub: "remove", App: shopApp, Key: shopApp}, nil); code != 0 {
		t.Errorf("remove: %d %s", code, stderr)
	}
}

func TestWrongRequestsGetAMessageAndExitOne(t *testing.T) {
	t.Parallel()

	r := start(t)

	for name, request := range map[string]control.Request{
		"unknown command": {Cmd: "format-disk"},
		"unknown app":     {Cmd: control.CmdReleases, App: "nope"},
		"bad env verb":    {Cmd: control.CmdEnv, App: "nope", Sub: "dump"},
		"bad apps verb":   {Cmd: control.CmdApps, Sub: "explode"},
	} {
		code, _, stderr := r.call(t, request, nil)
		if code != 1 || stderr == "" {
			t.Errorf("%s: code %d, message %q", name, code, stderr)
		}
	}
}

func TestAPushThatIsCutOffChangesNothing(t *testing.T) {
	t.Parallel()

	r := start(t)
	r.call(t, control.Request{Cmd: control.CmdApps, Sub: subAdd, App: shopApp, Domains: []string{shopHost}}, nil)
	r.call(t, control.Request{Cmd: control.CmdDeploy, App: shopApp, Rev: revA}, runnertest.Commit("v1", "ok"))

	archive := runnertest.Commit("v2", "ok", `build = "sleep 5"`)

	for _, cut := range []int{0, 1, 100, len(archive) / 2} {
		conn, err := (&net.Dialer{}).DialContext(context.Background(), "unix", r.socket)
		if err != nil {
			t.Fatal(err)
		}

		_ = ignore.Val(conn.Write([]byte(`{"cmd":"deploy","app":"shop","rev":"bbbbbbb","tar":true}` + "\n")))

		if cut > 0 {
			_ = ignore.Val(conn.Write([]byte{0, 0, 0x10, 0}))
			_ = ignore.Val(conn.Write(archive[:min(cut, len(archive))]))
		}

		ignore.Err(conn.Close())
	}

	time.Sleep(500 * time.Millisecond)

	if got := r.get(shopHost, "/"); got != "v1" {
		t.Errorf("after cut pushes the site serves %q", got)
	}

	conn, err := (&net.Dialer{}).DialContext(context.Background(), "unix", r.socket)
	if err != nil {
		t.Fatal(err)
	}

	_ = ignore.Val(conn.Write([]byte(`{"cmd":"deploy","app":"shop","rev":"ccccccc","tar":true}` + "\n")))
	_ = ignore.Val(conn.Write([]byte{0, 0, 0x08, 0}))
	_ = ignore.Val(conn.Write([]byte("short")))
	time.Sleep(100 * time.Millisecond)
	ignore.Err(conn.Close())
	time.Sleep(300 * time.Millisecond)

	if got := r.get(shopHost, "/"); got != "v1" {
		t.Errorf("after a push that stopped in a frame the site serves %q", got)
	}
}

func TestTheClientLeavingBeforeTheSwitchAbortsIt(t *testing.T) {
	t.Parallel()

	r := start(t)
	r.call(t, control.Request{Cmd: control.CmdApps, Sub: subAdd, App: shopApp, Domains: []string{shopHost}}, nil)
	r.call(t, control.Request{Cmd: control.CmdDeploy, App: shopApp, Rev: revA}, runnertest.Commit("v1", "ok"))

	archive := runnertest.Commit("v2", "ok", `build = "sleep 30"`)

	conn, err := (&net.Dialer{}).DialContext(context.Background(), "unix", r.socket)
	if err != nil {
		t.Fatal(err)
	}

	_ = ignore.Val(conn.Write([]byte(`{"cmd":"deploy","app":"shop","rev":"bbbbbbb","tar":true}` + "\n")))

	chunk := []byte{0, 0, byte(len(archive) >> 8), byte(len(archive))} //nolint:gosec // a test that makes its own files in its own directory
	_ = ignore.Val(conn.Write(chunk))
	_ = ignore.Val(conn.Write(archive))
	_ = ignore.Val(conn.Write([]byte{0, 0, 0, 0}))

	for len(ignore.Val(r.store.Releases("shop"))) < 2 {
		time.Sleep(20 * time.Millisecond)
	}

	ignore.Err(conn.Close())

	deadline := time.Now().Add(5 * time.Second)
	for len(ignore.Val(r.store.Releases("shop"))) > 1 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}

	if len(ignore.Val(r.store.Releases("shop"))) > 1 {
		t.Error("the build of a push that was left is still running")
	}

	if got := r.get(shopHost, "/"); got != "v1" {
		t.Errorf("the push went live after the client left: %q", got)
	}
}

func TestHintFollowsTheConnection(t *testing.T) {
	t.Parallel()

	env := func(value string) func(string) string {
		return func(string) string { return value }
	}

	if got := control.Hint("ship", env("198.51.100.4 5000 192.0.2.7 22")); got != "ssh ship@192.0.2.7" {
		t.Errorf("hint = %q", got)
	}

	if got := control.Hint("ship", env("::1 5000 ::1 22")); got != "ssh ship@::1" {
		t.Errorf("hint = %q", got)
	}

	if got := control.Hint("ship", env("garbage")); !strings.HasPrefix(got, "ssh ship@") && got != "swaplive" {
		t.Errorf("hint = %q", got)
	}

	if got := control.Hint("bad user", env("1.2.3.4 1 5.6.7.8 22")); got != "swaplive" {
		t.Errorf("a user name with a space gave %q", got)
	}
}

func TestACallWithoutAServerSaysSo(t *testing.T) {
	t.Parallel()

	_, err := control.Call(filepath.Join(t.TempDir(), "none"), control.Request{Cmd: "apps"}, nil, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "cannot reach the swaplive server") {
		t.Errorf("error = %v", err)
	}
}

func TestAppsAreAddedAndRemovedOnTheServerOnly(t *testing.T) {
	t.Parallel()

	r := start(t)

	for _, sub := range []string{subAdd, "remove"} {
		code, _, stderr := r.call(t, control.Request{Cmd: control.CmdApps, Sub: sub, App: shopApp, Key: shopApp, Domains: []string{shopHost}, Remote: true}, nil)
		if code != 1 || !strings.Contains(stderr, "as root on the server") {
			t.Errorf("%s over ssh: %d %q", sub, code, stderr)
		}
	}

	if code, _, stderr := r.call(t, control.Request{Cmd: control.CmdApps, Sub: subAdd, App: shopApp, Domains: []string{shopHost}}, nil); code != 0 {
		t.Errorf("add on the server: %d %q", code, stderr)
	}
}

func TestAPusherWhoIsGoneDoesNotGiveTheGo(t *testing.T) {
	t.Parallel()

	r := start(t)
	r.call(t, control.Request{Cmd: control.CmdApps, Sub: subAdd, App: shopApp, Domains: []string{shopHost}}, nil)
	r.call(t, control.Request{Cmd: control.CmdDeploy, App: shopApp, Rev: revA}, runnertest.Commit("v1", "ok"))

	var stderr bytes.Buffer

	request := control.Request{Cmd: control.CmdDeploy, App: shopApp, Rev: "bbbbbbb", Tar: true}

	code, err := control.CallPush(r.socket, request, bytes.NewReader(runnertest.Commit("v2", "ok")), io.Discard, &stderr, control.Pusher{Go: func() bool { return false }})
	if err != nil || code != 1 || !strings.Contains(stderr.String(), "connection was cut") {
		t.Fatalf("code %d, err %v, stderr %q", code, err, stderr.String())
	}

	if got := r.get(shopHost, "/"); got != "v1" {
		t.Errorf("the push went live without the go of its pusher: %q", got)
	}
}

func TestAPushThatWasNotSeenToItsEndIsSaidSo(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	r := start(t)
	r.call(t, control.Request{Cmd: control.CmdApps, Sub: subAdd, App: shopApp, Domains: []string{shopHost}}, nil)
	r.call(t, control.Request{Cmd: control.CmdDeploy, App: shopApp, Rev: revA}, runnertest.Commit("v1", "ok"))

	status := func() string {
		_, stdout, _ := r.call(t, control.Request{Cmd: control.CmdStatus, App: shopApp}, nil)

		return stdout
	}

	if got := status(); !strings.Contains(got, "seen to its end") || strings.Contains(got, "not seen") {
		t.Errorf("status after a push that was seen: %q", got)
	}

	// A pusher that gives its go, receives every line and is gone before it can say that it saw them.
	conn, err := (&net.Dialer{}).DialContext(context.Background(), "unix", r.socket)
	if err != nil {
		t.Fatal(err)
	}

	archive := runnertest.Commit("v2", "ok")
	_ = ignore.Val(conn.Write([]byte(`{"cmd":"deploy","app":"shop","rev":"bbbbbbb","tar":true}` + "\n")))
	_ = ignore.Val(conn.Write([]byte{0, 0, byte(len(archive) >> 8), byte(len(archive))})) //nolint:gosec // a small archive of the test
	_ = ignore.Val(conn.Write(archive))
	_ = ignore.Val(conn.Write([]byte{0, 0, 0, 0}))

	reader := bufio.NewReader(conn)

	for {
		line, readErr := reader.ReadString('\n')
		if readErr != nil {
			t.Fatalf("read: %v", readErr)
		}

		if strings.Contains(line, `"t":"ready"`) {
			_ = ignore.Val(conn.Write([]byte(`{"go":true}` + "\n")))
		}

		if strings.Contains(line, `"t":"done"`) {
			break
		}
	}

	ignore.Err(conn.Close())
	time.Sleep(500 * time.Millisecond)

	if got := status(); !strings.Contains(got, "not seen to its end") || !strings.Contains(got, "bbbbbbb") {
		t.Errorf("status after a push whose pusher left: %q", got)
	}

	_, releases, _ := r.call(t, control.Request{Cmd: control.CmdReleases, App: shopApp}, nil)
	_, apps, _ := r.call(t, control.Request{Cmd: control.CmdApps, Sub: subList}, nil)

	for what, got := range map[string]string{"releases": releases, "apps list": apps} {
		if !strings.Contains(got, "not seen to its end") {
			t.Errorf("%s says nothing: %q", what, got)
		}
	}

	_, _, stderr := r.call(t, control.Request{Cmd: control.CmdDeploy, App: shopApp, Rev: "ccccccc"}, runnertest.Commit("v3", "ok"))
	if !strings.Contains(stderr, "not seen to its end") {
		t.Errorf("the next push does not say it: %q", stderr)
	}

	if got := status(); strings.Contains(got, "not seen") {
		t.Errorf("after a push that was seen: %q", got)
	}
}

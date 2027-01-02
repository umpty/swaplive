package server_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/server"
)

const (
	appShop  = "shop"
	subList  = "list"
	shopSite = "shop.test"
	nobody   = "nobody-here-1234"
	subAdd   = "add"
	noop     = "/bin/true"
	otherApp = "other"
)

func TestMain(m *testing.M) {
	if runnertest.RunApp() {
		return
	}

	if dir := os.Getenv(askingEnv); dir != "" {
		askAndReport(dir)

		return
	}

	if len(os.Args) > 3 && os.Args[1] == "serve" {
		childServes(os.Args[3])

		return
	}

	m.Run()
}

func TestServeProxiesAndTakesCommands(t *testing.T) { //nolint:cyclop // a test that walks one flow step by step
	t.Parallel()

	dir, err := os.MkdirTemp("", "sv") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	socket := filepath.Join(dir, "c.sock")
	config := server.Config{Root: filepath.Join(dir, "root"), Bin: noop, Socket: socket, ShipUser: nobody}

	httpListener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	controlListener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	run := runnertest.New()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() {
		done <- server.Serve(ctx, &config, server.Listeners{HTTP: httpListener, Control: controlListener}, run, func(string, ...any) {})
	}()

	call := func(request control.Request, tar []byte) (int, string) {
		var stderr bytes.Buffer

		var body io.Reader
		if tar != nil {
			body, request.Tar = bytes.NewReader(tar), true
		}

		code, callErr := control.Call(socket, request, body, io.Discard, &stderr)
		if callErr != nil {
			t.Fatalf("call: %v", callErr)
		}

		return code, stderr.String()
	}

	if code, out := call(control.Request{Cmd: control.CmdApps, Sub: subAdd, App: appShop, Domains: []string{shopSite}}, nil); code != 0 {
		t.Fatalf("add: %s", out)
	}

	if code, out := call(control.Request{Cmd: control.CmdDeploy, App: appShop, Rev: "abcdefg"}, runnertest.Commit("served", "ok")); code != 0 {
		t.Fatalf("push: %s", out)
	}

	request := ignore.Val(http.NewRequestWithContext(ctx, http.MethodGet, "http://"+httpListener.Addr().String()+"/", http.NoBody))
	request.Host = shopSite

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}

	body := ignore.Val(io.ReadAll(response.Body))
	ignore.Err(response.Body.Close())

	if strings.TrimSpace(string(body)) != "served" {
		t.Errorf("the site serves %q", body)
	}

	if _, err := os.Stat(filepath.Join(config.Root, "reserve")); err != nil {
		t.Errorf("no reserve for a full disk: %v", err)
	}

	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Serve did not stop")
	}

	units := ignore.Val(run.Units(context.Background(), "swaplive-"))
	for _, unit := range units {
		ignore.Err(run.Stop(context.Background(), unit))
	}
}

func TestLoadConfig(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if _, err := server.LoadConfig(root); err == nil || !strings.Contains(err.Error(), "run swaplive install first") {
		t.Errorf("no config: %v", err)
	}

	if err := os.WriteFile(server.ConfigPath(root), []byte(`{"root":"/x","http":":80"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if config, err := server.LoadConfig(root); err != nil || config.HTTP != ":80" {
		t.Errorf("LoadConfig = %+v, %v", config, err)
	}

	if err := os.WriteFile(server.ConfigPath(root), []byte(`{`), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := server.LoadConfig(root); err == nil {
		t.Error("a broken config was accepted")
	}
}

func TestRunFailsClearlyWhenTheControlSocketCannotBeMade(t *testing.T) {
	t.Parallel()

	config := server.Config{Root: t.TempDir(), Socket: "/proc/swaplive-no-such-place/control.sock", HTTP: "127.0.0.1:0"}
	if err := server.Run(context.Background(), &config, func(string, ...any) {}); err == nil {
		t.Error("Run went on without a control socket")
	}

	file := filepath.Join(t.TempDir(), "in-the-way")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	config.Socket = file
	if err := server.Run(context.Background(), &config, func(string, ...any) {}); err == nil || !strings.Contains(err.Error(), "leaves it alone") {
		t.Errorf("a file in the way of the socket: %v", err)
	}

	if _, err := os.Stat(file); err != nil {
		t.Errorf("the file in the way was removed: %v", err)
	}
}

// writeProgram writes a script that can be started at once: no fork may happen while it is open for writing.
func writeProgram(path, script string) error {
	syscall.ForkLock.Lock()
	defer syscall.ForkLock.Unlock()

	if err := os.WriteFile(path, []byte(script), 0o755); err != nil { //nolint:gosec // a script that has to be executable
		return fmt.Errorf("write %s: %w", path, err)
	}

	return nil
}

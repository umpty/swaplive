package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/server"
)

func TestSystemdIsToldWhoServesNow(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "n")

	conn, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "unixgram", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(conn.Close()) })

	server.SendNotice(path, "MAINPID=42\nREADY=1")
	ignore.Err(conn.SetReadDeadline(time.Now().Add(2 * time.Second)))

	buf := make([]byte, 100)
	n, _, readErr := conn.ReadFrom(buf)
	if readErr != nil {
		t.Fatal(readErr)
	}

	if got := string(buf[:n]); got != "MAINPID=42\nREADY=1" {
		t.Errorf("systemd was told %q", got)
	}

	server.SendNotice("", "READY=1")
}

func TestTheOldProcessGetsAsMuchTimeAsTheUserSays(t *testing.T) {
	t.Parallel()

	if got := server.DrainOf(&server.Config{}); got != 30 {
		t.Errorf("default = %d", got)
	}

	if got := server.DrainOf(&server.Config{Drain: 300}); got != 300 {
		t.Errorf("set = %d", got)
	}
}

// childServes is the new process of a handover: the test binary started as "serve --root DIR".
func childServes(root string) {
	config := ignore.Val(server.LoadConfig(root))
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)

	defer cancel()

	ignore.Err(server.RunWith(ctx, &config, runnertest.New(), func(string, ...any) {}))
}

func TestTheNewProcessTakesOverTheOpenSocketsAndTheOldOneLeaves(t *testing.T) { //nolint:paralleltest,cyclop // it sends a signal to the whole process, and walks one flow
	dir, err := os.MkdirTemp("", "ho") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	socket := dir + "/c.sock"
	config := server.Config{Root: dir + "/root", Bin: os.Args[0], Socket: socket, ShipUser: nobody}

	if mkErr := os.MkdirAll(config.Root, 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}

	data := ignore.Val(json.Marshal(config))
	if writeErr := os.WriteFile(server.ConfigPath(config.Root), data, 0o600); writeErr != nil {
		t.Fatal(writeErr)
	}

	httpListener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	controlListener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	said := &notes{}

	go func() {
		done <- server.Serve(context.Background(), &config, server.Listeners{HTTP: httpListener, Control: controlListener}, runnertest.New(), said.addf)
	}()

	waitAnswer(t, httpListener.Addr().String())
	ignore.Err(syscall.Kill(os.Getpid(), syscall.SIGUSR2))

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the old process ended with %v", err)
		}
	case <-time.After(40 * time.Second):
		stacks := make([]byte, 1<<16)
		t.Fatalf("the old process did not leave; it said: %s\n%s", said.all(), stacks[:runtime.Stack(stacks, true)])
	}

	request := ignore.Val(http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+httpListener.Addr().String()+"/", http.NoBody))
	request.Host = "nothing.test"

	response, doErr := http.DefaultClient.Do(request)
	if doErr != nil {
		t.Fatalf("nobody answers on the old address: %v", doErr)
	}

	body := ignore.Val(io.ReadAll(response.Body))
	ignore.Err(response.Body.Close())

	if response.StatusCode != http.StatusNotFound || !strings.Contains(string(body), "no such site") {
		t.Errorf("the new process did not answer: %d %q", response.StatusCode, body)
	}

	var stdout strings.Builder

	if code, callErr := control.Call(socket, control.Request{Cmd: control.CmdApps, Sub: "list"}, nil, &stdout, io.Discard); callErr != nil || code != 0 {
		t.Errorf("the control socket of the new process: %d %v", code, callErr)
	}
}

// notes keeps what a server says, so that a test that fails can show it.
type notes struct {
	mu    sync.Mutex
	lines []string
}

func (n *notes) addf(format string, args ...any) {
	n.mu.Lock()
	defer n.mu.Unlock()

	n.lines = append(n.lines, time.Now().Format("15:04:05.000")+" "+fmt.Sprintf(format, args...))
}

func (n *notes) all() string {
	n.mu.Lock()
	defer n.mu.Unlock()

	return strings.Join(n.lines, "; ")
}

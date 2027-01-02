package server_test

import (
	"context"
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

type running struct {
	address, socket, marker string
	done                    chan error
	stop                    context.CancelFunc
}

// serveWith runs a server whose successor is the shell script, and returns when it answers.
func serveWith(t *testing.T, successor string) *running {
	t.Helper()

	dir, err := os.MkdirTemp("", "hf") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	run := &running{socket: dir + "/c.sock", marker: filepath.Join(dir, "started"), done: make(chan error, 1)}
	program := filepath.Join(dir, "next")

	script := "#!/bin/sh\ntouch '" + run.marker + "'\n" + successor + "\n"
	if writeErr := writeProgram(program, script); writeErr != nil {
		t.Fatal(writeErr)
	}

	httpListener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	controlListener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", run.socket)
	if err != nil {
		t.Fatal(err)
	}

	run.address = httpListener.Addr().String()
	config := server.Config{Root: dir + "/root", Bin: program, Socket: run.socket, ShipUser: nobody}

	ctx, cancel := context.WithCancel(context.Background())
	run.stop = cancel
	engineRun := runnertest.New()

	go func() {
		run.done <- server.Serve(ctx, &config, server.Listeners{HTTP: httpListener, Control: controlListener}, engineRun, func(string, ...any) {})
	}()

	t.Cleanup(func() {
		cancel()

		units := ignore.Val(engineRun.Units(context.Background(), "swaplive-"))
		for _, unit := range units {
			ignore.Err(engineRun.Stop(context.Background(), unit))
		}
	})

	waitAnswer(t, run.address)

	return run
}

func waitAnswer(t *testing.T, address string) {
	t.Helper()

	client := &http.Client{Timeout: 2 * time.Second}
	deadline := time.Now().Add(time.Minute)

	for {
		request := ignore.Val(http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+address+"/", http.NoBody))

		response, err := client.Do(request)
		if err == nil {
			ignore.Err(response.Body.Close())

			return
		}

		if time.Now().After(deadline) {
			t.Fatalf("nobody answers on %s: %v", address, err)
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func (r *running) stillServes(t *testing.T) {
	t.Helper()

	for range 100 {
		if _, err := os.Stat(r.marker); err == nil {
			break
		}

		time.Sleep(100 * time.Millisecond)
	}

	select {
	case err := <-r.done:
		t.Fatalf("the server ended although nobody took over: %v", err)
	case <-time.After(2 * time.Second):
	}

	waitAnswer(t, r.address)
}

func TestAHandoverThatFailsLeavesTheServerRunning(t *testing.T) { //nolint:paralleltest // it sends a signal to the whole process
	serveAndSignal(t, "exit 1")
}

func TestASuccessorThatEndsWithoutAWordIsNotTakenAsReady(t *testing.T) { //nolint:paralleltest // it sends a signal to the whole process
	serveAndSignal(t, "exit 0")
}

func serveAndSignal(t *testing.T, successor string) {
	t.Helper()

	run := serveWith(t, successor)
	ignore.Err(syscall.Kill(os.Getpid(), syscall.SIGUSR2))
	run.stillServes(t)
}

func TestAnUpdateStartsOnlyWhenARunningPushIsDone(t *testing.T) { //nolint:paralleltest,cyclop // it sends a signal to the whole process, and walks one flow
	run := serveWith(t, "exit 1")

	call := func(request control.Request, tar []byte) (int, string) {
		var stderr strings.Builder

		var body io.Reader
		if tar != nil {
			body, request.Tar = strings.NewReader(string(tar)), true
		}

		code, err := control.Call(run.socket, request, body, io.Discard, &stderr)
		if err != nil {
			return -1, err.Error()
		}

		return code, stderr.String()
	}

	call(control.Request{Cmd: control.CmdApps, Sub: subAdd, App: appShop, Domains: []string{shopSite}}, nil)
	call(control.Request{Cmd: control.CmdApps, Sub: subAdd, App: otherApp, Domains: []string{"other.test"}}, nil)

	gate := filepath.Join(t.TempDir(), "gate")
	pushed := make(chan int, 1)

	go func() {
		code, _ := call(control.Request{Cmd: control.CmdDeploy, App: appShop, Rev: "abcdefg"},
			runnertest.Commit("v1", "ok", `build = "touch `+gate+`.in; while [ ! -f `+gate+` ]; do sleep 0.05; done"`))
		pushed <- code
	}()

	for {
		if _, err := os.Stat(gate + ".in"); err == nil {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	ignore.Err(syscall.Kill(os.Getpid(), syscall.SIGUSR2))
	time.Sleep(time.Second)

	if _, err := os.Stat(run.marker); err == nil {
		t.Error("the new program was started while a push was running")
	}

	if code, out := call(control.Request{Cmd: control.CmdDeploy, App: otherApp, Rev: "bcdefgh"}, runnertest.Commit("v1", "ok")); code == 0 || !strings.Contains(out, "being updated") {
		t.Errorf("a push that came during the update: %d %q", code, out)
	}

	ignore.Err(os.WriteFile(gate, nil, 0o600))

	if code := <-pushed; code != 0 {
		t.Errorf("the push that was running: %d", code)
	}

	run.stillServes(t)

	if _, err := os.Stat(run.marker); err != nil {
		t.Error("after the push the new program was never started")
	}

	if code, out := call(control.Request{Cmd: control.CmdDeploy, App: otherApp, Rev: "cdefghi"}, runnertest.Commit("v2", "ok")); code != 0 {
		t.Errorf("after the failed update pushes are still refused: %q", out)
	}
}

func TestAfterAHandoverThatFailedTheServerCanStillStop(t *testing.T) { //nolint:paralleltest // it sends a signal to the whole process
	run := serveWith(t, "exit 1")
	ignore.Err(syscall.Kill(os.Getpid(), syscall.SIGUSR2))
	run.stillServes(t)

	for range 3 {
		if _, err := control.Call(run.socket, control.Request{Cmd: control.CmdApps, Sub: subList}, nil, io.Discard, io.Discard); err != nil {
			t.Fatalf("command: %v", err)
		}
	}

	run.stop()

	select {
	case err := <-run.done:
		if err != nil {
			t.Errorf("the server ended with %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the server did not stop: passing the sockets on changed them for the process that kept them")
	}
}

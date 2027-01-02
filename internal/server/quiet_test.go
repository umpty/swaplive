package server_test

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/server"
)

func TestTheControlSocketFileIsNeverRemovedByTheServer(t *testing.T) {
	t.Parallel()

	dir, err := os.MkdirTemp("", "ul") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	socket := dir + "/c.sock"

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	web := listenTCP(t)
	config := server.Config{Root: dir + "/root", Bin: noop, Socket: socket, ShipUser: nobody}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() {
		done <- server.Serve(ctx, &config, server.Listeners{HTTP: web, Control: listener}, runnertest.New(), func(string, ...any) {})
	}()

	time.Sleep(time.Second)
	cancel()

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// The file belongs to systemd, or to the process that takes over, or to the next start.
	if _, err := os.Lstat(socket); err != nil {
		t.Errorf("the server removed the socket file: %v", err)
	}
}

// askingEnv makes the test program ask for one certificate and report, so that all it prints is its own.
const askingEnv = "SWAPLIVE_TEST_ASK"

func askAndReport(dir string) {
	router := proxy.NewRouter()
	router.Set("shop", []string{covered})

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	started := time.Now()
	config := &server.Config{Root: dir, AcmeCA: os.Getenv("SWAPLIVE_TEST_CA"), AcmeRoot: filepath.Join(dir, "ca.pem")}
	report := fmt.Sprintf("%d %t", server.AskOnce(ctx, config, router, covered), time.Since(started) < 20*time.Second)

	ignore.Err(os.WriteFile(filepath.Join(dir, "report"), []byte(report), 0o600)) //nolint:gosec // the directory comes from the test that started this process
}

func TestAskingForACertificateAsksNobodyAQuestionAndTriesOnce(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	directory, _, asked := authority(t, dir)

	var printed strings.Builder

	child := exec.CommandContext(context.Background(), os.Args[0]) //nolint:gosec // the test program itself
	child.Env = append(os.Environ(), askingEnv+"="+dir, "SWAPLIVE_TEST_CA="+directory)
	child.Stdout = &printed

	if err := child.Run(); err != nil {
		t.Fatalf("the asking process: %v", err)
	}

	if printed.String() != "" {
		t.Errorf("asking for a certificate printed:\n%s", printed.String())
	}

	report := ignore.Val(os.ReadFile(filepath.Join(dir, "report"))) //nolint:gosec // a test that reads its own files
	if asked.Load() == 0 || string(report) != "1 true" {
		t.Errorf("asked %d times, failures and in time: %q", asked.Load(), report)
	}
}

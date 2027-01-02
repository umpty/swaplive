package server_test

import (
	"context"
	"io"
	"net"
	"os"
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

func TestAskingForACertificateAsksNobodyAQuestionAndTriesOnce(t *testing.T) { //nolint:paralleltest // it takes over the output of the whole process
	dir := t.TempDir()
	directory, rootFile, asked := authority(t, dir)
	router := proxy.NewRouter()
	router.Set("shop", []string{covered})

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}

	output := os.Stdout
	os.Stdout = writer

	printed := make(chan string, 1)

	go func() {
		data := ignore.Val(io.ReadAll(reader))
		printed <- string(data)
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	started := time.Now()
	failures := server.AskOnce(ctx, &server.Config{Root: dir, AcmeCA: directory, AcmeRoot: rootFile}, router, covered)
	took := time.Since(started)

	os.Stdout = output
	ignore.Err(writer.Close())

	if text := <-printed; text != "" {
		t.Errorf("asking for a certificate printed:\n%s", text)
	}

	if asked.Load() == 0 || failures != 1 || took > 20*time.Second {
		t.Errorf("asked %d times, %d failures noted, after %s", asked.Load(), failures, took.Round(time.Second))
	}
}

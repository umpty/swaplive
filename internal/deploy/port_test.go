package deploy_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/runner/runnertest"
)

func TestAnAnswerFromAnotherProgramOnThePortIsNotTheNewVersion(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	stranger := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		_ = ignore.Val(io.WriteString(rw, "a stranger"))
	}))
	t.Cleanup(stranger.Close)

	address := ignore.Val(url.Parse(stranger.URL))
	_, text, err := net.SplitHostPort(address.Host)
	if err != nil {
		t.Fatal(err)
	}

	taken := ignore.Val(strconv.Atoi(text))
	w.engine.Port = func() (int, error) { return taken, nil }

	rep := &recorder{confirm: true}
	err = w.engine.Deploy(context.Background(), "shop", deployRequest(runnertest.Commit("v2", good)), rep)
	if err == nil || !strings.Contains(err.Error(), "release 1 still serves") {
		t.Errorf("a push whose port belongs to another program: %v\n%s", err, rep.text())
	}

	w.serves("v1")
}

func TestAPortThatWasTakenInTheMeantimeIsTriedAgainOnAnother(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	holder, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(holder.Close()) })

	address, ok := holder.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("not a tcp address")
	}

	var picked int

	w.engine.Port = func() (int, error) {
		picked++
		if picked == 1 {
			return address.Port, nil
		}

		return freeTestPort(t), nil
	}

	rep := &recorder{confirm: true}
	if err := w.engine.Deploy(context.Background(), "shop", deployRequest(runnertest.Commit("v2", good)), rep); err != nil {
		t.Fatalf("push: %v\n%s", err, rep.text())
	}

	w.serves("v2")

	if !strings.Contains(rep.text(), "taken by another program") {
		t.Errorf("the push does not say what happened:\n%s", rep.text())
	}
}

func freeTestPort(t *testing.T) int {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	defer func() { ignore.Err(listener.Close()) }()

	address, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("not a tcp address")
	}

	return address.Port
}

// releasing lets go of the port as soon as the release is stopped, like a passing connection that holds it for a moment.
type releasing struct {
	runner.Runner

	holder net.Listener
}

func (r *releasing) Stop(ctx context.Context, unit string) error {
	ignore.Err(r.holder.Close())

	return r.Runner.Stop(ctx, unit) //nolint:wrapcheck // the test wants the error as it is
}

func TestAReleaseThatCouldNotHaveItsPortGetsAnotherEvenWhenThePortIsFreeAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t)
	if _, err := w.push(runnertest.Commit("v1", good), "abcdefg"); err != nil {
		t.Fatal(err)
	}

	holder, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	address, ok := holder.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("not a tcp address")
	}

	var picked int

	w.engine.Run = &releasing{Runner: w.run, holder: holder}
	w.engine.Port = func() (int, error) {
		picked++
		if picked == 1 {
			return address.Port, nil
		}

		return freeTestPort(t), nil
	}

	rep := &recorder{confirm: true}
	if err := w.engine.Deploy(context.Background(), "shop", deployRequest(runnertest.Commit("v2", good)), rep); err != nil {
		t.Fatalf("push: %v\n%s", err, rep.text())
	}

	w.serves("v2")
}

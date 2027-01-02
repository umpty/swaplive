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

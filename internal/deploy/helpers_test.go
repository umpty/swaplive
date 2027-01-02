package deploy_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/state"
)

func TestMain(m *testing.M) {
	if runnertest.RunApp() {
		return
	}

	m.Run()
}

const (
	shopHost = "shop.test"
	sleeper  = "sleep 30"
)

type recorder struct {
	mu      sync.Mutex
	lines   []string
	confirm bool
}

func (r *recorder) Say(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.lines = append(r.lines, line)
}

func (r *recorder) Confirm() bool { return r.confirm }

func (r *recorder) text() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return strings.Join(r.lines, "\n")
}

type world struct {
	t      *testing.T
	engine *deploy.Engine
	router *proxy.Router
	store  *state.Store
	run    *runnertest.Local
}

func newWorld(t *testing.T) *world {
	t.Helper()

	store := state.Open(t.TempDir(), nil)
	run := runnertest.New()
	router := proxy.NewRouter()
	engine := deploy.New(store, run, router, "/bin/true")

	t.Cleanup(func() {
		for _, name := range []string{"shop", "other"} {
			units := ignore.Val(run.Units(context.Background(), "swaplive-"+name+"."))
			for _, unit := range units {
				ignore.Err(run.Stop(context.Background(), unit))
			}
		}

		engine.Wait()
	})

	w := &world{t: t, engine: engine, router: router, store: store, run: run}
	w.addApp("shop", shopHost)

	return w
}

func (w *world) addApp(name, domain string) {
	w.t.Helper()

	if err := w.engine.AddApp(context.Background(), name, []string{domain}, "", &recorder{}); err != nil {
		w.t.Fatalf("add %s: %v", name, err)
	}
}

func (w *world) push(archive []byte, rev string) (*recorder, error) {
	w.t.Helper()

	rep := &recorder{confirm: true}
	err := w.engine.Deploy(context.Background(), "shop", deploy.Request{Rev: rev, Subject: "subject of " + rev, Tar: bytes.NewReader(archive), Hint: "swaplive", Confirm: true}, rep)
	if err != nil {
		return rep, fmt.Errorf("deploy: %w\n%s", err, rep.text())
	}

	return rep, nil
}

func (w *world) get(host, path string) (code int, body string) {
	w.t.Helper()

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, http.NoBody)
	request.Host = host
	recorded := httptest.NewRecorder()
	w.router.ServeHTTP(recorded, request)

	data := ignore.Val(io.ReadAll(recorded.Body))

	return recorded.Code, strings.TrimSpace(string(data))
}

func (w *world) serves(version string) {
	w.t.Helper()

	if code, body := w.get(shopHost, "/"); code != http.StatusOK || body != version {
		w.t.Fatalf("shop answers %d %q, want 200 %q", code, body, version)
	}
}

func deployRequest(archive []byte) deploy.Request {
	return deploy.Request{Rev: "abcdefg", Tar: bytes.NewReader(archive), Hint: "swaplive"}
}

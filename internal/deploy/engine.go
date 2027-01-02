package deploy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/ship"
	"github.com/umpty/swaplive/internal/state"
	"github.com/umpty/swaplive/internal/text"
)

const (
	logLines   = 20
	twoDays    = 48 * time.Hour
	hoursInDay = 24
	maxSubject = 200
	shortRev   = 7
)

// Engine does the work of the server.
type Engine struct {
	Store  *state.Store
	Run    runner.Runner
	Router *proxy.Router
	Keep   int
	Self   string
	Ship   Ship
	Logf   func(format string, args ...any)
	// Port picks the port a release is to listen on. Nil asks the system for a free one.
	Port func() (int, error)
	// Heir reports whether the process that this one took over from is still there, finishing old releases.
	// Nil means that there was none.
	Heir func() bool

	mu sync.Mutex
	// routing is held while the live release of an app and where its requests go are read or changed together.
	routing sync.Mutex
	// draining are the old units that this process still lets finish.
	draining map[string]bool
	swept    bool
	busy     map[string]job
	drains   sync.WaitGroup
	closing  bool
	retry    map[string]*backoff
}

// Reporter receives the lines a person sees and decides whether the switch may go on.
type Reporter interface {
	Say(line string)
	Confirm() bool
}

// Request is one push.
type Request struct {
	Rev     string
	Subject string
	Tar     io.Reader
	Hint    string
	Confirm bool
}

// change is one attempt to put a release live.
type change struct {
	e        *Engine
	ctx      context.Context //nolint:containedctx // a change lives for one request and carries its context
	app      state.App
	rel      state.Release
	cfg      ship.Config
	rep      Reporter
	filter   *text.Filter
	settings map[string]string
	hint     string
	before   int64
	started  time.Time
	unit     string
	// pushed says that this change is a push.
	pushed bool
}

func (e *Engine) begin(app, what string) (func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.closing {
		return nil, failf("swaplive is being updated, try again in a moment")
	}

	if busy, ok := e.busy[app]; ok {
		return nil, failf("%s is busy with %s since %s, try again when it is done", app, busy.what, humanAge(time.Since(busy.since)))
	}

	unlock, err := e.lockFile(app)
	if err != nil {
		return nil, err
	}

	e.busy[app] = job{what: what, since: time.Now()}

	return func() {
		e.mu.Lock()
		delete(e.busy, app)
		e.mu.Unlock()
		unlock()
	}, nil
}

type job struct {
	what  string
	since time.Time
}

func (e *Engine) newChange(ctx context.Context, name string, rep Reporter, hint string) (*change, error) {
	app, err := e.Store.App(name)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	settings, err := e.Store.Settings(name)
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}

	return &change{
		e: e, ctx: ctx, app: app, rep: rep, settings: settings, hint: hint,
		filter: text.NewFilter(e.secretValues(name)), before: e.Router.Failures(name), started: time.Now(),
	}, nil
}

func (c *change) sayf(format string, args ...any) {
	c.rep.Say(c.filter.Safe(fmt.Sprintf(format, args...)))
}

func (c *change) output() io.Writer {
	return &lineWriter{say: func(line string) { c.rep.Say(c.filter.Safe(line)) }}
}

type lineWriter struct {
	say func(string)
	buf []byte
}

const maxLine = 4096

func (w *lineWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)

	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 && len(w.buf) < maxLine {
			break
		}

		if i < 0 {
			i = maxLine
		}

		w.say("  " + strings.TrimRight(string(w.buf[:i]), "\r\n"))
		w.buf = w.buf[min(i+1, len(w.buf)):]
	}

	return len(p), nil
}

func (c *change) previous() string {
	if c.app.Live.N == 0 {
		return "nothing was running before"
	}

	return fmt.Sprintf("release %d still serves", c.app.Live.N)
}

func (c *change) fail(err error) error {
	c.cleanup()

	message := err.Error()
	if state.IsFull(err) {
		message = "the disk of the server is full"
	}

	tail := ""
	if c.rel.Migrates {
		tail = ". The migration step did run: the database may have changed, and going back does not bring the data back"
	}

	return failf("release %d failed: %s. Nothing was switched, %s%s", c.rel.N, message, c.previous(), tail)
}

func (c *change) cleanup() {
	ctx := context.WithoutCancel(c.ctx)

	if c.unit != "" {
		ignore.Err(c.e.Run.Stop(ctx, c.unit))
	}

	if c.rel.N > 0 && c.rel.N != c.app.Live.N {
		ignore.Err(c.e.Run.Stop(ctx, c.buildUnit("build")))
		ignore.Err(c.e.Run.Stop(ctx, c.buildUnit("migrate")))
		ignore.Err(c.e.Store.RemoveRelease(c.app.Name, c.rel.N))
		if !c.rel.Migrates {
			c.giveBackNumber()
		}
	}
}

func (c *change) giveBackNumber() {
	fresh, err := c.e.Store.App(c.app.Name)
	if err == nil && fresh.Next == c.rel.N {
		fresh.Next--
		ignore.Err(c.e.Store.SaveApp(&fresh, false))
	}
}

func (c *change) buildUnit(step string) string {
	return fmt.Sprintf("swaplive-%s.%d-%s", c.app.Name, c.rel.N, step)
}

func shortOf(rev string) string {
	if len(rev) > shortRev {
		return rev[:shortRev]
	}

	return rev
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(text.Clean(s)), " ")
	if len(s) > maxSubject {
		s = string([]rune(s)[:maxSubject/2]) + "..."
	}

	return s
}

func freePort() (int, error) {
	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find a free port: %w", err)
	}

	defer func() { ignore.Err(listener.Close()) }()

	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		return 0, failf("no port")
	}

	return addr.Port, nil
}

func humanAge(age time.Duration) string {
	switch {
	case age < time.Minute:
		return fmt.Sprintf("%d s", int(age.Seconds()))
	case age < time.Hour:
		return fmt.Sprintf("%d min", int(age.Minutes()))
	case age < twoDays:
		return fmt.Sprintf("%d hours", int(age.Hours()))
	default:
		return strconv.Itoa(int(age.Hours()/hoursInDay)) + " days"
	}
}

const defaultKeep = 5

// New returns an engine. Keep is how many finished releases stay on disk.
func New(store *state.Store, run runner.Runner, router *proxy.Router, self string) *Engine {
	return &Engine{Store: store, Run: run, Router: router, Keep: defaultKeep, Self: self, Ship: Ship{UID: -1, GID: -1}, Logf: func(string, ...any) {}, busy: map[string]job{}, retry: map[string]*backoff{}, draining: map[string]bool{}}
}

// Wait returns when the old releases that are draining have stopped.
func (e *Engine) Wait() { e.drains.Wait() }

// secretValues is every value that is a setting now or ever was one.
func (e *Engine) secretValues(app string) []string {
	values := e.Store.SeenSecrets(app)

	if settings, err := e.Store.Settings(app); err == nil {
		for _, value := range settings {
			values = append(values, value)
		}
	}

	return values
}

// Hide replaces every value that is or was a setting of the app, and makes the text safe to print.
func (e *Engine) Hide(app, s string) string {
	return text.NewFilter(e.secretValues(app)).Safe(s)
}

// releasesOf lists the releases of an app. A damaged record is skipped and logged.
func (e *Engine) releasesOf(app string) ([]state.Release, error) {
	releases, err := e.Store.Releases(app)

	if _, ok := errors.AsType[*state.DamagedError](err); ok {
		e.Logf("%s: %v", app, err)

		return releases, nil
	}

	return releases, err //nolint:wrapcheck // the store names what it was reading
}

// appsOf lists the apps. A damaged one is skipped and logged.
func (e *Engine) appsOf() ([]state.App, error) {
	apps, err := e.Store.Apps()

	if _, ok := errors.AsType[*state.DamagedError](err); ok {
		e.Logf("%v", err)

		return apps, nil
	}

	return apps, err //nolint:wrapcheck // the store names what it was reading
}

// lockFile keeps two server processes, the old and the new one during an update, from changing one app at once.
func (e *Engine) lockFile(app string) (func(), error) {
	file, err := os.Open(e.Store.AppDir(app))
	if err != nil {
		return func() {}, nil //nolint:nilerr // an app that is being added has no directory yet
	}

	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		ignore.Err(file.Close())

		return nil, failf("%s is being changed by another process of swaplive (an update is under way), try again in a moment", app)
	}

	return func() {
		ignore.Err(syscall.Flock(int(file.Fd()), syscall.LOCK_UN))
		ignore.Err(file.Close())
	}, nil
}

const idlePoll = 100 * time.Millisecond

// Quiesce refuses new changes and returns when the running ones are done.
func (e *Engine) Quiesce(ctx context.Context) error {
	e.mu.Lock()
	e.closing = true
	e.mu.Unlock()

	for {
		e.mu.Lock()
		running := len(e.busy)
		e.mu.Unlock()

		if running == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			e.Resume()

			return fmt.Errorf("a change was still running: %w", ctx.Err())
		case <-time.After(idlePoll):
		}
	}
}

// Resume takes changes again.
func (e *Engine) Resume() {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.closing = false
}

func (e *Engine) port() (int, error) {
	if e.Port != nil {
		return e.Port()
	}

	return freePort()
}

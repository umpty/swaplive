package deploy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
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

	mu     sync.Mutex
	busy   map[string]job
	drains sync.WaitGroup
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
}

func (e *Engine) begin(app, what string) (func(), error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if busy, ok := e.busy[app]; ok {
		return nil, failf("%s is busy with %s since %s, try again when it is done", app, busy.what, humanAge(time.Since(busy.since)))
	}

	e.busy[app] = job{what: what, since: time.Now()}

	return func() {
		e.mu.Lock()
		delete(e.busy, app)
		e.mu.Unlock()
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

	values := make([]string, 0, len(settings))
	for _, value := range settings {
		values = append(values, value)
	}

	return &change{
		e: e, ctx: ctx, app: app, rep: rep, settings: settings, hint: hint,
		filter: text.NewFilter(values), before: e.Router.Failures(name), started: time.Now(),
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

	return failf("release %d failed: %s. Nothing was switched, %s", c.rel.N, message, c.previous())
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
		c.giveBackNumber()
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
	return &Engine{Store: store, Run: run, Router: router, Keep: defaultKeep, Self: self, Ship: Ship{UID: -1, GID: -1}, Logf: func(string, ...any) {}, busy: map[string]job{}}
}

// Wait returns when the old releases that are draining have stopped.
func (e *Engine) Wait() { e.drains.Wait() }

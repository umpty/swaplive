package deploy

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/ship"
	"github.com/umpty/swaplive/internal/state"
)

// Attach sends requests to the releases that already run, before anything else is done. It is quick and starts nothing.
func (e *Engine) Attach(ctx context.Context) {
	apps, err := e.appsOf()
	if err != nil {
		e.Logf("list apps: %v", err)

		return
	}

	for _, app := range apps { //nolint:gocritic // the records are small and only read
		e.Router.Set(app.Name, app.Domains)

		if app.Live.N > 0 && e.Run.Active(ctx, app.Live.Unit) {
			e.Router.Switch(app.Name, app.Live.Port)
		}
	}
}

// Reconcile brings the server in line with what is on disk after a start: it clears
// what an interrupted change left behind and runs the live release of every app.
func (e *Engine) Reconcile(ctx context.Context) {
	apps, err := e.appsOf()
	if err != nil {
		e.Logf("list apps: %v", err)

		return
	}

	for _, app := range apps { //nolint:gocritic // the records are small and only read
		e.Router.Set(app.Name, app.Domains)
	}

	for _, app := range apps { //nolint:gocritic // the records are small and only read
		if err := e.recoverApp(ctx, app.Name); err != nil {
			e.Logf("%s: %v", app.Name, err)
		}
	}
}

func (e *Engine) recoverApp(ctx context.Context, name string) error {
	end, err := e.begin(name, "starting up")
	if err != nil {
		return err
	}

	defer end()

	app, err := e.Store.App(name)
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	e.clearInterrupted(&app)
	if e.Heir == nil || !e.Heir() {
		e.stopStrays(ctx, app)
	}

	lost, err := e.route(ctx, name)
	if err != nil || !lost {
		return err
	}

	// The system may still know the unit. It is ended first, so that an application never runs twice.
	if err := e.Run.Stop(ctx, app.Live.Unit); err != nil {
		return fmt.Errorf("stop %s: %w", app.Live.Unit, err)
	}

	return e.restart(ctx, app)
}

// route sends requests to the live release while it serves, and away from it while it does not run. A unit that
// the system is about to start again is left to the system. It reports a release that nothing will start again.
// When the system can not say what a unit does, nothing changes.
func (e *Engine) route(ctx context.Context, name string) (lost bool, err error) {
	e.routing.Lock()
	defer e.routing.Unlock()

	app, err := e.Store.App(name)
	if err != nil {
		return false, fmt.Errorf("%w", err)
	}

	if app.Live.N == 0 {
		return false, nil
	}

	unit, port := app.Live.Unit, app.Live.Port

	condition, err := e.Run.State(ctx, unit)
	if err != nil {
		return false, fmt.Errorf("ask about %s: %w", unit, err)
	}

	if condition != runner.Up {
		e.Router.Switch(name, 0)

		return condition == runner.Gone || e.taken(ctx, unit, port), nil
	}

	if e.Router.Port(name) == port {
		return false, nil
	}

	own, err := e.Run.Listens(ctx, unit, port)
	if err != nil {
		return false, fmt.Errorf("ask who listens for %s: %w", unit, err)
	}

	if own {
		e.Router.Switch(name, port)
		e.Logf("%s: release %d answers", name, app.Live.N)
	}

	return false, nil
}

const dialLimit = time.Second

// taken reports whether another program answers on the port of a unit that does not run.
func (e *Engine) taken(ctx context.Context, unit string, port int) bool {
	conn, err := (&net.Dialer{Timeout: dialLimit}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return false
	}

	ignore.Err(conn.Close())

	own, err := e.Run.Listens(ctx, unit, port)

	return err == nil && !own
}

func (e *Engine) clearInterrupted(app *state.App) {
	releases, err := e.releasesOf(app.Name)
	if err != nil {
		e.Logf("%s: list releases: %v", app.Name, err)

		return
	}

	for _, release := range releases { //nolint:gocritic // the records are small and only read
		switch {
		case release.N == app.Live.N && release.Status != state.Live:
			release.Status = state.Live
			ignore.Err(e.Store.SaveRelease(app.Name, &release))
		case release.N != app.Live.N && (release.Status == state.Building || release.Status == state.Ready):
			e.Logf("%s: release %d was never finished, removed", app.Name, release.N)
			ignore.Err(e.Store.RemoveRelease(app.Name, release.N))
		case release.N != app.Live.N && release.Status == state.Live:
			release.Status = state.Old
			ignore.Err(e.Store.SaveRelease(app.Name, &release))
		}
	}
}

func (e *Engine) stopStrays(ctx context.Context, app state.App) { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	units, err := e.Run.Units(ctx, "swaplive-"+app.Name+".")
	if err != nil {
		e.Logf("%s: list units: %v", app.Name, err)

		return
	}

	for _, unit := range units {
		if unit != app.Live.Unit && !e.drainingNow(unit) {
			ignore.Err(e.Run.Stop(ctx, unit))
		}
	}
}

func (e *Engine) restart(ctx context.Context, app state.App) error { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	release, err := e.Store.Release(app.Name, app.Live.N)
	if err != nil {
		return fmt.Errorf("the live release is gone: %w", err)
	}

	c, err := e.newChange(ctx, app.Name, discard{}, "swaplive")
	if err != nil {
		return err
	}

	c.rel = release

	c.cfg, err = ship.Parse([]byte(release.Config))
	if err != nil {
		return fmt.Errorf("release %d: %w", release.N, err)
	}

	port, err := e.port() //nolint:contextcheck // the context of the request is kept in the change
	if err != nil {
		return err
	}

	c.unit = fmt.Sprintf("swaplive-%s.%d-%d", app.Name, release.N, port)
	job := c.job(c.unit, c.cfg.Start, true)
	job.Env["PORT"] = strconv.Itoa(port)

	if err := e.Run.Start(ctx, job); err != nil {
		return fmt.Errorf("start release %d: %w", release.N, err)
	}

	limit := time.Duration(c.cfg.CheckTimeout) * secondsPerStep

	active := func() bool { return e.Run.Active(ctx, c.unit) }
	own := func() (bool, error) { return e.Run.Listens(ctx, c.unit, port) }

	if _, err := probe(ctx, port, c.cfg.Check, limit, active, own); err != nil {
		ignore.Err(e.Run.Stop(ctx, c.unit))

		return fmt.Errorf("release %d did not come up: %w", release.N, err)
	}

	app.Live = state.Instance{N: release.N, Port: port, Unit: c.unit}
	if _, err := e.record(&app, true); err != nil {
		return fmt.Errorf("record: %w", err)
	}

	e.Logf("%s: release %d started again", app.Name, release.N)

	return nil
}

type discard struct{}

func (discard) Say(string)    {}
func (discard) Confirm() bool { return true }

type backoff struct {
	next  time.Time
	delay time.Duration
}

const (
	firstDelay = 5 * time.Second
	maxDelay   = 5 * time.Minute
	growth     = 2
)

// Revive looks after the live releases: it sends requests to those that serve and starts again those that
// nothing else will start, with growing pauses between tries. While one is down visitors get "not running",
// never the port of something else.
func (e *Engine) Revive(ctx context.Context) {
	ignore.Err(e.Store.EnsureReserve())

	apps, err := e.appsOf()
	if err != nil {
		e.Logf("list apps: %v", err)
	}

	e.sweep(ctx, apps)

	for i := range apps {
		app := &apps[i]

		lost, err := e.route(ctx, app.Name)

		switch {
		case err != nil:
			e.Logf("%s: %v", app.Name, err)
		case lost:
			e.reviveOne(ctx, app)
		default:
			e.forget(app.Name)
		}
	}
}

// sweep ends, once the process that this one took over from has left, what that one may have left running.
func (e *Engine) sweep(ctx context.Context, apps []state.App) {
	if e.swept || e.Heir == nil || e.Heir() {
		return
	}

	done := true

	for i := range apps {
		end, err := e.begin(apps[i].Name, "clearing up")
		if err != nil {
			done = false

			continue
		}

		if app, err := e.Store.App(apps[i].Name); err == nil {
			e.stopStrays(ctx, app)
		}

		end()
	}

	e.swept = done
}

func (e *Engine) forget(name string) {
	e.mu.Lock()
	delete(e.retry, name)
	e.mu.Unlock()
}

func (e *Engine) reviveOne(ctx context.Context, app *state.App) {
	e.mu.Lock()
	wait := e.retry[app.Name]
	e.mu.Unlock()

	if wait != nil && time.Now().Before(wait.next) {
		return
	}

	err := e.recoverApp(ctx, app.Name)
	if err == nil {
		e.forget(app.Name)

		return
	}

	e.mu.Lock()
	defer e.mu.Unlock()

	if wait == nil {
		wait = &backoff{delay: firstDelay / growth}
	}

	wait.delay = min(wait.delay*growth, maxDelay)
	wait.next = time.Now().Add(wait.delay)
	e.retry[app.Name] = wait
	e.Logf("%s: release %d is not running, the next try is in %s: %v", app.Name, app.Live.N, wait.delay, err)
}

// Watch calls Revive until ctx ends.
func (e *Engine) Watch(ctx context.Context, every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.Revive(ctx)
		}
	}
}

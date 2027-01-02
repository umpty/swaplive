package deploy

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/ship"
	"github.com/umpty/swaplive/internal/state"
)

const (
	secondsPerStep = time.Second
	fixedHidden    = 3
	openMode       = 0o644
)

// Deploy builds a pushed commit, tries it next to the live release and switches to it.
func (e *Engine) Deploy(ctx context.Context, app string, req Request, rep Reporter) error {
	end, err := e.begin(app, "a push")
	if err != nil {
		return err
	}

	defer end()

	ignore.Err(e.Store.EnsureReserve())

	c, err := e.newChange(ctx, app, rep, req.Hint)
	if err != nil {
		return err
	}

	if c.app.LastPush.Rev != "" && !e.seen(&c.app) {
		rep.Say(strings.TrimSpace(e.pushNote(&c.app)))
	}

	if err := c.deploy(req); err != nil { //nolint:contextcheck // the context of the request is kept in the change
		return c.fail(err) //nolint:contextcheck // the context of the request is kept in the change
	}

	return nil
}

func (c *change) deploy(req Request) error {
	c.rel = state.Release{Rev: req.Rev, Subject: oneLine(req.Subject), Created: time.Now().UTC()}
	if err := c.e.Store.NewRelease(c.app.Name, &c.rel); err != nil {
		return fmt.Errorf("start release: %w", err)
	}

	c.sayf("receiving %s as release %d  %s", shortOf(req.Rev), c.rel.N, c.rel.Subject)

	c.pushed = true

	if err := c.unpack(req); err != nil {
		return err
	}

	if err := c.prepare(); err != nil {
		return err
	}

	if err := c.runSteps(); err != nil {
		return err
	}

	return c.goLive(req.Confirm, false)
}

func (c *change) unpack(req Request) error {
	return extract(req.Tar, c.e.Store.SrcDir(c.app.Name, c.rel.N), c.app.UID, c.app.GID)
}

func (c *change) prepare() error {
	data, err := os.ReadFile(filepath.Join(c.e.Store.SrcDir(c.app.Name, c.rel.N), ship.File))
	if err != nil {
		return failf("the commit has no %s in its top directory, it says how to build, start and check the application", ship.File)
	}

	c.cfg, err = ship.Parse(data)
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	c.rel.Config = string(data)
	c.rel.Settings = names(c.settings)

	if err := c.e.Store.SaveRelease(c.app.Name, &c.rel); err != nil {
		return fmt.Errorf("save release: %w", err)
	}

	return nil
}

func names(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}

	slices.Sort(keys)

	return keys
}

func (c *change) runSteps() error {
	if c.cfg.Build != "" {
		started := time.Now()
		c.sayf("building %s  (%s)", shortOf(c.rel.Rev), c.cfg.Build)

		job := c.job(c.buildUnit("build"), c.cfg.Build, false)
		job.MemoryMax = c.cfg.BuildMemory
		job.Timeout = time.Duration(c.cfg.BuildTimeout) * secondsPerStep
		job.Hidden = c.hiddenFromBuild()

		cleanup, err := c.buildSettings(&job)
		if err != nil {
			return err
		}

		defer cleanup()

		if err := c.e.Run.Build(c.ctx, job, c.output()); err != nil {
			return failf("the build failed (%v), its output is above", err)
		}

		c.sayf("built in %.1f s", time.Since(started).Seconds())
	}

	if err := c.e.Store.WriteEnv(c.app.Name, c.rel.N, c.settings); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}

	return c.migrate()
}

func (c *change) migrate() error {
	if c.cfg.Migrate == "" {
		return nil
	}

	c.rel.Migrates = true
	if err := c.e.Store.SaveRelease(c.app.Name, &c.rel); err != nil {
		return fmt.Errorf("save release: %w", err)
	}

	if err := c.rememberMigration(); err != nil {
		return err
	}

	c.sayf("running the migration step  (%s)", c.cfg.Migrate)

	job := c.job(c.buildUnit("migrate"), c.cfg.Migrate, true)
	job.Timeout = time.Duration(c.cfg.BuildTimeout) * secondsPerStep

	if err := c.e.Run.Build(c.ctx, job, c.output()); err != nil {
		return failf("the migration step failed (%v), its output is above.  The migration is remembered, so going back past it asks for a second word", err)
	}

	return nil
}

func (c *change) job(unit, command string, withEnv bool) runner.Job { //nolint:revive // it names the one question the caller answers
	src := c.e.Store.SrcDir(c.app.Name, c.rel.N)
	job := runner.Job{
		Unit: unit, Dir: src, User: c.app.User, Command: command,
		Env: map[string]string{
			"HOME":             c.e.Store.HomeDir(c.app.Name),
			"DATA_DIR":         c.e.Store.DataDir(c.app.Name),
			"SWAPLIVE_APP":     c.app.Name,
			"SWAPLIVE_RELEASE": strconv.Itoa(c.rel.N),
		},
		Writable: []string{src, c.e.Store.DataDir(c.app.Name), c.e.Store.HomeDir(c.app.Name)},
	}
	if withEnv {
		job.EnvFile = c.e.Store.EnvPath(c.app.Name, c.rel.N)
	}

	return job
}

func (c *change) goLive(confirm, emergency bool) error { //nolint:revive // it names the one question the caller answers
	port, took, err := c.trial()
	if err != nil {
		return err
	}

	c.sayf("started on trial, GET %s 200  %.1f s", c.cfg.Check, took.Seconds())

	c.rel.Status = state.Ready
	ignore.Err(c.e.Store.SaveRelease(c.app.Name, &c.rel))

	if confirm && !c.rep.Confirm() {
		return failf("the connection was cut before the switch")
	}

	if c.ctx.Err() != nil {
		return failf("it was stopped before the switch")
	}

	return c.switchTo(port, emergency)
}

// lastWords is what the new version wrote last, read while its unit is still known.
func (c *change) lastWords() string {
	logs, err := c.e.Run.Logs(context.WithoutCancel(c.ctx), c.unit, logLines)
	if err != nil {
		return ""
	}

	return strings.TrimRight(logs, "\n")
}

func (c *change) explain(err error, logs string) error {
	if strings.TrimSpace(logs) == "" {
		return err
	}

	c.sayf("what the new version wrote last:")

	for line := range strings.SplitSeq(logs, "\n") {
		c.sayf("  %s", line)
	}

	return err
}

func (c *change) switchTo(port int, emergency bool) error { //nolint:revive // it names the one difference of going back
	fresh, err := c.e.Store.App(c.app.Name)
	if err != nil {
		return fmt.Errorf("record the switch: %w", err)
	}

	previous := c.app.Live
	fresh.Live = state.Instance{N: c.rel.N, Port: port, Unit: c.unit}

	if c.pushed {
		// Part of the switch itself: the new release is never live without this note.
		fresh.LastPush = state.Push{Rev: c.rel.Rev, Release: c.rel.N}
	}

	old, err := c.e.record(&fresh, emergency)
	if err != nil {
		return fmt.Errorf("record the switch: %w", err)
	}

	c.app = fresh

	c.rel.Status = state.Live
	ignore.Err(c.e.Store.SaveRelease(c.app.Name, &c.rel))

	if old, err := c.e.Store.Release(c.app.Name, previous.N); err == nil && previous.N != c.rel.N {
		old.Status = state.Old
		ignore.Err(c.e.Store.SaveRelease(c.app.Name, &old))
	}

	failed := c.e.Router.Failures(c.app.Name) - c.before
	c.unit = ""

	c.sayf("switched. %d requests failed so far. %s", failed, c.advice(previous.N))
	c.retire(old, previous)

	// Only a new release makes room: going back deletes nothing, whatever the older release said about how many to keep.
	if !emergency {
		c.prune()
	}

	return nil
}

// record makes the live release of app the recorded one and sends requests to it, in one step for whoever watches.
func (e *Engine) record(app *state.App, emergency bool) (*proxy.Target, error) {
	e.routing.Lock()
	defer e.routing.Unlock()

	if err := e.Store.SaveApp(app, emergency); err != nil {
		return nil, err //nolint:wrapcheck // the caller says what was being recorded
	}

	return e.Router.Switch(app.Name, app.Live.Port), nil
}

// startDraining keeps an old unit from being taken for a left over while it finishes.
func (e *Engine) startDraining(unit string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	e.draining[unit] = true
}

func (e *Engine) stopDraining(unit string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	delete(e.draining, unit)
}

func (e *Engine) drainingNow(unit string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()

	return e.draining[unit]
}

func (c *change) advice(previous int) string {
	if previous == 0 || previous == c.rel.N {
		return "First release, nothing to go back to yet."
	}

	return fmt.Sprintf("Back with: %s back %s", c.hint, c.app.Name)
}

func (c *change) retire(old *proxy.Target, previous state.Instance) {
	if previous.Unit == "" || previous.Unit == c.app.Live.Unit {
		return
	}

	limit := time.Duration(c.cfg.Drain) * secondsPerStep
	e := c.e

	e.startDraining(previous.Unit)
	e.drains.Go(func() {
		defer e.stopDraining(previous.Unit)

		if !old.Drain(context.Background(), limit) {
			e.Logf("%s: requests were still running after %d s, the old release was stopped", c.app.Name, int(limit.Seconds()))
		}

		if err := e.Run.Stop(context.Background(), previous.Unit); err != nil {
			e.Logf("%s: stop %s: %v", c.app.Name, previous.Unit, err)
		}
	})
}

func (c *change) prune() {
	releases, err := c.e.releasesOf(c.app.Name)
	if err != nil {
		return
	}

	var finished []state.Release

	for _, release := range releases { //nolint:gocritic // the records are small and only read
		if release.Status == state.Live || release.Status == state.Old {
			finished = append(finished, release)
		}
	}

	keep := c.cfg.Keep
	if keep == 0 {
		keep = c.e.Keep
	}

	for len(finished) > keep {
		oldest := finished[0]
		finished = finished[1:]

		if oldest.N != c.app.Live.N {
			ignore.Err(c.e.Store.RemoveRelease(c.app.Name, oldest.N))
		}
	}
}

func (c *change) rememberMigration() error {
	fresh, err := c.e.Store.App(c.app.Name)
	if err != nil {
		return fmt.Errorf("remember the migration: %w", err)
	}

	fresh.Migrated = max(fresh.Migrated, c.rel.N)

	if err := c.e.Store.SaveApp(&fresh, false); err != nil {
		return fmt.Errorf("remember the migration: %w", err)
	}

	c.app.Migrated = fresh.Migrated

	return nil
}

// hiddenFromBuild lists what the build may not see: the settings of every release and of the app, and the data.
func (c *change) hiddenFromBuild() []string {
	releases := ignore.Val(c.e.releasesOf(c.app.Name))
	hidden := make([]string, 0, len(releases)+fixedHidden)
	hidden = append(hidden, filepath.Join(c.e.Store.AppDir(c.app.Name), "settings.json"), filepath.Join(c.e.Store.AppDir(c.app.Name), "seen.json"), c.e.Store.DataDir(c.app.Name))

	for _, release := range releases { //nolint:gocritic // the records are small and only read
		hidden = append(hidden, c.e.Store.EnvPath(c.app.Name, release.N))
	}

	return hidden
}

// buildSettings gives the build the settings that the repository marked for it, and no others.
func (c *change) buildSettings(job *runner.Job) (func(), error) {
	if len(c.cfg.BuildEnv) == 0 {
		return func() {}, nil
	}

	marked := map[string]string{}

	for _, name := range c.cfg.BuildEnv {
		if value, ok := c.settings[name]; ok {
			marked[name] = value
		}
	}

	path, err := c.e.Store.WriteBuildEnv(c.app.Name, c.rel.N, marked)
	if err != nil {
		return nil, fmt.Errorf("settings for the build: %w", err)
	}

	job.EnvFile = path

	return func() { ignore.Err(os.Remove(path)) }, nil
}

const portTries = 3

// trial starts the release on a free port and waits until it passes its check. Another program can take the port
// between the moment it is picked and the moment the release asks for it: then the release gets another one.
func (c *change) trial() (port int, took time.Duration, err error) {
	limit := time.Duration(c.cfg.CheckTimeout) * secondsPerStep

	for try := 1; ; try++ {
		if port, err = c.e.port(); err != nil {
			return 0, 0, err
		}

		c.unit = fmt.Sprintf("swaplive-%s.%d-%d", c.app.Name, c.rel.N, port)
		job := c.job(c.unit, c.cfg.Start, true)
		job.Env["PORT"] = strconv.Itoa(port)

		if startErr := c.e.Run.Start(c.ctx, job); startErr != nil {
			return 0, 0, failf("it did not start: %v", startErr)
		}

		took, err = probe(c.ctx, port, c.cfg.Check, limit, func() bool { return c.e.Run.Active(c.ctx, c.unit) },
			func() (bool, error) { return c.e.Run.Listens(c.ctx, c.unit, port) })
		if err == nil {
			return port, took, nil
		}

		wrote := c.lastWords()
		taken := c.takenByAnother(port)
		if try == portTries || c.ctx.Err() != nil || (!taken && !saysPortInUse(wrote)) {
			return 0, 0, c.explain(err, wrote)
		}

		c.sayf("port %d was taken by another program, trying another one", port)
	}
}

// takenByAnother says, once the release is stopped, whether something else holds its port.
func (c *change) takenByAnother(port int) bool {
	if c.ctx.Err() != nil || c.e.Run.Stop(c.ctx, c.unit) != nil {
		return false
	}

	listener, err := (&net.ListenConfig{}).Listen(c.ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return true
	}

	ignore.Err(listener.Close())

	return false
}

// saysPortInUse recognises a release that could not have its port, also when whoever held it is gone again.
func saysPortInUse(logs string) bool {
	lower := strings.ToLower(logs)

	return strings.Contains(lower, "address already in use") || strings.Contains(lower, "eaddrinuse")
}

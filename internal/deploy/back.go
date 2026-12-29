package deploy

import (
	"context"
	"fmt"

	"github.com/umpty/swaplive/internal/envfile"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/ship"
	"github.com/umpty/swaplive/internal/state"
)

// Back switches to an earlier release, or to the newest earlier one when target is 0.
func (e *Engine) Back(ctx context.Context, app string, target int, anyway bool, hint string, rep Reporter) error {
	end, err := e.begin(app, "a change")
	if err != nil {
		return err
	}

	defer end()

	// Whatever back used of the reserve is set aside again when it is done, and not before: its own writes need the room.
	defer func() { ignore.Err(e.Store.EnsureReserve()) }()

	c, err := e.newChange(ctx, app, rep, hint)
	if err != nil {
		return err
	}

	release, err := c.pick(target, anyway)
	if err != nil {
		return err
	}

	c.rel = release

	c.cfg, err = ship.Parse([]byte(release.Config))
	if err != nil {
		return fmt.Errorf("release %d: %w", release.N, err)
	}

	c.sayf("going back to release %d  %s  %s", release.N, shortOf(release.Rev), release.Subject)

	if err := c.goLive(false, true); err != nil { //nolint:contextcheck // the context of the request is kept in the change
		c.cleanupInstance() //nolint:contextcheck // the context of the request is kept in the change

		return failf("could not go back to release %d: %v. Nothing was switched, %s", release.N, err, c.previous())
	}

	return c.takeSettingsOf(release.N)
}

func (c *change) cleanupInstance() {
	if c.unit != "" {
		ignore.Err(c.e.Run.Stop(context.WithoutCancel(c.ctx), c.unit))
	}
}

func (c *change) pick(target int, anyway bool) (state.Release, error) { //nolint:revive,cyclop // it names the one question the caller answers, and walks the releases once
	releases, err := c.e.releasesOf(c.app.Name)
	if err != nil {
		return state.Release{}, fmt.Errorf("list releases: %w", err)
	}

	var chosen state.Release

	for _, release := range releases { //nolint:gocritic // the records are small and only read
		finished := release.Status == state.Live || release.Status == state.Old
		isLive := release.N == c.app.Live.N
		if isLive && target == release.N && !c.e.Run.Active(c.ctx, c.app.Live.Unit) {
			chosen = release

			continue
		}

		if !finished || isLive {
			continue
		}

		if target == 0 && release.N < c.app.Live.N || target != 0 && release.N == target {
			chosen = release
		}
	}

	if chosen.N == 0 {
		return chosen, c.nothingToGoBackTo(target)
	}

	blocker := max(migrationBetween(releases, chosen.N, c.app.Live.N), c.app.Migrated)
	if blocker > chosen.N && chosen.N != c.app.Live.N && !anyway {
		return chosen, failf("release %d ran a migration step, so the database may not work with release %d, and the data does not go back with the code. If you are sure, say so with a second word: %s back %s %d anyway",
			blocker, chosen.N, c.hint, c.app.Name, chosen.N)
	}

	return chosen, nil
}

func (c *change) nothingToGoBackTo(target int) error {
	if target != 0 {
		return failf("release %d is not kept. List the ones that are with: %s releases %s", target, c.hint, c.app.Name)
	}

	return failf("there is no earlier release of %s to go back to", c.app.Name)
}

func migrationBetween(releases []state.Release, target, live int) int {
	blocker := 0

	for _, release := range releases { //nolint:gocritic // the records are small and only read
		if release.N > target && release.N <= live && release.Migrates && blocker == 0 {
			blocker = release.N
		}
	}

	return blocker
}

// takeSettingsOf makes the settings of a release the settings of the app, so that the next push does not bring back what was left.
func (c *change) takeSettingsOf(n int) error {
	values, err := envfile.Load(c.e.Store.EnvPath(c.app.Name, n))
	if err != nil {
		return failf("went back, but the settings of release %d could not be read (%v): the next push uses the settings that were set last", n, err)
	}

	if err := c.e.Store.SaveSettings(c.app.Name, values); err != nil {
		return failf("went back, but the settings could not be saved (%v): the next push uses the settings that were set last", err)
	}

	return nil
}

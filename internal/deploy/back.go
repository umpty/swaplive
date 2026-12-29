package deploy

import (
	"context"
	"fmt"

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

	return nil
}

func (c *change) cleanupInstance() {
	if c.unit != "" {
		ignore.Err(c.e.Run.Stop(context.WithoutCancel(c.ctx), c.unit))
	}
}

func (c *change) pick(target int, anyway bool) (state.Release, error) { //nolint:revive,cyclop // it names the one question the caller answers, and walks the releases once
	releases, err := c.e.Store.Releases(c.app.Name)
	if err != nil {
		return state.Release{}, fmt.Errorf("list releases: %w", err)
	}

	var chosen state.Release

	for _, release := range releases { //nolint:gocritic // the records are small and only read
		finished := release.Status == state.Live || release.Status == state.Old
		if !finished || release.N == c.app.Live.N {
			continue
		}

		if target == 0 && release.N < c.app.Live.N || target != 0 && release.N == target {
			chosen = release
		}
	}

	if chosen.N == 0 {
		return chosen, c.nothingToGoBackTo(target)
	}

	if blocker := migrationBetween(releases, chosen.N, c.app.Live.N); blocker != 0 && !anyway {
		return chosen, failf("release %d ran a migration step, so the database may not work with release %d. If you are sure, say so with a second word: %s back %s %d anyway",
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

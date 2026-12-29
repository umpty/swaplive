package deploy

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/ship"
	"github.com/umpty/swaplive/internal/state"
	"github.com/umpty/swaplive/internal/text"
)

const maxValue = 8192

var settingName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

func reserved(name string) bool {
	switch name {
	case "PORT", "HOME", "PATH", "DATA_DIR", "USER", "SHELL", "PWD", "IFS", "TMPDIR":
		return true
	}

	return strings.HasPrefix(name, "SWAPLIVE_") || strings.HasPrefix(name, "LD_") || strings.HasPrefix(name, "BASH_")
}

// ListSettings returns the names of the settings of an app, never their values.
func (e *Engine) ListSettings(app string) ([]string, error) {
	if _, err := e.Store.App(app); err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	values, err := e.Store.Settings(app)
	if err != nil {
		return nil, fmt.Errorf("read settings: %w", err)
	}

	return names(values), nil
}

// Change sets a setting, or removes it when value is nil, and puts a release with the new settings live.
func (e *Engine) Change(ctx context.Context, app, name string, value *string, hint string, rep Reporter) error {
	if !settingName.MatchString(name) || reserved(name) {
		return failf("%q is not a name for a setting: use capital letters, digits and underscores, not one that swaplive or the system uses", clipName(name))
	}

	if value != nil && (len(*value) > maxValue || strings.ContainsRune(*value, 0)) {
		return failf("a value may have at most %d bytes and no NUL character", maxValue)
	}

	end, err := e.begin(app, "a change")
	if err != nil {
		return err
	}

	defer end()

	c, err := e.newChange(ctx, app, rep, hint)
	if err != nil {
		return err
	}

	next := make(map[string]string, len(c.settings)+1)
	maps.Copy(next, c.settings)

	if value == nil {
		if _, ok := next[name]; !ok {
			return failf("%s has no setting %s", app, name)
		}

		delete(next, name)
	} else {
		next[name] = *value
	}

	return c.apply(name, value != nil, next) //nolint:contextcheck // the context of the request is kept in the change
}

func clipName(name string) string {
	const limit = 40

	if len(name) > limit {
		name = name[:limit]
	}

	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return '?'
		}

		return r
	}, name)
}

func (c *change) apply(name string, set bool, next map[string]string) error { //nolint:revive // it names the one question the caller answers
	if c.app.Live.N == 0 {
		if err := c.e.Store.SaveSettings(c.app.Name, next); err != nil {
			return fmt.Errorf("save settings: %w", err)
		}

		c.sayf("saved. Nothing is running yet, the first push uses it")

		return nil
	}

	live, err := c.e.Store.Release(c.app.Name, c.app.Live.N)
	if err != nil {
		return fmt.Errorf("read the live release: %w", err)
	}

	verb := "unset"
	if set {
		verb = "set"
	}

	if err := c.settingsRelease(&live, verb+" "+name, next); err != nil {
		return c.fail(err)
	}

	return nil
}

func (c *change) settingsRelease(live *state.Release, subject string, next map[string]string) error {
	c.rel = state.Release{Rev: live.Rev, Subject: "settings: " + subject, Created: time.Now().UTC(), Config: live.Config}
	if err := c.e.Store.NewRelease(c.app.Name, &c.rel); err != nil {
		return fmt.Errorf("start release: %w", err)
	}

	c.sayf("release %d: same code as release %d, settings changed (%s)", c.rel.N, live.N, subject)

	from, to := c.e.Store.SrcDir(c.app.Name, live.N), c.e.Store.SrcDir(c.app.Name, c.rel.N)
	if err := copyTree(from, to, c.app.UID, c.app.GID); err != nil {
		return err
	}

	config, err := ship.Parse([]byte(live.Config))
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	c.cfg = config
	previous := c.settings
	c.settings = next
	c.hideValues(previous, next)
	c.rel.Settings = names(next)

	if err := c.e.Store.WriteEnv(c.app.Name, c.rel.N, next); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}

	if err := c.e.Store.SaveSettings(c.app.Name, next); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}

	if err := c.goLive(false, false); err != nil {
		ignore.Err(c.e.Store.SaveSettings(c.app.Name, previous))

		return err
	}

	return nil
}

func (c *change) hideValues(sets ...map[string]string) {
	values := c.e.secretValues(c.app.Name)

	for _, set := range sets {
		for _, value := range set {
			values = append(values, value)
		}
	}

	c.filter = text.NewFilter(values)
}

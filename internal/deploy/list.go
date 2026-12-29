package deploy

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/umpty/swaplive/internal/ignore"
	"slices"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/state"
	"github.com/umpty/swaplive/internal/text"
)

const (
	maxLogLines     = 1000
	defaultLogLines = 100
)

type item struct {
	N        int       `json:"release"`
	Rev      string    `json:"rev"`
	Subject  string    `json:"subject"`
	Created  time.Time `json:"created"`
	Live     bool      `json:"live"`
	Running  bool      `json:"running"`
	Migrates bool      `json:"migrates"`
	Settings []string  `json:"settings"`
}

// Releases lists the finished releases of an app, newest first, as lines of text or as JSON.
func (e *Engine) Releases(app string, asJSON bool) (string, error) { //nolint:revive,cyclop // it lists and marks in one pass, and names the one question the caller answers
	current, err := e.Store.App(app)
	if err != nil {
		return "", fmt.Errorf("%w", err)
	}

	items, err := e.items(&current)
	if err != nil {
		return "", err
	}

	if asJSON {
		data, err := json.Marshal(items)
		if err != nil {
			return "", fmt.Errorf("encode: %w", err)
		}

		return string(data) + "\n", nil
	}

	var b strings.Builder

	for _, it := range items {
		mark := " "
		if it.Live {
			mark = "*"
		}

		note := ""
		if it.Live && !it.Running {
			note += "  not running"
		}

		if it.Migrates {
			note += "  migration"
		}

		text.Printf(&b, "%s %3d  %-7s  %-9s  %s%s\n", mark, it.N, it.Rev, humanOrNow(time.Since(it.Created), it.Live), text.Clean(it.Subject), note)
	}

	if len(items) == 0 {
		return "no releases yet\n", nil
	}

	b.WriteString(pushNote(&current))

	return b.String(), nil
}

func humanOrNow(age time.Duration, live bool) string { //nolint:revive // it names the one question the caller answers
	if live && age < time.Minute {
		return "now"
	}

	return humanAge(max(age, 0))
}

func (e *Engine) items(app *state.App) ([]item, error) {
	releases, err := e.releasesOf(app.Name)
	if err != nil {
		return nil, fmt.Errorf("list releases: %w", err)
	}

	items := []item{}

	for _, release := range slices.Backward(releases) { //nolint:gocritic // the records are small and only read
		if release.Status != state.Live && release.Status != state.Old {
			continue
		}

		items = append(items, item{
			N: release.N, Rev: shortOf(release.Rev), Subject: release.Subject, Created: release.Created,
			Live: release.N == app.Live.N, Running: release.N == app.Live.N && e.Run.Active(context.Background(), app.Live.Unit), Migrates: release.Migrates, Settings: release.Settings,
		})
	}

	return items, nil
}

// Logs returns the last lines of the live release of an app. Values of settings are hidden.
func (e *Engine) Logs(ctx context.Context, app string, lines int) (string, error) {
	current, err := e.Store.App(app)
	if err != nil {
		return "", fmt.Errorf("%w", err)
	}

	if current.Live.N == 0 {
		return "", failf("%s has no live release yet", app)
	}

	if lines < 1 {
		lines = defaultLogLines
	}

	data, err := e.Run.Logs(ctx, current.Live.Unit, min(lines, maxLogLines))
	if err != nil {
		return "", failf("no logs: %v", err)
	}

	return e.Hide(app, data), nil
}

// RecordPush notes that the push of rev is live and whether its pusher was there when it ended.
func (e *Engine) RecordPush(app, rev string, seen bool) {
	current, err := e.Store.App(app)
	if err != nil || current.Live.N == 0 {
		return
	}

	if release, relErr := e.Store.Release(app, current.Live.N); relErr != nil || release.Rev != rev {
		return
	}

	current.LastPush = state.Push{Rev: rev, Release: current.Live.N, Seen: seen}
	ignore.Err(e.Store.SaveApp(&current, false))
}

func pushNote(app *state.App) string {
	switch {
	case app.LastPush.Rev == "":
		return ""
	case app.LastPush.Seen:
		return fmt.Sprintf("last push %s: seen to its end\n", shortOf(app.LastPush.Rev))
	default:
		return fmt.Sprintf("last push %s: not seen to its end, the person who pushed was gone; it is live as release %d\n", shortOf(app.LastPush.Rev), app.LastPush.Release)
	}
}

// Status says what is live and whether the last push was seen to its end.
func (e *Engine) Status(app string) (string, error) {
	current, err := e.Store.App(app)
	if err != nil {
		return "", fmt.Errorf("%w", err)
	}

	if current.Live.N == 0 {
		return app + ": nothing is live yet\n", nil
	}

	running := "running"
	if !e.Run.Active(context.Background(), current.Live.Unit) {
		running = "not running"
	}

	return fmt.Sprintf("%s: release %d is live (%s)\n%s", app, current.Live.N, running, pushNote(&current)), nil
}

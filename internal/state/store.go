// Package state keeps what swaplive knows on disk: apps, releases and settings.
package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
)

// Release states.
const (
	Building = "building"
	Ready    = "ready"
	Live     = "live"
	Old      = "old"
)

const (
	// Marker is the file that says that swaplive placed a directory.
	Marker     = ".swaplive"
	maxName    = 24
	appFile    = "app.json"
	metaFile   = "meta.json"
	envFile    = "env.json"
	settings   = "settings.json"
	rootPerm   = 0o700
	traverse   = 0o111
	secretPerm = 0o400
)

// Errors that callers branch on.
var (
	ErrName    = errors.New("name not allowed")
	ErrNoApp   = errors.New("no such app")
	ErrNoRel   = errors.New("no such release")
	ErrExists  = errors.New("already exists")
	ErrNotOurs = errors.New("not placed by swaplive")
)

var nameRule = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// ChownFunc changes the owner of a path; a negative number leaves it as it is.
type ChownFunc func(path string, uid, gid int) error

// Push says what became of a push.
type Push struct {
	Rev     string `json:"rev"`
	Release int    `json:"release"`
}

// Instance is a running release.
type Instance struct {
	N    int    `json:"n"`
	Port int    `json:"port"`
	Unit string `json:"unit"`
}

// App is one application on the server.
type App struct {
	Name    string   `json:"name"`
	User    string   `json:"user"`
	UID     int      `json:"uid"`
	GID     int      `json:"gid"`
	Domains []string `json:"domains"`
	Branch  string   `json:"branch"`
	Next    int      `json:"next"`
	Live    Instance `json:"live"`
	// Migrated is the newest release whose migration step ran, also when that release was refused.
	Migrated int `json:"migrated"`
	// LastPush is the newest push that went live, and whether the person who pushed was there to the end.
	LastPush Push      `json:"last_push"`
	Created  time.Time `json:"created"`
}

// Store is the directory tree below one root.
type Store struct {
	root  string
	chown ChownFunc
	put   func(path string, data []byte, mode os.FileMode) error
}

// Open returns the store below root. A nil chown leaves every owner alone.
func Open(root string, chown ChownFunc) *Store {
	if chown == nil {
		chown = func(string, int, int) error { return nil }
	}

	return &Store{root: root, chown: chown, put: writeAtomic}
}

// Root is the directory the store lives in.
func (s *Store) Root() string {
	return s.root
}

// ValidName checks the name of an app.
func ValidName(name string) error {
	if len(name) > maxName || !nameRule.MatchString(name) || name[len(name)-1] == '-' {
		return fmt.Errorf("%w: use lowercase letters, digits and dashes, starting with a letter, at most %d characters", ErrName, maxName)
	}

	return nil
}

// AppDir is the directory of an app.
func (s *Store) AppDir(name string) string { return filepath.Join(s.root, "apps", name) }

// DataDir is the directory an app keeps its own files in across releases.
func (s *Store) DataDir(name string) string { return filepath.Join(s.AppDir(name), "data") }

// HomeDir is the home directory of the user of an app.
func (s *Store) HomeDir(name string) string { return filepath.Join(s.AppDir(name), "home") }

// RepoDir is the bare repository an app is pushed to.
func (s *Store) RepoDir(name string) string { return filepath.Join(s.root, "repos", name+".git") }

// ReleaseDir is the directory of one release.
func (s *Store) ReleaseDir(name string, n int) string {
	return filepath.Join(s.AppDir(name), "releases", strconv.Itoa(n))
}

// SrcDir is where the code of a release lies.
func (s *Store) SrcDir(name string, n int) string { return filepath.Join(s.ReleaseDir(name, n), "src") }

// EnvPath is the file with the settings of a release.
func (s *Store) EnvPath(name string, n int) string {
	return filepath.Join(s.ReleaseDir(name, n), envFile)
}

func readJSON(path string, value any) error {
	data, err := os.ReadFile(path) //nolint:gosec // the path is built by swaplive from names it checked
	if err != nil {
		return fmt.Errorf("read %s: %w", filepath.Base(path), err)
	}

	if err := json.Unmarshal(data, value); err != nil {
		return fmt.Errorf("parse %s: %w", filepath.Base(path), err)
	}

	return nil
}

func (s *Store) writeJSON(path string, value any, mode os.FileMode, emergency bool) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("encode %s: %w", filepath.Base(path), err)
	}

	return s.write(path, data, mode, emergency)
}

// AddApp creates the directories of a new app. It fails when anything of that name exists.
func (s *Store) AddApp(app *App) error {
	if err := ValidName(app.Name); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Join(s.root, "apps"), rootPerm|traverse); err != nil { //nolint:gosec // the app users have to pass through this directory, and it lists nothing that is secret
		return fmt.Errorf("create apps: %w", err)
	}

	dir := s.AppDir(app.Name)
	if err := os.Mkdir(dir, dirPerm); err != nil {
		if errors.Is(err, os.ErrExist) {
			return fmt.Errorf("%w: %s is in the way, swaplive did not place it and leaves it alone", ErrExists, dir)
		}

		return fmt.Errorf("create %s: %w", dir, err)
	}

	if err := s.chown(dir, -1, app.GID); err != nil {
		return err
	}

	if err := s.populate(app); err != nil {
		return err
	}

	return s.writeJSON(filepath.Join(dir, appFile), app, filePerm, false)
}

func (s *Store) populate(app *App) error {
	if err := os.WriteFile(filepath.Join(s.AppDir(app.Name), Marker), nil, filePerm); err != nil {
		return fmt.Errorf("mark %s: %w", app.Name, err)
	}

	for _, sub := range []struct {
		path  string
		mode  os.FileMode
		owner int
	}{
		{filepath.Join(s.AppDir(app.Name), "releases"), dirPerm, -1},
		{s.DataDir(app.Name), rootPerm, app.UID},
		{s.HomeDir(app.Name), rootPerm, app.UID},
	} {
		if err := os.Mkdir(sub.path, sub.mode); err != nil {
			return fmt.Errorf("create %s: %w", sub.path, err)
		}

		if err := s.chown(sub.path, sub.owner, app.GID); err != nil {
			return err
		}
	}

	return nil
}

// App reads one app.
func (s *Store) App(name string) (App, error) {
	var app App

	if ValidName(name) != nil {
		return app, fmt.Errorf("%w: %q", ErrNoApp, name)
	}

	err := readJSON(filepath.Join(s.AppDir(name), appFile), &app)
	if errors.Is(err, os.ErrNotExist) {
		return app, fmt.Errorf("%w: %s", ErrNoApp, name)
	}

	return app, err
}

// Apps reads all apps, ordered by name. Directories that swaplive did not place are skipped.
func (s *Store) Apps() ([]App, error) {
	entries, err := os.ReadDir(filepath.Join(s.root, "apps"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("list apps: %w", err)
	}

	var (
		apps    []App
		damaged DamagedError
	)

	for _, entry := range entries {
		app, err := s.App(entry.Name())
		if errors.Is(err, ErrNoApp) {
			continue
		}

		if err != nil {
			damaged.add(entry.Name(), err)

			continue
		}

		apps = append(apps, app)
	}

	return apps, damaged.orNil()
}

// DamagedError names what could not be read, while the rest could.
type DamagedError struct {
	Names   []string
	Reasons []string
}

func (d *DamagedError) add(name string, err error) {
	d.Names = append(d.Names, name)
	d.Reasons = append(d.Reasons, name+": "+err.Error())
}

func (d *DamagedError) orNil() error {
	if len(d.Names) == 0 {
		return nil
	}

	return d
}

func (d *DamagedError) Error() string { return "damaged: " + strings.Join(d.Reasons, "; ") }

// SaveApp writes the state of an app. An emergency write may use the reserve of a full disk.
func (s *Store) SaveApp(app *App, emergency bool) error {
	return s.writeJSON(filepath.Join(s.AppDir(app.Name), appFile), app, filePerm, emergency)
}

// RemoveApp deletes what swaplive placed for an app. Nothing is removed unless the Marker is there.
func (s *Store) RemoveApp(name string) error {
	if _, err := os.Stat(filepath.Join(s.AppDir(name), Marker)); err != nil {
		return fmt.Errorf("%w: %s", ErrNotOurs, s.AppDir(name))
	}

	if err := os.RemoveAll(s.AppDir(name)); err != nil {
		return fmt.Errorf("remove %s: %w", name, err)
	}

	return nil
}

// Release describes one release of an app.
type Release struct {
	N        int       `json:"n"`
	Rev      string    `json:"rev"`
	Subject  string    `json:"subject"`
	Created  time.Time `json:"created"`
	Status   string    `json:"status"`
	Migrates bool      `json:"migrates"`
	Settings []string  `json:"settings"`
	Config   string    `json:"config"`
	Unit     string    `json:"unit"`
}

// NewRelease numbers a release, creates its directory and records it as building.
func (s *Store) NewRelease(app string, release *Release) error {
	current, err := s.App(app)
	if err != nil {
		return err
	}

	current.Next++
	release.N = current.Next
	release.Status = Building

	if err := s.SaveApp(&current, false); err != nil {
		return err
	}

	dir := s.ReleaseDir(app, release.N)
	if err := os.Mkdir(dir, dirPerm); err != nil {
		return fmt.Errorf("create release %d: %w", release.N, err)
	}

	if err := s.chown(dir, -1, current.GID); err != nil {
		return err
	}

	if err := os.WriteFile(filepath.Join(dir, Marker), nil, filePerm); err != nil {
		return fmt.Errorf("mark release %d: %w", release.N, err)
	}

	return s.SaveRelease(app, release)
}

// SaveRelease writes the record of a release.
func (s *Store) SaveRelease(app string, release *Release) error {
	return s.writeJSON(filepath.Join(s.ReleaseDir(app, release.N), metaFile), release, filePerm, false)
}

// Release reads one release.
func (s *Store) Release(app string, n int) (Release, error) {
	var release Release

	err := readJSON(filepath.Join(s.ReleaseDir(app, n), metaFile), &release)
	if errors.Is(err, os.ErrNotExist) {
		return release, fmt.Errorf("%w: %s %d", ErrNoRel, app, n)
	}

	return release, err
}

// Releases reads all releases of an app, oldest first. A directory without a record is skipped.
func (s *Store) Releases(app string) ([]Release, error) {
	entries, err := os.ReadDir(filepath.Join(s.AppDir(app), "releases"))
	if err != nil {
		return nil, fmt.Errorf("list releases of %s: %w", app, err)
	}

	var (
		releases []Release
		damaged  DamagedError
	)

	for _, entry := range entries {
		n, err := strconv.Atoi(entry.Name())
		if err != nil || n < 1 {
			continue
		}

		release, err := s.Release(app, n)
		if errors.Is(err, ErrNoRel) {
			continue
		}

		if err != nil {
			damaged.add(app+" release "+entry.Name(), err)

			continue
		}

		releases = append(releases, release)
	}

	slices.SortFunc(releases, func(a, b Release) int { return a.N - b.N })

	return releases, damaged.orNil()
}

// RemoveRelease deletes a release. Nothing is removed unless swaplive marked the directory.
func (s *Store) RemoveRelease(app string, n int) error {
	dir := s.ReleaseDir(app, n)
	if n < 1 {
		return fmt.Errorf("%w: release %d", ErrNoRel, n)
	}

	if _, err := os.Stat(filepath.Join(dir, Marker)); err != nil {
		return fmt.Errorf("%w: %s", ErrNotOurs, dir)
	}

	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove release %d: %w", n, err)
	}

	return nil
}

// Settings reads the current settings of an app.
func (s *Store) Settings(app string) (map[string]string, error) {
	values := map[string]string{}

	err := readJSON(filepath.Join(s.AppDir(app), settings), &values)
	if errors.Is(err, os.ErrNotExist) {
		return values, nil
	}

	return values, err
}

// SaveSettings replaces the current settings of an app.
func (s *Store) SaveSettings(app string, values map[string]string) error {
	if err := s.RememberSecrets(app, values); err != nil {
		return err
	}

	return s.writeJSON(filepath.Join(s.AppDir(app), settings), values, filePerm, false)
}

// WriteBuildEnv writes the settings that the build may see, for the user of the app only.
func (s *Store) WriteBuildEnv(app string, n int, values map[string]string) (string, error) {
	state, err := s.App(app)
	if err != nil {
		return "", err
	}

	path := filepath.Join(s.ReleaseDir(app, n), "build-env.json")
	if err := s.writeJSON(path, values, secretPerm, false); err != nil {
		return "", err
	}

	return path, s.chown(path, state.UID, state.GID)
}

// WriteEnv gives a release its own copy of the settings, readable by the user of the app only.
func (s *Store) WriteEnv(app string, n int, values map[string]string) error {
	state, err := s.App(app)
	if err != nil {
		return err
	}

	if err := s.RememberSecrets(app, values); err != nil {
		return err
	}

	path := s.EnvPath(app, n)
	if err := s.writeJSON(path, values, secretPerm, false); err != nil {
		return err
	}

	return s.chown(path, state.UID, state.GID)
}

// RememberSecrets adds values to the list of every value that was ever a setting of the app.
func (s *Store) RememberSecrets(app string, values map[string]string) error {
	seen := s.SeenSecrets(app)

	for _, value := range values {
		if value != "" && !slices.Contains(seen, value) {
			seen = append(seen, value)
		}
	}

	return s.writeJSON(filepath.Join(s.AppDir(app), "seen.json"), seen, filePerm, false)
}

// SeenSecrets lists every value that was ever a setting of the app.
func (s *Store) SeenSecrets(app string) []string {
	var seen []string

	ignore.Err(readJSON(filepath.Join(s.AppDir(app), "seen.json"), &seen))

	return seen
}

// The release that the pusher saw through lies in a file of its own: writing it never touches the state of the app.
const seenPush = "pushed.json"

// MarkSeen notes that the person who pushed release n saw the push to its end.
func (s *Store) MarkSeen(app string, n int) error {
	return s.writeJSON(filepath.Join(s.AppDir(app), seenPush), n, filePerm, false)
}

// SeenPush is the newest release whose push was seen to its end, 0 when there is none.
func (s *Store) SeenPush(app string) int {
	var n int

	if err := readJSON(filepath.Join(s.AppDir(app), seenPush), &n); err != nil {
		return 0
	}

	return n
}

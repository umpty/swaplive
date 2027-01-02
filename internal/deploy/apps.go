package deploy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/certstate"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/state"
	"github.com/umpty/swaplive/internal/text"
)

const (
	userPrefix  = "sl-"
	maxDomain   = 253
	hookMarker  = "# placed by swaplive"
	defaultRef  = "main"
	repoDirMode = 0o700
	modeHooks   = 0o750
)

var (
	domainRule = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	branchRule = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,59}$`)
)

// Ship says which user receives pushes and where the control socket is.
type Ship struct {
	UID, GID int
	Socket   string
}

func (e *Engine) checkDomains(name string, domains []string) error {
	if len(domains) == 0 {
		return failf("an app needs at least one domain, as in: apps add %s shop.example.com", name)
	}

	apps, err := e.appsOf()
	if err != nil {
		return fmt.Errorf("list apps: %w", err)
	}

	for _, domain := range domains {
		if len(domain) > maxDomain || !domainRule.MatchString(domain) {
			return failf("%q is not a domain name: lowercase letters, digits, dashes and dots", clipName(domain))
		}

		for _, other := range apps { //nolint:gocritic // the records are small and only read
			if other.Name != name && slices.Contains(other.Domains, domain) {
				return failf("%s already belongs to %s", domain, other.Name)
			}
		}
	}

	return nil
}

// AddApp makes the user, the directories and the repository of a new app.
func (e *Engine) AddApp(ctx context.Context, name string, domains []string, branch string, rep Reporter) error {
	if err := state.ValidName(name); err != nil {
		return fmt.Errorf("%w", err)
	}

	if branch == "" {
		branch = defaultRef
	}

	if !branchRule.MatchString(branch) || strings.Contains(branch, "..") {
		return failf("%q is not a branch name", clipName(branch))
	}

	if err := e.checkDomains(name, domains); err != nil {
		return err
	}

	end, err := e.begin(name, "adding it")
	if err != nil {
		return err
	}

	defer end()

	return e.create(ctx, name, domains, branch, rep)
}

func (e *Engine) create(ctx context.Context, name string, domains []string, branch string, rep Reporter) error {
	user := userPrefix + name

	ident, err := e.Run.AddUser(ctx, user, e.Store.HomeDir(name))
	if err != nil {
		return failf("%v", err)
	}

	app := state.App{Name: name, User: user, UID: ident.UID, GID: ident.GID, Domains: domains, Branch: branch, Created: time.Now().UTC()}

	if err := e.Store.AddApp(&app); err != nil {
		ignore.Err(e.Run.DropUser(ctx, user))

		return failf("%v", err)
	}

	if err := e.initRepo(ctx, name, branch); err != nil {
		ignore.Err(e.Store.RemoveApp(name))
		ignore.Err(e.Run.DropUser(ctx, user))

		return err
	}

	e.Router.Set(name, domains)
	rep.Say(fmt.Sprintf("added %s: pushes of %s go to its repository, it answers for %s", name, branch, strings.Join(domains, ", ")))

	return nil
}

func (e *Engine) initRepo(ctx context.Context, name, branch string) error {
	dir := e.Store.RepoDir(name)
	if err := os.MkdirAll(filepath.Dir(dir), repoDirMode); err != nil {
		return fmt.Errorf("create repos: %w", err)
	}

	if _, err := os.Stat(dir); err == nil {
		return failf("%s is in the way, swaplive did not place it and leaves it alone", dir)
	}

	output, err := exec.CommandContext(ctx, "git", "init", "--bare", "--quiet", "--initial-branch="+branch, "--template=", dir).CombinedOutput() //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	if err != nil {
		return failf("git init failed: %v: %s", err, strings.TrimSpace(string(output)))
	}

	if output, err := exec.CommandContext(ctx, "git", "-C", dir, "config", "receive.fsckObjects", "true").CombinedOutput(); err != nil { //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
		return failf("git config failed: %v: %s", err, strings.TrimSpace(string(output)))
	}

	if err := e.writeHook(dir, name, branch); err != nil {
		return err
	}

	return e.giveToShip(dir)
}

func (e *Engine) writeHook(dir, name, branch string) error {
	hooks := filepath.Join(dir, "hooks")
	if err := os.MkdirAll(hooks, modeHooks); err != nil {
		return fmt.Errorf("create hooks: %w", err)
	}

	script := fmt.Sprintf("#!/bin/sh\n%s\nexec '%s' hook --socket '%s' --branch '%s' '%s'\n", hookMarker, e.Self, e.Ship.Socket, branch, name)

	if err := os.WriteFile(filepath.Join(hooks, "pre-receive"), []byte(script), modeExec); err != nil { //nolint:gosec // a hook has to be executable
		return fmt.Errorf("write hook: %w", err)
	}

	return nil
}

func (e *Engine) giveToShip(dir string) error {
	if e.Ship.UID < 0 {
		return nil
	}

	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		return os.Lchown(path, e.Ship.UID, e.Ship.GID) //nolint:gosec // the tree was made by swaplive a moment ago and nobody else can write in it
	})
	if err != nil {
		return fmt.Errorf("give the repository to the user that receives pushes: %w", err)
	}

	return nil
}

// RemoveApp stops an app and removes what swaplive placed for it. The second name must be the same.
func (e *Engine) RemoveApp(ctx context.Context, name, again string, rep Reporter, deleteData bool) error { //nolint:revive // it names the one question the caller answers
	app, err := e.Store.App(name)
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	if again != name {
		return failf("this removes %s with its releases, settings and data. To do it, write its name twice: apps remove %s %s", name, name, name)
	}

	end, err := e.begin(name, "removing it")
	if err != nil {
		return err
	}

	defer end()

	e.Router.Remove(name)

	units := ignore.Val(e.Run.Units(ctx, "swaplive-"+name+"."))
	for _, unit := range units {
		ignore.Err(e.Run.Stop(ctx, unit))
	}

	if !deleteData {
		kept, keepErr := e.keepData(name)
		if keepErr != nil {
			return failf("the data of %s could not be kept (%v), nothing was removed. Say delete-data to remove it with the app", name, keepErr)
		}

		rep.Say("the data is kept in " + kept)
	}

	if err := e.Store.RemoveApp(name); err != nil {
		return failf("%v", err)
	}

	e.removeRepo(name)

	keysErr := e.Store.DropKeys(name)

	if err := e.Run.DropUser(ctx, app.User); err != nil {
		rep.Say("the user " + app.User + " could not be removed: " + err.Error())
	}

	if keysErr != nil {
		return failf("%s is removed, but the keys that belong to it are still there (%v): take the lines with --app %s out of authorized_keys", name, keysErr, name)
	}

	rep.Say("removed " + name)

	return nil
}

func (e *Engine) removeRepo(name string) {
	dir := e.Store.RepoDir(name)

	data, err := os.ReadFile(filepath.Join(dir, "hooks", "pre-receive")) //nolint:gosec // the path is built by swaplive from names it checked
	if err != nil || !strings.Contains(string(data), hookMarker) {
		return
	}

	ignore.Err(os.RemoveAll(dir))
}

// ListApps lists the apps with their domains and what runs now. A damaged app is named, not hidden.
func (e *Engine) ListApps() (string, error) {
	apps, err := e.Store.Apps()

	var damaged *state.DamagedError
	if err != nil && !errors.As(err, &damaged) {
		return "", fmt.Errorf("list apps: %w", err)
	}

	var b strings.Builder

	for i := range apps {
		app := &apps[i]
		live := "-"

		if app.Live.N > 0 {
			live = fmt.Sprintf("release %d", app.Live.N)
			if !e.Run.Active(context.Background(), app.Live.Unit) {
				live += " (not running)"
			}
		}

		text.Printf(&b, "%-24s  %-24s  %s\n", app.Name, live, strings.Join(app.Domains, ","))
		e.certLines(&b, app)

		if app.LastPush.Rev != "" && !e.seen(app) {
			text.Printf(&b, "  %s", e.pushNote(app))
		}
	}

	if damaged != nil {
		text.Printf(&b, "damaged, left alone: %s\n", text.Clean(strings.Join(damaged.Reasons, "; ")))
	}

	if b.Len() == 0 {
		return "no apps yet\n", nil
	}

	return b.String(), nil
}

func (e *Engine) keepData(name string) (string, error) {
	dir := filepath.Join(e.Store.Root(), "removed")
	if err := os.MkdirAll(dir, repoDirMode); err != nil {
		return "", fmt.Errorf("create %s: %w", dir, err)
	}

	target := filepath.Join(dir, fmt.Sprintf("%s-%d", name, time.Now().Unix()))
	if err := os.Rename(e.Store.DataDir(name), target); err != nil {
		return "", fmt.Errorf("move the data: %w", err)
	}

	return target, nil
}

// certLines says, for every domain with a known state, how its certificate stands and why it fails.
func (e *Engine) certLines(b *strings.Builder, app *state.App) {
	book := certstate.Open(filepath.Join(e.Store.Root(), "certstate.json"), time.Now)

	for _, domain := range app.Domains {
		entry, known := book.Entry(domain)

		switch {
		case !known:
		case entry.OK:
			text.Printf(b, "  %s: certificate ok\n", domain)
		default:
			text.Printf(b, "  %s: certificate failing (%d tries), next try at %s: %s\n", domain, entry.Failures, entry.Next.Format("2006-01-02 15:04"), text.Clean(entry.Reason))
		}
	}
}

// SetDomains changes the domains of an app. The release that is live goes on without a restart.
func (e *Engine) SetDomains(name string, domains []string, rep Reporter) error {
	if err := e.checkDomains(name, domains); err != nil {
		return err
	}

	end, err := e.begin(name, "changing its domains")
	if err != nil {
		return err
	}

	defer end()

	app, err := e.Store.App(name)
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	app.Domains = domains
	if err := e.Store.SaveApp(&app, false); err != nil {
		return failf("the domains were not saved: %v", err)
	}

	e.Router.Set(name, domains)
	rep.Say(fmt.Sprintf("%s answers for %s now", name, strings.Join(domains, ", ")))

	return nil
}

package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/state"
	"github.com/umpty/swaplive/internal/text"
)

// UninstallPlan says what removing swaplive from root removes and what it keeps.
func UninstallPlan(root string, deleteData bool) ([]string, error) { //nolint:revive // it names the one question the caller answers
	config, err := server.LoadConfig(root)
	if err != nil {
		return nil, fmt.Errorf("%w", err)
	}

	names, err := appNames(root)
	if err != nil {
		return nil, err
	}

	plan := []string{"stop and disable swaplive.socket and swaplive.service, remove their units"}

	for _, name := range names {
		plan = append(plan, fmt.Sprintf("stop %s and remove its user %s", name, userOf(root, name)))
	}

	plan = append(plan, "remove the user "+config.ShipUser,
		"remove from "+root+" the repositories, releases, settings and certificates that swaplive placed",
		"remove "+config.Bin+" and the control socket")

	if deleteData {
		plan = append(plan, "the data of the apps is DELETED")
	} else {
		plan = append(plan, "the data of the apps is kept in a directory next to "+root+", named swaplive-kept-<time>")
	}

	return plan, nil
}

// appNames lists the apps that swaplive placed in root, also one whose state cannot be read.
func appNames(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, "apps"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, fmt.Errorf("list apps: %w", err)
	}

	var names []string

	store := state.Open(root, nil)

	for _, entry := range entries {
		if _, err := os.Stat(filepath.Join(store.AppDir(entry.Name()), state.Marker)); err == nil && state.ValidName(entry.Name()) == nil {
			names = append(names, entry.Name())
		}
	}

	return names, nil
}

func userOf(root, name string) string {
	if app, err := state.Open(root, nil).App(name); err == nil && app.User != "" {
		return app.User
	}

	return "sl-" + name
}

// Uninstall removes swaplive. It only removes what swaplive placed, and says what it left.
func Uninstall(ctx context.Context, root string, deleteData bool, out io.Writer) error { //nolint:cyclop // it walks the steps of a removal in order
	if os.Geteuid() != 0 {
		return refuse("run it as root")
	}

	config, err := server.LoadConfig(root)
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	names, err := appNames(root)
	if err != nil {
		return err
	}

	users := make([]string, 0, len(names)+1)
	systemd := runner.Systemd{Self: config.Bin}

	removeUnits(ctx, root, out)

	for _, name := range names {
		users = append(users, userOf(root, name))

		for _, unit := range ignore.Val(systemd.Units(ctx, "swaplive-"+name+".")) {
			ignore.Err(systemd.Stop(ctx, unit))
		}
	}

	if err := keepData(root, names, deleteData, out); err != nil {
		return err
	}

	removeFiles(root, &config, names, out)

	for _, name := range append(users, config.ShipUser) {
		if err := systemd.DropUser(ctx, name); err != nil {
			text.Printf(out, "%v\n", err)
		}
	}

	if output, runErr := exec.CommandContext(ctx, config.Bin, "--version").Output(); runErr == nil && strings.HasPrefix(string(output), "swaplive ") { //nolint:gosec // the program that install placed
		ignore.Err(os.Remove(config.Bin))
	}

	text.Println(out, "swaplive is removed")

	return nil
}

// removeUnits stops and removes the units, when they are the ones of this root.
func removeUnits(ctx context.Context, root string, out io.Writer) {
	data, err := os.ReadFile(filepath.Join(unitDir, serviceName))
	if err != nil || !strings.HasPrefix(string(data), marker) || !strings.Contains(string(data), " serve --root "+root+"\n") {
		text.Printf(out, "the units of swaplive do not serve %s, they are left alone\n", root)

		return
	}

	ignore.Err(execute(ctx, "systemctl", "disable", "--now", socketName, serviceName))

	for _, name := range []string{socketName, serviceName} {
		path := filepath.Join(unitDir, name)
		if unit, readErr := os.ReadFile(path); readErr == nil && strings.HasPrefix(string(unit), marker) { //nolint:gosec // our own units
			ignore.Err(os.Remove(path))
		}
	}

	ignore.Err(execute(ctx, "systemctl", "daemon-reload"))
}

// keepData moves the data of every app, and the copies of apps removed earlier, next to the root.
func keepData(root string, names []string, deleteData bool, out io.Writer) error { //nolint:revive // it names the one question the caller answers
	if deleteData {
		return nil
	}

	kept := filepath.Join(filepath.Dir(root), fmt.Sprintf("swaplive-kept-%d", time.Now().Unix()))
	store := state.Open(root, nil)

	for _, name := range names {
		if err := keep(store.DataDir(name), filepath.Join(kept, name)); err != nil {
			return refuse("the data of %s could not be kept (%v): nothing more was removed", name, err)
		}
	}

	if err := keep(filepath.Join(root, "removed"), filepath.Join(kept, "removed")); err != nil {
		return refuse("the data of apps removed earlier could not be kept (%v): nothing more was removed", err)
	}

	text.Printf(out, "the data of the apps is kept in %s\n", kept)

	return nil
}

// removeFiles removes what swaplive placed in root and its socket. A directory goes only when nothing else is in it.
func removeFiles(root string, config *server.Config, names []string, out io.Writer) {
	store := state.Open(root, nil)

	for _, name := range names {
		repo := store.RepoDir(name)
		if hook, err := os.ReadFile(filepath.Join(repo, "hooks", "pre-receive")); err == nil && strings.Contains(string(hook), "# placed by swaplive") { //nolint:gosec // a path of our own
			ignore.Err(os.RemoveAll(repo))
		}

		ignore.Err(store.RemoveApp(name))
	}

	for _, own := range []string{"ship", "certs", "removed"} {
		ignore.Err(os.RemoveAll(filepath.Join(root, own)))
	}

	for _, own := range []string{"reserve", "config.json", "certstate.json", "apps", "repos"} {
		ignore.Err(os.Remove(filepath.Join(root, own)))
	}

	if info, err := os.Lstat(config.Socket); err == nil && info.Mode()&os.ModeSocket != 0 {
		ignore.Err(os.Remove(config.Socket))
	}

	ignore.Err(os.Remove(filepath.Dir(config.Socket)))

	if err := os.Remove(root); err != nil {
		text.Printf(out, "%s is kept: there is something in it that swaplive did not place\n", root)
	}
}

func keep(from, to string) error {
	if _, err := os.Stat(from); err != nil {
		return nil //nolint:nilerr // an app without data directory has nothing to keep
	}

	if err := os.MkdirAll(filepath.Dir(to), modeRoot); err != nil { //nolint:gosec // a directory next to the root
		return fmt.Errorf("create %s: %w", filepath.Dir(to), err)
	}

	if err := os.Rename(from, to); err != nil {
		return fmt.Errorf("move %s: %w", from, err)
	}

	return nil
}

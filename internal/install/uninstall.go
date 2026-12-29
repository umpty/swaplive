package install

import (
	"context"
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

	apps, err := state.Open(root, nil).Apps()
	if err != nil {
		return nil, fmt.Errorf("list apps: %w", err)
	}

	plan := []string{"stop and disable swaplive.socket and swaplive.service, remove their units"}

	for i := range apps {
		plan = append(plan, fmt.Sprintf("stop %s and remove its user %s", apps[i].Name, apps[i].User))
	}

	plan = append(plan, "remove the user "+config.ShipUser, "remove "+root+" with the repositories, releases, settings and certificates", "remove "+config.Bin+" and /run/swaplive")

	if deleteData {
		plan = append(plan, "the data of the apps is DELETED")
	} else {
		plan = append(plan, "the data of the apps is kept in a directory next to "+root+", named swaplive-kept-<time>")
	}

	return plan, nil
}

// Uninstall removes swaplive. It only removes what the configuration and the records say that swaplive placed.
func Uninstall(ctx context.Context, root string, deleteData bool, out io.Writer) error { //nolint:revive,cyclop // it names the one question the caller answers, and walks the steps in order
	if os.Geteuid() != 0 {
		return refuse("run it as root")
	}

	config, err := server.LoadConfig(root)
	if err != nil {
		return fmt.Errorf("%w", err)
	}

	apps := ignore.Val(state.Open(root, nil).Apps())
	systemd := runner.Systemd{Self: config.Bin}

	ignore.Err(execute(ctx, "systemctl", "disable", "--now", socketName, serviceName))

	for i := range apps {
		units := ignore.Val(systemd.Units(ctx, "swaplive-"+apps[i].Name+"."))
		for _, unit := range units {
			ignore.Err(systemd.Stop(ctx, unit))
		}
	}

	for _, name := range []string{socketName, serviceName} {
		path := filepath.Join(unitDir, name)
		if data, readErr := os.ReadFile(path); readErr == nil && strings.HasPrefix(string(data), marker) { //nolint:gosec // our own units
			ignore.Err(os.Remove(path))
		}
	}

	ignore.Err(execute(ctx, "systemctl", "daemon-reload"))

	if !deleteData {
		kept := filepath.Join(filepath.Dir(root), fmt.Sprintf("swaplive-kept-%d", time.Now().Unix()))
		for i := range apps {
			if err := keep(filepath.Join(root, "apps", apps[i].Name, "data"), filepath.Join(kept, apps[i].Name)); err != nil {
				return refuse("the data of %s could not be kept (%v): nothing more was removed", apps[i].Name, err)
			}
		}

		text.Printf(out, "the data of the apps is kept in %s\n", kept)
	}

	for i := range apps {
		ignore.Err(systemd.DropUser(ctx, apps[i].User))
	}

	ignore.Err(exec.CommandContext(ctx, "userdel", config.ShipUser).Run()) //nolint:gosec // the name was checked when it was made

	ignore.Err(os.RemoveAll(root))
	ignore.Err(os.RemoveAll(filepath.Dir(config.Socket)))

	if output, runErr := exec.CommandContext(ctx, config.Bin, "--version").Output(); runErr == nil && strings.HasPrefix(string(output), "swaplive ") { //nolint:gosec // the program that install placed
		ignore.Err(os.Remove(config.Bin))
	}

	text.Println(out, "swaplive is removed")

	return nil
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

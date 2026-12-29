// Package install sets a server up for swaplive, and brings an installed one to a newer program.
package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/state"
)

const (
	unitDir     = "/etc/systemd/system"
	modeProgram = 0o755
	modePublic  = 0o644
	marker      = "# managed by swaplive, changes are overwritten by swaplive install"
)

// Options are what install is told.
type Options struct {
	server.Config

	UnitDir string

	Keys []string
	Out  io.Writer
}

// ErrInstall is wrapped by every refusal.
var ErrInstall = errors.New("install")

var (
	pathRule = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,200}$`)
	userRule = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,30}$`)
	addrRule = regexp.MustCompile(`^([0-9.]*|\[[0-9a-f:]+\]):\d{1,5}$`)
)

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInstall, fmt.Sprintf(format, args...))
}

// Defaults fills in what was not given.
func (o *Options) Defaults() {
	set := func(value *string, fallback string) {
		if *value == "" {
			*value = fallback
		}
	}

	set(&o.Root, server.DefaultRoot)
	set(&o.Bin, server.DefaultBin)
	set(&o.Socket, server.DefaultSocket)
	set(&o.ShipUser, server.DefaultShip)
	set(&o.HTTP, server.DefaultHTTP)
	set(&o.UnitDir, unitDir)
}

// Validate checks the paths, the user and the addresses.
func (o *Options) Validate() error {
	for name, path := range map[string]string{"root": o.Root, "program": o.Bin, "socket": o.Socket} {
		if !pathRule.MatchString(path) || strings.Contains(path, "..") {
			return refuse("the %s path %q must be absolute and use only letters, digits and . _ / -", name, path)
		}
	}

	if !userRule.MatchString(o.ShipUser) {
		return refuse("%q is not a user name", o.ShipUser)
	}

	for _, addr := range []string{o.HTTP, o.HTTPS} {
		if addr != "" && !addrRule.MatchString(addr) {
			return refuse("%q is not an address like :80 or 127.0.0.1:8080", addr)
		}
	}

	return nil
}

// Run installs or updates. It never touches a file, user or unit that it did not place itself.
func Run(ctx context.Context, options *Options) error {
	if os.Geteuid() != 0 {
		return refuse("run it as root")
	}

	if _, err := os.Stat("/run/systemd/system"); err != nil {
		return refuse("this machine does not run systemd")
	}

	options.Defaults()

	if err := options.Validate(); err != nil {
		return err
	}

	if err := claimRoot(options); err != nil {
		return err
	}

	owner, err := shipUser(ctx, options)
	if err != nil {
		return err
	}

	changed, err := install(options, owner) //nolint:contextcheck // the context of the request is kept in the change
	if err != nil {
		return err
	}

	return start(ctx, options, changed)
}

func install(options *Options, owner account) (bool, error) {
	if err := layout(options, owner); err != nil {
		return false, err
	}

	if err := placeProgram(options); err != nil {
		return false, err
	}

	if err := addKeys(options, owner); err != nil {
		return false, err
	}

	changed, err := writeUnits(options)
	if err != nil {
		return false, err
	}

	return changed, saveConfig(options)
}

func claimRoot(options *Options) error {
	entries, err := os.ReadDir(options.Root)
	if errors.Is(err, os.ErrNotExist) || err == nil && len(entries) == 0 {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read %s: %w", options.Root, err)
	}

	old, err := server.LoadConfig(options.Root)
	if err != nil {
		return refuse("%s exists and swaplive did not place it. Use another --root or empty it yourself", options.Root)
	}

	if old.ShipUser != options.ShipUser {
		return refuse("this server is already set up for the user %s, not %s", old.ShipUser, options.ShipUser)
	}

	return nil
}

type account struct {
	uid, gid int
}

func shipUser(ctx context.Context, options *Options) (account, error) {
	if found, err := user.Lookup(options.ShipUser); err == nil {
		if _, ours := server.LoadConfig(options.Root); ours != nil {
			return account{}, refuse("the user %s exists and swaplive did not make it. Choose another with --user", options.ShipUser)
		}

		uid := ignore.Val(strconv.Atoi(found.Uid))
		gid := ignore.Val(strconv.Atoi(found.Gid))

		return account{uid, gid}, nil
	}

	home := filepath.Join(options.Root, "ship")
	if err := execute(ctx, "useradd", "--system", "--user-group", "--no-create-home", "--home-dir", home, "--shell", "/bin/sh", "--password", "*", options.ShipUser); err != nil {
		return account{}, err
	}

	found, err := user.Lookup(options.ShipUser)
	if err != nil {
		return account{}, fmt.Errorf("look up %s: %w", options.ShipUser, err)
	}

	uid := ignore.Val(strconv.Atoi(found.Uid))
	gid := ignore.Val(strconv.Atoi(found.Gid))

	return account{uid, gid}, nil
}

func execute(ctx context.Context, name string, args ...string) error {
	output, err := exec.CommandContext(ctx, name, args...).CombinedOutput() //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(output)))
	}

	return nil
}

func layout(options *Options, owner account) error {
	for _, dir := range []struct {
		path string
		mode os.FileMode
		uid  int
		gid  int
	}{
		{options.Root, 0o711, -1, -1},
		{filepath.Join(options.Root, "apps"), 0o711, -1, -1},
		{filepath.Join(options.Root, "ship"), 0o700, owner.uid, owner.gid},
		{filepath.Join(options.Root, "repos"), 0o700, owner.uid, owner.gid},
	} {
		if err := os.MkdirAll(dir.path, dir.mode); err != nil {
			return fmt.Errorf("create %s: %w", dir.path, err)
		}

		if err := os.Chown(dir.path, dir.uid, dir.gid); err != nil {
			return fmt.Errorf("give %s away: %w", dir.path, err)
		}

		if err := os.Chmod(dir.path, dir.mode); err != nil {
			return fmt.Errorf("protect %s: %w", dir.path, err)
		}
	}

	if err := state.Open(options.Root, nil).EnsureReserve(); err != nil {
		return fmt.Errorf("make the reserve for a full disk: %w", err)
	}

	return nil
}

func placeProgram(options *Options) error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this program: %w", err)
	}

	if info, statErr := os.Lstat(options.Bin); statErr == nil {
		if !info.Mode().IsRegular() {
			return refuse("%s exists and is not a plain file, swaplive leaves it alone", options.Bin)
		}

		output, runErr := exec.CommandContext(context.Background(), options.Bin, "--version").Output() //nolint:gosec // the path was checked
		if runErr != nil || !bytes.HasPrefix(output, []byte("swaplive ")) {
			return refuse("%s exists and is not swaplive, it is left alone", options.Bin)
		}
	}

	data, err := os.ReadFile(self) //nolint:gosec // the path is built by swaplive from names it checked
	if err != nil {
		return fmt.Errorf("read %s: %w", self, err)
	}

	temp := options.Bin + ".new"
	if err := os.WriteFile(temp, data, modeProgram); err != nil { //nolint:gosec // a program has to be executable
		return fmt.Errorf("write %s: %w", temp, err)
	}

	if err := os.Rename(temp, options.Bin); err != nil {
		ignore.Err(os.Remove(temp))

		return fmt.Errorf("replace %s: %w", options.Bin, err)
	}

	return nil
}

func saveConfig(options *Options) error {
	data, err := json.MarshalIndent(options.Config, "", "  ")
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}

	path := server.ConfigPath(options.Root)
	if err := os.WriteFile(path+".new", data, modePublic); err != nil { //nolint:gosec // the config holds no secret
		return fmt.Errorf("write config: %w", err)
	}

	if err := os.Rename(path+".new", path); err != nil {
		return fmt.Errorf("replace config: %w", err)
	}

	return nil
}

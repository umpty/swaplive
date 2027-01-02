// Package install sets a server up for swaplive, and brings an installed one to a newer program.
package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/state"
)

const (
	unitDir     = "/etc/systemd/system"
	serviceName = "swaplive.service"
	modeProgram = 0o755
	modePublic  = 0o644
	modeRoot    = 0o711
	marker      = "# managed by swaplive, changes are overwritten by swaplive install"
)

// Options are what install is told.
type Options struct {
	server.Config

	UnitDir string
	// NoHTTPS turns https off on an update. Without it an update keeps what was chosen before.
	NoHTTPS bool
	// KeyApp makes the keys that are added belong to one application. Empty means all of them.
	KeyApp string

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

	if err := prepare(ctx, options); err != nil {
		return err
	}

	if err := claimRoot(options); err != nil {
		return err
	}

	previous := ignore.Val(os.ReadFile(server.ConfigPath(options.Root)))

	if err := saveConfig(options); err != nil {
		return err
	}

	owner, err := shipUser(ctx, options, user.Lookup)
	if err != nil {
		return err
	}

	changed, err := install(options, owner) //nolint:contextcheck // the context of the request is kept in the change
	if err == nil {
		err = start(ctx, options, changed)
	}

	if err != nil && len(previous) > 0 {
		ignore.Err(os.WriteFile(server.ConfigPath(options.Root), previous, modePublic)) //nolint:gosec // the config holds no secret
	}

	return err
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

	return writeUnits(options)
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

// checkSocket refuses a control socket path where something is already, unless it is the one of the installation before.
func checkSocket(options *Options, old *server.Config) error {
	if old != nil && old.Socket == options.Socket {
		return nil
	}

	// The socket file outlives the units: when our own unit names it, it is ours.
	unit, err := os.ReadFile(filepath.Join(options.UnitDir, socketName))
	if err == nil && strings.HasPrefix(string(unit), marker) && strings.Contains(string(unit), "ListenStream="+options.Socket+"\n") {
		return nil
	}

	if _, err := os.Lstat(options.Socket); err == nil {
		return refuse("%s is there already and swaplive did not place it. Choose another path with --socket", options.Socket)
	}

	return nil
}

// checkUser refuses a user that is there and that swaplive did not make.
func checkUser(name string, lookup func(string) (*user.User, error)) error {
	found, err := lookup(name)
	if err == nil && found.Name != runner.UserMark {
		return refuse("the user %s exists and swaplive did not make it. Choose another with --user", name)
	}

	return nil
}

type account struct {
	uid, gid int
}

func shipUser(ctx context.Context, options *Options, lookup func(string) (*user.User, error)) (account, error) {
	if err := checkUser(options.ShipUser, lookup); err != nil {
		return account{}, err
	}

	if found, err := lookup(options.ShipUser); err == nil {
		uid := ignore.Val(strconv.Atoi(found.Uid))
		gid := ignore.Val(strconv.Atoi(found.Gid))

		return account{uid, gid}, nil
	}

	home := filepath.Join(options.Root, "ship")
	if err := execute(ctx, "useradd", "--system", "--user-group", "--no-create-home", "--home-dir", home, "--shell", "/bin/sh", "--password", "*", "--comment", runner.UserMark, options.ShipUser); err != nil {
		return account{}, err
	}

	found, err := lookup(options.ShipUser)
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

	temp, err := writeProgram(filepath.Dir(options.Bin), data)
	if err != nil {
		return err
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

	if err := os.MkdirAll(options.Root, modeRoot); err != nil { //nolint:gosec // the app users pass through this directory
		return fmt.Errorf("create %s: %w", options.Root, err)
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

// Inherit fills what was not given from the configuration of an earlier installation.
func (o *Options) Inherit(old *server.Config) {
	take := func(value *string, earlier string) {
		if *value == "" {
			*value = earlier
		}
	}

	take(&o.Root, old.Root)
	take(&o.Bin, old.Bin)
	take(&o.Socket, old.Socket)
	take(&o.ShipUser, old.ShipUser)
	take(&o.HTTP, old.HTTP)
	take(&o.HTTPS, old.HTTPS)
	take(&o.AcmeCA, old.AcmeCA)
	take(&o.Email, old.Email)
	take(&o.AcmeRoot, old.AcmeRoot)

	if o.Drain == 0 {
		o.Drain = old.Drain
	}

	if o.NoHTTPS {
		o.HTTPS = ""
	}
}

// preCheck looks at everything that can be looked at before the first change.
func preCheck(options *Options) error {
	path := filepath.Join(options.Root, "ship", ".ssh", "authorized_keys")

	lines, err := readKeys(path)
	if err != nil {
		return err
	}

	_, err = withKeys(lines, options)

	return err
}

func activeSocket(ctx context.Context) bool {
	return exec.CommandContext(ctx, "systemctl", "is-active", "--quiet", socketName).Run() == nil
}

// checkPorts refuses when another program holds a port that swaplive is to listen on. Addresses in held are swaplive's own.
func checkPorts(options *Options, held []string, holder func(string) string) error {
	for _, addr := range []string{options.HTTP, options.HTTPS} {
		if addr == "" || slices.Contains(held, addr) {
			continue
		}

		listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", addr)
		if err == nil {
			ignore.Err(listener.Close())

			continue
		}

		name := holder(addr)
		if name == "" {
			name = "another program"
		}

		return refuse("%s is in use by %s. swaplive does not take a port that another program has, and nothing was installed or enabled. Either let %s stay and run swaplive behind it (install with --http 127.0.0.1:8080 and send that server's traffic for the sites there; the applications are then told http, not https), or stop it yourself and run install again",
			addr, name, name)
	}

	return nil
}

var psUsers = regexp.MustCompile(`users:\(\("([^"]+)"`)

func holderIn(output string) string {
	if match := psUsers.FindStringSubmatch(output); match != nil {
		return match[1]
	}

	return ""
}

func portHolder(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}

	out, err := exec.CommandContext(context.Background(), "ss", "-H", "-ltnp", "sport = :"+port).Output() //nolint:gosec // the port comes from our own address
	if err != nil {
		return ""
	}

	return holderIn(string(out))
}

// prepare reads the earlier installation and looks at everything that can be looked at before the first change.
func prepare(ctx context.Context, options *Options) error {
	var (
		held    []string
		earlier *server.Config
	)

	if options.Root == "" {
		options.Root = server.DefaultRoot
	}

	if old, err := server.LoadConfig(options.Root); err == nil {
		options.Inherit(&old)
		earlier = &old

		if activeSocket(ctx) {
			held = []string{old.HTTP, old.HTTPS}
		}
	}

	options.Defaults()

	if err := options.Validate(); err != nil {
		return err
	}

	if err := preCheck(options); err != nil {
		return err
	}

	if err := checkPorts(options, held, portHolder); err != nil { //nolint:contextcheck // the context of the request is kept in the change
		return err
	}

	if err := checkSocket(options, earlier); err != nil {
		return err
	}

	return checkUser(options.ShipUser, user.Lookup)
}

// writeProgram writes the program under a new name, so that no file that is there already is written over.
func writeProgram(dir string, data []byte) (string, error) {
	file, err := os.CreateTemp(dir, ".swaplive-*")
	if err != nil {
		return "", fmt.Errorf("write the program: %w", err)
	}

	_, err = file.Write(data)
	if err == nil {
		err = file.Chmod(modeProgram)
	}

	if closeErr := file.Close(); err == nil {
		err = closeErr
	}

	if err != nil {
		ignore.Err(os.Remove(file.Name()))

		return "", fmt.Errorf("write the program: %w", err)
	}

	return file.Name(), nil
}

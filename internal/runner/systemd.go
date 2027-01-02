package runner

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
)

const (
	stopTimeout  = 40 * time.Second
	shortRun     = 20 * time.Second
	exitKilled   = 137
	fieldsInRow  = 2
	commentField = 4
)

// ErrBuild says that a build or migration step failed.
var ErrBuild = errors.New("step failed")

// ErrState is returned when systemd gives no usable answer about a unit.
var ErrState = errors.New("unit state unknown")

// Systemd runs applications as transient units of systemd.
type Systemd struct {
	// Self is the program that starts a command with the settings of a release.
	Self string
	// Dir is where the tools of systemd are looked for. Empty means the search path.
	Dir string
	// Proc and Cgroups are where the kernel tells who listens. Empty means the usual places.
	Proc, Cgroups string
}

func (s Systemd) tool(name string) string {
	if s.Dir == "" {
		return name
	}

	return filepath.Join(s.Dir, name)
}

func properties(job Job) []string { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	props := make([]string, 0, 12+len(job.Writable)+len(job.Env))
	props = append(props,
		"User="+job.User,
		"WorkingDirectory="+job.Dir,
		"NoNewPrivileges=yes",
		"PrivateTmp=yes",
		"ProtectSystem=strict",
		"ProtectHome=yes",
		"ProtectKernelTunables=yes",
		"ProtectControlGroups=yes",
		"RestrictSUIDSGID=yes",
		"LockPersonality=yes",
		"UMask=0077",
	)

	for _, path := range job.Hidden {
		props = append(props, "InaccessiblePaths=-"+path)
	}

	for _, path := range job.Writable {
		props = append(props, "ReadWritePaths="+path)
	}

	for name, value := range job.Env {
		props = append(props, "Environment="+name+"="+value)
	}

	return props
}

func (s Systemd) command(job Job) []string { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	args := []string{s.Self, "run"}
	if job.EnvFile != "" {
		args = append(args, "--env", job.EnvFile)
	}

	return append(args, "--", job.Command)
}

func runArgs(unit string, props []string, flags ...string) []string {
	args := []string{"--unit=" + unit, "--collect", "--quiet", "--expand-environment=no"}
	args = append(args, flags...)

	for _, prop := range props {
		args = append(args, "--property="+prop)
	}

	return append(args, "--")
}

// Build runs a command to its end as a unit and sends its output to out.
func (s Systemd) Build(ctx context.Context, job Job, out io.Writer) error { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	props := properties(job)
	if job.MemoryMax != "" {
		props = append(props, "MemoryMax="+job.MemoryMax, "MemorySwapMax=0")
	}

	if job.Timeout > 0 {
		props = append(props, "RuntimeMaxSec="+strconv.Itoa(int(job.Timeout.Seconds())))
	}

	args := append(runArgs(job.Unit, props, "--wait", "--pipe"), s.command(job)...)
	command := exec.CommandContext(ctx, s.tool("systemd-run"), args...) //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	command.Stdout, command.Stderr = out, out
	command.WaitDelay = shortRun

	err := command.Run()
	if ctx.Err() != nil {
		ignore.Err(s.Stop(context.WithoutCancel(ctx), job.Unit))

		return fmt.Errorf("%w: stopped", ErrBuild)
	}

	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == exitKilled && job.MemoryMax != "" {
		return fmt.Errorf("%w: killed, probably by the memory limit of %s (build_memory)", ErrBuild, job.MemoryMax)
	}

	if errors.As(err, &exit) {
		return fmt.Errorf("%w: exit code %d", ErrBuild, exit.ExitCode())
	}

	if err != nil {
		return fmt.Errorf("systemd-run: %w", err)
	}

	return nil
}

// Start starts a unit and returns when systemd has started it.
func (s Systemd) Start(ctx context.Context, job Job) error { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	props := append(properties(job), "Restart=always", "RestartSec=2", "RestartSteps=6", "RestartMaxDelaySec=60", "StartLimitIntervalSec=0", "TimeoutStopSec=20", "SyslogIdentifier="+job.Unit)
	args := append(runArgs(job.Unit, props), s.command(job)...)

	return output(ctx, s.tool("systemd-run"), args...)
}

// Stop stops a unit. A unit that is not there is stopped already.
func (s Systemd) Stop(ctx context.Context, unit string) error {
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()

	if err := output(ctx, s.tool("systemctl"), "stop", unit+".service"); err != nil && !strings.Contains(err.Error(), "not loaded") {
		return err
	}

	return nil
}

// Active reports whether a unit is running.
func (s Systemd) Active(ctx context.Context, unit string) bool {
	return exec.CommandContext(ctx, s.tool("systemctl"), "is-active", "--quiet", unit+".service").Run() == nil //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
}

// State asks systemd what it does with a unit.
func (s Systemd) State(ctx context.Context, unit string) (Condition, error) {
	data, err := exec.CommandContext(ctx, s.tool("systemctl"), "show", "--property=ActiveState", "--value", unit+".service").Output() //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	if err != nil {
		return 0, fmt.Errorf("systemctl show: %w", err)
	}

	switch answer := strings.TrimSpace(string(data)); answer {
	case "active", "reloading", "refreshing":
		return Up, nil
	case "activating", "deactivating":
		return Coming, nil
	case "inactive", "failed":
		return Gone, nil
	default:
		return 0, fmt.Errorf("%w: %q is not a state of a unit", ErrState, answer)
	}
}

// Units lists known units that start with prefix.
func (s Systemd) Units(ctx context.Context, prefix string) ([]string, error) {
	data, err := exec.CommandContext(ctx, s.tool("systemctl"), "list-units", "--plain", "--no-legend", "--no-pager", "--all", prefix+"*.service").Output() //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	if err != nil {
		return nil, fmt.Errorf("systemctl list-units: %w", err)
	}

	var units []string

	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		if fields := strings.Fields(scanner.Text()); len(fields) >= fieldsInRow && strings.HasPrefix(fields[0], prefix) {
			units = append(units, strings.TrimSuffix(fields[0], ".service"))
		}
	}

	return units, nil
}

// Logs returns the last lines a unit wrote.
func (s Systemd) Logs(ctx context.Context, unit string, lines int) (string, error) {
	data, err := exec.CommandContext(ctx, s.tool("journalctl"), "--unit="+unit+".service", "--lines="+strconv.Itoa(lines), "--no-pager", "--output=cat").Output() //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	if err != nil {
		return "", fmt.Errorf("journalctl: %w", err)
	}

	return string(data), nil
}

// AddUser creates a system user without a login. It fails when the name is in use.
func (s Systemd) AddUser(ctx context.Context, name, home string) (Ident, error) {
	if exec.CommandContext(ctx, s.tool("id"), "-u", name).Run() == nil { //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
		return Ident{}, fmt.Errorf("%w: user %s exists and swaplive did not make it", ErrBuild, name)
	}

	if err := output(ctx, s.tool("useradd"), "--system", "--user-group", "--no-create-home", "--home-dir", home, "--shell", "/usr/sbin/nologin", "--comment", UserMark, name); err != nil {
		return Ident{}, err
	}

	uid, err := idOf(ctx, s.tool("id"), "-u", name)
	if err != nil {
		return Ident{}, err
	}

	gid, err := idOf(ctx, s.tool("id"), "-g", name)

	return Ident{UID: uid, GID: gid}, err
}

func idOf(ctx context.Context, tool, flag, name string) (int, error) {
	data, err := exec.CommandContext(ctx, tool, flag, name).Output() //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	if err != nil {
		return 0, fmt.Errorf("id %s: %w", name, err)
	}

	number, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return 0, fmt.Errorf("id %s: %w", name, err)
	}

	return number, nil
}

// DropUser removes a user that AddUser made. A user without the mark is left alone.
func (s Systemd) DropUser(ctx context.Context, name string) error {
	entry, err := exec.CommandContext(ctx, s.tool("getent"), "passwd", name).Output() //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	if err != nil {
		return fmt.Errorf("look up %s: %w", name, err)
	}

	if fields := strings.Split(strings.TrimSpace(string(entry)), ":"); len(fields) <= commentField || fields[commentField] != UserMark {
		return fmt.Errorf("%w: user %s was not made by swaplive and is left alone", ErrBuild, name)
	}

	return output(ctx, s.tool("userdel"), name)
}

func output(ctx context.Context, name string, args ...string) error {
	command := exec.CommandContext(ctx, name, args...) //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request

	data, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(data)))
	}

	return nil
}

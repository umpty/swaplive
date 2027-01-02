// Package runnertest runs jobs as plain processes of the current user, for tests that have no systemd.
package runnertest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/umpty/swaplive/internal/envfile"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner"
)

// ErrUnit is returned for a unit that is not known.
var ErrUnit = errors.New("unit not found")

// Local implements runner.Runner without privileges.
type Local struct {
	mu    sync.Mutex
	procs map[string]*proc
	Users map[string]bool
}

type proc struct {
	cmd  *exec.Cmd
	logs *bytes.Buffer
	// notes is where the test application says that it listens.
	notes string
	done  chan struct{}
}

// New returns an empty Local.
func New() *Local {
	return &Local{procs: map[string]*proc{}, Users: map[string]bool{}}
}

func command(ctx context.Context, job runner.Job) (*exec.Cmd, error) { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	values, err := envfile.Load(job.EnvFile)
	if err != nil {
		return nil, fmt.Errorf("settings: %w", err)
	}

	maps.Copy(values, job.Env)

	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", job.Command) //nolint:gosec // the command and its arguments are made by swaplive, not taken from a request
	cmd.Dir = job.Dir
	cmd.Env = envfile.Environ(os.Environ(), values)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killGroup(cmd) }

	return cmd, nil
}

func killGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}

	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if err != nil && !errors.Is(err, syscall.ESRCH) {
		return fmt.Errorf("kill: %w", err)
	}

	return nil
}

// Build runs a command to its end.
func (*Local) Build(ctx context.Context, job runner.Job, out io.Writer) error { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	cmd, err := command(ctx, job)
	if err != nil {
		return err
	}

	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%w: %w", runner.ErrBuild, err)
	}

	return nil
}

// Start starts a command and keeps its output.
func (l *Local) Start(_ context.Context, job runner.Job) error { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	cmd, err := command(context.Background(), job) //nolint:contextcheck // the context of the request is kept in the change
	if err != nil {
		return err
	}

	notes, err := os.MkdirTemp("", "swaplive-notes-")
	if err != nil {
		return fmt.Errorf("notes: %w", err)
	}

	cmd.Env = append(cmd.Env, notesEnv+"="+notes)
	process := &proc{cmd: cmd, logs: &bytes.Buffer{}, notes: notes, done: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = &lockedWriter{mu: &l.mu, buf: process.logs}, &lockedWriter{mu: &l.mu, buf: process.logs}

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, taken := l.procs[job.Unit]; taken {
		return fmt.Errorf("%w: %s is in use", runner.ErrBuild, job.Unit)
	}

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start: %w", err)
	}

	l.procs[job.Unit] = process

	go func() {
		ignore.Err(cmd.Wait())

		close(process.done)
	}()

	return nil
}

type lockedWriter struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	n, err := w.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("keep the output: %w", err)
	}

	return n, nil
}

// Stop ends a unit and waits for it.
func (l *Local) Stop(_ context.Context, unit string) error {
	l.mu.Lock()
	process := l.procs[unit]
	l.mu.Unlock()

	if process == nil {
		return nil
	}

	ignore.Err(syscall.Kill(-process.cmd.Process.Pid, syscall.SIGTERM))
	<-process.done

	ignore.Err(os.RemoveAll(process.notes))

	l.mu.Lock()
	delete(l.procs, unit)
	l.mu.Unlock()

	return nil
}

// Listens reports whether the test application of the unit said that it listens on the port.
func (l *Local) Listens(_ context.Context, unit string, port int) (bool, error) {
	l.mu.Lock()
	process := l.procs[unit]
	l.mu.Unlock()

	if process == nil {
		return false, nil
	}

	_, err := os.Stat(noteName(process.notes, process.cmd.Process.Pid, strconv.Itoa(port)))

	return err == nil, nil
}

// Active reports whether a unit still runs.
func (l *Local) Active(_ context.Context, unit string) bool {
	l.mu.Lock()
	process := l.procs[unit]
	l.mu.Unlock()

	if process == nil {
		return false
	}

	select {
	case <-process.done:
		return false
	default:
		return true
	}
}

// State reports a unit as up or gone: nothing here starts a process again.
func (l *Local) State(ctx context.Context, unit string) (runner.Condition, error) {
	if l.Active(ctx, unit) {
		return runner.Up, nil
	}

	return runner.Gone, nil
}

// Units lists known units that start with prefix.
func (l *Local) Units(_ context.Context, prefix string) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	var units []string

	for unit := range l.procs {
		if strings.HasPrefix(unit, prefix) {
			units = append(units, unit)
		}
	}

	slices.Sort(units)

	return units, nil
}

// Logs returns what a unit wrote.
func (l *Local) Logs(_ context.Context, unit string, _ int) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	process := l.procs[unit]
	if process == nil {
		return "", fmt.Errorf("%w: %s", ErrUnit, unit)
	}

	return process.logs.String(), nil
}

// AddUser pretends to make a user.
func (l *Local) AddUser(_ context.Context, name, _ string) (runner.Ident, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.Users[name] {
		return runner.Ident{}, fmt.Errorf("%w: user %s exists", runner.ErrBuild, name)
	}

	l.Users[name] = true

	return runner.Ident{UID: -1, GID: -1}, nil
}

// DropUser forgets a user.
func (l *Local) DropUser(_ context.Context, name string) error {
	l.mu.Lock()
	defer l.mu.Unlock()

	delete(l.Users, name)

	return nil
}

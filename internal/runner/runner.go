// Package runner starts, stops and watches the processes of applications.
package runner

import (
	"context"
	"io"
	"time"
)

// Ident is the user and group an application runs as.
type Ident struct {
	UID, GID int
}

// Job is one process to run.
type Job struct {
	Unit      string
	Dir       string
	User      string
	Command   string
	EnvFile   string
	Env       map[string]string
	Writable  []string
	Hidden    []string
	MemoryMax string
	Timeout   time.Duration
}

// Runner is what swaplive needs from the system.
type Runner interface {
	Build(ctx context.Context, job Job, out io.Writer) error
	Start(ctx context.Context, job Job) error
	Stop(ctx context.Context, unit string) error
	Active(ctx context.Context, unit string) bool
	Units(ctx context.Context, prefix string) ([]string, error)
	Logs(ctx context.Context, unit string, lines int) (string, error)
	AddUser(ctx context.Context, name, home string) (Ident, error)
	DropUser(ctx context.Context, name string) error
}

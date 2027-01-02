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

// UserMark is written into every user that swaplive makes. A user without it is never used or removed.
const UserMark = "placed by swaplive"

// Condition is what the system does with a unit.
type Condition int

const (
	// Up is a unit that runs.
	Up Condition = iota + 1
	// Coming is a unit that the system is starting, stopping or about to start again.
	Coming
	// Gone is a unit that nothing will start again.
	Gone
)

// Runner is what swaplive needs from the system.
type Runner interface {
	Build(ctx context.Context, job Job, out io.Writer) error
	Start(ctx context.Context, job Job) error
	Stop(ctx context.Context, unit string) error
	Active(ctx context.Context, unit string) bool
	// State tells whether the unit runs, will run or is gone. It is an error when the system can not say.
	State(ctx context.Context, unit string) (Condition, error)
	// Listens reports whether a connection to the port reaches the unit and no other program.
	Listens(ctx context.Context, unit string, port int) (bool, error)
	Units(ctx context.Context, prefix string) ([]string, error)
	Logs(ctx context.Context, unit string, lines int) (string, error)
	AddUser(ctx context.Context, name, home string) (Ident, error)
	DropUser(ctx context.Context, name string) error
}

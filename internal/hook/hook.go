// Package hook is the pre-receive hook of a repository: it sends the pushed commit to the server and relays what the server says.
package hook

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/text"
)

const (
	zeroRev      = "0000000000000000000000000000000000000000"
	fieldsInLine = 3
	exitFailure  = 1
	maxSubject   = 500
)

// Options say which app and branch a hook belongs to.
type Options struct {
	Socket string
	Branch string
	App    string
	GitDir string
	// Listening says whether the person who pushed is still there. Nil asks the process that runs the hook.
	Listening func() bool
}

// Run reads the updates git offers on stdin and deploys the one for the branch. It returns the exit code.
func Run(options Options, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	scanner := bufio.NewScanner(stdin)
	code := 0

	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != fieldsInLine {
			continue
		}

		if c := update(options, fields[1], fields[2], stdout, stderr, getenv); c != 0 {
			code = c
		}
	}

	return code
}

func update(options Options, newRev, ref string, stdout, stderr io.Writer, getenv func(string) string) int {
	if ref != "refs/heads/"+options.Branch {
		text.Printf(stderr, "%s is not deployed, only %s is\n", strings.TrimPrefix(ref, "refs/heads/"), options.Branch)

		return 0
	}

	if newRev == zeroRev {
		text.Printf(stderr, "refusing to delete %s: it is the branch that is deployed\n", options.Branch)

		return exitFailure
	}

	archive, err := startArchive(options.GitDir, newRev)
	if err != nil {
		text.Printf(stderr, "%v\n", err)

		return exitFailure
	}

	account := "ship"
	if current, lookupErr := user.Current(); lookupErr == nil {
		account = current.Username
	}

	request := control.Request{
		Cmd: control.CmdDeploy, App: options.App, Rev: newRev, Subject: subject(options.GitDir, newRev),
		Hint: control.Hint(account, getenv), Tar: true,
	}

	code, err := control.CallPush(options.Socket, request, archive, stdout, stderr, options.pusher(stderr, getenv))
	if err != nil {
		text.Printf(stderr, "swaplive: %v\n", err)

		return exitFailure
	}

	return code
}

func gitArgs(dir string, args ...string) []string {
	if dir == "" {
		return args
	}

	return append([]string{"--git-dir=" + dir}, args...)
}

func subject(dir, rev string) string {
	out, err := exec.CommandContext(context.Background(), gitPath(), gitArgs(dir, "log", "-1", "--format=%s", rev)...).Output() //nolint:gosec // rev comes from git
	if err != nil {
		return ""
	}

	line := strings.TrimSpace(string(out))
	if len(line) > maxSubject {
		line = line[:maxSubject]
	}

	return line
}

func gitPath() string {
	if path, err := exec.LookPath("git"); err == nil {
		return path
	}

	return "/usr/bin/git"
}

type archive struct {
	cmd *exec.Cmd
	out io.ReadCloser
}

func startArchive(dir, rev string) (*archive, error) {
	cmd := exec.CommandContext(context.Background(), gitPath(), gitArgs(dir, "archive", "--format=tar", rev)...) //nolint:gosec // rev comes from git
	cmd.Stderr = os.Stderr

	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, fmt.Errorf("git archive: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("git archive: %w", err)
	}

	return &archive{cmd: cmd, out: out}, nil
}

var errArchive = errors.New("git archive failed")

func (a *archive) Read(p []byte) (int, error) {
	n, err := a.out.Read(p)
	if errors.Is(err, io.EOF) {
		if waitErr := a.cmd.Wait(); waitErr != nil {
			return n, fmt.Errorf("%w: %w", errArchive, waitErr)
		}
	}

	return n, err //nolint:wrapcheck // io.EOF has to stay as it is
}

const pause = 300 * time.Millisecond

// pusher looks whether the person who pushed is still there: before the switch, after writing a line that git has
// to relay, and once more after the last line. When the connection is gone git ends on a write, and the hook has
// lost its parent.
func (o *Options) pusher(stderr io.Writer, getenv func(string) string) control.Pusher {
	parent := os.Getppid()

	there := func() bool {
		time.Sleep(pause)

		if o.Listening != nil {
			return o.Listening()
		}

		return connectionAlive(getenv) && os.Getppid() == parent
	}

	return control.Pusher{
		Go: func() bool {
			text.Println(stderr, "all checks passed, switching now")

			return there()
		},
		Seen: there,
	}
}

const (
	sshFields  = 4
	minColumns = 2
)

// connectionAlive asks the kernel whether the ssh connection of the pusher is still established.
// When it cannot tell (no SSH_CONNECTION, no ss) it says yes: only a connection that is seen to be gone stops a push.
func connectionAlive(getenv func(string) string) bool {
	fields := strings.Fields(getenv("SSH_CONNECTION"))
	if len(fields) != sshFields {
		return true
	}

	out, err := exec.CommandContext(context.Background(), "ss", "-H", "-t", "-n", "state", "established").Output()
	if err != nil {
		return true
	}

	return hasConnection(string(out), fields)
}

func endpoint(ip, port string) string {
	if strings.Contains(ip, ":") {
		return "[" + ip + "]:" + port
	}

	return ip + ":" + port
}

// hasConnection looks for the connection of SSH_CONNECTION (client address and port, server address and port) in the output of ss.
func hasConnection(output string, fields []string) bool {
	local, peer := endpoint(fields[2], fields[3]), endpoint(fields[0], fields[1])

	for line := range strings.SplitSeq(output, "\n") {
		columns := strings.Fields(line)
		if len(columns) >= minColumns && columns[len(columns)-2] == local && columns[len(columns)-1] == peer {
			return true
		}
	}

	return false
}

package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/text"
)

const socketName = "swaplive.socket"

func listen(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return port
	}

	return addr
}

func socketUnit(options *Options) string {
	var b strings.Builder

	text.Printf(&b, "%s\n[Unit]\nDescription=swaplive sockets\n\n[Socket]\n", marker)
	text.Printf(&b, "ListenStream=%s\n", listen(options.HTTP))

	if options.HTTPS != "" {
		text.Printf(&b, "ListenStream=%s\n", listen(options.HTTPS))
	}

	text.Printf(&b, "ListenStream=%s\nSocketUser=root\nSocketGroup=%s\nSocketMode=0660\nDirectoryMode=0755\nService=swaplive.service\n", options.Socket, options.ShipUser)
	b.WriteString("\n[Install]\nWantedBy=sockets.target\n")

	return b.String()
}

func serviceUnit(options *Options) string {
	return fmt.Sprintf(`%s
[Unit]
Description=swaplive
Requires=swaplive.socket
After=swaplive.socket network.target

[Service]
Type=notify
NotifyAccess=all
ExecStart=%s serve --root %s
Restart=on-failure
RestartSec=1
TimeoutStopSec=45
LimitNOFILE=65536

[Install]
WantedBy=multi-user.target
`, marker, options.Bin, options.Root)
}

func writeUnit(dir, name, content string) (bool, error) {
	path := filepath.Join(dir, name)

	old, err := os.ReadFile(path) //nolint:gosec // the path is built by swaplive from names it checked
	if err == nil && !strings.HasPrefix(string(old), marker) {
		return false, refuse("%s exists and swaplive did not place it, it is left alone", path)
	}

	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("read %s: %w", path, err)
	}

	if string(old) == content {
		return false, nil
	}

	if err := os.WriteFile(path+".new", []byte(content), modePublic); err != nil { //nolint:gosec // units are public
		return false, fmt.Errorf("write %s: %w", path, err)
	}

	if err := os.Rename(path+".new", path); err != nil {
		return false, fmt.Errorf("replace %s: %w", path, err)
	}

	return true, nil
}

func writeUnits(options *Options) (bool, error) {
	socket, err := writeUnit(options.UnitDir, socketName, socketUnit(options))
	if err != nil {
		return false, err
	}

	if _, err := writeUnit(options.UnitDir, serviceName, serviceUnit(options)); err != nil {
		return false, err
	}

	return socket, nil
}

func start(ctx context.Context, options *Options, socketChanged bool) error { //nolint:revive // it names the one question the caller answers
	wasEnabled := exec.CommandContext(ctx, "systemctl", "is-enabled", "--quiet", socketName).Run() == nil
	steps := [][]string{{"daemon-reload"}}

	if socketChanged {
		steps = append(steps, []string{"restart", socketName})
	} else {
		steps = append(steps, []string{"start", socketName})
	}

	handover := !socketChanged && canHandOver(ctx)
	if !handover {
		steps = append(steps, []string{"restart", serviceName})
	}

	steps = append(steps, []string{"enable", socketName, serviceName})

	if handover {
		if err := handOver(ctx, options.Out); err != nil {
			return err
		}
	}

	for _, step := range steps {
		if err := execute(ctx, "systemctl", step...); err != nil {
			if wasEnabled {
				return err
			}

			ignore.Err(execute(context.WithoutCancel(ctx), "systemctl", "disable", socketName, serviceName))

			return fmt.Errorf("%w: nothing is left enabled, so the next start of the machine is not changed", err)
		}
	}

	text.Printf(options.Out, "swaplive is running. Next, add an app and push to it:\n\n  swaplive apps add shop shop.example.com\n  git remote add live %s@%s:shop\n  git push live main\n", options.ShipUser, hostname())

	return nil
}

func hostname() string {
	if name, err := os.Hostname(); err == nil {
		return name
	}

	return "localhost"
}

func property(ctx context.Context, name string) string {
	out, err := exec.CommandContext(ctx, "systemctl", "show", "--property="+name, "--value", serviceName).Output() //nolint:gosec // the property names are ours
	if err != nil {
		return ""
	}

	return strings.TrimSpace(string(out))
}

// canHandOver says whether the running server is one that passes its sockets on to a new process.
func canHandOver(ctx context.Context) bool {
	return property(ctx, "Type") == "notify" && property(ctx, "ActiveState") == "active" && property(ctx, "MainPID") != "0"
}

// handOver asks the running server to start the new program on its sockets, and waits until it has done so.
// takenOver reports whether systemd names another process than before. No answer is not another process.
func takenOver(before, now string) bool {
	pid, err := strconv.Atoi(now)

	return err == nil && pid > 0 && now != before
}

func handOver(ctx context.Context, out io.Writer) error {
	before := property(ctx, "MainPID")
	if err := execute(ctx, "systemctl", "kill", "--kill-whom=main", "--signal=SIGUSR2", serviceName); err != nil {
		return err
	}

	started, told := time.Now(), false
	deadline := started.Add(handoverWait)

	for time.Now().Before(deadline) {
		if !told && time.Since(started) > quickHandover {
			told = true

			text.Println(out, "waiting: the new program has not taken over yet, a push or another change that is running is finished first")
		}

		if takenOver(before, property(ctx, "MainPID")) {
			return nil
		}

		time.Sleep(pollEvery)
	}

	return refuse("the running server did not hand over to the new program within %s. It goes on running the old one", handoverWait)
}

const (
	handoverWait  = 30 * time.Minute
	quickHandover = 5 * time.Second
	pollEvery     = 300 * time.Millisecond
)

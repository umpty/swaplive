package install

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

	if _, err := writeUnit(options.UnitDir, "swaplive.service", serviceUnit(options)); err != nil {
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

	steps = append(steps, []string{"restart", "swaplive.service"}, []string{"enable", socketName, "swaplive.service"})

	for _, step := range steps {
		if err := execute(ctx, "systemctl", step...); err != nil {
			if wasEnabled {
				return err
			}

			ignore.Err(execute(context.WithoutCancel(ctx), "systemctl", "disable", socketName, "swaplive.service"))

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

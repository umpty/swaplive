package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/envfile"
	"github.com/umpty/swaplive/internal/ignore"
)

const (
	handoverEnv   = "SWAPLIVE_HANDOVER"
	readyWait     = 30 * time.Second
	notifyTimeout = time.Second
)

// ErrHandover is returned when the new process did not take over.
var ErrHandover = errors.New("the new process did not take over")

// notify tells systemd something, when systemd asked for it.
func notify(message string) {
	notifyTo(os.Getenv("NOTIFY_SOCKET"), message)
}

func notifyTo(path, message string) {
	if path == "" {
		return
	}

	if strings.HasPrefix(path, "@") {
		path = "\x00" + path[1:]
	}

	dialer := net.Dialer{Timeout: notifyTimeout}

	conn, err := dialer.DialContext(context.Background(), "unixgram", path)
	if err != nil {
		return
	}

	defer func() { ignore.Err(conn.Close()) }()

	_ = ignore.Val(conn.Write([]byte(message)))
}

type fileListener interface {
	net.Listener
	File() (*os.File, error)
}

// names are the sockets in the order in which they are passed on.
func (l *Listeners) named() (names []string, files []*os.File, err error) {
	for _, item := range []struct {
		name     string
		listener net.Listener
	}{{"http", l.HTTP}, {"https", l.HTTPS}, {"control", l.Control}} {
		if item.listener == nil {
			continue
		}

		source, ok := item.listener.(fileListener)
		if !ok {
			return nil, nil, fmt.Errorf("%w: %s cannot be passed on", ErrHandover, item.name)
		}

		file, err := source.File()
		if err != nil {
			return nil, nil, fmt.Errorf("pass on %s: %w", item.name, err)
		}

		names = append(names, item.name)
		files = append(files, file)
	}

	return names, files, nil
}

// startSuccessor runs a new copy of the program on the same open sockets and waits until it serves.
func startSuccessor(config *Config, listeners *Listeners) error {
	names, files, err := listeners.named()
	if err != nil {
		return err
	}

	defer func() {
		for _, file := range files {
			ignore.Err(file.Close())
		}
	}()

	reader, writer, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("pipe: %w", err)
	}

	defer func() { ignore.Err(reader.Close()) }()

	err = spawn(config, names, append(files, writer))
	ignore.Err(writer.Close())

	if err != nil {
		return err
	}

	ready := make(chan bool, 1)

	// A process that ends closes the pipe without writing: only the byte means that it serves.
	go func() {
		n := ignore.Val(reader.Read(make([]byte, 1)))

		ready <- n == 1
	}()

	select {
	case serves := <-ready:
		if serves {
			return nil
		}

		return fmt.Errorf("%w: it ended before it served", ErrHandover)
	case <-time.After(readyWait):
		return fmt.Errorf("%w: no sign of life in %s", ErrHandover, readyWait)
	}
}

// spawn starts the program with files as its descriptors from 3 on. It does not use os/exec: that asks each file for
// its descriptor in a way that switches a socket to blocking mode, also for this process, which goes on using it. An
// accept that then waits in the kernel cannot be stopped, and this process would never leave.
func spawn(config *Config, names []string, files []*os.File) error {
	descriptors := []uintptr{0, 1, 2}

	for _, file := range files {
		number, err := descriptor(file)
		if err != nil {
			return fmt.Errorf("pass on %s: %w", file.Name(), err)
		}

		descriptors = append(descriptors, number)
	}

	environment := envfile.Environ(os.Environ(), map[string]string{handoverEnv: strings.Join(names, ",")})
	arguments := []string{config.Bin, "serve", "--root", config.Root}

	pid, err := syscall.ForkExec(config.Bin, arguments, &syscall.ProcAttr{Env: environment, Files: descriptors}) //nolint:gosec // the program that install placed
	if err != nil {
		return fmt.Errorf("start the new process: %w", err)
	}

	process, err := os.FindProcess(pid)
	if err != nil {
		return fmt.Errorf("find the new process: %w", err)
	}

	go func() { _ = ignore.Val(process.Wait()) }()

	return nil
}

// descriptor is the number of an open file, read without changing anything about it.
func descriptor(file *os.File) (uintptr, error) {
	connection, err := file.SyscallConn()
	if err != nil {
		return 0, fmt.Errorf("reach the file: %w", err)
	}

	var number uintptr

	if err := connection.Control(func(fd uintptr) { number = fd }); err != nil {
		return 0, fmt.Errorf("read the descriptor: %w", err)
	}

	return number, nil
}

// handedOver takes the sockets that the process before this one passed on.
func handedOver(getenv func(string) string) (Listeners, bool, error) {
	var listeners Listeners

	list := getenv(handoverEnv)
	if list == "" {
		return listeners, false, nil
	}

	names := strings.Split(list, ",")

	for i, name := range names {
		fd := firstSocket + i

		// Nothing that this process starts gets the sockets by accident, and the number it came in on is closed.
		syscall.CloseOnExec(fd)
		passed := os.NewFile(uintptr(fd), name)
		listener, err := net.FileListener(passed)
		ignore.Err(passed.Close())

		if err != nil {
			return listeners, true, fmt.Errorf("socket %s from the old process: %w", name, err)
		}

		switch name {
		case "http":
			listeners.HTTP = listener
		case "https":
			listeners.HTTPS = listener
		default:
			listeners.Control = listener
		}
	}

	syscall.CloseOnExec(firstSocket + len(names))
	listeners.ready = os.NewFile(uintptr(firstSocket+len(names)), "ready")

	return listeners, true, nil
}

// announce tells the old process and systemd that this one serves now.
func announce(ready *os.File) {
	if ready != nil {
		_ = ignore.Val(ready.Write([]byte{1}))
		ignore.Err(ready.Close())
		notify("MAINPID=" + strconv.Itoa(os.Getpid()) + "\nREADY=1")

		return
	}

	notify("READY=1")
}

// handOver waits until nothing is being changed, then lets a new process take over. When that fails, this one goes on.
func handOver(ctx context.Context, config *Config, engine *deploy.Engine, listeners *Listeners) error {
	if err := engine.Quiesce(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrHandover, err)
	}

	if err := startSuccessor(latest(config), listeners); err != nil {
		engine.Resume()

		return err
	}

	return nil
}

// latest is the configuration on disk, which install may have changed since this process started.
func latest(config *Config) *Config {
	fresh, err := LoadConfig(config.Root)
	if err != nil {
		return config
	}

	return &fresh
}

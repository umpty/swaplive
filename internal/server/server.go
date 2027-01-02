package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/runner"
	"github.com/umpty/swaplive/internal/state"
)

const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 90 * time.Second
	shutdownTimeout   = 30 * time.Second
	maxHeader         = 1 << 20
	firstSocket       = 3
	maxErrors         = 3
	watchEvery        = 5 * time.Second
	modeSocketDir     = 0o750
	fdsPerBase        = 1
)

// ErrNotSocket is returned when something that is not a socket is in the way of the control socket.
var ErrNotSocket = errors.New("exists and is not a socket")

// Listeners are the three sockets of the server.
type Listeners struct {
	HTTP, HTTPS, Control net.Listener

	ready *os.File
}

// Run serves until ctx ends. Sockets that systemd passed on are used as they are.
func Run(ctx context.Context, config *Config, logf func(string, ...any)) error {
	listeners, err := open(config) //nolint:contextcheck // the context of the request is kept in the change
	if err != nil {
		return err
	}

	return Serve(ctx, config, listeners, runner.Systemd{Self: config.Bin}, logf)
}

// RunWith is Run with another runner.
func RunWith(ctx context.Context, config *Config, run runner.Runner, logf func(string, ...any)) error {
	listeners, err := open(config) //nolint:contextcheck // the context of the request is kept in the change
	if err != nil {
		return err
	}

	return Serve(ctx, config, listeners, run, logf)
}

// predecessor reports whether the process that handed over to this one is still there. A server that the system
// started has none.
func predecessor(listeners Listeners) func() bool {
	if listeners.ready == nil {
		return nil
	}

	old := os.Getppid()

	return func() bool { return os.Getppid() == old }
}

// Serve runs the server on listeners with a runner.
func Serve(ctx context.Context, config *Config, listeners Listeners, run runner.Runner, logf func(string, ...any)) error {
	update := make(chan os.Signal, 1)
	signal.Notify(update, syscall.SIGUSR2)

	defer signal.Stop(update)

	// The socket file is never ours to remove: it belongs to systemd, to the process that takes over or to the next
	// start. This is set before anything runs that could close the listener.
	keepFile(listeners.Control)

	store := state.Open(config.Root, os.Lchown)
	router := proxy.NewRouter()
	engine := deploy.New(store, run, router, config.Bin)
	engine.Logf = logf
	engine.Heir = predecessor(listeners)
	engine.Ship = deploy.Ship{UID: -1, GID: -1, Socket: config.Socket}

	if account, err := user.Lookup(config.ShipUser); err == nil {
		engine.Ship.UID = ignore.Val(strconv.Atoi(account.Uid))
		engine.Ship.GID = ignore.Val(strconv.Atoi(account.Gid))
	}

	if err := store.EnsureReserve(); err != nil {
		logf("reserve for a full disk: %v", err)
	}

	engine.Attach(ctx)

	handler, tlsConfig := withTLS(ctx, config, router, store, logf)

	var wg sync.WaitGroup

	errs := make(chan error, maxErrors)
	servers := []*http.Server{}

	start := func(listener net.Listener, handler http.Handler, secure *tls.Config) {
		if listener == nil {
			return
		}

		srv := newServer(handler, secure)
		servers = append(servers, srv)

		wg.Go(func() {
			if secure != nil {
				listener = tls.NewListener(listener, secure)
			}

			if err := srv.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
				errs <- fmt.Errorf("serve: %w", err)
			}
		})
	}

	start(listeners.HTTP, handler.http, nil)
	start(listeners.HTTPS, router, tlsConfig)

	controlServer := &control.Server{Engine: engine, Logf: logf}

	wg.Go(func() {
		if err := controlServer.Serve(ctx, listeners.Control); err != nil {
			errs <- err
		}
	})

	watching, stopWatching := context.WithCancel(ctx)
	defer stopWatching()

	go engine.Reconcile(ctx)
	announce(listeners.ready) //nolint:contextcheck // the context of the request is kept in the change

	go engine.Watch(watching, watchEvery)

	if handler.keep != nil {
		go handler.keep(watching)
	}

	result := untilTheEnd(ctx, errs, update, func() error {
		if err := handOver(ctx, config, engine, &listeners); err != nil {
			return err
		}

		stopWatching()
		controlServer.StopAccepting()

		return nil
	}, logf)

	stop(servers, engine, drain(config)) //nolint:contextcheck // the context of the request is kept in the change
	wg.Wait()

	return result
}

func stop(servers []*http.Server, engine *deploy.Engine, limit time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()

	var wg sync.WaitGroup

	for _, srv := range servers {
		wg.Go(func() { ignore.Err(srv.Shutdown(ctx)) })
	}

	wg.Wait()
	engine.Wait()
}

func open(config *Config) (Listeners, error) {
	if listeners, ok, err := handedOver(os.Getenv); ok || err != nil {
		return listeners, err
	}

	if listeners, ok, err := inherited(config); ok || err != nil {
		return listeners, err
	}

	var listeners Listeners

	var err error

	if listeners.Control, err = listenControl(config.Socket); err != nil {
		return listeners, err
	}

	if listeners.HTTP, err = (&net.ListenConfig{}).Listen(context.Background(), "tcp", config.HTTP); err != nil {
		return listeners, fmt.Errorf("listen on %s: %w", config.HTTP, err)
	}

	if config.HTTPS != "" {
		if listeners.HTTPS, err = (&net.ListenConfig{}).Listen(context.Background(), "tcp", config.HTTPS); err != nil {
			return listeners, fmt.Errorf("listen on %s: %w", config.HTTPS, err)
		}
	}

	return listeners, nil
}

func listenControl(path string) (net.Listener, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%w: %s, swaplive leaves it alone", ErrNotSocket, path)
		}

		ignore.Err(os.Remove(path))
	}

	if err := os.MkdirAll(filepath.Dir(path), modeSocketDir); err != nil {
		return nil, fmt.Errorf("create the directory of %s: %w", path, err)
	}

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}

	return listener, nil
}

func inherited(config *Config) (Listeners, bool, error) {
	var listeners Listeners

	if os.Getenv("LISTEN_PID") != strconv.Itoa(os.Getpid()) {
		return listeners, false, nil
	}

	count, err := strconv.Atoi(os.Getenv("LISTEN_FDS"))
	if err != nil || count < 1 {
		return listeners, false, nil //nolint:nilerr // no number of sockets means no socket activation
	}

	httpsPort := portOf(config.HTTPS)

	for fd := firstSocket; fd < firstSocket+count; fd++ {
		syscall.CloseOnExec(fd)

		listener, err := net.FileListener(os.NewFile(uintptr(fd), "socket"))
		if err != nil {
			return listeners, true, fmt.Errorf("socket %d from systemd: %w", fd, err)
		}

		classify(&listeners, listener, httpsPort)
	}

	return listeners, true, nil
}

func classify(listeners *Listeners, listener net.Listener, httpsPort string) {
	tcp, ok := listener.Addr().(*net.TCPAddr)

	switch {
	case !ok:
		listeners.Control = listener
	case strconv.Itoa(tcp.Port) == httpsPort:
		listeners.HTTPS = listener
	default:
		listeners.HTTP = listener
	}
}

func portOf(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}

	return port
}

func drain(config *Config) time.Duration {
	if config.Drain > 0 {
		return time.Duration(config.Drain) * time.Second
	}

	return shutdownTimeout
}

func newServer(handler http.Handler, secure *tls.Config) *http.Server {
	return &http.Server{Handler: handler, ReadHeaderTimeout: readHeaderTimeout, IdleTimeout: idleTimeout, MaxHeaderBytes: maxHeader, TLSConfig: secure}
}

// untilTheEnd waits for the first reason to stop: the end of ctx, a server that fails, or a new process that took over.
func untilTheEnd(ctx context.Context, errs <-chan error, update <-chan os.Signal, handOver func() error, logf func(string, ...any)) error {
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errs:
			return err
		case <-update:
			if err := handOver(); err != nil {
				logf("handover failed, this process goes on: %v", err)

				continue
			}

			return nil
		}
	}
}

func keepFile(listener net.Listener) {
	if unix, ok := listener.(*net.UnixListener); ok {
		unix.SetUnlinkOnClose(false)
	}
}

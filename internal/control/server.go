package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/umpty/swaplive/internal/deploy"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/text"
)

const (
	headerTimeout = 10 * time.Second
	goTimeout     = 30 * time.Second
	maxConns      = 16
	exitFailure   = 1
)

// Server answers commands on a listener.
type Server struct {
	Engine *deploy.Engine
	Logf   func(format string, args ...any)

	mu       sync.Mutex
	listener net.Listener
	stopped  bool
}

// StopAccepting closes the listener and lets the connections that run finish.
func (s *Server) StopAccepting() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stopped = true

	if s.listener != nil {
		ignore.Err(s.listener.Close())
	}
}

func (s *Server) isStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.stopped
}

// Serve answers connections until ctx ends or the listener fails.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	var wg sync.WaitGroup

	slots := make(chan struct{}, maxConns)

	s.mu.Lock()
	s.listener = listener
	s.mu.Unlock()

	go func() {
		<-ctx.Done()

		ignore.Err(listener.Close())
	}()

	defer wg.Wait()

	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil || s.isStopped() {
				return nil
			}

			return fmt.Errorf("accept: %w", err)
		}

		select {
		case slots <- struct{}{}:
		default:
			ignore.Err(conn.Close())

			continue
		}

		wg.Go(func() {
			defer func() { <-slots }()

			s.handle(ctx, conn)
		})
	}
}

type session struct {
	events *eventWriter
	goes   chan bool
}

func (s *session) Say(line string) { s.events.send(Event{T: EventSay, S: line}) }

func (s *session) Confirm() bool {
	s.events.send(Event{T: EventReady})

	return s.answer()
}

// answer is the next answer of the client. One that is gone or silent says no.
func (s *session) answer() bool {
	select {
	case ok := <-s.goes:
		return ok
	case <-time.After(goTimeout):
		return false
	}
}

func (s *Server) handle(parent context.Context, conn net.Conn) {
	defer func() { ignore.Err(conn.Close()) }()

	reader := bufio.NewReaderSize(conn, headerMax)
	ignore.Err(conn.SetReadDeadline(time.Now().Add(headerTimeout)))

	line, err := readLine(reader)
	if err != nil {
		return
	}

	var request Request
	if json.Unmarshal(line, &request) != nil {
		return
	}

	ignore.Err(conn.SetReadDeadline(time.Time{}))

	events := &eventWriter{w: conn}
	ctx, cancel := context.WithCancel(parent)

	defer cancel()

	session := &session{events: events, goes: make(chan bool, 1)}
	finished := make(chan struct{})
	watch := sync.OnceFunc(func() { go watch(reader, session, cancel, finished) })

	var body io.Reader = empty{}

	if request.Tar {
		body = &chunkReader{r: reader, onEnd: watch}
	} else {
		watch()
	}

	err = s.run(ctx, request, body, session)
	close(finished)

	if err != nil {
		events.send(Event{T: EventDone, Code: exitFailure, S: message(err)})

		return
	}

	events.send(Event{T: EventDone})

	if request.Cmd == CmdDeploy && session.answer() {
		s.Engine.RecordPush(request.App, request.Rev)
	}
}

type empty struct{}

func (empty) Read([]byte) (int, error) { return 0, io.EOF }

func watch(reader *bufio.Reader, session *session, cancel context.CancelFunc, finished <-chan struct{}) {
	for {
		line, err := readLine(reader)
		if err != nil {
			select {
			case <-finished:
			default:
				cancel()
			}

			close(session.goes)

			return
		}

		var answer Go
		if json.Unmarshal(line, &answer) == nil {
			select {
			case session.goes <- answer.Go:
			default:
			}
		}
	}
}

func message(err error) string {
	if failure, ok := errors.AsType[*deploy.UserError](err); ok {
		return text.Clean(failure.Msg)
	}

	return text.Clean(err.Error())
}

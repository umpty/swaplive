// Package control carries commands from the person at the other end of ssh to the server process.
package control

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/umpty/swaplive/internal/ignore"
)

const (
	frameLimit = 1 << 20
	headerMax  = 64 << 10
)

// Commands.
const (
	CmdDeploy   = "deploy"
	CmdBack     = "back"
	CmdReleases = "releases"
	CmdLogs     = "logs"
	CmdEnv      = "env"
	CmdApps     = "apps"
	CmdStatus   = "status"
)

// Request is what a client asks for, in the first line it sends.
type Request struct {
	Cmd     string   `json:"cmd"`
	App     string   `json:"app,omitempty"`
	Sub     string   `json:"sub,omitempty"`
	Key     string   `json:"key,omitempty"`
	Value   *string  `json:"value,omitempty"`
	N       int      `json:"n,omitempty"`
	Domains []string `json:"domains,omitempty"`
	Branch  string   `json:"branch,omitempty"`
	Rev     string   `json:"rev,omitempty"`
	Subject string   `json:"subject,omitempty"`
	Hint    string   `json:"hint,omitempty"`
	Anyway  bool     `json:"anyway,omitempty"`
	JSON    bool     `json:"json,omitempty"`
	Delete  bool     `json:"delete,omitempty"`
	Remote  bool     `json:"remote,omitempty"`
	Tar     bool     `json:"tar,omitempty"`
}

// Event kinds in an answer.
const (
	EventSay   = "say"
	EventOut   = "out"
	EventReady = "ready"
	EventDone  = "done"
)

// Event is one line of an answer.
type Event struct {
	T    string `json:"t"`
	S    string `json:"s,omitempty"`
	Code int    `json:"code,omitempty"`
}

// Go is the answer of the client to a ready event.
type Go struct {
	Go bool `json:"go"`
}

// ErrProtocol is returned when the other side does not follow the protocol.
var ErrProtocol = errors.New("protocol error")

type eventWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (e *eventWriter) send(event Event) {
	e.mu.Lock()
	defer e.mu.Unlock()

	data, err := json.Marshal(event)
	if err != nil {
		return
	}

	_ = ignore.Val(e.w.Write(append(data, '\n')))
}

func readLine(r *bufio.Reader) ([]byte, error) {
	line, err := r.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, fmt.Errorf("%w: line too long", ErrProtocol)
	}

	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}

	return line, nil
}

type chunkWriter struct {
	w io.Writer
}

func (c chunkWriter) Write(p []byte) (int, error) {
	written := 0

	for len(p) > 0 {
		part := p[:min(len(p), frameLimit)]

		var head [4]byte

		binary.BigEndian.PutUint32(head[:], uint32(len(part))) //nolint:gosec // bounded by frameLimit

		if _, err := c.w.Write(head[:]); err != nil {
			return written, fmt.Errorf("write: %w", err)
		}

		if _, err := c.w.Write(part); err != nil {
			return written, fmt.Errorf("write: %w", err)
		}

		written += len(part)
		p = p[len(part):]
	}

	return written, nil
}

func (c chunkWriter) end() error {
	if _, err := c.w.Write([]byte{0, 0, 0, 0}); err != nil {
		return fmt.Errorf("write: %w", err)
	}

	return nil
}

type chunkReader struct {
	r    io.Reader
	left uint32
	done bool

	onEnd func()
}

func (c *chunkReader) Read(p []byte) (int, error) {
	for c.left == 0 {
		if c.done {
			return 0, io.EOF
		}

		if err := c.next(); err != nil {
			return 0, err
		}
	}

	n, err := c.r.Read(p[:min(len(p), int(c.left))])
	c.left -= uint32(n) //nolint:gosec // n is at most left

	switch {
	case errors.Is(err, io.EOF) && c.left > 0:
		return n, io.ErrUnexpectedEOF
	case err != nil && !errors.Is(err, io.EOF):
		return n, fmt.Errorf("read: %w", err)
	}

	return n, nil
}

func (c *chunkReader) next() error {
	var head [4]byte
	if _, err := io.ReadFull(c.r, head[:]); err != nil {
		return fmt.Errorf("the push stopped before its end: %w", err)
	}

	c.left = binary.BigEndian.Uint32(head[:])
	if c.left > frameLimit {
		return fmt.Errorf("%w: frame too large", ErrProtocol)
	}

	if c.done = c.left == 0; c.done && c.onEnd != nil {
		c.onEnd()
	}

	return nil
}

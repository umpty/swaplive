package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/text"
)

const dialTimeout = 5 * time.Second

func dial(socket string) (net.Conn, error) {
	dialer := net.Dialer{Timeout: dialTimeout}

	conn, err := dialer.DialContext(context.Background(), "unix", socket)
	if err != nil {
		return nil, fmt.Errorf("dial: %w", err)
	}

	return conn, nil
}

// Call sends a request and prints the answer: lines for people to stderr, results to stdout. It returns the exit code.
func Call(socket string, request Request, tar io.Reader, stdout, stderr io.Writer) (int, error) { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	return CallConfirm(socket, request, tar, stdout, stderr, nil)
}

// CallConfirm is Call, and asks confirm before it gives the go for the switch. A nil confirm always says yes.
func CallConfirm(socket string, request Request, tar io.Reader, stdout, stderr io.Writer, confirm func() bool) (int, error) { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	conn, err := dial(socket)
	if err != nil {
		return 1, fmt.Errorf("cannot reach the swaplive server at %s: %w", socket, err)
	}

	defer func() { ignore.Err(conn.Close()) }()

	head, err := json.Marshal(request)
	if err != nil {
		return 1, fmt.Errorf("encode: %w", err)
	}

	if _, err := conn.Write(append(head, '\n')); err != nil {
		return 1, fmt.Errorf("send: %w", err)
	}

	if tar != nil {
		if err := upload(conn, tar); err != nil {
			return afterBrokenUpload(conn, err, stdout, stderr)
		}
	}

	return listen(conn, stdout, stderr, confirm)
}

func upload(conn net.Conn, tar io.Reader) error {
	chunks := chunkWriter{w: conn}

	if _, err := io.Copy(chunks, tar); err != nil {
		return fmt.Errorf("send the commit: %w", err)
	}

	return chunks.end()
}

func listen(conn net.Conn, stdout, stderr io.Writer, confirm func() bool) (int, error) {
	reader := bufio.NewReaderSize(conn, headerMax)

	for {
		line, err := readLine(reader)
		if err != nil {
			return 1, fmt.Errorf("the server closed the connection before it was done: %w", err)
		}

		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			return 1, fmt.Errorf("%w: %w", ErrProtocol, err)
		}

		switch event.T {
		case EventSay:
			text.Println(stderr, event.S)
		case EventOut:
			text.Print(stdout, event.S)
		case EventReady:
			answer := ignore.Val(json.Marshal(Go{Go: confirm == nil || confirm()}))
			_ = ignore.Val(conn.Write(append(answer, '\n')))
		case EventDone:
			if event.S != "" {
				text.Println(stderr, event.S)
			}

			return event.Code, nil
		}
	}
}

// afterBrokenUpload lets the server say why it stopped listening, when it can.
func afterBrokenUpload(conn net.Conn, cause error, stdout, stderr io.Writer) (int, error) {
	if unix, ok := conn.(*net.UnixConn); ok {
		ignore.Err(unix.CloseWrite())
	}

	if !errors.Is(cause, syscall.EPIPE) {
		text.Printf(stderr, "swaplive: %v\n", cause)
	}

	if code, err := listen(conn, stdout, stderr, nil); err == nil {
		return max(code, 1), nil
	}

	return 1, cause
}

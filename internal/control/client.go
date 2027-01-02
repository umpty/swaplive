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
	return CallPush(socket, request, tar, stdout, stderr, Pusher{})
}

// Pusher answers the two questions a push is asked. A nil answer means yes.
type Pusher struct {
	// Go says whether the switch may happen.
	Go func() bool
	// Seen says, after the last line, whether the person who pushed got to see it.
	Seen func() bool
}

func yes(question func() bool) bool { return question == nil || question() }

// CallPush is Call, and answers what the server asks a push.
func CallPush(socket string, request Request, tar io.Reader, stdout, stderr io.Writer, pusher Pusher) (int, error) { //nolint:gocritic // a record that is read and not changed, a copy is clearer than a pointer
	conn, err := dial(socket)
	if err != nil {
		return 1, fmt.Errorf("cannot reach the swaplive server at %s: %w", socket, err)
	}

	defer func() { ignore.Err(conn.Close()) }()

	head, err := json.Marshal(request)
	if err != nil {
		return 1, fmt.Errorf("encode: %w", err)
	}

	if _, sendErr := conn.Write(append(head, '\n')); sendErr != nil {
		return 1, fmt.Errorf("send: %w", sendErr)
	}

	if tar != nil {
		if uploadErr := upload(conn, tar); uploadErr != nil {
			return afterBrokenUpload(conn, uploadErr, stdout, stderr)
		}
	}

	pushing := Pusher{}
	if request.Cmd == CmdDeploy {
		pushing = pusher
	}

	code, err := listen(conn, stdout, stderr, pushing)
	if err == nil && code == 0 && request.Cmd == CmdDeploy {
		tell(conn, yes(pushing.Seen))
	}

	return code, err
}

func upload(conn net.Conn, tar io.Reader) error {
	chunks := chunkWriter{w: conn}

	if _, err := io.Copy(chunks, tar); err != nil {
		return fmt.Errorf("send the commit: %w", err)
	}

	return chunks.end()
}

func listen(conn net.Conn, stdout, stderr io.Writer, pusher Pusher) (int, error) {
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
			answer := ignore.Val(json.Marshal(Go{Go: yes(pusher.Go)}))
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

	if code, err := listen(conn, stdout, stderr, Pusher{}); err == nil {
		return max(code, 1), nil
	}

	return 1, cause
}

const recordWait = 15 * time.Second

// tell gives the last answer and waits until the server has noted it and closed the connection.
func tell(conn net.Conn, seen bool) {
	answer := ignore.Val(json.Marshal(Go{Go: seen}))
	_ = ignore.Val(conn.Write(append(answer, '\n')))

	ignore.Err(conn.SetReadDeadline(time.Now().Add(recordWait)))
	_ = ignore.Val(io.Copy(io.Discard, conn))
}

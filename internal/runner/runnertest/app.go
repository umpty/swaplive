package runnertest

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/text"
)

const (
	appSwitch = "SWAPLIVE_TEST_APP"
	slowness  = 120 * time.Millisecond
	fileMode  = 0o644
)

func read(name string) string {
	data := ignore.Val(os.ReadFile(name)) //nolint:gosec // the path is built by swaplive from names it checked

	return strings.TrimSpace(string(data))
}

// RunApp serves the test application when the environment asks for it, and reports whether it did.
func RunApp() bool {
	if os.Getenv(appSwitch) != "1" {
		return false
	}

	version, mode := read("version.txt"), read("mode.txt")
	if mode == "exit" {
		text.Println(os.Stderr, "failing on purpose, secret is", os.Getenv("DB_PASSWORD"))

		return true
	}

	var answered atomic.Int64

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		switch mode {
		case "500":
			http.Error(w, "broken", http.StatusInternalServerError)
		case "hang":
			time.Sleep(time.Minute)
		case "flap":
			if answered.Add(1) > 1 {
				http.Error(w, "gone", http.StatusInternalServerError)

				return
			}

			text.Println(w, "ok")
		default:
			text.Println(w, "ok")
		}
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(slowness)
		text.Println(w, version)
	})
	mux.HandleFunc("/env", func(w http.ResponseWriter, r *http.Request) {
		text.Println(w, os.Getenv(r.URL.Query().Get("name")))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { text.Println(w, version) })

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:"+os.Getenv("PORT"))
	if err == nil {
		note(os.Getenv("PORT"))

		err = http.Serve(listener, mux) //nolint:gosec // a test application
	}

	text.Println(os.Stderr, err)

	return true
}

// StartCommand runs the test binary as the application.
func StartCommand() string {
	return appSwitch + "=1 exec '" + strings.ReplaceAll(os.Args[0], "'", "") + "'"
}

// Commit returns the tar archive of a commit of the test application. Extra lines go into ship.toml.
func Commit(version, mode string, extra ...string) []byte {
	// A release that should pass gets long enough on a loaded machine; one that should fail is given up sooner.
	timeout := "3"
	if mode == "ok" {
		timeout = "30"
	}

	config := "start = " + fmt.Sprintf("%q", StartCommand()) + "\ncheck_timeout = " + timeout + "\ndrain = 2\n" + strings.Join(extra, "\n") + "\n"

	var buf bytes.Buffer

	writer := tar.NewWriter(&buf)

	for name, content := range map[string]string{"ship.toml": config, "version.txt": version + "\n", "mode.txt": mode + "\n"} {
		ignore.Err(writer.WriteHeader(&tar.Header{Name: name, Mode: fileMode, Size: int64(len(content)), Typeflag: tar.TypeReg}))
		_ = ignore.Val(writer.Write([]byte(content)))
	}

	ignore.Err(writer.Close())

	return buf.Bytes()
}

const (
	notesEnv = "SWAPLIVE_TEST_NOTES"
	noteMode = 0o600
)

func noteName(dir string, pid int, port string) string {
	return filepath.Join(dir, fmt.Sprintf("listens-%d-%s", pid, port))
}

// note tells the test runner that this process listens on the port.
func note(port string) {
	if dir := os.Getenv(notesEnv); dir != "" {
		ignore.Err(os.WriteFile(noteName(dir, os.Getpid(), port), nil, noteMode))
	}
}

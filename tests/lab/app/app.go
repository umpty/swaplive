//go:build ignore

package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func read(name string) string {
	data, _ := os.ReadFile(name)

	return strings.TrimSpace(string(data))
}

func main() {
	version, mode := read("version.txt"), read("mode.txt")
	if mode == "logexit" {
		fmt.Fprintln(os.Stderr, "starting with", os.Getenv("DB_PASSWORD"))
		os.Exit(3)
	}

	if mode == "exit" {
		fmt.Fprintln(os.Stderr, "starting version", version, "and failing on purpose")
		os.Exit(3)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		switch mode {
		case "500":
			http.Error(w, "broken", http.StatusInternalServerError)
		case "hang":
			time.Sleep(time.Hour)
		default:
			fmt.Fprintln(w, "ok")
		}
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		fmt.Fprintln(w, version)
	})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		time.Sleep(100 * time.Millisecond)
		fmt.Fprintln(w, version, n)
	})
	mux.HandleFunc("/download", func(w http.ResponseWriter, _ *http.Request) {
		for range 60 {
			_, _ = w.Write(make([]byte, 1000))
			w.(http.Flusher).Flush()
			time.Sleep(500 * time.Millisecond)
		}
	})
	mux.HandleFunc("/env", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintln(w, os.Getenv(r.URL.Query().Get("name")))
	})
	mux.HandleFunc("/peek", func(w http.ResponseWriter, r *http.Request) {
		data, err := os.ReadFile(r.URL.Query().Get("path"))
		if err != nil {
			fmt.Fprintln(w, "denied")

			return
		}

		fmt.Fprintf(w, "READ %d bytes\n", len(data))
	})
	mux.HandleFunc("/uid", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, strconv.Itoa(os.Getuid()))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintln(w, version)
	})

	if err := http.ListenAndServe("127.0.0.1:"+os.Getenv("PORT"), mux); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

package server

import (
	"context"
	"crypto/tls"
	"net/http"
	"path/filepath"
	"time"

	"github.com/umpty/swaplive/internal/certstate"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/state"
)

func SendNotice(path, message string) { notifyTo(path, message) }

func DrainOf(config *Config) int { return int(drain(config).Seconds()) }

func DecisionFor(router *proxy.Router, book *certstate.Book) func(context.Context, string) error {
	return decision(router, book)
}

func RedirectFor(config *Config, router *proxy.Router, has func(string) bool) http.Handler {
	return redirect(config, router, has)
}

func NewServerFor(handler http.Handler) *http.Server { return newServer(handler, nil) }

func TLSFor(config *Config, router *proxy.Router, store *state.Store) *tls.Config {
	_, secure := withTLS(context.Background(), config, router, store, func(string, ...any) {})

	return secure
}

func RecordEventFor(book *certstate.Book, event string, data map[string]any) {
	recordEvent(book, func(string, ...any) {}, event, data)
}

func AskOnce(ctx context.Context, config *Config, router *proxy.Router, name string) int {
	book := certstate.Open(filepath.Join(config.Root, CertState), time.Now)

	magic, _, err := newMagic(config, router, book, func(string, ...any) {})
	if err != nil {
		return -1
	}

	ask(ctx, magic, book, func(string, ...any) {}, name)

	entry, _ := book.Entry(name)

	return entry.Failures
}

package server_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/certstate"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/state"
)

const (
	site  = "shop.example.com"
	idKey = "identifier"
)

func TestACertificateIsAskedOnlyForNamesOfAppsAndNotInAPause(t *testing.T) {
	t.Parallel()

	router := proxy.NewRouter()
	router.Set("shop", []string{site})

	book := certstate.Open(filepath.Join(t.TempDir(), "c.json"), time.Now)
	decide := server.DecisionFor(router, book)

	if err := decide(context.Background(), site); err != nil {
		t.Errorf("a name of an app: %v", err)
	}

	if err := decide(context.Background(), "evil.example.com"); !errors.Is(err, server.ErrUnknownHost) {
		t.Errorf("a name no app has: %v", err)
	}

	ignore.Err(book.Failed(site, "no"))

	if err := decide(context.Background(), site); !errors.Is(err, server.ErrPause) {
		t.Errorf("a name in its pause: %v", err)
	}
}

func TestHttpIsSentToHttpsOnlyWhenACertificateIsThere(t *testing.T) {
	t.Parallel()

	router := proxy.NewRouter()
	router.Set("shop", []string{site})

	config := &server.Config{HTTPS: ":8443"}

	ask := func(handler http.Handler, host string) *httptest.ResponseRecorder {
		request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/x?y=1", http.NoBody)
		request.Host = host
		recorded := httptest.NewRecorder()
		handler.ServeHTTP(recorded, request)

		return recorded
	}

	with := server.RedirectFor(config, router, func(string) bool { return true })
	if got := ask(with, site); got.Code != http.StatusPermanentRedirect || got.Header().Get("Location") != "https://shop.example.com:8443/x?y=1" {
		t.Errorf("with a certificate: %d %v", got.Code, got.Header())
	}

	without := server.RedirectFor(config, router, func(string) bool { return false })
	if got := ask(without, site); got.Code == http.StatusPermanentRedirect {
		t.Error("a name without a certificate was sent to https")
	}

	if got := ask(with, "nobody.example.com"); got.Code != http.StatusNotFound {
		t.Errorf("a name no app has: %d", got.Code)
	}
}

func TestTheServerHasTimeAndSizeLimitsAndHttpsIsOnlyOnWhenAsked(t *testing.T) {
	t.Parallel()

	srv := server.NewServerFor(http.NotFoundHandler())
	if srv.ReadHeaderTimeout <= 0 || srv.ReadHeaderTimeout > 30*time.Second || srv.MaxHeaderBytes <= 0 || srv.IdleTimeout <= 0 {
		t.Errorf("limits: %v %d %v", srv.ReadHeaderTimeout, srv.MaxHeaderBytes, srv.IdleTimeout)
	}

	store := state.Open(t.TempDir(), nil)
	if server.TLSFor(&server.Config{Root: t.TempDir()}, proxy.NewRouter(), store) != nil {
		t.Error("https is on without being asked")
	}

	if server.TLSFor(&server.Config{Root: t.TempDir(), HTTPS: ":8443"}, proxy.NewRouter(), store) == nil {
		t.Error("https is off although it was asked for")
	}
}

func TestTheEventsOfTheCertificateLibraryAreRemembered(t *testing.T) {
	t.Parallel()

	book := certstate.Open(filepath.Join(t.TempDir(), "c.json"), time.Now)

	server.RecordEventFor(book, "cert_failed", map[string]any{idKey: site, "error": errors.New("no route")}) //nolint:err113 // a test
	server.RecordEventFor(book, "cert_failed", map[string]any{"error": "x"})
	server.RecordEventFor(book, "something_else", map[string]any{idKey: "other.example.com"})

	if entry, _ := book.Entry(site); entry.OK || entry.Failures != 1 || entry.Reason != "no route" {
		t.Errorf("entry = %+v", entry)
	}

	if _, known := book.Entry("other.example.com"); known {
		t.Error("an event that is not about a certificate was noted")
	}

	server.RecordEventFor(book, "cert_obtained", map[string]any{idKey: site})

	if entry, _ := book.Entry(site); !entry.OK {
		t.Errorf("entry = %+v", entry)
	}
}

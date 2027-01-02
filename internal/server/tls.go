package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/caddyserver/certmagic"
	"go.uber.org/zap"

	"github.com/umpty/swaplive/internal/certstate"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/state"
)

type handlers struct {
	http http.Handler
	// keep asks for the certificates that are missing, until ctx ends.
	keep func(ctx context.Context)
}

// ErrNoCertificate is returned for a file that holds no certificate.
var ErrNoCertificate = errors.New("holds no certificate")

// CertState is the file in the root that remembers how getting certificates went.
const CertState = "certstate.json"

// ErrPause is the answer to a name that is in its pause after a failure.
var ErrPause = errors.New("a certificate was tried and failed lately")

// ErrUnknownHost is the answer to a handshake for a name that no app has.
var ErrUnknownHost = errors.New("no app has this name")

func withTLS(ctx context.Context, config *Config, router *proxy.Router, store *state.Store, logf func(string, ...any)) (handlers, *tls.Config) {
	if config.HTTPS == "" {
		return handlers{http: router}, nil
	}

	book := certstate.Open(filepath.Join(config.Root, CertState), time.Now)
	magic, issuer, err := newMagic(config, router, book, logf)
	if err != nil {
		logf("certificates are off: %v", err)

		return handlers{http: router}, nil
	}

	secure := magic.TLSConfig()
	secure.NextProtos = append([]string{"h2", "http/1.1"}, secure.NextProtos...)
	secure.MinVersion = tls.VersionTLS12

	return handlers{
		http: issuer.HTTPChallengeHandler(redirect(config, router, func(host string) bool {
			_, err := magic.CacheManagedCertificate(ctx, host)

			return err == nil
		})),
		keep: func(ctx context.Context) { keepCertificates(ctx, store, magic, book, logf) },
	}, secure
}

func newMagic(config *Config, router *proxy.Router, book *certstate.Book, logf func(string, ...any)) (*certmagic.Config, *certmagic.ACMEIssuer, error) {
	pool, err := roots(config.AcmeRoot)
	if err != nil {
		return nil, nil, err
	}

	var magic *certmagic.Config

	cache := certmagic.NewCache(certmagic.CacheOptions{Logger: zap.NewNop(), GetConfigForCert: func(certmagic.Certificate) (*certmagic.Config, error) { return magic, nil }})
	magic = certmagic.New(cache, certmagic.Config{
		Storage: &certmagic.FileStorage{Path: filepath.Join(config.Root, "certs")},
		Logger:  zap.NewNop(),
		OnEvent: func(ctx context.Context, event string, data map[string]any) error {
			recordEvent(book, logf, event, data)

			if stop, ok := ctx.Value(oneTry{}).(context.CancelFunc); ok && event == "cert_failed" {
				stop()
			}

			return nil
		},
		OnDemand: &certmagic.OnDemandConfig{DecisionFunc: decision(router, book)},
	})

	authority := config.AcmeCA
	if authority == "" {
		authority = certmagic.LetsEncryptProductionCA
	}

	issuer := certmagic.NewACMEIssuer(magic, certmagic.ACMEIssuer{CA: authority, Email: config.Email, Agreed: true, TrustedRoots: pool, Logger: zap.NewNop()})
	magic.Issuers = []certmagic.Issuer{issuer}

	return magic, issuer, nil
}

func roots(path string) (*x509.CertPool, error) {
	if path == "" {
		return nil, nil //nolint:nilnil // no extra roots means the roots of the system
	}

	data, err := os.ReadFile(path) //nolint:gosec // the path is built by swaplive from names it checked
	if err != nil {
		return nil, fmt.Errorf("read the root certificate of the authority: %w", err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(data) {
		return nil, fmt.Errorf("%w: %s", ErrNoCertificate, path)
	}

	return pool, nil
}

func redirect(config *Config, router *proxy.Router, hasCertificate func(string) bool) http.Handler {
	port := portOf(config.HTTPS)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}

		if !router.Handles(host) || !hasCertificate(host) {
			router.ServeHTTP(w, r)

			return
		}

		if port != "" && port != "443" {
			host = net.JoinHostPort(host, port)
		}

		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect) //nolint:gosec // the host was matched against the names of our own apps
	})
}

func recordEvent(book *certstate.Book, logf func(string, ...any), event string, data map[string]any) {
	name, ok := data["identifier"].(string)
	if !ok || name == "" {
		return
	}

	switch event {
	case "cert_failed":
		reason := "unknown"
		if err, ok := data["error"].(error); ok {
			reason = err.Error()
		}

		logf("certificate for %s failed: %s", name, reason)
		ignore.Err(book.Failed(name, reason))
	case "cert_obtained":
		ignore.Err(book.Obtained(name))
	}
}

// decision says for which names a certificate may be asked: names of apps, and not while a failure is in its pause.
func decision(router *proxy.Router, book *certstate.Book) func(context.Context, string) error {
	return func(_ context.Context, name string) error {
		if !router.Handles(name) {
			return fmt.Errorf("%w: %s", ErrUnknownHost, name)
		}

		if ok, next := book.Allowed(name); !ok {
			return fmt.Errorf("%w: %s, the next try is at %s", ErrPause, name, next.Format(time.RFC3339))
		}

		return nil
	}
}

const (
	certEvery = 5 * time.Second
	certWait  = 3 * time.Minute
)

// keepCertificates asks for every certificate that is missing: at the start, and for names that are added later.
// Every try goes through the book, so that after a failure the authority is left alone for the pause.
func keepCertificates(ctx context.Context, store *state.Store, magic *certmagic.Config, book *certstate.Book, logf func(string, ...any)) {
	ticker := time.NewTicker(certEvery)
	defer ticker.Stop()

	for {
		askMissing(ctx, store, magic, book, logf)

		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func askMissing(ctx context.Context, store *state.Store, magic *certmagic.Config, book *certstate.Book, logf func(string, ...any)) {
	// A damaged app is named elsewhere; the names of the others are still looked after.
	apps := ignore.Val(store.Apps())

	for i := range apps {
		for _, name := range apps[i].Domains {
			if ctx.Err() != nil {
				return
			}

			ask(ctx, magic, book, logf, name)
		}
	}
}

func ask(ctx context.Context, magic *certmagic.Config, book *certstate.Book, logf func(string, ...any), name string) {
	if _, err := magic.CacheManagedCertificate(ctx, name); err == nil {
		if _, known := book.Entry(name); !known {
			ignore.Err(book.Obtained(name))
		}

		return
	}

	if ok, _ := book.Allowed(name); !ok {
		return
	}

	attempt, cancel := context.WithTimeout(ctx, certWait)
	defer cancel()

	// Not the library's own foreground mode: that one asks for an e-mail address on the terminal. In the background it
	// retries by itself, so the first failure ends the attempt, and the book says when the next one is.
	err := magic.ObtainCertAsync(context.WithValue(attempt, oneTry{}, cancel), name)
	if err == nil || ctx.Err() != nil {
		return
	}

	if unnoted, _ := book.Allowed(name); unnoted {
		logf("certificate for %s failed: %v", name, err)
		ignore.Err(book.Failed(name, err.Error()))
	}
}

// oneTry marks the context of an attempt that ends at its first failure.
type oneTry struct{}

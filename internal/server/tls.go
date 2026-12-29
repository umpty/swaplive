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

	"github.com/caddyserver/certmagic"
	"go.uber.org/zap"

	"github.com/umpty/swaplive/internal/proxy"
	"github.com/umpty/swaplive/internal/state"
)

type handlers struct {
	http http.Handler
}

// ErrNoCertificate is returned for a file that holds no certificate.
var ErrNoCertificate = errors.New("holds no certificate")

// ErrUnknownHost is the answer to a handshake for a name that no app has.
var ErrUnknownHost = errors.New("no app has this name")

func withTLS(ctx context.Context, config *Config, router *proxy.Router, store *state.Store, logf func(string, ...any)) (handlers, *tls.Config) {
	if config.HTTPS == "" {
		return handlers{http: router}, nil
	}

	magic, issuer, err := newMagic(config, router)
	if err != nil {
		logf("certificates are off: %v", err)

		return handlers{http: router}, nil
	}

	if apps, err := store.Apps(); err == nil {
		var names []string
		for _, app := range apps { //nolint:gocritic // the records are small and only read
			names = append(names, app.Domains...)
		}

		if err := magic.ManageAsync(ctx, names); err != nil {
			logf("certificates: %v", err)
		}
	}

	secure := magic.TLSConfig()
	secure.NextProtos = append([]string{"h2", "http/1.1"}, secure.NextProtos...)
	secure.MinVersion = tls.VersionTLS12

	return handlers{http: issuer.HTTPChallengeHandler(redirect(config, router))}, secure
}

func newMagic(config *Config, router *proxy.Router) (*certmagic.Config, *certmagic.ACMEIssuer, error) {
	pool, err := roots(config.AcmeRoot)
	if err != nil {
		return nil, nil, err
	}

	var magic *certmagic.Config

	cache := certmagic.NewCache(certmagic.CacheOptions{GetConfigForCert: func(certmagic.Certificate) (*certmagic.Config, error) { return magic, nil }})
	magic = certmagic.New(cache, certmagic.Config{
		Storage: &certmagic.FileStorage{Path: filepath.Join(config.Root, "certs")},
		Logger:  zap.NewNop(),
		OnDemand: &certmagic.OnDemandConfig{DecisionFunc: func(_ context.Context, name string) error {
			if router.Handles(name) {
				return nil
			}

			return fmt.Errorf("%w: %s", ErrUnknownHost, name)
		}},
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

func redirect(config *Config, router *proxy.Router) http.Handler {
	port := portOf(config.HTTPS)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if name, _, err := net.SplitHostPort(host); err == nil {
			host = name
		}

		if !router.Handles(host) {
			router.ServeHTTP(w, r)

			return
		}

		if port != "" && port != "443" {
			host = net.JoinHostPort(host, port)
		}

		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect) //nolint:gosec // the host was matched against the names of our own apps
	})
}

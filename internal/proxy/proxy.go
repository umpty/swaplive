// Package proxy sends requests to the current release of an app and lets the old one finish.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	dialTimeout  = 3 * time.Second
	idleTimeout  = 30 * time.Second
	idlePerHost  = 64
	pollInterval = 20 * time.Millisecond
	retryAfter   = "2"
)

// Target is one running release.
type Target struct {
	port      int
	proxy     *httputil.ReverseProxy
	transport *http.Transport
	inflight  atomic.Int64
}

// Site is the place where an app is reached.
type Site struct {
	name   string
	mu     sync.RWMutex
	cur    *Target
	failed atomic.Int64
}

// Router finds the site of a request by its host name.
type Router struct {
	mu    sync.RWMutex
	hosts map[string]*Site
	sites map[string]*Site
}

// NewRouter returns a router without sites.
func NewRouter() *Router {
	return &Router{hosts: map[string]*Site{}, sites: map[string]*Site{}}
}

// Set makes a site answer for domains, and keeps its current release.
func (r *Router) Set(name string, domains []string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	site := r.sites[name]
	if site == nil {
		site = &Site{name: name}
		r.sites[name] = site
	}

	for host, other := range r.hosts {
		if other == site {
			delete(r.hosts, host)
		}
	}

	for _, domain := range domains {
		r.hosts[strings.ToLower(domain)] = site
	}
}

// Remove forgets a site.
func (r *Router) Remove(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	site := r.sites[name]
	for host, other := range r.hosts {
		if other == site {
			delete(r.hosts, host)
		}
	}

	delete(r.sites, name)
}

// Handles reports whether a host belongs to a site.
func (r *Router) Handles(host string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()

	return r.hosts[strings.ToLower(host)] != nil
}

// Failures counts the requests that could not be passed on to a release.
func (r *Router) Failures(name string) int64 {
	r.mu.RLock()
	defer r.mu.RUnlock()

	if site := r.sites[name]; site != nil {
		return site.failed.Load()
	}

	return 0
}

// Port is where new requests of a site go, 0 when they go nowhere.
func (r *Router) Port(name string) int {
	r.mu.RLock()
	site := r.sites[name]
	r.mu.RUnlock()

	if site == nil {
		return 0
	}

	site.mu.RLock()
	defer site.mu.RUnlock()

	if site.cur == nil {
		return 0
	}

	return site.cur.port
}

// Switch sends new requests to the release on port and returns the one that served until now. Port 0 clears the site.
func (r *Router) Switch(name string, port int) *Target {
	r.mu.RLock()
	site := r.sites[name]
	r.mu.RUnlock()

	if site == nil {
		return nil
	}

	var next *Target
	if port > 0 {
		next = site.target(port)
	}

	site.mu.Lock()
	old := site.cur
	site.cur = next
	site.mu.Unlock()

	return old
}

func (s *Site) target(port int) *Target {
	target := &Target{port: port}
	target.transport = &http.Transport{
		DialContext:         (&net.Dialer{Timeout: dialTimeout}).DialContext,
		MaxIdleConnsPerHost: idlePerHost,
		IdleConnTimeout:     idleTimeout,
		DisableCompression:  true,
	}
	address := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(port))}
	target.proxy = &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			request.SetURL(address)
			request.Out.Host = request.In.Host
			request.SetXForwarded()
		},
		Transport:     target.transport,
		FlushInterval: -1,
		ErrorHandler: func(w http.ResponseWriter, request *http.Request, err error) {
			if !errors.Is(err, context.Canceled) && request.Context().Err() == nil {
				s.failed.Add(1)
			}

			http.Error(w, "bad gateway", http.StatusBadGateway)
		},
	}

	return target
}

// Drain waits until a target has no request left, at most for limit, and reports whether it got there.
func (t *Target) Drain(ctx context.Context, limit time.Duration) bool {
	if t == nil {
		return true
	}

	deadline := time.NewTimer(limit)
	defer deadline.Stop()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for t.inflight.Load() > 0 {
		select {
		case <-ctx.Done():
			return false
		case <-deadline.C:
			return false
		case <-ticker.C:
		}
	}

	t.transport.CloseIdleConnections()

	return true
}

// Port is where the release listens.
func (t *Target) Port() int {
	return t.port
}

func (s *Site) acquire() *Target {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.cur != nil {
		s.cur.inflight.Add(1)
	}

	return s.cur
}

// ServeHTTP passes a request to the current release of the site that its host names.
func (r *Router) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	host := request.Host
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}

	r.mu.RLock()
	site := r.hosts[strings.ToLower(strings.TrimSuffix(host, "."))]
	r.mu.RUnlock()

	if site == nil {
		http.Error(w, "no such site", http.StatusNotFound)

		return
	}

	target := site.acquire()
	if target == nil {
		w.Header().Set("Retry-After", retryAfter)
		http.Error(w, "not running", http.StatusServiceUnavailable)

		return
	}

	defer target.inflight.Add(-1)

	target.proxy.ServeHTTP(w, request)
}

// String names a target for messages.
func (t *Target) String() string {
	return fmt.Sprintf("127.0.0.1:%d", t.port)
}

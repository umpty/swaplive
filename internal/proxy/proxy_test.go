package proxy_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/proxy"
)

const shopHost = "shop.test"

func upstream(t *testing.T, handler http.Handler) int {
	t.Helper()

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)

	address, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}

	return ignore.Val(strconv.Atoi(address.Port()))
}

func get(router *proxy.Router, host string) (code int, body string, header http.Header) {
	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/x?y=1", http.NoBody)
	request.Host = host
	recorded := httptest.NewRecorder()
	router.ServeHTTP(recorded, request)
	data := ignore.Val(io.ReadAll(recorded.Body))

	return recorded.Code, strings.TrimSpace(string(data)), recorded.Header()
}

func TestRouterAnswersByHostAndCountsNothingForUnknownOnes(t *testing.T) {
	t.Parallel()

	router := proxy.NewRouter()
	router.Set("shop", []string{"Shop.Test", "www.shop.test"})
	router.Switch("shop", upstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = ignore.Val(io.WriteString(w, "host="+r.Host+" for="+r.Header.Get("X-Forwarded-For")+" path="+r.URL.RequestURI())) //nolint:gosec // a test server that answers with what it was asked
	})))

	for _, host := range []string{shopHost, "SHOP.test:8080", "www.shop.test."} {
		code, body, _ := get(router, host)
		if code != http.StatusOK || !strings.Contains(body, "host="+host) || !strings.Contains(body, "path=/x?y=1") || !strings.Contains(body, "for=192.0.2.1") {
			t.Errorf("%s: %d %q", host, code, body)
		}
	}

	if code, _, _ := get(router, "other.test"); code != http.StatusNotFound {
		t.Errorf("unknown host: %d", code)
	}

	if !router.Handles(shopHost) || router.Handles("other.test") {
		t.Error("Handles is wrong")
	}

	router.Remove("shop")

	if code, _, _ := get(router, shopHost); code != http.StatusNotFound {
		t.Errorf("removed site: %d", code)
	}
}

func TestSiteWithoutReleaseAsksToTryAgain(t *testing.T) {
	t.Parallel()

	router := proxy.NewRouter()
	router.Set("shop", []string{shopHost})

	code, _, header := get(router, shopHost)
	if code != http.StatusServiceUnavailable || header.Get("Retry-After") == "" {
		t.Errorf("got %d %v", code, header)
	}

	if router.Switch("nope", 5) != nil || router.Failures("nope") != 0 {
		t.Error("an unknown site reacted")
	}
}

func TestSwitchLetsRunningRequestsFinishOnTheOldRelease(t *testing.T) {
	t.Parallel()

	router := proxy.NewRouter()
	router.Set("shop", []string{shopHost})

	started, release := make(chan struct{}), make(chan struct{})
	router.Switch("shop", upstream(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_ = ignore.Val(io.WriteString(w, "old"))
	})))

	var wg sync.WaitGroup

	answer := make(chan string, 1)

	wg.Go(func() {
		_, body, _ := get(router, shopHost)
		answer <- body
	})

	<-started

	old := router.Switch("shop", upstream(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { ignore.Val(io.WriteString(w, "new")) })))

	if _, body, _ := get(router, shopHost); body != "new" {
		t.Errorf("a new request got %q", body)
	}

	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	if old.Drain(short, time.Minute) {
		t.Error("drain returned while a request was still running")
	}

	close(release)
	wg.Wait()

	if got := <-answer; got != "old" {
		t.Errorf("the running request got %q", got)
	}

	if !old.Drain(context.Background(), time.Second) {
		t.Error("drain did not finish after the request ended")
	}

	if old.Port() == 0 || old.String() == "" {
		t.Error("target has no name")
	}
}

func TestDrainGivesUpAfterTheLimit(t *testing.T) {
	t.Parallel()

	router := proxy.NewRouter()
	router.Set("shop", []string{shopHost})

	started, release := make(chan struct{}), make(chan struct{})
	port := upstream(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		close(started)
		<-release
	}))

	t.Cleanup(func() { close(release) })
	router.Switch("shop", port)

	go get(router, shopHost)

	<-started

	target := router.Switch("shop", 0)
	if target.Drain(context.Background(), 100*time.Millisecond) {
		t.Error("drain claims to be done with a request running")
	}

	var none *proxy.Target
	if !none.Drain(context.Background(), time.Second) {
		t.Error("nothing to drain is not done")
	}
}

func TestFailuresAreCountedButNotAbandonedClients(t *testing.T) {
	t.Parallel()

	router := proxy.NewRouter()
	router.Set("shop", []string{shopHost})

	closed, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	address, ok := closed.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("not a tcp address")
	}

	port := address.Port
	ignore.Err(closed.Close())

	router.Switch("shop", port)

	if code, _, _ := get(router, shopHost); code != http.StatusBadGateway {
		t.Errorf("code = %d", code)
	}

	if router.Failures("shop") != 1 {
		t.Errorf("failures = %d", router.Failures("shop"))
	}

	request := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", http.NoBody)
	request.Host = shopHost

	cancelled, cancel := context.WithCancel(request.Context())
	cancel()
	router.ServeHTTP(httptest.NewRecorder(), request.WithContext(cancelled))

	if router.Failures("shop") != 1 {
		t.Errorf("a client that left was counted: %d", router.Failures("shop"))
	}
}

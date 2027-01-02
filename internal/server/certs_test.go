package server_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caddyserver/certmagic"

	"github.com/umpty/swaplive/internal/certstate"
	"github.com/umpty/swaplive/internal/control"
	"github.com/umpty/swaplive/internal/ignore"
	"github.com/umpty/swaplive/internal/runner/runnertest"
	"github.com/umpty/swaplive/internal/server"
	"github.com/umpty/swaplive/internal/state"
)

const covered = "shop.example.com"

// authority stands in for a certificate authority: it refuses everything and counts who asks.
func authority(t *testing.T, root string) (url, rootFile string, asked *atomic.Int64) {
	t.Helper()

	asked = &atomic.Int64{}
	fake := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		http.Error(w, "no", http.StatusForbidden)
	}))
	t.Cleanup(fake.Close)

	rootFile = filepath.Join(root, "ca.pem")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: fake.Certificate().Raw})

	if err := os.WriteFile(rootFile, data, 0o600); err != nil {
		t.Fatal(err)
	}

	return fake.URL + "/dir", rootFile, asked
}

// storeCertificate puts a certificate for name where the server keeps those it got, and returns who trusts it.
func storeCertificate(t *testing.T, root, directory, name string) *x509.CertPool {
	t.Helper()

	key := ignore.Val(ecdsa.GenerateKey(elliptic.P256(), rand.Reader))
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}

	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}

	certificate := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	private := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ignore.Val(x509.MarshalECPrivateKey(key))})
	storage := &certmagic.FileStorage{Path: filepath.Join(root, "certs")}
	issuer := certmagic.NewACMEIssuer(&certmagic.Config{}, certmagic.ACMEIssuer{CA: directory}).IssuerKey()

	for path, data := range map[string][]byte{
		certmagic.StorageKeys.SiteCert(issuer, name):       certificate,
		certmagic.StorageKeys.SitePrivateKey(issuer, name): private,
		certmagic.StorageKeys.SiteMeta(issuer, name):       []byte(`{"sans":["` + name + `"]}`),
	} {
		if err := storage.Store(context.Background(), path, data); err != nil {
			t.Fatal(err)
		}
	}

	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(certificate)

	return pool
}

type secured struct {
	plain, secure, socket, root string
}

func listenTCP(t *testing.T) net.Listener {
	t.Helper()

	listener, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	return listener
}

// serveSecured runs a server with https on. prepare gets the root before the server starts.
func serveSecured(t *testing.T, prepare func(root, directory string)) (*secured, *atomic.Int64) {
	t.Helper()

	dir, err := os.MkdirTemp("", "tl") //nolint:usetesting // the path of a unix socket must stay short
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ignore.Err(os.RemoveAll(dir)) })

	root := dir + "/root"
	if mkErr := os.MkdirAll(root, 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}

	directory, rootFile, asked := authority(t, dir)
	prepare(root, directory)

	plain, secure := listenTCP(t), listenTCP(t)
	socket := dir + "/c.sock"

	commands, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	config := server.Config{Root: root, Bin: "/bin/true", Socket: socket, ShipUser: nobody, HTTPS: secure.Addr().String(), AcmeCA: directory, AcmeRoot: rootFile}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		ignore.Err(server.Serve(ctx, &config, server.Listeners{HTTP: plain, HTTPS: secure, Control: commands}, runnertest.New(), func(string, ...any) {}))
	}()

	t.Cleanup(func() {
		cancel()
		<-done
	})

	waitAnswer(t, plain.Addr().String())

	return &secured{plain: plain.Addr().String(), secure: secure.Addr().String(), socket: socket, root: root}, asked
}

func TestHttpsServesStoredCertificatesSendsHttpThereAndAsksForNoStranger(t *testing.T) {
	t.Parallel()

	var trusted *x509.CertPool

	run, asked := serveSecured(t, func(root, directory string) {
		trusted = storeCertificate(t, root, directory, covered)
		ignore.Err(state.Open(root, nil).AddApp(&state.App{Name: appShop, User: "sl-shop", UID: -1, GID: -1, Domains: []string{covered}}))
	})

	dial := func(name string, roots *x509.CertPool) (*tls.Conn, error) {
		dialer := &tls.Dialer{Config: &tls.Config{ServerName: name, RootCAs: roots, MinVersion: tls.VersionTLS12}}

		deadline, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()

		conn, err := dialer.DialContext(deadline, "tcp", run.secure)
		if err != nil {
			return nil, err //nolint:wrapcheck // the test looks at the error itself
		}

		secured, ok := conn.(*tls.Conn)
		if !ok {
			t.Fatal("not a tls connection")
		}

		return secured, nil
	}

	conn, err := dial(covered, trusted)
	if err != nil {
		t.Fatalf("https does not serve the certificate it has: %v", err)
	}

	ignore.Err(conn.Close())

	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request := ignore.Val(http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+run.plain+"/x?y=1", http.NoBody))
	request.Host = covered

	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}

	ignore.Err(response.Body.Close())

	_, port, err := net.SplitHostPort(run.secure)
	if err != nil {
		t.Fatal(err)
	}

	if want := "https://" + covered + ":" + port + "/x?y=1"; response.StatusCode != http.StatusPermanentRedirect || response.Header.Get("Location") != want {
		t.Errorf("plain http: %d %q, want 308 to %s", response.StatusCode, response.Header.Get("Location"), want)
	}

	before := asked.Load()

	if stranger, err := dial("stranger.example.com", trusted); err == nil {
		ignore.Err(stranger.Close())
		t.Error("a name no app has got a certificate")
	}

	if asked.Load() != before {
		t.Error("the authority was asked for a name that no app has")
	}
}

func TestANewNameGetsItsCertificateAskedForWithoutAVisitorAndOnlyOncePerPause(t *testing.T) {
	t.Parallel()

	run, asked := serveSecured(t, func(string, string) {})

	code, err := control.Call(run.socket, control.Request{Cmd: control.CmdApps, Sub: subAdd, App: appShop, Domains: []string{covered}}, nil, io.Discard, io.Discard)
	if err != nil || code != 0 {
		t.Fatalf("add: %d %v", code, err)
	}

	book := func() (certstate.Entry, bool) {
		return certstate.Open(filepath.Join(run.root, server.CertState), time.Now).Entry(covered)
	}

	deadline := time.Now().Add(time.Minute)
	for {
		if entry, known := book(); known && entry.Failures > 0 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("nobody asked for a certificate (the authority was asked %d times)", asked.Load())
		}

		time.Sleep(200 * time.Millisecond)
	}

	first := asked.Load()
	time.Sleep(12 * time.Second)

	if entry, _ := book(); asked.Load() != first || entry.Failures != 1 {
		t.Errorf("asked again within the pause: %d then %d, %d failures", first, asked.Load(), entry.Failures)
	}

	var stdout strings.Builder

	ignore.Val(control.Call(run.socket, control.Request{Cmd: control.CmdApps, Sub: "list"}, nil, &stdout, io.Discard))

	if !strings.Contains(stdout.String(), "certificate failing") {
		t.Errorf("the list does not say it:\n%s", stdout.String())
	}
}

func TestAConnectionThatNeverFinishesItsHeaderIsClosed(t *testing.T) {
	t.Parallel()

	run, _ := serveSecured(t, func(string, string) {})

	conn, err := (&net.Dialer{}).DialContext(context.Background(), "tcp", run.plain)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { ignore.Err(conn.Close()) }()

	_ = ignore.Val(io.WriteString(conn, "GET / HTTP/1.1\r\nHost: slow\r\n"))
	ignore.Err(conn.SetReadDeadline(time.Now().Add(45 * time.Second)))

	started := time.Now()
	_ = ignore.Val(io.Copy(io.Discard, conn))

	if took := time.Since(started); took > 30*time.Second {
		t.Errorf("the connection was still open after %s", took.Round(time.Second))
	}
}

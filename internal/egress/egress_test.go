package egress

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseAllowlist(t *testing.T) {
	a, err := ParseAllowlist("github.com, API.GitHub.com.\n registry.npmjs.org;proxy.golang.org")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(a.Hosts(), ","); got != "api.github.com,github.com,proxy.golang.org,registry.npmjs.org" {
		t.Fatalf("hosts = %s", got)
	}
	for _, h := range []string{"github.com", "GITHUB.COM", "github.com."} {
		if !a.Has(h) {
			t.Errorf("%q should be allowed", h)
		}
	}
	for _, h := range []string{"evil.github.com", "github.com.evil.test", "githubXcom", "", "localhost"} {
		if a.Has(h) {
			t.Errorf("%q should not be allowed", h)
		}
	}
	for _, bad := range []string{"", " , ", "*.github.com", "github.com/path", "github.com:443", "localhost", "-bad.example.com", "a b.example.com"} {
		if _, err := ParseAllowlist(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	if a, err := ParseAllowlist(DefaultAllow); err != nil || len(a) != 8 {
		t.Fatalf("default allowlist: %v, %d hosts", err, len(a))
	}
}

func TestIsPublic(t *testing.T) {
	for ip, want := range map[string]bool{
		"140.82.112.3": true, "2606:50c0:8000::153": true,
		"127.0.0.1": false, "::1": false, "10.1.2.3": false, "172.16.5.5": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "100.100.100.100": false, "100.127.255.255": false, "100.128.0.1": true,
		"fd00::1": false, "fe80::1": false, "0.0.0.0": false, "::": false, "224.0.0.1": false, "::ffff:127.0.0.1": false, "::ffff:8.8.8.8": true,
	} {
		if got := IsPublic(net.ParseIP(ip)); got != want {
			t.Errorf("IsPublic(%s) = %v, want %v", ip, got, want)
		}
	}
}

// fakeResolver maps names to loopback so a test backend can stand in
// for the internet.
type fakeResolver map[string][]string

func (f fakeResolver) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	var out []net.IPAddr
	for _, a := range f[host] {
		out = append(out, net.IPAddr{IP: net.ParseIP(a)})
	}
	if out == nil {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	return out, nil
}

type rig struct {
	proxy   *Proxy
	psrv    *httptest.Server
	backend *httptest.Server
	port    string
}

func newRig(t *testing.T, allowPrivate bool) *rig {
	t.Helper()
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hi from "+r.Host+r.URL.Path)
	}))
	t.Cleanup(backend.Close)
	_, port, _ := net.SplitHostPort(backend.Listener.Addr().String())
	allow, _ := ParseAllowlist("allowed.test, also.test")
	p := &Proxy{
		Allow:        allow,
		Ports:        map[string]bool{port: true},
		AllowPrivate: allowPrivate,
		Resolver:     fakeResolver{"allowed.test": {"127.0.0.1"}, "also.test": {"192.0.2.1", "127.0.0.1"}},
		DialTimeout:  2 * time.Second,
		Logger:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	psrv := httptest.NewServer(p)
	t.Cleanup(psrv.Close)
	return &rig{proxy: p, psrv: psrv, backend: backend, port: port}
}

// connect sends a raw CONNECT and returns the status line and, when the
// tunnel opened, the connection.
func (rg *rig) connect(t *testing.T, target string) (string, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", rg.psrv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(c, "CONNECT "+target+" HTTP/1.1\r\nHost: "+target+"\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	line, err := br.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(line), c, br
}

func TestConnectTunnelsToAnAllowedHost(t *testing.T) {
	rg := newRig(t, true)
	status, c, br := rg.connect(t, "allowed.test:"+rg.port)
	defer c.Close()
	if status != "HTTP/1.1 200 Connection established" {
		t.Fatalf("status = %q", status)
	}
	// Skip the empty header block, then speak plain HTTP through the tunnel.
	for {
		l, err := br.ReadString('\n')
		if err != nil || l == "\r\n" {
			break
		}
	}
	if _, err := io.WriteString(c, "GET /hello HTTP/1.1\r\nHost: allowed.test\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || string(body) != "hi from allowed.test/hello" {
		t.Fatalf("through the tunnel: %d %q", resp.StatusCode, body)
	}
	c.Close()
	deadline := time.Now().Add(2 * time.Second)
	for rg.proxy.Snapshot().Allowed != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if s := rg.proxy.Snapshot(); s.Allowed != 1 || s.Denied != 0 {
		t.Fatalf("counts = %+v", s)
	}
}

func TestConnectRefusesWhatIsNotAllowed(t *testing.T) {
	rg := newRig(t, true)
	for _, target := range []string{"other.test:" + rg.port, "evil.allowed.test:" + rg.port, "allowed.test:80", "allowed.test", "127.0.0.1:" + rg.port} {
		status, c, _ := rg.connect(t, target)
		c.Close()
		if !strings.HasPrefix(status, "HTTP/1.1 403") {
			t.Errorf("CONNECT %s: %s", target, status)
		}
	}
	s := rg.proxy.Snapshot()
	if s.Denied != 5 || s.Allowed != 0 {
		t.Fatalf("counts = %+v", s)
	}
	if s.DeniedHosts["other.test"] != 1 || s.DeniedHosts["allowed.test"] != 2 {
		t.Fatalf("denied hosts = %v", s.DeniedHosts)
	}
}

func TestNonPublicAddressesAreRefusedUnlessAllowed(t *testing.T) {
	rg := newRig(t, false)
	status, c, _ := rg.connect(t, "allowed.test:"+rg.port)
	c.Close()
	if !strings.HasPrefix(status, "HTTP/1.1 403") {
		t.Fatalf("a name resolving to loopback was tunnelled: %s", status)
	}
	// also.test has a public address first, which is unreachable here, and
	// loopback second, which must not be used as the fallback.
	rg.proxy.DialTimeout = 200 * time.Millisecond
	status, c, _ = rg.connect(t, "also.test:"+rg.port)
	c.Close()
	if !strings.HasPrefix(status, "HTTP/1.1 502") {
		t.Fatalf("expected the public address to fail and no fallback to loopback: %s", status)
	}
	s := rg.proxy.Snapshot()
	if s.Denied != 1 || s.Failed != 1 || s.Allowed != 0 {
		t.Fatalf("counts = %+v", s)
	}
}

func TestPlainHTTPIsRefusedAndHealthAnswers(t *testing.T) {
	rg := newRig(t, true)
	// Absolute-form request: a plain http:// fetch through the proxy.
	req, _ := http.NewRequest("GET", "http://allowed.test/", nil)
	req.URL.Host = "allowed.test"
	c, err := net.Dial("tcp", rg.psrv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.WriteString(c, "GET http://allowed.test/ HTTP/1.1\r\nHost: allowed.test\r\n\r\n")
	resp, err := http.ReadResponse(bufio.NewReader(c), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 403 {
		t.Fatalf("plain HTTP through the proxy: %d", resp.StatusCode)
	}
	resp.Body.Close()

	hr, err := http.Get(rg.psrv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer hr.Body.Close()
	var got Counts
	if err := json.NewDecoder(hr.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if !got.OK || got.Denied != 0 || strings.Join(got.Hosts, ",") != "allowed.test,also.test" || strings.Join(got.Ports, ",") != rg.port {
		t.Fatalf("health = %+v", got)
	}
	if or, err := http.Get(rg.psrv.URL + "/other"); err != nil || or.StatusCode != 403 {
		t.Fatalf("GET /other: %v %v", or.StatusCode, err)
	}
}

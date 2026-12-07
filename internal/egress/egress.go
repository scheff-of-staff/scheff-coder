// Package egress is the sandbox's only way out: an HTTP proxy that
// tunnels CONNECT requests to an allowlist of hostnames on an allowlist
// of ports, and nothing else. It never terminates TLS, so it sees
// hostnames and byte counts, never content. Git, Go, npm and pip honour
// HTTPS_PROXY, so pointing the sandbox at it covers the toolchains; the
// sandbox's network is internal, so a tool that ignores the proxy has no
// route at all.
//
// A name that resolves to a non-public address is refused (loopback,
// private, link-local, the carrier range tailnets use), so an allowlisted
// name cannot be rebound onto the stack.
package egress

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultAllow is the allowlist from the design: GitHub for the clone
// and its release assets, and the module registries the repositories'
// checks need.
const DefaultAllow = "github.com,api.github.com,objects.githubusercontent.com,proxy.golang.org,sum.golang.org,registry.npmjs.org,pypi.org,files.pythonhosted.org"

// Allowlist holds exact hostnames, lower-case, without a trailing dot.
type Allowlist map[string]bool

var hostRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,62}[a-z0-9])?)+$`)

// ParseAllowlist reads hostnames separated by commas, spaces or newlines.
// Wildcards are refused: the allowlist names hosts, not patterns.
func ParseAllowlist(s string) (Allowlist, error) {
	a := Allowlist{}
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' || r == ';' }) {
		h := normalize(f)
		if !hostRe.MatchString(h) {
			return nil, fmt.Errorf("allowlist entry %q is not a hostname", f)
		}
		a[h] = true
	}
	if len(a) == 0 {
		return nil, errors.New("the allowlist is empty")
	}
	return a, nil
}

// Has reports whether host (any case, trailing dot allowed) is listed.
func (a Allowlist) Has(host string) bool { return a[normalize(host)] }

// Hosts lists the allowlist, sorted, for logs and health.
func (a Allowlist) Hosts() []string {
	out := make([]string, 0, len(a))
	for h := range a {
		out = append(out, h)
	}
	sort.Strings(out)
	return out
}

func normalize(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

// Resolver is the part of net.Resolver the proxy uses; tests swap it.
type Resolver interface {
	LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error)
}

// Proxy is the handler. Zero values: port 443 only, public addresses
// only, a 10-second dial.
type Proxy struct {
	Allow        Allowlist
	Ports        map[string]bool // "443" by default
	AllowPrivate bool            // local development only: tunnel to non-public addresses
	DialTimeout  time.Duration
	Resolver     Resolver
	Dial         func(ctx context.Context, network, addr string) (net.Conn, error)
	Logger       *slog.Logger

	allowed, denied, failed atomic.Int64
	mu                      sync.Mutex
	deniedHosts             map[string]int64
}

// Counts is what /healthz reports: tunnels opened, requests refused and
// dials that failed, plus the refused hostnames (metadata; a refused
// name is the one fact worth seeing).
type Counts struct {
	OK          bool             `json:"ok"`
	Version     string           `json:"version,omitempty"`
	Hosts       []string         `json:"hosts"`
	Ports       []string         `json:"ports"`
	Allowed     int64            `json:"allowed"`
	Denied      int64            `json:"denied"`
	Failed      int64            `json:"failed"`
	DeniedHosts map[string]int64 `json:"denied_hosts,omitempty"`
}

// Version is reported on /healthz.
var Version = "dev"

func (p *Proxy) ports() map[string]bool {
	if len(p.Ports) == 0 {
		return map[string]bool{"443": true}
	}
	return p.Ports
}

func (p *Proxy) logger() *slog.Logger {
	if p.Logger == nil {
		return slog.Default()
	}
	return p.Logger
}

func (p *Proxy) resolver() Resolver {
	if p.Resolver == nil {
		return net.DefaultResolver
	}
	return p.Resolver
}

func (p *Proxy) dialTimeout() time.Duration {
	if p.DialTimeout <= 0 {
		return 10 * time.Second
	}
	return p.DialTimeout
}

// Snapshot returns the counters.
func (p *Proxy) Snapshot() Counts {
	ports := make([]string, 0, len(p.ports()))
	for k := range p.ports() {
		ports = append(ports, k)
	}
	sort.Strings(ports)
	p.mu.Lock()
	hosts := make(map[string]int64, len(p.deniedHosts))
	for k, v := range p.deniedHosts {
		hosts[k] = v
	}
	p.mu.Unlock()
	return Counts{OK: true, Version: Version, Hosts: p.Allow.Hosts(), Ports: ports,
		Allowed: p.allowed.Load(), Denied: p.denied.Load(), Failed: p.failed.Load(), DeniedHosts: hosts}
}

func (p *Proxy) deny(w http.ResponseWriter, host, port, why string) {
	p.denied.Add(1)
	p.mu.Lock()
	if p.deniedHosts == nil {
		p.deniedHosts = map[string]int64{}
	}
	if _, seen := p.deniedHosts[host]; seen || len(p.deniedHosts) < 200 {
		p.deniedHosts[host]++
	}
	p.mu.Unlock()
	p.logger().Warn("egress.denied", "host", host, "port", port, "why", why)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": why})
}

// ServeHTTP tunnels CONNECT, answers /healthz, refuses everything else.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodConnect {
		p.connect(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodGet && r.URL.Host == "" && r.URL.Path == "/healthz" {
		_ = json.NewEncoder(w).Encode(p.Snapshot())
		return
	}
	// A plain-HTTP request to the internet (absolute-form URL), or a
	// request to the proxy itself for anything but health.
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "this proxy tunnels HTTPS (CONNECT) to allowlisted hosts only"})
}

func (p *Proxy) connect(w http.ResponseWriter, r *http.Request) {
	host, port, err := net.SplitHostPort(r.Host)
	if err != nil {
		p.deny(w, r.Host, "", "CONNECT needs host:port")
		return
	}
	host = normalize(host)
	if !p.Allow.Has(host) {
		p.deny(w, host, port, "host is not on the allowlist")
		return
	}
	if !p.ports()[port] {
		p.deny(w, host, port, "port is not allowed")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), p.dialTimeout())
	defer cancel()
	addrs, err := p.resolver().LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		p.failed.Add(1)
		p.logger().Warn("egress.resolve_failed", "host", host)
		http.Error(w, `{"error":"name resolution failed"}`, http.StatusBadGateway)
		return
	}
	var targets []net.IP
	for _, a := range addrs {
		if p.AllowPrivate || IsPublic(a.IP) {
			targets = append(targets, a.IP)
		}
	}
	if len(targets) == 0 {
		p.deny(w, host, port, "host resolves to a non-public address")
		return
	}
	upstream, err := p.dialAny(ctx, targets, port)
	if err != nil {
		p.failed.Add(1)
		p.logger().Warn("egress.dial_failed", "host", host, "port", port)
		http.Error(w, `{"error":"upstream unreachable"}`, http.StatusBadGateway)
		return
	}
	defer upstream.Close()

	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		p.failed.Add(1)
		p.logger().Error("egress.hijack", "err", err.Error())
		return
	}
	defer client.Close()
	if _, err := io.WriteString(client, "HTTP/1.1 200 Connection established\r\n\r\n"); err != nil {
		return
	}
	p.allowed.Add(1)
	started := time.Now()
	var up, down int64
	done := make(chan struct{}, 2)
	go func() {
		// Bytes the client already sent past the request line.
		if n := buf.Reader.Buffered(); n > 0 {
			up, _ = io.CopyN(upstream, buf.Reader, int64(n))
		}
		n, _ := io.Copy(upstream, client)
		up += n
		if tc, ok := upstream.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	go func() {
		down, _ = io.Copy(client, upstream)
		if tc, ok := client.(*net.TCPConn); ok {
			_ = tc.CloseWrite()
		}
		done <- struct{}{}
	}()
	<-done
	<-done
	p.logger().Info("egress.tunnel", "host", host, "port", port, "up_bytes", up, "down_bytes", down, "ms", time.Since(started).Milliseconds())
}

func (p *Proxy) dialAny(ctx context.Context, ips []net.IP, port string) (net.Conn, error) {
	dial := p.Dial
	if dial == nil {
		dial = (&net.Dialer{Timeout: p.dialTimeout()}).DialContext
	}
	var last error
	for i, ip := range ips {
		if i == 3 {
			break
		}
		c, err := dial(ctx, "tcp", net.JoinHostPort(ip.String(), port))
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, last
}

var carrier = net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// IsPublic reports whether ip is a globally routable unicast address:
// not loopback, private, link-local, multicast, unspecified, or in the
// carrier range (100.64.0.0/10) tailnets use.
func IsPublic(ip net.IP) bool {
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
	}
	switch {
	case ip.IsLoopback(), ip.IsPrivate(), ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(),
		ip.IsInterfaceLocalMulticast(), ip.IsMulticast(), ip.IsUnspecified(), carrier.Contains(ip):
		return false
	}
	return true
}

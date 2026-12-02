package client

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	defaultFallbackDNSTTL = 15 * time.Minute
	dnsLookupTimeout      = 2500 * time.Millisecond
)

type cachedDNSRecord struct {
	ip        string
	expiresAt time.Time
}

type resilientDialer struct {
	dialRaw        func(ctx context.Context, network, addr string) (net.Conn, error)
	lookupFallback func(ctx context.Context, server, host string) ([]string, error)
	fallbackDNS    []string
	sleepFn        func(ctx context.Context, d time.Duration) error
	nowFn          func() time.Time
	cacheTTL       time.Duration

	mu    sync.RWMutex
	cache map[string]cachedDNSRecord
}

func newResilientSAPTransport() *http.Transport {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConns = 100
	transport.MaxConnsPerHost = 100
	transport.MaxIdleConnsPerHost = 100

	dialer := newResilientDialer(parseFallbackDNSServers(os.Getenv("SAP_DNS_SERVERS")))
	transport.DialContext = dialer.DialContext
	return transport
}

func newResilientDialer(fallbackServers []string) *resilientDialer {
	baseDialer := &net.Dialer{
		Timeout:   20 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	return &resilientDialer{
		dialRaw:        baseDialer.DialContext,
		lookupFallback: lookupIPv4ViaServer,
		fallbackDNS:    fallbackServers,
		sleepFn:        sleepWithContext,
		nowFn:          time.Now,
		cacheTTL:       defaultFallbackDNSTTL,
		cache:          make(map[string]cachedDNSRecord),
	}
}

func parseFallbackDNSServers(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, "none") || strings.EqualFold(trimmed, "off") {
		return nil
	}
	if trimmed == "" {
		return []string{"8.8.8.8:53", "1.1.1.1:53"}
	}
	var out []string
	for _, part := range strings.Split(trimmed, ",") {
		srv := strings.TrimSpace(part)
		if srv == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(srv); err != nil {
			srv = net.JoinHostPort(srv, "53")
		}
		out = append(out, srv)
	}
	return out
}

func sleepWithContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func lookupIPv4ViaServer(ctx context.Context, server, host string) ([]string, error) {
	lctx, cancel := context.WithTimeout(ctx, dnsLookupTimeout)
	defer cancel()

	r := &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := net.Dialer{Timeout: dnsLookupTimeout}
			return d.DialContext(ctx, "udp4", server)
		},
	}
	ips, err := r.LookupIP(lctx, "ip4", host)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		if v4 := ip.To4(); v4 != nil {
			out = append(out, v4.String())
		}
	}
	if len(out) == 0 {
		return nil, &net.DNSError{Err: "no IPv4 addresses returned", Name: host, Server: server}
	}
	return out, nil
}

func isLocalOrSingleLabelHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" || h == "localhost" {
		return true
	}
	if strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal") {
		return true
	}
	return !strings.Contains(h, ".")
}

func isDNSLookupError(err error) bool {
	if err == nil {
		return false
	}
	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "server misbehaving") ||
		strings.Contains(msg, "temporary failure in name resolution") ||
		strings.Contains(msg, "no such host") ||
		strings.Contains(msg, "lookup ")
}

func (d *resilientDialer) setCachedIP(host, ip string) {
	if host == "" || ip == "" {
		return
	}
	d.mu.Lock()
	d.cache[strings.ToLower(host)] = cachedDNSRecord{
		ip:        ip,
		expiresAt: d.nowFn().Add(d.cacheTTL),
	}
	d.mu.Unlock()
}

func (d *resilientDialer) getCachedIP(host string) (string, bool) {
	d.mu.RLock()
	rec, ok := d.cache[strings.ToLower(host)]
	d.mu.RUnlock()
	if !ok || rec.ip == "" || d.nowFn().After(rec.expiresAt) {
		return "", false
	}
	return rec.ip, true
}

func (d *resilientDialer) recordConnIP(host string, conn net.Conn) {
	if conn == nil {
		return
	}
	if tcpAddr, ok := conn.RemoteAddr().(*net.TCPAddr); ok && tcpAddr.IP != nil {
		d.setCachedIP(host, tcpAddr.IP.String())
	}
}

// DialContext menanggulangi kegagalan DNS sementara Docker (127.0.0.11:53: server misbehaving)
// dengan retry IPv4-only ("tcp4"), resolver DNS cadangan (SAP_DNS_SERVERS), dan cache IP terakhir.
func (d *resilientDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, splitErr := net.SplitHostPort(addr)
	if splitErr != nil || host == "" || net.ParseIP(host) != nil || isLocalOrSingleLabelHost(host) {
		return d.dialRaw(ctx, network, addr)
	}

	conn, firstErr := d.dialRaw(ctx, network, addr)
	if firstErr == nil {
		d.recordConnIP(host, conn)
		return conn, nil
	}
	if !isDNSLookupError(firstErr) {
		return nil, firstErr
	}

	// 1. Retry memakai "tcp4" untuk menghindari race/SERVFAIL query AAAA pada Docker 127.0.0.11:53.
	backoffs := []time.Duration{100 * time.Millisecond, 250 * time.Millisecond}
	for _, wait := range backoffs {
		if err := d.sleepFn(ctx, wait); err != nil {
			return nil, firstErr
		}
		if c, err := d.dialRaw(ctx, "tcp4", addr); err == nil {
			d.recordConnIP(host, c)
			return c, nil
		}
	}

	// 2. Jika DNS container masih bermasalah, resolve IPv4 langsung via fallback DNS server.
	for _, dnsSrv := range d.fallbackDNS {
		if ctx.Err() != nil {
			return nil, firstErr
		}
		ips, err := d.lookupFallback(ctx, dnsSrv, host)
		if err != nil {
			continue
		}
		for _, ip := range ips {
			target := net.JoinHostPort(ip, port)
			if c, dialErr := d.dialRaw(ctx, "tcp4", target); dialErr == nil {
				d.setCachedIP(host, ip)
				log.Printf("[SAP_DNS] Fallback DNS %s berhasil resolve %s -> %s", dnsSrv, host, ip)
				return c, nil
			}
		}
	}

	// 3. Upaya terakhir: gunakan IP valid terakhir yang pernah berhasil di-resolve (TTL 15 menit).
	if cachedIP, ok := d.getCachedIP(host); ok {
		target := net.JoinHostPort(cachedIP, port)
		if c, dialErr := d.dialRaw(ctx, "tcp4", target); dialErr == nil {
			log.Printf("[SAP_DNS] Memakai cached IP terakhir untuk %s -> %s setelah DNS gagal", host, cachedIP)
			return c, nil
		}
	}

	return nil, firstErr
}

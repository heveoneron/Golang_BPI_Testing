package client

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"
)

type stubConn struct {
	net.Conn
	remoteAddr net.Addr
}

func (c *stubConn) RemoteAddr() net.Addr { return c.remoteAddr }
func (c *stubConn) Close() error         { return nil }

func TestResilientDialer_TCP4RetryOnServerMisbehaving(t *testing.T) {
	d := newResilientDialer([]string{"8.8.8.8:53"})
	d.sleepFn = func(context.Context, time.Duration) error { return nil }

	var networks []string
	d.dialRaw = func(ctx context.Context, network, addr string) (net.Conn, error) {
		networks = append(networks, network)
		if network == "tcp" {
			return nil, &net.DNSError{
				Err:    "server misbehaving",
				Name:   "my446666-api.s4hana.cloud.sap",
				Server: "127.0.0.11:53",
			}
		}
		return &stubConn{remoteAddr: &net.TCPAddr{IP: net.ParseIP("23.56.10.20"), Port: 443}}, nil
	}

	conn, err := d.DialContext(context.Background(), "tcp", "my446666-api.s4hana.cloud.sap:443")
	if err != nil {
		t.Fatalf("expected tcp4 retry to succeed, got error: %v", err)
	}
	if conn == nil {
		t.Fatalf("expected non-nil conn")
	}
	if len(networks) != 2 || networks[0] != "tcp" || networks[1] != "tcp4" {
		t.Fatalf("expected [tcp tcp4], got %v", networks)
	}
	if cached, ok := d.getCachedIP("my446666-api.s4hana.cloud.sap"); !ok || cached != "23.56.10.20" {
		t.Fatalf("expected cached IP 23.56.10.20, got %q (ok=%v)", cached, ok)
	}
}

func TestResilientDialer_FallbackDNSWhenContainerDNSFails(t *testing.T) {
	d := newResilientDialer([]string{"8.8.8.8:53", "1.1.1.1:53"})
	d.sleepFn = func(context.Context, time.Duration) error { return nil }

	var dialedAddrs []string
	d.dialRaw = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialedAddrs = append(dialedAddrs, addr)
		if strings.HasPrefix(addr, "my446666-api.s4hana.cloud.sap:") {
			return nil, &net.DNSError{
				Err:    "server misbehaving",
				Name:   "my446666-api.s4hana.cloud.sap",
				Server: "127.0.0.11:53",
			}
		}
		return &stubConn{remoteAddr: &net.TCPAddr{IP: net.ParseIP("104.18.2.3"), Port: 443}}, nil
	}

	var queriedServers []string
	d.lookupFallback = func(ctx context.Context, server, host string) ([]string, error) {
		queriedServers = append(queriedServers, server)
		if server == "8.8.8.8:53" {
			return nil, errors.New("udp timeout")
		}
		return []string{"104.18.2.3"}, nil
	}

	conn, err := d.DialContext(context.Background(), "tcp", "my446666-api.s4hana.cloud.sap:443")
	if err != nil {
		t.Fatalf("expected fallback DNS dial to succeed, got error: %v", err)
	}
	if conn == nil {
		t.Fatalf("expected non-nil conn")
	}
	if len(queriedServers) != 2 || queriedServers[0] != "8.8.8.8:53" || queriedServers[1] != "1.1.1.1:53" {
		t.Fatalf("expected fallback DNS sequence [8.8.8.8:53 1.1.1.1:53], got %v", queriedServers)
	}
	if dialedAddrs[len(dialedAddrs)-1] != "104.18.2.3:443" {
		t.Fatalf("expected dial to resolved fallback IP 104.18.2.3:443, got %v", dialedAddrs)
	}
}

func TestResilientDialer_CachedIPFallbackWhenAllDNSFail(t *testing.T) {
	d := newResilientDialer([]string{"8.8.8.8:53"})
	d.sleepFn = func(context.Context, time.Duration) error { return nil }
	d.setCachedIP("my446666-api.s4hana.cloud.sap", "198.51.100.42")

	d.dialRaw = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if addr == "198.51.100.42:443" {
			return &stubConn{remoteAddr: &net.TCPAddr{IP: net.ParseIP("198.51.100.42"), Port: 443}}, nil
		}
		return nil, &net.DNSError{
			Err:    "server misbehaving",
			Name:   "my446666-api.s4hana.cloud.sap",
			Server: "127.0.0.11:53",
		}
	}
	d.lookupFallback = func(ctx context.Context, server, host string) ([]string, error) {
		return nil, errors.New("blocked by firewall")
	}

	conn, err := d.DialContext(context.Background(), "tcp", "my446666-api.s4hana.cloud.sap:443")
	if err != nil {
		t.Fatalf("expected cached IP fallback to succeed, got %v", err)
	}
	if conn == nil {
		t.Fatalf("expected non-nil conn")
	}
}

func TestResilientDialer_NonDNSErrorFailsImmediately(t *testing.T) {
	d := newResilientDialer([]string{"8.8.8.8:53"})
	attempts := 0
	d.dialRaw = func(ctx context.Context, network, addr string) (net.Conn, error) {
		attempts++
		return nil, errors.New("connect: connection refused")
	}
	d.lookupFallback = func(ctx context.Context, server, host string) ([]string, error) {
		t.Fatalf("fallback DNS should not be called on non-DNS error")
		return nil, nil
	}

	_, err := d.DialContext(context.Background(), "tcp", "my446666-api.s4hana.cloud.sap:443")
	if err == nil {
		t.Fatalf("expected error")
	}
	if attempts != 1 {
		t.Fatalf("expected single attempt on connection refused, got %d", attempts)
	}
}

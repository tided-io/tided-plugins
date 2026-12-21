package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
)

func allowLoopback() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("TIDED_ALLOW_LOOPBACK")))
	return v == "1" || v == "true" || v == "yes"
}

func validateTargetURL(ctx context.Context, raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q (want http or https)", u.Scheme)
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return nil, errors.New("url missing host")
	}
	allowLB := allowLoopback()
	if host == "metadata.google.internal" || host == "metadata.goog" || strings.HasSuffix(host, ".internal") {
		return nil, fmt.Errorf("blocked metadata/internal host %q", host)
	}
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		if !allowLB {
			return nil, fmt.Errorf("blocked loopback host %q (set TIDED_ALLOW_LOOPBACK=1 for local testing)", host)
		}
		return u, nil
	}
	if addr, perr := netip.ParseAddr(host); perr == nil {
		if err := checkAddr(addr, allowLB); err != nil {
			return nil, err
		}
		return u, nil
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("resolve %s: no IP addresses", host)
	}
	for _, addr := range ips {
		if err := checkAddr(addr, allowLB); err != nil {
			return nil, fmt.Errorf("%s resolved to %s: %w", host, addr, err)
		}
	}
	return u, nil
}

func checkAddr(addr netip.Addr, allowLB bool) error {
	addr = addr.Unmap()
	if addr.IsLoopback() {
		if allowLB {
			return nil
		}
		return errors.New("loopback address blocked")
	}
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsMulticast() {
		return errors.New("private, link-local, or non-public address blocked")
	}
	if addr.Is4() {
		b := addr.As4()
		// 0.0.0.0/8, 100.64.0.0/10 (CGNAT), 169.254.0.0/16 (IMDS), 192.0.0.0/24, 198.18.0.0/15, >=240.0.0.0/4
		if b[0] == 0 || (b[0] == 100 && b[1] >= 64 && b[1] <= 127) || (b[0] == 169 && b[1] == 254) || b[0] >= 240 {
			return errors.New("reserved or metadata IPv4 address blocked")
		}
	}
	return nil
}

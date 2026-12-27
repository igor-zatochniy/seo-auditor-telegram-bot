package pulse

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

var errPrivateAddress = errors.New("the address belongs to a private network")

// Адреси, на які бот не ходить: поруч із ним у закритій мережі працюють база й SEO Auditor.
var closedNetworks = func() []netip.Prefix {
	var prefixes []netip.Prefix
	for _, raw := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24",
		"192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"2001::/23", "2001:db8::/32", "2002::/16",
	} {
		prefixes = append(prefixes, netip.MustParsePrefix(raw))
	}
	return prefixes
}()

var globalIPv6 = netip.MustParsePrefix("2000::/3")

func publicAddress(address netip.Addr) bool {
	address = address.Unmap()
	if address.Is6() && !globalIPv6.Contains(address) {
		return false
	}
	for _, prefix := range closedNetworks {
		if prefix.Contains(address) {
			return false
		}
	}
	return address.IsValid()
}

// guard перевіряє вже знайдену адресу перед самим з'єднанням, тому підмінити її через DNS
// між перевіркою і з'єднанням неможливо.
func guard(_ string, address string, _ syscall.RawConn) error {
	target, err := netip.ParseAddrPort(address)
	if err != nil {
		return err
	}
	if !publicAddress(target.Addr()) || target.Port() != 80 && target.Port() != 443 {
		return errPrivateAddress
	}
	return nil
}

func newTransport(control func(string, string, syscall.RawConn) error) *http.Transport {
	dialer := &net.Dialer{Timeout: 10 * time.Second, Control: control}
	return &http.Transport{
		// Без проксі з оточення: інакше перевірка адреси стосувалася б лише проксі.
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		ForceAttemptHTTP2:     true,
		DisableKeepAlives:     true,
	}
}

// Online каже, чи має сам сервер зв'язок: без нього «не відкриваються» всі сайти одразу.
func Online(ctx context.Context, address string) bool {
	dialer := net.Dialer{Timeout: 5 * time.Second}
	connection, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return false
	}
	_ = connection.Close()
	return true
}

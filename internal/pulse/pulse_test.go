package pulse

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"
)

func TestParseSite(t *testing.T) {
	for text, want := range map[string]Site{
		"example.com":                             {Host: "example.com", URL: "https://example.com/"},
		"  HTTPS://WWW.Example.com/a/b?c=d#e ":    {Host: "example.com", URL: "https://www.example.com/", Explicit: true},
		"http://example.com":                      {Host: "example.com", URL: "http://example.com/", Explicit: true},
		"глянь example.com, будь ласка":           {Host: "example.com", URL: "https://example.com/"},
		"(shop.example.com.ua/catalog).":          {Host: "shop.example.com.ua", URL: "https://shop.example.com.ua/"},
		"приклад.укр":                             {Host: "xn--80aikifvh.xn--j1amh", URL: "https://xn--80aikifvh.xn--j1amh/"},
		"пошта me@example.com, сайт example.org!": {Host: "example.org", URL: "https://example.org/"},
	} {
		if got, ok := ParseSite(text); !ok || got != want {
			t.Errorf("ParseSite(%q) = %+v, %v; want %+v", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "привіт", "localhost", "http://localhost/", "127.0.0.1", "http://10.0.0.1/", "[::1]", "2130706433", "example.com:8080", "http://user:pass@example.com/",
		"ftp://example.com", "me@example.com", "printer.local", "egress-guard", "postgres", "12.5", "кінець.", "a..b", "javascript:alert(1)", "0x7f.1"} {
		if got, ok := ParseSite(text); ok {
			t.Errorf("ParseSite(%q) accepted %+v", text, got)
		}
	}
	if got := ReadableHost("xn--80aikifvh.xn--j1amh"); got != "приклад.укр" {
		t.Errorf("ReadableHost = %q", got)
	}
}

func TestPublicAddress(t *testing.T) {
	for address, want := range map[string]bool{
		"8.8.8.8": true, "93.184.215.14": true, "2606:4700::1111": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.17.0.2": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false,
		"224.0.0.1": false, "::1": false, "fe80::1": false, "fd00::1": false, "::ffff:127.0.0.1": false, "::ffff:8.8.8.8": true, "2002:7f00:1::": false, "64:ff9b::7f00:1": false,
	} {
		if got := publicAddress(netip.MustParseAddr(address)); got != want {
			t.Errorf("publicAddress(%s) = %v", address, got)
		}
	}
	if err := guard("tcp", "8.8.8.8:5432", nil); !errors.Is(err, errPrivateAddress) {
		t.Errorf("guard let a database port through: %v", err)
	}
}

func TestCheckerNeverReachesPrivateNetwork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the private server was reached") }))
	defer server.Close()
	if got := NewChecker().Check(context.Background(), server.URL); got.State != Down || got.Reason != ReasonPrivate {
		t.Fatalf("result = %+v", got)
	}
}

func TestCheck(t *testing.T) {
	robots := "User-agent: *\nDisallow: /admin/\n"
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(robots)) })
	page := func(path string, status int, header, body string) {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
			if header != "" {
				w.Header().Set("X-Robots-Tag", header)
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		})
	}
	page("/ok", 200, "", `<html><head><meta name="robots" content="index, follow"><title>noindex</title></head></html>`)
	page("/meta", 200, "", `<META NAME="Robots" CONTENT="NOINDEX,follow">`)
	page("/header", 200, "googlebot: noindex", "")
	page("/other", 200, "otherbot: noindex", "")
	page("/gone", 404, "", "")
	page("/broken", 503, "", "")
	page("/denied", 403, "", "")
	mux.HandleFunc("/moved", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ok", http.StatusMovedPermanently) })
	mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/loop", http.StatusFound) })
	server := httptest.NewServer(mux)
	defer server.Close()
	checker := newChecker(http.DefaultTransport)
	for path, want := range map[string]Result{
		"/ok": {State: Up, Code: 200}, "/moved": {State: Up, Code: 200}, "/meta": {State: Up, Code: 200, NoIndex: true}, "/header": {State: Up, Code: 200, NoIndex: true},
		"/other": {State: Up, Code: 200}, "/gone": {State: Down, Reason: ReasonHTTP, Code: 404}, "/broken": {State: Down, Reason: ReasonHTTP, Code: 503},
		"/denied": {State: Blocked, Code: 403}, "/loop": {State: Down, Reason: ReasonLoop},
	} {
		got := checker.Check(context.Background(), server.URL+path)
		if got.State != want.State || got.Reason != want.Reason || got.Code != want.Code || got.NoIndex != want.NoIndex || got.RobotsClosed {
			t.Errorf("Check(%s) = %+v, want %+v", path, got, want)
		}
	}
	if got := checker.Check(context.Background(), server.URL+"/moved"); got.Final != server.URL+"/ok" {
		t.Errorf("final address = %q", got.Final)
	}
	robots = "User-agent: *\nDisallow: /\n"
	if got := checker.Check(context.Background(), server.URL+"/ok"); !got.RobotsClosed {
		t.Error("closed robots.txt was not noticed")
	}
	server.Close()
	if got := checker.Check(context.Background(), server.URL+"/ok"); got.State != Down || got.Reason != ReasonRefused || !got.Network() {
		t.Errorf("stopped server = %+v", got)
	}
}

func TestCertificateProblems(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }))
	defer server.Close()
	if got := newChecker(http.DefaultTransport).Check(context.Background(), server.URL); got.State != Down || got.Reason != ReasonCertificate {
		t.Errorf("unknown certificate = %+v", got)
	}
	if got := newChecker(server.Client().Transport).Check(context.Background(), server.URL); got.State != Up || got.CertificateEnds.Before(time.Now()) {
		t.Errorf("trusted certificate = %+v", got)
	}
}

func TestClosedByRobots(t *testing.T) {
	for _, test := range []struct {
		name, body, path string
		closed           bool
	}{
		{"порожній", "", "/", false},
		{"порожня заборона", "User-agent: *\nDisallow:", "/", false},
		{"усе закрито", "User-agent: *\nDisallow: /", "/", true},
		{"BOM і CRLF", "\ufeffUser-agent: *\r\nDisallow: /\r\n", "/", true},
		{"лише розділ", "User-agent: *\nDisallow: /cart", "/", false},
		{"група Googlebot важливіша", "User-agent: *\nDisallow: /\n\nUser-agent: Googlebot\nDisallow: /cart", "/", false},
		{"закрито саме Googlebot", "User-agent: Googlebot\nDisallow: /\n\nUser-agent: *\nDisallow:", "/", true},
		{"спільна група", "User-agent: Bingbot\nUser-agent: Googlebot\nDisallow: /", "/", true},
		{"інший бот", "User-agent: Bingbot\nDisallow: /", "/", false},
		{"дозвіл довший", "User-agent: *\nDisallow: /\nAllow: /$", "/", false},
		{"дозвіл такої ж довжини", "User-agent: *\nDisallow: /\nAllow: /", "/", false},
		{"зірочка", "User-agent: *\nDisallow: /*", "/", true},
		{"зірочка посередині", "User-agent: *\nDisallow: /*/print", "/ua/", false},
		{"кінець адреси", "User-agent: *\nDisallow: /ua$", "/ua/", false},
		{"мовна головна", "User-agent: *\nDisallow: /ua/", "/ua/", true},
		{"коментар", "User-agent: * # усі\nDisallow: / # закрито", "/", true},
		{"порожня група Googlebot", "User-agent: *\nDisallow: /\nUser-agent: Googlebot\nDisallow:", "/", false},
	} {
		if got := closedByRobots([]byte(test.body), "googlebot", test.path); got != test.closed {
			t.Errorf("%s: closed = %v", test.name, got)
		}
	}
}

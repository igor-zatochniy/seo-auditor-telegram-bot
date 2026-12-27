// Package pulse — сторож: раз на кілька хвилин дивиться, чи відкривається сайт і чи не
// закрили його від Google.
package pulse

import (
	"net/netip"
	"net/url"
	"strings"
	"unicode"

	"golang.org/x/net/idna"
)

// Site — сайт, який назвала людина.
type Site struct {
	// Host — назва без www, однакова для всіх варіантів адреси.
	Host string
	// URL — головна сторінка, з якої починається перевірка.
	URL string
	// Explicit — людина сама вказала http:// або https://.
	Explicit bool
}

// ParseSite знаходить у повідомленні адресу сайту. Її можна написати без https:// та
// разом зі словами: «глянь example.com, будь ласка».
func ParseSite(text string) (Site, bool) {
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || r == ',' || r == ';' || r == '<' || r == '>' }) {
		if site, ok := parseWord(strings.Trim(word, "().!?\"'«»„“”[]{}")); ok {
			return site, true
		}
	}
	return Site{}, false
}

func parseWord(word string) (Site, bool) {
	if strings.Contains(word, "@") {
		return Site{}, false
	}
	explicit := strings.Contains(word, "://")
	if !explicit {
		word = "https://" + word
	}
	parsed, err := url.Parse(word)
	if err != nil || parsed.Scheme != "http" && parsed.Scheme != "https" || parsed.User != nil || parsed.Port() != "" {
		return Site{}, false
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	ascii, err := idna.Lookup.ToASCII(host)
	if err != nil || len(ascii) > 253 || !strings.Contains(ascii, ".") {
		return Site{}, false
	}
	if _, err := netip.ParseAddr(ascii); err == nil {
		return Site{}, false
	}
	zone := ascii[strings.LastIndexByte(ascii, '.')+1:]
	if len(zone) < 2 || strings.ContainsFunc(zone, unicode.IsDigit) && !strings.HasPrefix(zone, "xn--") || localZones[zone] {
		return Site{}, false
	}
	return Site{Host: strings.TrimPrefix(ascii, "www."), URL: parsed.Scheme + "://" + ascii + "/", Explicit: explicit}, true
}

var localZones = map[string]bool{"local": true, "localhost": true, "internal": true, "lan": true, "test": true, "invalid": true, "onion": true, "home": true}

// ReadableHost показує кириличний домен кирилицею.
func ReadableHost(host string) string {
	if text, err := idna.Display.ToUnicode(host); err == nil {
		return text
	}
	return host
}

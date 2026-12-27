package pulse

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// UserAgent чесно називає бота, щоб власник сайту міг його впізнати в журналі.
const UserAgent = "SEO-Auditor-Watch/1.0 (+https://github.com/igor-zatochniy/seo-auditor)"

const (
	checkTimeout = 25 * time.Second
	maxPageBytes = 1 << 20
	maxRobots    = 500 << 10 // стільки читає Google
	maxRedirects = 10
)

// Стани головної сторінки.
const (
	Up      = "up"
	Down    = "down"
	Blocked = "blocked" // сайт не пускає саме бота, тож про відвідувачів нічого не відомо
)

// Причини, з яких сторінка не відкрилася.
const (
	ReasonHTTP        = "http"
	ReasonNoDomain    = "no_domain"
	ReasonTimeout     = "timeout"
	ReasonRefused     = "refused"
	ReasonCertificate = "certificate"
	ReasonLoop        = "loop"
	ReasonPrivate     = "private"
)

// Result — що сторож побачив під час однієї перевірки.
type Result struct {
	State  string
	Reason string
	Code   int
	// Final — адреса, на якій зупинилися редиректи.
	Final   string
	Took    time.Duration
	NoIndex bool
	// RobotsClosed — robots.txt забороняє Googlebot головну сторінку.
	RobotsClosed bool
	// CertificateEnds — коли закінчиться сертифікат; нульовий для http.
	CertificateEnds time.Time
	// CertificateLife — на скільки його видано: від 6 днів до року.
	CertificateLife time.Duration
}

// Host — домен без www, на якому зупинилися редиректи.
func (r Result) Host() string {
	parsed, err := url.Parse(r.Final)
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(parsed.Hostname()), "www.")
}

// Network — невдача могла статися і з вини нашого власного зв'язку.
func (r Result) Network() bool {
	return r.State == Down && (r.Reason == ReasonTimeout || r.Reason == ReasonRefused || r.Reason == ReasonNoDomain)
}

type Checker struct{ client *http.Client }

func NewChecker() *Checker { return newChecker(newTransport(guard)) }

func newChecker(transport http.RoundTripper) *Checker {
	return &Checker{client: &http.Client{Transport: transport, CheckRedirect: func(_ *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errRedirectLoop
		}
		return nil
	}}}
}

var errRedirectLoop = errors.New("too many redirects")

func (c *Checker) get(ctx context.Context, address string) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("User-Agent", UserAgent)
	request.Header.Set("Accept", "text/html,application/xhtml+xml,*/*;q=0.8")
	request.Header.Set("Accept-Language", "uk,en;q=0.8")
	return c.client.Do(request)
}

// Check відкриває головну сторінку й robots.txt.
func (c *Checker) Check(ctx context.Context, address string) Result {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	started := time.Now()
	response, err := c.get(ctx, address)
	if err != nil {
		return Result{State: Down, Reason: explain(err), Took: time.Since(started)}
	}
	defer func() { _ = response.Body.Close() }()
	result := Result{State: Up, Code: response.StatusCode, Final: response.Request.URL.String()}
	if response.TLS != nil && len(response.TLS.PeerCertificates) > 0 {
		certificate := response.TLS.PeerCertificates[0]
		result.CertificateEnds, result.CertificateLife = certificate.NotAfter, certificate.NotAfter.Sub(certificate.NotBefore)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxPageBytes))
	result.Took = time.Since(started)
	switch code := response.StatusCode; {
	case code == http.StatusUnauthorized || code == http.StatusForbidden || code == http.StatusTooManyRequests || response.Header.Get("Cf-Mitigated") != "":
		result.State = Blocked
		return result
	case code >= 400:
		result.State, result.Reason = Down, ReasonHTTP
		return result
	case err != nil:
		return Result{State: Down, Reason: explain(err), Took: result.Took}
	}
	result.NoIndex = headerForbids(response.Header.Values("X-Robots-Tag")) || pageForbids(body)
	result.RobotsClosed = c.robotsClosed(ctx, response.Request.URL)
	return result
}

func explain(err error) string {
	var noHost *net.DNSError
	var timeout net.Error
	var verification *tls.CertificateVerificationError
	var record tls.RecordHeaderError
	var authority x509.UnknownAuthorityError
	switch {
	case errors.Is(err, errPrivateAddress):
		return ReasonPrivate
	case errors.Is(err, errRedirectLoop):
		return ReasonLoop
	case errors.As(err, &verification), errors.As(err, &authority), errors.As(err, &record):
		return ReasonCertificate
	case errors.As(err, &noHost) && noHost.IsNotFound:
		return ReasonNoDomain
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &timeout) && timeout.Timeout():
		return ReasonTimeout
	}
	return ReasonRefused
}

func forbids(content string) bool {
	for _, part := range strings.FieldsFunc(strings.ToLower(content), func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		if part == "noindex" || part == "none" {
			return true
		}
	}
	return false
}

// headerForbids читає X-Robots-Tag. Правило може стосуватися лише одного бота: «otherbot: noindex».
func headerForbids(values []string) bool {
	for _, value := range values {
		if agent, rule, named := strings.Cut(value, ":"); named && !strings.Contains(agent, ",") && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(agent)), "max-") && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(agent)), "unavailable_after") {
			if !strings.EqualFold(strings.TrimSpace(agent), "googlebot") {
				continue
			}
			value = rule
		}
		if forbids(value) {
			return true
		}
	}
	return false
}

func pageForbids(body []byte) bool {
	tokens := html.NewTokenizer(bytes.NewReader(body))
	for {
		switch tokens.Next() {
		case html.ErrorToken:
			return false
		case html.StartTagToken, html.SelfClosingTagToken:
			token := tokens.Token()
			if token.Data != "meta" {
				continue
			}
			name, content := "", ""
			for _, attribute := range token.Attr {
				switch attribute.Key {
				case "name":
					name = strings.ToLower(strings.TrimSpace(attribute.Val))
				case "content":
					content = attribute.Val
				}
			}
			if (name == "robots" || name == "googlebot") && forbids(content) {
				return true
			}
		}
	}
}

func (c *Checker) robotsClosed(ctx context.Context, page *url.URL) bool {
	response, err := c.get(ctx, fmt.Sprintf("%s://%s/robots.txt", page.Scheme, page.Host))
	if err != nil {
		return false
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxRobots))
	return err == nil && closedByRobots(body, "googlebot", page.EscapedPath())
}

// closedByRobots вирішує за правилами Google: група бота важливіша за загальну, а з
// правил, що збіглися, діє найдовше; за рівної довжини дозвіл сильніший за заборону.
func closedByRobots(body []byte, agent, path string) bool {
	if path == "" {
		path = "/"
	}
	type rule struct {
		allow   bool
		pattern string
	}
	groups := map[string][]rule{}
	named := map[string]bool{}
	var agents []string
	rulesStarted := false
	scanner := bufio.NewScanner(bytes.NewReader(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf"))))
	scanner.Buffer(make([]byte, 0, 64<<10), maxRobots)
	for scanner.Scan() {
		text, _, _ := strings.Cut(scanner.Text(), "#")
		key, value, found := strings.Cut(text, ":")
		if !found {
			continue
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch key {
		case "user-agent":
			if rulesStarted {
				agents, rulesStarted = nil, false
			}
			agents = append(agents, strings.ToLower(value))
			named[strings.ToLower(value)] = true
		case "allow", "disallow":
			rulesStarted = true
			if value == "" {
				continue
			}
			for _, name := range agents {
				groups[name] = append(groups[name], rule{key == "allow", value})
			}
		}
	}
	group := "*"
	if named[agent] {
		group = agent
	}
	closed, longest := false, -1
	for _, r := range groups[group] {
		if !matches(r.pattern, path) || len(r.pattern) < longest || len(r.pattern) == longest && !r.allow {
			continue
		}
		closed, longest = !r.allow, len(r.pattern)
	}
	return closed
}

// matches порівнює шлях із правилом, де * — будь-які символи, а $ — кінець адреси.
func matches(pattern, path string) bool {
	exact := strings.HasSuffix(pattern, "$")
	parts := strings.Split(strings.TrimSuffix(pattern, "$"), "*")
	if !strings.HasPrefix(path, parts[0]) {
		return false
	}
	rest := path[len(parts[0]):]
	for i, part := range parts[1:] {
		if exact && i == len(parts)-2 {
			return strings.HasSuffix(rest, part)
		}
		at := strings.Index(rest, part)
		if at < 0 {
			return false
		}
		rest = rest[at+len(part):]
	}
	return !exact || rest == ""
}

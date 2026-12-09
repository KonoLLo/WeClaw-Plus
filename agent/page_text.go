package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/fastclaw-ai/weclaw/internal/safego"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	xhtml "golang.org/x/net/html"
	"golang.org/x/net/html/charset"
)

const (
	pageFetchTimeout  = 7 * time.Second
	pageFetchMaxBytes = 3 << 20
	pageTextMaxRunes  = 2400
)

var (
	errUnsafeURL = errors.New("不是公网 http(s) 链接，跳过")
	pageSpaceRE  = regexp.MustCompile(`[\t\r\f\v ]+`)
	pageBlankRE  = regexp.MustCompile(`\n{3,}`)
)

var pageSkipTags = map[string]bool{
	"script": true, "style": true, "noscript": true, "iframe": true,
	"svg": true, "canvas": true, "head": true, "nav": true, "footer": true,
	"header": true, "aside": true, "form": true, "button": true,
	"select": true, "option": true, "template": true,
}

var pageBlockTags = map[string]bool{
	"p": true, "div": true, "li": true, "ul": true, "ol": true, "br": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"tr": true, "td": true, "th": true, "section": true, "article": true,
	"main": true, "blockquote": true, "pre": true, "table": true, "dd": true,
	"dt": true, "figcaption": true,
}

var pageUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// PageTextFetcher downloads readable text for a URL. It is a variable so
// callers and tests can substitute a stub.
var PageTextFetcher = FetchPageText

// FetchPageText downloads a search result page and returns its readable text.
// Non-HTML payloads, private hosts and empty pages are rejected so the caller
// can fall back to the search snippet.
func FetchPageText(ctx context.Context, rawURL string, maxRunes int) (string, error) {
	return fetchPageText(ctx, rawURL, maxRunes, false)
}

func fetchPageText(ctx context.Context, rawURL string, maxRunes int, allowPrivate bool) (string, error) {
	if maxRunes <= 0 {
		maxRunes = pageTextMaxRunes
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", errUnsafeURL
	}
	if !allowPrivate {
		if err := checkHostLiteral(u.Hostname()); err != nil {
			return "", err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, pageFetchTimeout)
	defer cancel()

	client := newPageHTTPClient(allowPrivate, net.DefaultResolver.LookupIPAddr)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", pageUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,text/plain;q=0.8")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.5")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("打不开：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	lower := strings.ToLower(ct)
	isHTML := strings.Contains(lower, "html") || strings.Contains(lower, "xml") || lower == ""
	isPlain := strings.Contains(lower, "text/plain")
	if !isHTML && !isPlain {
		return "", fmt.Errorf("不是网页（%s）", ct)
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, pageFetchMaxBytes))
	if len(raw) == 0 {
		return "", errors.New("页面是空的")
	}
	decoded, err := charset.NewReader(bytes.NewReader(raw), ct)
	if err != nil {
		decoded = bytes.NewReader(raw)
	}
	var text string
	if isPlain {
		b, _ := io.ReadAll(io.LimitReader(decoded, pageFetchMaxBytes))
		text = normalizePageText(string(b))
	} else {
		doc, err := xhtml.Parse(decoded)
		if err != nil {
			return "", fmt.Errorf("网页解析失败：%w", err)
		}
		text = normalizePageText(htmlToText(doc))
	}
	if utf8.RuneCountInString(text) < 40 {
		return "", errors.New("正文太短")
	}
	return truncateText(text, maxRunes), nil
}

func htmlToText(doc *xhtml.Node) string {
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode {
			tag := strings.ToLower(n.Data)
			if pageSkipTags[tag] {
				return
			}
			if tag == "br" {
				b.WriteString("\n")
			}
		}
		if n.Type == xhtml.TextNode {
			b.WriteString(n.Data)
			b.WriteString(" ")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if n.Type == xhtml.ElementNode && pageBlockTags[strings.ToLower(n.Data)] {
			b.WriteString("\n")
		}
	}
	walk(doc)
	return b.String()
}

func normalizePageText(s string) string {
	s = strings.ReplaceAll(s, "\u00a0", " ")
	s = pageSpaceRE.ReplaceAllString(s, " ")
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		kept = append(kept, strings.TrimSpace(ln))
	}
	s = strings.Join(kept, "\n")
	s = pageBlankRE.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

func truncateText(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}

// pageResolver resolves and validates a host immediately before dialing. The
// returned addresses are the exact ones used by net.Dialer, so a second DNS
// lookup cannot substitute an unchecked address (DNS rebinding).
type pageResolver struct {
	allowPrivate bool
	lookupIPAddr func(context.Context, string) ([]net.IPAddr, error)
	// dial 只给测试注入用（nil＝生产默认 net.Dialer）。B3-b 的"一路 panic 必须能被判定"针
	// 需要一个可控的 panic 源，否则只能靠真实网络偶发。
	dial func(context.Context, string, string) (net.Conn, error)
}

func (r *pageResolver) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	host = strings.Trim(host, "[]")
	if !r.allowPrivate {
		if err := checkHostLiteral(host); err != nil {
			return nil, err
		}
	}

	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		ips, err = r.LookupIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
	}

	// Dial only the validated addresses. Racing them preserves the default
	// dialer's fallback behavior without ever performing another DNS lookup.
	dialCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type dialResult struct {
		conn net.Conn
		err  error
	}
	results := make(chan dialResult, len(ips))
	// 批 B3-b：投递放进 defer。消费方是 `for ; remaining > 0; remaining--` 计数式收，
	// 一路 panic 就永远少一次接收 ⇒ 整页抓取挂死。这里让"中断"也投一条可判定的 error。
	dial := r.dial
	if dial == nil {
		dialer := &net.Dialer{Timeout: pageFetchTimeout, KeepAlive: 30 * time.Second}
		dial = dialer.DialContext
	}
	for _, ip := range ips {
		safego.Run1("page_text:DialContext", ip, func(ip net.IP) {
			delivered := false
			defer func() {
				if delivered {
					return
				}
				rec := recover()
				reason := "提前返回"
				if rec != nil {
					reason = fmt.Sprintf("panic: %v", rec)
				}
				results <- dialResult{err: fmt.Errorf("拨号这一路中断（%s）", reason)}
				if rec != nil {
					panic(rec) // 保留原语义：交 safego 记一行 [panic-guard]
				}
			}()
			conn, err := dial(dialCtx, network, net.JoinHostPort(ip.String(), port))
			delivered = true
			results <- dialResult{conn: conn, err: err}
		})
	}

	remaining := len(ips)
	var lastErr error
	for ; remaining > 0; remaining-- {
		result := <-results
		if result.err == nil {
			cancel()
			for i := 1; i < remaining; i++ {
				extra := <-results
				if extra.conn != nil {
					extra.conn.Close()
				}
			}
			return result.conn, nil
		}
		lastErr = result.err
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, ctx.Err()
}

func (r *pageResolver) LookupIP(ctx context.Context, network, host string) ([]net.IP, error) {
	if !r.allowPrivate {
		if err := checkHostLiteral(host); err != nil {
			return nil, err
		}
	}
	// Keep the DNS lookup bounded independently of the overall page timeout.
	lctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addrs, err := r.lookupIPAddr(lctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("DNS 查询未返回地址：%s", host)
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if addr.IP == nil || (!r.allowPrivate && isPrivateIP(addr.IP)) {
			return nil, errUnsafeURL
		}
		ips = append(ips, addr.IP)
	}
	return ips, nil
}

func newPageHTTPClient(allowPrivate bool, lookupIPAddr func(context.Context, string) ([]net.IPAddr, error)) *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	// A proxy would resolve the target itself, bypassing the pinned resolver.
	transport.Proxy = nil
	transport.DialContext = (&pageResolver{
		allowPrivate: allowPrivate,
		lookupIPAddr: lookupIPAddr,
	}).DialContext
	return &http.Client{
		Timeout:   pageFetchTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("跳转次数太多")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errUnsafeURL
			}
			if !allowPrivate {
				if err := checkHostLiteral(req.URL.Hostname()); err != nil {
					return err
				}
			}
			// Hostnames are resolved, validated and pinned by DialContext for
			// every new connection, including every redirect hop.
			return nil
		},
	}
}

func checkHostLiteral(host string) error {
	host = strings.Trim(host, "[]")
	if host == "" || isLocalName(host) {
		return errUnsafeURL
	}
	if ip := net.ParseIP(host); ip != nil && isPrivateIP(ip) {
		return errUnsafeURL
	}
	return nil
}

func isLocalName(host string) bool {
	h := strings.ToLower(host)
	return h == "localhost" || strings.HasSuffix(h, ".localhost")
}

func isPrivateIP(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast()
}

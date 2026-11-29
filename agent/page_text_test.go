package agent

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	xhtml "golang.org/x/net/html"
	"golang.org/x/text/encoding/simplifiedchinese"
)

func TestNormalizePageText(t *testing.T) {
	in := "  第一段\t内容  \n\n\n\n第二段\u00a0内容  "
	want := "第一段 内容\n\n第二段 内容"
	if got := normalizePageText(in); got != want {
		t.Fatalf("normalizePageText() = %q, want %q", got, want)
	}
}

func TestHTMLToTextSkipsChromeAndScripts(t *testing.T) {
	src := `<html><head><title>页面标题</title><style>.a{}</style></head><body>` +
		`<nav>导航栏</nav><article><h1>大标题</h1><p>正文一</p><script>alert(1)</script>` +
		`<p>正文二&nbsp;结束</p></article><footer>页脚</footer></body></html>`
	doc, err := xhtml.Parse(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	got := normalizePageText(htmlToText(doc))
	for _, want := range []string{"大标题", "正文一", "正文二 结束"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
	for _, bad := range []string{"导航栏", "页脚", "alert(1)", "页面标题", ".a{}"} {
		if strings.Contains(got, bad) {
			t.Fatalf("leaked %q in %q", bad, got)
		}
	}
}

func TestFetchPageTextUTF8(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<html><body><article><p>这是`+strings.Repeat("正文", 40)+`</p></article></body></html>`)
	}))
	defer srv.Close()
	got, err := fetchPageText(context.Background(), srv.URL, 100, true)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !strings.Contains(got, "正文正文") {
		t.Fatalf("unexpected text: %q", got)
	}
	if n := len([]rune(got)); n > 101 {
		t.Fatalf("not truncated: %d runes", n)
	}
}

func TestFetchPageTextGBK(t *testing.T) {
	body := `<html><body><p>` + strings.Repeat("中文正文", 20) + `</p></body></html>`
	gbk, err := simplifiedchinese.GBK.NewEncoder().Bytes([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=gbk")
		_, _ = w.Write(gbk)
	}))
	defer srv.Close()
	got, err := fetchPageText(context.Background(), srv.URL, 200, true)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if !strings.Contains(got, "中文正文") {
		t.Fatalf("gbk page not decoded: %q", got)
	}
}

func TestFetchPageTextRejectsNonHTML(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		_, _ = io.WriteString(w, "%PDF-1.4")
	}))
	defer srv.Close()
	if _, err := fetchPageText(context.Background(), srv.URL, 100, true); err == nil {
		t.Fatal("pdf should be rejected")
	}
}

func TestFetchPageTextRejectsPrivateHosts(t *testing.T) {
	for _, u := range []string{
		"http://127.0.0.1:18011/health",
		"http://localhost/",
		"http://192.168.1.1/",
		"file:///etc/passwd",
	} {
		if _, err := FetchPageText(context.Background(), u, 100); err == nil {
			t.Fatalf("%s should be rejected", u)
		}
	}
}

func TestPageResolverRejectsReboundAddress(t *testing.T) {
	publicIP := net.ParseIP("93.184.216.34")
	calls := 0
	resolver := &pageResolver{lookupIPAddr: func(context.Context, string) ([]net.IPAddr, error) {
		calls++
		if calls == 1 {
			return []net.IPAddr{{IP: publicIP}}, nil
		}
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}}

	ips, err := resolver.LookupIP(context.Background(), "ip", "public.example")
	if err != nil {
		t.Fatalf("first lookup: %v", err)
	}
	if len(ips) != 1 || !ips[0].Equal(publicIP) {
		t.Fatalf("first lookup = %v, want pinned public IP", ips)
	}
	if _, err := resolver.LookupIP(context.Background(), "ip", "public.example"); !errors.Is(err, errUnsafeURL) {
		t.Fatalf("rebound lookup error = %v, want errUnsafeURL", err)
	}
	if calls != 2 {
		t.Fatalf("lookup calls = %d, want 2", calls)
	}
}

func TestPageResolverDialResolvesOnceAndDialsReturnedIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}

	var lookups atomic.Int32
	resolver := &pageResolver{
		allowPrivate: true,
		lookupIPAddr: func(context.Context, string) ([]net.IPAddr, error) {
			lookups.Add(1)
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		},
	}
	conn, err := resolver.DialContext(context.Background(), "tcp", net.JoinHostPort("pinned.example", port))
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	conn.Close()
	if got := lookups.Load(); got != 1 {
		t.Fatalf("DNS lookups = %d, want exactly 1", got)
	}
}

func TestPageResolverRejectsMixedAndEmptyDNSResults(t *testing.T) {
	for _, addrs := range [][]net.IPAddr{
		{{IP: net.ParseIP("93.184.216.34")}, {IP: net.ParseIP("10.0.0.1")}},
		{{IP: nil}},
		{},
	} {
		resolver := &pageResolver{lookupIPAddr: func(context.Context, string) ([]net.IPAddr, error) {
			return addrs, nil
		}}
		if _, err := resolver.LookupIP(context.Background(), "ip", "public.example"); err == nil {
			t.Fatalf("DNS result %v should be rejected", addrs)
		}
	}
}

func TestPageResolverDialRejectsPrivateLiteralBeforeLookup(t *testing.T) {
	resolver := &pageResolver{lookupIPAddr: func(context.Context, string) ([]net.IPAddr, error) {
		t.Fatal("literal address must not trigger DNS")
		return nil, nil
	}}
	for _, address := range []string{"127.0.0.1:80", "localhost:80", "[::1]:80"} {
		if _, err := resolver.DialContext(context.Background(), "tcp", address); !errors.Is(err, errUnsafeURL) {
			t.Fatalf("DialContext(%q) error = %v, want errUnsafeURL", address, err)
		}
	}
}

func TestFetchPageTextRejectsRedirectToPrivateDNSName(t *testing.T) {
	var secretHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/secret" {
			secretHits.Add(1)
			return
		}
		http.Redirect(w, r, "http://redirect.example/secret", http.StatusFound)
	}))
	defer srv.Close()

	lookup := func(_ context.Context, host string) ([]net.IPAddr, error) {
		if host != "redirect.example" {
			t.Fatalf("unexpected DNS lookup for %q", host)
		}
		return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
	}
	client := newPageHTTPClient(false, lookup)
	transport := client.Transport.(*http.Transport)
	pinnedDial := transport.DialContext
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if strings.HasPrefix(address, "public.example:") {
			// Simulate an initially public host without external network access.
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		}
		return pinnedDial(ctx, network, address)
	}

	resp, err := client.Get("http://public.example/")
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, errUnsafeURL) {
		t.Fatalf("redirect error = %v, want errUnsafeURL", err)
	}
	if got := secretHits.Load(); got != 0 {
		t.Fatalf("private redirect target received %d requests", got)
	}
}

func TestFetchPageTextPreservesStatusAndSizeLimit(t *testing.T) {
	t.Run("status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "missing", http.StatusNotFound)
		}))
		defer srv.Close()
		if _, err := fetchPageText(context.Background(), srv.URL, 100, true); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
			t.Fatalf("error = %v, want HTTP 404", err)
		}
	})

	t.Run("size limit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = io.WriteString(w, strings.Repeat("a", pageFetchMaxBytes)+"TRUNCATED")
		}))
		defer srv.Close()
		got, err := fetchPageText(context.Background(), srv.URL, pageFetchMaxBytes+100, true)
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		if len(got) != pageFetchMaxBytes || strings.Contains(got, "TRUNCATED") {
			t.Fatalf("size limit not preserved: len=%d", len(got))
		}
	})
}

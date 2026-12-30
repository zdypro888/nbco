package tools

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

type searchTransport func(*http.Request) (*http.Response, error)

func (f searchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPublicSearchSources(t *testing.T) {
	for _, tc := range []struct{ source, host, body, site string }{
		{"web", "api.mwmbl.org", `{"results":[{"title":"Demo","url":"https://example.org/a","content":"<b>hi</b>"},{"title":"local","url":"http://localhost/"}]}`, "example.org"},
		{"bing", "www.bing.com", `<rss><channel><item><title>Demo</title><link>https://example.org/a</link><description>hi</description></item><item><title>Dup</title><link>https://example.org/a#x</link></item><item><title>local</title><link>http://127.0.0.1/</link></item></channel></rss>`, "example.org"},
		{"news", "news.google.com", `<rss><channel><item><title>中文报道</title><link>https://news.google.com/test</link><source>news.example</source><description>&lt;b&gt;你好&lt;/b&gt;</description></item></channel></rss>`, "news.example"},
		{"wiki", "zh.wikipedia.org", `{"query":{"search":[{"title":"答复","pageid":32,"snippet":"中文<span>测试</span>"}]}}`, "Wikipedia"},
		{"papers", "api.crossref.org", `{"message":{"items":[{"title":["New"],"URL":"https://doi.org/10.1/x","publisher":"test","published":{"date-parts":[[2026]]}}]}}`, "test"},
	} {
		t.Run(tc.source, func(t *testing.T) {
			client := &http.Client{Transport: searchTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.Hostname() != tc.host || !strings.Contains(r.URL.Query().Encode(), "%26") || r.Method != "GET" {
					t.Fatal(r.URL)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
			})}
			b, _ := json.Marshal(searchInput{Query: "R&D", Source: tc.source})
			s, err := webSearchTool(client).Handler(t.Context(), b)
			var out struct{ Results []searchHit }
			if err != nil || json.Unmarshal([]byte(s), &out) != nil || len(out.Results) != 1 || out.Results[0].Site != tc.site || strings.Contains(out.Results[0].Snippet, "<") {
				t.Fatal(s, err)
			}
		})
	}
}

func TestPublicSearchBoundaries(t *testing.T) {
	client := &http.Client{Transport: searchTransport(func(*http.Request) (*http.Response, error) {
		t.Fatal("invalid input left process")
		return nil, nil
	})}
	for _, raw := range []string{`{"query":"  "}`, `{"query":"token=abcdefabcdef"}`, `{"query":"token%3Dabcdefabcdef"}`, `{"query":"hello","language":"elsewhere"}`, `{"query":"x","source":"invalid"}`, `{"query":"x","limit":9}`} {
		s, err := webSearchTool(client).Handler(t.Context(), []byte(raw))
		if err != nil || !strings.Contains(s, "rejected") {
			t.Fatal(s, err)
		}
	}
	for _, ip := range []string{"100.64.1.1", "::ffff:127.0.0.1", "192.0.2.3", "::1", "2001:db8::1", "169.254.1.1"} {
		if publicIP(net.ParseIP(ip)) {
			t.Fatal(ip)
		}
	}
	for _, ip := range []string{"1.1.1.1", "2606:4700:4700::1111"} {
		if !publicIP(net.ParseIP(ip)) {
			t.Fatal(ip)
		}
	}
	if _, err := (searchInput{Source: "web", Limit: 5}).parse([]byte("<html>verification required</html>")); err == nil {
		t.Fatal("accepted non-result document")
	}
	rows := make([]searchHit, 8)
	for i := range rows {
		rows[i].URL = "https://example.org/" + strings.Repeat("A", 1777)
	}
	s := encodeSearchResults("web", rows)
	if !json.Valid([]byte(s)) || utf8.RuneCountInString(s) > toolOutputLimit || !strings.Contains(s, "truncated") {
		t.Fatal("unbounded response")
	}
}

func TestPublicSearchLive(t *testing.T) {
	if os.Getenv("NBCO_TEST_PUBLIC_SEARCH") != "1" {
		t.Skip("public network opt-in")
	}
	for _, source := range []string{"web", "bing", "news", "wiki", "papers"} {
		t.Run(source, func(t *testing.T) {
			q := searchInput{Query: "人工智能", Source: source, Limit: 3}
			if source == "bing" {
				q.Query = "PostgreSQL official release notes"
				q.Language = "en-US"
			}
			if source == "papers" {
				q.Query = "machine learning"
			}
			if err := q.normalize(); err != nil {
				t.Fatal(err)
			}
			hits, err := q.execute(context.Background(), sharedPublicHTTPClient)
			if err != nil || len(hits) == 0 {
				t.Fatal(source, err)
			}
			t.Log(source, hits[0].Site, hits[0].Title)
		})
	}
}

func TestRejectUnrelatedFeed(t *testing.T) {
	if hasSearchOverlap("检索研究", searchHit{Title: "体育比分"}) || !hasSearchOverlap("人工智能发展", searchHit{Title: "近期人工智能报告"}) {
		t.Fatal("unexpected term overlap")
	}
	q := searchInput{Query: "人工智能", Source: "bing", Limit: 1}
	rows, err := q.parse([]byte(`<rss><channel><item><title>人工（词汇）</title><link>https://example.org/a</link></item><item><title>报告</title><description>最新人工智能进展</description><link>https://example.org/b</link></item></channel></rss>`))
	if err != nil || len(rows) != 1 || rows[0].URL != "https://example.org/b" {
		t.Fatal(rows, err)
	}
}

func TestFetchSourcePagesAndFailures(t *testing.T) {
	status := 200
	client := &http.Client{Transport: searchTransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: status, Request: r, Body: io.NopCloser(strings.NewReader(strings.Repeat("正文", 7800) + "最后一行")), Header: http.Header{"Content-Type": {"text/plain"}}}, nil
	})}
	out, err := fetchPublicURL(t.Context(), client, "https://example.org/", 0)
	if err != nil || utf8.RuneCountInString(out) > toolOutputLimit || !strings.Contains(out, "续读 offset=") || strings.Contains(out, "最后一行") {
		t.Fatalf("first %.120s %v", out, err)
	}
	_, portion, _ := strings.Cut(out, "正文：\n")
	tail, err := fetchPublicURL(t.Context(), client, "https://example.org/", utf8.RuneCountInString(portion))
	if err != nil || !strings.HasSuffix(tail, "最后一行") || strings.Contains(tail, "续读 offset=") {
		t.Fatalf("second %.120s %v", tail, err)
	}
	status = 403
	out, _ = fetchPublicURL(t.Context(), client, "https://example.org/", 0)
	if !ToolResultRejected(out) || !strings.Contains(out, "403") {
		t.Fatal(out)
	}
}

// Check that a Chinese query reaches an actual public technical document,
// independent of other indexes or any model credentials.
func TestPublicSearchReadChineseSource(t *testing.T) {
	if os.Getenv("NBCO_TEST_PUBLIC_SEARCH") != "1" {
		t.Skip("public network opt-in")
	}
	q := searchInput{Query: "Python 教程", Limit: 8}
	if err := q.normalize(); err != nil {
		t.Fatal(err)
	}
	hits, err := q.execute(t.Context(), sharedPublicHTTPClient)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range hits {
		if hit.Site != "docs.python.org" || !strings.HasPrefix(hit.URL, "https://docs.python.org/zh-") {
			continue
		}
		out, err := fetchPublicURL(t.Context(), sharedPublicHTTPClient, hit.URL, 0)
		if err == nil && !ToolResultRejected(out) && strings.Contains(out, "Python") && strings.Contains(out, "教程") {
			t.Log(hit.Title, hit.URL)
			return
		}
	}
	t.Fatal("no matching public Python documentation could be read")
}

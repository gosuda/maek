package server

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

func TestInjectFloatScript(t *testing.T) {
	input := "<html><body><h1>Hello</h1></body></html>"
	got := string(InjectFloatScript([]byte(input), "abc123", "webapp"))
	want := `<script src="/_maek/float.js" data-id="abc123" data-alias="webapp" data-name="webapp" defer></script>`
	if !strings.Contains(got, want) {
		t.Fatalf("got %q, expected %q", got, want)
	}
}

func TestBuildResponseModifierGzip(t *testing.T) {
	originalHTML := "<html><body><h1>Gzipped Page</h1></body></html>"
	var buf bytes.Buffer
	gzWriter := gzip.NewWriter(&buf)
	_, _ = gzWriter.Write([]byte(originalHTML))
	_ = gzWriter.Close()
	resp := &http.Response{
		Header: http.Header{
			"Content-Type":            []string{"text/html; charset=utf-8"},
			"Content-Encoding":        []string{"gzip"},
			"Content-Security-Policy": []string{"default-src 'self'"},
		},
		Body: io.NopCloser(&buf),
	}
	if err := (proxyTarget{id: "k8x2p9", alias: "my-app"}).modifyResponse(resp); err != nil {
		t.Fatal(err)
	}
	if resp.Header.Get("Content-Encoding") != "" || resp.Header.Get("Content-Security-Policy") != "" {
		t.Fatal("expected modified response headers to be stripped")
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `data-alias="my-app"`) {
		t.Fatalf("alias metadata not injected: %s", body)
	}
}

func TestBuildResponseModifierNonHTML(t *testing.T) {
	const payload = `{"status":"ok"}`
	resp := &http.Response{Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(payload))}
	if err := (proxyTarget{id: "id", alias: "alias"}).modifyResponse(resp); err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != payload {
		t.Fatalf("got %q", body)
	}
}

func TestBuildResponseModifierRootNoCache(t *testing.T) {
	newResp := func(path string) *http.Response {
		return &http.Response{
			Header:  http.Header{"Content-Type": []string{"text/html"}, "Cache-Control": []string{"public, max-age=3600"}},
			Body:    io.NopCloser(strings.NewReader("<html><body>ok</body></html>")),
			Request: &http.Request{URL: &url.URL{Path: path}},
		}
	}
	root := newResp("/")
	if err := (proxyTarget{id: "id", alias: "alias"}).modifyResponse(root); err != nil {
		t.Fatal(err)
	}
	if got := root.Header.Get("Cache-Control"); got != "no-cache, no-store, must-revalidate" {
		t.Fatalf("root Cache-Control=%q", got)
	}
	sub := newResp("/assets/app.js")
	if err := (proxyTarget{id: "id", alias: "alias"}).modifyResponse(sub); err != nil {
		t.Fatal(err)
	}
	if got := sub.Header.Get("Cache-Control"); got != "public, max-age=3600" {
		t.Fatalf("subpath Cache-Control=%q", got)
	}
}

func TestBuildResponseModifierNoWidgetPreservesGzip(t *testing.T) {
	originalHTML := "<html><head><meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'self'\"></head><body><h1>No Widget</h1></body></html>"
	var buf bytes.Buffer
	gzWriter := gzip.NewWriter(&buf)
	_, _ = gzWriter.Write([]byte(originalHTML))
	_ = gzWriter.Close()
	gzipped := append([]byte(nil), buf.Bytes()...)
	contentLength := strconv.Itoa(len(gzipped))
	resp := &http.Response{
		Header: http.Header{
			"Content-Type":            []string{"text/html; charset=utf-8"},
			"Content-Encoding":        []string{"gzip"},
			"Content-Security-Policy": []string{"default-src 'self'"},
			"Etag":                    []string{`"abc"`},
			"Content-Length":          []string{contentLength},
			"Cache-Control":           []string{"public, max-age=3600"},
			"Set-Cookie":              []string{"session=1; Domain=example.com; Secure; Path=/"},
		},
		Body:          io.NopCloser(bytes.NewReader(gzipped)),
		ContentLength: int64(len(gzipped)),
		Request:       &http.Request{URL: &url.URL{Path: "/"}},
	}
	if err := (proxyTarget{id: "id", alias: "alias", noWidget: true}).modifyResponse(resp); err != nil {
		t.Fatal(err)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-cache, no-store, must-revalidate" {
		t.Fatalf("root Cache-Control=%q", got)
	}
	if got := resp.Header.Get("Set-Cookie"); got != "session=1; Path=/" {
		t.Fatalf("Set-Cookie=%q", got)
	}
	if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding=%q", got)
	}
	if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'self'" {
		t.Fatalf("Content-Security-Policy=%q", got)
	}
	if got := resp.Header.Get("Etag"); got != `"abc"` {
		t.Fatalf("Etag=%q", got)
	}
	if got := resp.Header.Get("Content-Length"); got != contentLength {
		t.Fatalf("Content-Length header=%q, want %q", got, contentLength)
	}
	if resp.ContentLength != int64(len(gzipped)) {
		t.Fatalf("ContentLength=%d, want %d", resp.ContentLength, len(gzipped))
	}
	body, _ := io.ReadAll(resp.Body)
	if !bytes.Equal(body, gzipped) {
		t.Fatalf("body bytes changed: got %q, want %q", body, gzipped)
	}
	gzReader, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	decompressed, _ := io.ReadAll(gzReader)
	_ = gzReader.Close()
	if string(decompressed) != originalHTML {
		t.Fatalf("decompressed=%q, want %q", decompressed, originalHTML)
	}
	if strings.Contains(string(decompressed), "float.js") {
		t.Fatalf("unexpected float.js injection: %s", decompressed)
	}
}

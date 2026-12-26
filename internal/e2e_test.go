package internal_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gosuda/maek/internal/agent"
	"github.com/gosuda/maek/internal/protocol"
	"github.com/gosuda/maek/internal/server"
)

func newTarget(t *testing.T, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(body))
	}))
}

func waitForServices(t *testing.T, srv *server.Server, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(srv.Registry().List()) == n {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("got %d services, want %d", len(srv.Registry().List()), n)
}

func routedGET(t *testing.T, baseURL, serviceKey string) string {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(protocol.HeaderService, serviceKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("route %q returned %d: %s", serviceKey, resp.StatusCode, body)
	}
	return string(body)
}

func TestE2E_MultiServiceSessionAndAliasRouting(t *testing.T) {
	targetA := newTarget(t, "target-a")
	defer targetA.Close()
	targetB := newTarget(t, "target-b")
	defer targetB.Close()

	srv := server.NewServer(server.Config{Addr: ":0"})
	master := httptest.NewServer(srv.Handler())
	defer master.Close()

	ag, err := agent.NewAgent(agent.Config{
		ServerURL: master.URL,
		Services: []agent.ServiceConfig{
			{Alias: "shared", Target: targetA.URL},
			{Alias: "shared", Target: targetB.URL},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ag.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})

	waitForServices(t, srv, 2)
	services := srv.Registry().List()
	if services[0].ID != "shared" || services[1].ID != "shared-2" {
		t.Fatalf("unexpected alias-derived IDs: %+v", services)
	}
	if got := routedGET(t, master.URL, "shared"); got != "target-a" {
		t.Fatalf("shared routed to %q", got)
	}
	if got := routedGET(t, master.URL, "shared-2"); got != "target-b" {
		t.Fatalf("shared-2 routed to %q", got)
	}

	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(srv.Registry().List()) != 0 {
		time.Sleep(25 * time.Millisecond)
	}
	if got := len(srv.Registry().List()); got != 0 {
		t.Fatalf("got %d services after disconnect", got)
	}
}

func newHTMLTarget(t *testing.T, marker string) *httptest.Server {
	t.Helper()
	body := `<html><head><meta http-equiv="Content-Security-Policy" content="default-src 'self'"></head><body><h1>` + marker + `</h1></body></html>`
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Security-Policy", "default-src 'self'")
		w.Header().Set("Etag", `"`+marker+`"`)
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			_, _ = gz.Write([]byte(body))
			_ = gz.Close()
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(buf.Bytes())
			return
		}
		_, _ = w.Write([]byte(body))
	}))
}

func routedGETGzip(t *testing.T, client *http.Client, baseURL, serviceKey string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, baseURL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set(protocol.HeaderService, serviceKey)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("route %q returned %d: %s", serviceKey, resp.StatusCode, body)
	}
	return resp, body
}

func TestE2E_NoWidgetPerServicePreservesGzip(t *testing.T) {
	targetOn := newHTMLTarget(t, "widget-on")
	defer targetOn.Close()
	targetOff := newHTMLTarget(t, "widget-off")
	defer targetOff.Close()

	srv := server.NewServer(server.Config{Addr: ":0"})
	master := httptest.NewServer(srv.Handler())
	defer master.Close()

	ag, err := agent.NewAgent(agent.Config{
		ServerURL: master.URL,
		Services: []agent.ServiceConfig{
			{Alias: "widget-on", Target: targetOn.URL, NoWidget: false},
			{Alias: "widget-off", Target: targetOff.URL, NoWidget: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ag.Run(ctx) }()
	agentDone := false
	t.Cleanup(func() {
		cancel()
		if agentDone {
			return
		}
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})

	waitForServices(t, srv, 2)

	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: 1}}

	gunzip := func(raw []byte) string {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("gunzip response: %v", err)
		}
		defer zr.Close()
		out, err := io.ReadAll(zr)
		if err != nil {
			t.Fatalf("read gunzipped response: %v", err)
		}
		return string(out)
	}

	wantOff := `<html><head><meta http-equiv="Content-Security-Policy" content="default-src 'self'"></head><body><h1>widget-off</h1></body></html>`

	assertWidgetOff := func(resp *http.Response, raw []byte) {
		if got := resp.Header.Get("Content-Encoding"); got != "gzip" {
			t.Fatalf("widget-off Content-Encoding = %q, want %q", got, "gzip")
		}
		if got := resp.Header.Get("Content-Security-Policy"); got != "default-src 'self'" {
			t.Fatalf("widget-off Content-Security-Policy = %q, want %q", got, "default-src 'self'")
		}
		if got := resp.Header.Get("Etag"); got != `"widget-off"` {
			t.Fatalf("widget-off Etag = %q, want %q", got, `"widget-off"`)
		}
		body := gunzip(raw)
		if body != wantOff {
			t.Fatalf("widget-off body = %q, want %q", body, wantOff)
		}
		if strings.Contains(body, "float.js") {
			t.Fatalf("widget-off body contains float.js: %q", body)
		}
	}

	respOff, rawOff := routedGETGzip(t, client, master.URL, "widget-off")
	assertWidgetOff(respOff, rawOff)

	respOn, rawOn := routedGETGzip(t, client, master.URL, "widget-on")
	bodyOn := string(rawOn)
	if !strings.Contains(bodyOn, "widget-on") {
		t.Fatalf("widget-on body does not contain widget-on: %q", bodyOn)
	}
	if !strings.Contains(bodyOn, "float.js") {
		t.Fatalf("widget-on body does not contain float.js: %q", bodyOn)
	}
	if !strings.Contains(bodyOn, `data-alias="widget-on"`) {
		t.Fatalf("widget-on body does not contain data-alias=\"widget-on\": %q", bodyOn)
	}
	if strings.Contains(bodyOn, "widget-off") {
		t.Fatalf("widget-on body contains widget-off: %q", bodyOn)
	}
	if got := respOn.Header.Get("Content-Encoding"); got != "" {
		t.Fatalf("widget-on Content-Encoding = %q, want stripped", got)
	}
	if got := respOn.Header.Get("Content-Security-Policy"); got != "" {
		t.Fatalf("widget-on Content-Security-Policy = %q, want stripped", got)
	}

	respOffAgain, rawOffAgain := routedGETGzip(t, client, master.URL, "widget-off")
	assertWidgetOff(respOffAgain, rawOffAgain)

	cancel()
	select {
	case <-done:
		agentDone = true
	case <-time.After(3 * time.Second):
		t.Fatal("agent did not stop within 3 seconds")
	}
}

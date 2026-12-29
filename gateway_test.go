package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestOrigin(t *testing.T) {
	for _, origin := range []string{defaultOrigin, "http://localhost:5173", "http://127.0.0.1:8080"} {
		if !validOrigin(origin) {
			t.Errorf("origin rejected: %s", origin)
		}
	}
	for _, origin := range []string{"*", "", "null", "http://example.org", "https://*.example.org", "https://demo.example.org/", "https://a@example.org", "https://demo.example.org?x"} {
		if validOrigin(origin) {
			t.Errorf("origin allowed: %s", origin)
		}
	}
}

func TestReadOnly(t *testing.T) {
	g := newGateway(defaultOrigin)
	for _, tc := range []struct {
		method, path, origin string
		status               int
	}{
		{"GET", "/healthz/live", "", 200},
		{"GET", "/healthz/ready", "", 503},
		{"GET", "/edge/stats", "https://other.example.org", 403},
		{"GET", "/relay/alerts/stream", "", 403},
		{"GET", "/edge/tags/stream", defaultOrigin, 400},
		{"GET", "/edge/configs/raw", defaultOrigin, 404},
		{"GET", "/edge/logs", defaultOrigin, 400},
		{"GET", "/edge/write/history", defaultOrigin, 404},
		{"GET", "/relay/metrics", defaultOrigin, 404},
		{"GET", "/other/stats", defaultOrigin, 404},
		{"GET", "/edge/tags/snapshot?driver=other", defaultOrigin, 404},
		{"GET", "/relay/memory?interval=1ms", defaultOrigin, 404},
		{"GET", "/relay/traffic?interval=5s&interval=1s", defaultOrigin, 404},
		{"POST", "/edge/write", defaultOrigin, 405},
		{"POST", "/relay/alerts/ack", defaultOrigin, 405},
		{"PUT", "/edge/configs", defaultOrigin, 405},
		{"DELETE", "/edge/drivers/plc", defaultOrigin, 405},
		{"PATCH", "/relay/rules/disable", defaultOrigin, 405},
		{"OPTIONS", "/edge/stats", defaultOrigin, 204},
		{"OPTIONS", "/relay/configs", defaultOrigin, 404},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.method == "OPTIONS" {
			r.Header.Set("Access-Control-Request-Method", "GET")
		}
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != tc.status || (w.Header().Get("Access-Control-Allow-Origin") == defaultOrigin) != (tc.origin == defaultOrigin) {
			t.Errorf("%s %s: status %d, CORS %q", tc.method, tc.path, w.Code, w.Header().Get("Access-Control-Allow-Origin"))
		}
	}
}

func TestStationBoundary(t *testing.T) {
	g := newGateway(defaultOrigin)
	s := g.stations["edge"]
	if s.secret == g.stations["relay"].secret || s.secret == "" {
		t.Fatal("stations need different ephemeral secrets")
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+s.secret || r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-For") != "" {
			t.Error("incorrect request headers")
		}
		w.Header().Set("Set-Cookie", "internal=local")
		switch r.URL.Path {
		case "/drivers":
			io.WriteString(w, `{"drivers":[{"name":"plc","can_write":true,"write_revision":"internal"}]}`)
		case "/version":
			http.Redirect(w, r, "/stats", 302)
		case "/stats":
			http.Error(w, "internal", 500)
		case "/healthz/ready":
			io.WriteString(w, `{"status":"ready"}`)
		case "/tags/snapshot":
			io.WriteString(w, `{"complete":true,"points":[{"tag":"counter","quality":0},{"tag":"temperature","is_stale":true,"quality":0}]}`)
		default:
			t.Errorf("unexpected upstream route: %s", r.URL)
		}
	}))
	defer backend.Close()
	s.base = backend.URL
	g.stations["edge"] = s
	if s.ready(t.Context()) {
		t.Fatal("stale points passed readiness")
	}
	for path, code := range map[string]int{"/edge/drivers": 200, "/edge/version": 503, "/edge/stats": 503} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Cookie", "client=demo")
		r.Header.Set("Authorization", "Bearer demo")
		r.Header.Set("X-Forwarded-For", "client")
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		body := w.Body.String()
		if w.Code != code || strings.Contains(body, "internal") || w.Header().Get("Set-Cookie") != "" {
			t.Errorf("incorrect response to %s", path)
		}
		if path == "/edge/drivers" && !strings.Contains(body, `"can_write":false`) {
			t.Error("writable driver exposed")
		}
	}
}

func TestReadStream(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	g := newGateway(defaultOrigin)
	s := g.stations["relay"]
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+s.secret || r.URL.RequestURI() != "/traffic?interval=2s&mode=totals" {
			t.Error("incorrect stream handshake")
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer c.CloseNow()
		if err := c.Write(ctx, websocket.MessageText, []byte(`{"read":4}`)); err != nil {
			t.Error(err)
		}
	}))
	defer backend.Close()
	s.base = backend.URL
	g.stations["relay"] = s
	server := httptest.NewServer(g)
	defer server.Close()
	for _, origin := range []string{"https://different.example.org", defaultOrigin} {
		c, resp, err := websocket.Dial(ctx, server.URL+"/relay/traffic?interval=2s&mode=totals", &websocket.DialOptions{
			HTTPHeader: http.Header{"Origin": {origin}}, Subprotocols: []string{"corec.v1"},
		})
		if origin != defaultOrigin {
			if err == nil || resp == nil || resp.StatusCode != 403 {
				t.Fatal("expected rejection of other origin")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		_, data, err := c.Read(ctx)
		if err != nil || c.Subprotocol() != "corec.v1" || string(data) != `{"read":4}` || strings.Contains(fmt.Sprint(resp.Header), s.secret) {
			t.Fatalf("unexpected stream response: %v", err)
		}
	}
}

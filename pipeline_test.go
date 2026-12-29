package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Run against the published port of the real container, never the child APIs.
func TestPipeline(t *testing.T) {
	base := strings.TrimRight(os.Getenv("DEMO_URL"), "/")
	if base == "" {
		t.Skip("set DEMO_URL to run the container smoke test")
	}
	origin := os.Getenv("DASHBOARD_ORIGIN")
	if origin == "" {
		origin = defaultOrigin
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 4 * time.Second}
	get := func(path string, value any) bool {
		r, err := http.NewRequestWithContext(ctx, "GET", base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Origin", origin)
		res, err := client.Do(r)
		if err != nil {
			return false
		}
		defer res.Body.Close()
		return res.StatusCode == 200 && res.Header.Get("Access-Control-Allow-Origin") == origin && json.NewDecoder(res.Body).Decode(value) == nil
	}
	var health struct{ Status string }
	deadline := time.Now().Add(25 * time.Second)
	for !get("/healthz/ready", &health) || health.Status != "ready" {
		if time.Now().After(deadline) {
			t.Fatal("demo did not become ready with the configured origin")
		}
		time.Sleep(500 * time.Millisecond)
	}
	open := func(path string) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, base+path, &websocket.DialOptions{
			HTTPHeader: http.Header{"Origin": {origin}}, Subprotocols: []string{"corec.v1"},
		})
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		t.Cleanup(func() { c.CloseNow() })
		if c.Subprotocol() != "corec.v1" {
			t.Fatalf("%s: missing subprotocol", path)
		}
		return c
	}
	alerts := open("/relay/alerts/stream")
	streams := map[string]*websocket.Conn{}
	for _, role := range []string{"edge", "relay"} {
		for _, route := range []string{"/", "/healthz/ready", "/stats", "/drivers", "/transports", "/rules", "/alerts", "/write/failed"} {
			if !get("/"+role+route, new(map[string]any)) {
				t.Fatalf("monitor endpoint failed: /%s%s", role, route)
			}
		}
		var snapshot struct {
			Complete bool
			Points   []struct {
				Tag     string
				Quality int
				Stale   bool `json:"is_stale"`
			}
		}
		if !get("/"+role+"/tags/snapshot?driver=plc", &snapshot) || !snapshot.Complete || len(snapshot.Points) != 2 {
			t.Fatalf("%s: incomplete snapshot", role)
		}
		for _, p := range snapshot.Points {
			if p.Quality != 0 || p.Stale {
				t.Fatalf("%s: unhealthy %s", role, p.Tag)
			}
		}
		streams[role] = open("/" + role + "/tags/stream?driver=plc")
	}
	for _, path := range []string{"/edge/traffic?interval=1s", "/relay/memory?interval=1s", "/edge/logs"} {
		c := open(path)
		var frame map[string]any
		if err := wsjson.Read(ctx, c, &frame); err != nil || len(frame) == 0 {
			t.Fatalf("%s: no chart or status frame: %v", path, err)
		}
		c.CloseNow()
	}
	type sample struct {
		Tag, Timestamp string
		Value          float64
	}
	// Match actual samples across the MQTT hop, not just two moving counters.
	edge := make(map[sample]bool)
	matches := make(map[string]map[float64]bool)
	for _, role := range []string{"edge", "relay"} {
		for range 12 {
			var p sample
			if err := wsjson.Read(ctx, streams[role], &p); err != nil {
				t.Fatalf("%s: %v", role, err)
			}
			if role == "edge" {
				edge[p] = true
			} else if edge[p] {
				if matches[p.Tag] == nil {
					matches[p.Tag] = make(map[float64]bool)
				}
				matches[p.Tag][p.Value] = true
			}
		}
	}
	for _, tag := range []string{"counter", "temperature"} {
		if len(matches[tag]) < 3 {
			t.Fatalf("%s: no matching dynamic samples", tag)
		}
		t.Logf("%s: matched %d distinct values and timestamps", tag, len(matches[tag]))
	}
	var fired, cleared bool
	for !fired || !cleared {
		var event struct{ Type string }
		if err := wsjson.Read(ctx, alerts, &event); err != nil {
			t.Fatalf("relay alert cycle incomplete: %v", err)
		}
		if event.Type == "fired" {
			fired = true
		}
		if fired && event.Type == "cleared" {
			cleared = true
		}
	}
	t.Log("relay: fired → cleared")
}

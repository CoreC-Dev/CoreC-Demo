package main

import (
	"context"
	"encoding/json"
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
		default:
			t.Errorf("unexpected upstream route: %s", r.URL)
		}
	}))
	defer backend.Close()
	s.base = backend.URL
	g.stations["edge"] = s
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

func TestDriverQueries(t *testing.T) {
	for _, path := range []string{"/tags/snapshot", "/tags/stream"} {
		stream := path == "/tags/stream"
		for _, driver := range []string{"", "plc", "filtered", "plant", "inspection", "radio", "derived"} {
			raw := ""
			if driver != "" {
				raw = "driver=" + driver
			}
			if gotStream, allowed := publicRoute(path, raw); !allowed || gotStream != stream {
				t.Errorf("%s?%s: stream=%t allowed=%t", path, raw, gotStream, allowed)
			}
		}
		for _, raw := range []string{
			"driver=other", "driver=", "driver", "driver=PLC", "driver=plc&driver=plc", "driver=plc&driver=plant",
			"driver=plc&%64river=radio", "driver=plc&url=http://127.0.0.1:9090", "url=http://example.org",
			"driver=plc&tag=counter", "driver=plc&prefix=x", "driver=plc&limit=1", "driver=plc&device=x",
			"driver=plc&interval=1s", "driver=plc&mode=totals", "driver=plc&x=", "driver=plc&=x",
			"driver=plc;url=x", "driver=%zz", "driver=plc%00", "driver=plc+", "driver=plc%26url%3Dx",
		} {
			if _, allowed := publicRoute(path, raw); allowed {
				t.Errorf("allowed %s?%s", path, raw)
			}
			// Invalid queries must be rejected at the actual gateway too,
			// without reaching even a valid station or opening an upstream WS.
			for _, role := range []string{"edge", "relay"} {
				g := newGateway(defaultOrigin)
				g.stations = map[string]station{role: {base: "://must-not-be-used"}}
				r := httptest.NewRequest(http.MethodGet, "/"+role+path+"?"+raw, nil)
				r.Header.Set("Origin", defaultOrigin)
				r.Header.Set("Upgrade", "websocket")
				w := httptest.NewRecorder()
				g.ServeHTTP(w, r)
				if w.Code != http.StatusNotFound {
					t.Errorf("/%s%s?%s: status %d", role, path, raw, w.Code)
				}
			}
		}
	}
}

func TestStationReady(t *testing.T) {
	required := map[string]string{
		"plc//counter": "uint16", "plc//temperature": "float32", "plant//air_pressure": "float32",
		"inspection//inspection_station_id": "string", "radio/warehouse-01/temperature_c": "float64",
		"radio/warehouse-01/humidity_pct": "float64", "derived//cooling_delta_c": "float64", "plc//temperature_f": "float32",
	}
	fixture := func() pipelineSnapshot {
		s := pipelineSnapshot{Complete: true}
		add := func(key, kind string) {
			parts, good := strings.Split(key, "/"), 0
			s.Points = append(s.Points, pipelinePoint{
				Driver: parts[0], Device: parts[1], Tag: parts[2], Type: kind,
				Quality: &good, Timestamp: time.Now().UTC(), Value: json.RawMessage(pipelineTypeValues[kind]),
			})
		}
		for key, kind := range required {
			add(key, kind)
		}
		// Independent witnesses keep all 13 types present when a required
		// source is mutated, so failure cannot be attributed to missing types.
		for kind := range pipelineTypeValues {
			add("types//"+kind, kind)
		}
		return s
	}
	probe := func(t *testing.T, healthCode, snapshotCode int, body string, wantEdge, wantRelay bool) {
		t.Helper()
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer readiness-test" {
				t.Error("unexpected readiness request")
			}
			switch r.URL.Path {
			case "/healthz/ready":
				w.WriteHeader(healthCode)
				io.WriteString(w, `{"status":"ready"}`)
			case "/tags/snapshot":
				w.WriteHeader(snapshotCode)
				io.WriteString(w, body)
			default:
				t.Errorf("unexpected readiness path %s", r.URL.Path)
			}
		}))
		defer backend.Close()
		for _, requireHTTP := range []bool{false, true} {
			want := wantEdge
			if requireHTTP {
				want = wantRelay
			}
			if got := (station{base: backend.URL, secret: "readiness-test", requireHTTP: requireHTTP}).ready(t.Context()); got != want {
				t.Errorf("requireHTTP=%t: ready=%t, want %t", requireHTTP, got, want)
			}
		}
	}
	check := func(t *testing.T, s pipelineSnapshot, wantEdge, wantRelay bool) {
		t.Helper()
		body, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		probe(t, 200, 200, string(body), wantEdge, wantRelay)
	}
	t.Run("complete-positive", func(t *testing.T) { check(t, fixture(), true, true) })
	mutations := map[string]func(*pipelinePoint){
		"missing":      func(p *pipelinePoint) { *p = pipelinePoint{} },
		"wrong-driver": func(p *pipelinePoint) { p.Driver = "unrelated" },
		"wrong-device": func(p *pipelinePoint) { p.Device += "-wrong" },
		"wrong-tag":    func(p *pipelinePoint) { p.Tag += "-wrong" },
		"wrong-type":   func(p *pipelinePoint) { p.Type = "bytes" },
		"stale":        func(p *pipelinePoint) { p.Stale = true },
		"zero-time":    func(p *pipelinePoint) { p.Timestamp = time.Time{} },
		"old-time":     func(p *pipelinePoint) { p.Timestamp = time.Now().Add(-11 * time.Second) },
		"future-time":  func(p *pipelinePoint) { p.Timestamp = time.Now().Add(6 * time.Second) },
		"no-value":     func(p *pipelinePoint) { p.Value = nil },
		"null":         func(p *pipelinePoint) { p.Value = json.RawMessage(`null`) },
		"no-quality":   func(p *pipelinePoint) { p.Quality = nil },
		"bad-quality":  func(p *pipelinePoint) { bad := 1; p.Quality = &bad },
		"uncertain":    func(p *pipelinePoint) { uncertain := 2; p.Quality = &uncertain },
	}
	for key := range required {
		t.Run(key, func(t *testing.T) {
			for name, mutate := range mutations {
				t.Run(name, func(t *testing.T) {
					s := fixture()
					for i := range s.Points {
						if s.Points[i].key() == key {
							mutate(&s.Points[i])
						}
					}
					// Edge doesn't require the renamed HTTP-only point; relay
					// must fail closed even when MQTT's original remains good.
					check(t, s, key == "plc//temperature_f", false)
				})
			}
		})
	}
	for kind := range pipelineTypeValues {
		t.Run("missing-type/"+kind, func(t *testing.T) {
			s := fixture()
			for i := range s.Points {
				if s.Points[i].Type == kind {
					s.Points[i].Value = json.RawMessage(`null`)
				}
			}
			check(t, s, false, false)
		})
	}
	t.Run("unhealthy-type-witness", func(t *testing.T) {
		for name, mutate := range mutations {
			if name == "wrong-driver" || name == "wrong-device" || name == "wrong-tag" || name == "wrong-type" {
				continue // Type coverage is deliberately independent of identity.
			}
			t.Run(name, func(t *testing.T) {
				s := fixture()
				for i := range s.Points {
					if s.Points[i].Type == "bytes" {
						mutate(&s.Points[i])
					}
				}
				check(t, s, false, false)
			})
		}
	})
	t.Run("unrelated-bad-point-does-not-block", func(t *testing.T) {
		s := fixture()
		s.Points = append(s.Points, pipelinePoint{Driver: "plant", Tag: "motor_current"})
		check(t, s, true, true)
	})
	valid, err := json.Marshal(fixture())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, body       string
		health, snapshot int
	}{
		{"health-failed", string(valid), 503, 200},
		{"snapshot-failed", string(valid), 200, 503},
		{"malformed", `{`, 200, 200},
		{"wrong-shape", `{"complete":true,"points":{}}`, 200, 200},
		{"empty", `{"complete":true,"points":[]}`, 200, 200},
		{"no-complete", `{"points":[]}`, 200, 200},
	} {
		t.Run(tc.name, func(t *testing.T) { probe(t, tc.health, tc.snapshot, tc.body, false, false) })
	}
	t.Run("incomplete-with-all-points", func(t *testing.T) {
		s := fixture()
		s.Complete = false
		check(t, s, false, false)
	})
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

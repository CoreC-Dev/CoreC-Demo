package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"golang.org/x/time/rate"
)

// Only the two local processes started by this program are upstreams. Never
// forward a browser request, header set, body, or redirect to another server.
type station struct {
	base        string
	secret      string
	requireHTTP bool
}

type gateway struct {
	origin     string
	stations   map[string]station
	requests   *rate.Limiter
	streams    chan struct{}
	redactions []string // Extra secrets discovered in a configuration document.
	ready      atomic.Bool
}

func newGateway(origin string) *gateway {
	return &gateway{
		origin: origin,
		stations: map[string]station{
			"edge":  {"http://127.0.0.1:9090", rand.Text(), false},
			"relay": {"http://127.0.0.1:9091", rand.Text(), true},
		},
		requests: rate.NewLimiter(40, 80),
		streams:  make(chan struct{}, 48),
	}
}

var localClient = &http.Client{
	Transport:     &http.Transport{MaxConnsPerHost: 64, IdleConnTimeout: 30 * time.Second},
	Timeout:       3 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type stationHTTPError struct {
	status int
	body   []byte
}

func (e *stationHTTPError) Error() string { return "station read failed" }

func (s station) read(ctx context.Context, path, accept string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.secret)
	if accept == "application/json; profile=corec-point-list" {
		req.Header.Set("Accept", accept)
	}
	res, err := localClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	const limit = 512 << 10
	data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || len(data) > limit {
		return nil, errors.New("station unavailable")
	}
	if res.StatusCode != http.StatusOK {
		return nil, &stationHTTPError{status: res.StatusCode, body: data}
	}
	return data, nil
}

func (s station) get(ctx context.Context, path, accept string) ([]byte, error) {
	data, err := s.read(ctx, path, accept)
	if err != nil {
		return nil, err
	}
	if !json.Valid(data) {
		return nil, errors.New("station unavailable")
	}
	// Don't send hundreds of old alarm transitions on each dashboard poll.
	switch path {
	case "/alerts":
		var result struct {
			Alerts  json.RawMessage   `json:"alerts"`
			Active  int               `json:"active_count"`
			Acked   int               `json:"acked_count"`
			History []json.RawMessage `json:"history"`
		}
		if err := json.Unmarshal(data, &result); err != nil {
			return nil, err
		}
		result.History = result.History[:min(20, len(result.History))]
		return json.Marshal(result)
	}
	return data, nil
}

// Cache expensive readiness checks independently of incoming public requests.
func (g *gateway) monitor(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		probe, cancel := context.WithTimeout(ctx, 2*time.Second)
		g.ready.Store(g.stations["edge"].ready(probe) && g.stations["relay"].ready(probe))
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Broker connectivity alone doesn't imply that the relay is receiving data.
func (s station) ready(ctx context.Context) bool {
	if _, err := s.get(ctx, "/healthz/ready", ""); err != nil {
		return false
	}
	data, err := s.get(ctx, "/tags/snapshot", "")
	var snap struct {
		Complete bool `json:"complete"`
		Points   []struct {
			Driver, Device, Tag, Type string
			Quality                   *int            `json:"quality"`
			Stale                     bool            `json:"is_stale"`
			Timestamp                 time.Time       `json:"timestamp"`
			Value                     json.RawMessage `json:"value"`
		} `json:"points"`
	}
	if err != nil || json.Unmarshal(data, &snap) != nil || !snap.Complete {
		return false
	}
	seen, types := make(map[string]string), make(map[string]bool)
	for _, p := range snap.Points {
		if p.Quality == nil || *p.Quality != 0 || p.Stale || p.Timestamp.IsZero() || time.Since(p.Timestamp) > 10*time.Second || time.Until(p.Timestamp) > 5*time.Second || len(p.Value) == 0 || string(p.Value) == "null" {
			continue
		}
		seen[p.Driver+"/"+p.Device+"/"+p.Tag] = p.Type
		types[p.Type] = true
	}
	for key, kind := range map[string]string{
		"plc//counter": "uint16", "plc//temperature": "float32",
		"plant//air_pressure": "float32", "inspection//inspection_station_id": "string",
		"radio/warehouse-01/temperature_c": "float64", "radio/warehouse-01/humidity_pct": "float64",
		"derived//cooling_delta_c": "float64",
	} {
		if seen[key] != kind {
			return false
		}
	}
	for _, kind := range []string{"bool", "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64", "float32", "float64", "string", "bytes"} {
		if !types[kind] {
			return false
		}
	}
	return !s.requireHTTP || seen["plc//temperature_f"] == "float32"
}

func (g *gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Vary", "Origin")
	origin := r.Header.Get("Origin")
	if origins := r.Header.Values("Origin"); len(origins) > 1 || (len(origins) == 1 && origin != g.origin) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
	if r.Method != http.MethodGet && r.Method != http.MethodOptions {
		w.Header().Set("Allow", "GET, OPTIONS")
		http.Error(w, "read-only demo", http.StatusMethodNotAllowed)
		return
	}
	if r.ContentLength != 0 || r.URL.RawPath != "" || len(r.URL.RawQuery) > 2048 {
		http.Error(w, "invalid request", http.StatusBadRequest)
		return
	}
	if r.Method == http.MethodGet && r.URL.RawQuery == "" {
		switch r.URL.Path {
		case "/":
			jsonReply(w, 200, `{"service":"CoreC-Demo","read_only":true,"instances":["/edge","/relay"]}`)
			return
		case "/healthz/live":
			jsonReply(w, 200, `{"status":"alive"}`)
			return
		case "/healthz/ready":
			if !g.ready.Load() {
				jsonReply(w, 503, `{"status":"not_ready"}`)
				return
			}
			jsonReply(w, 200, `{"status":"ready"}`)
			return
		}
	}
	role, suffix, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	s, ok := g.stations[role]
	path := "/" + suffix
	stream, allowed := publicRoute(path, r.URL.RawQuery)
	if !ok || !allowed {
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodOptions {
		if origin == "" || r.Header.Get("Access-Control-Request-Method") != "GET" || stream {
			http.Error(w, "preflight denied", http.StatusForbidden)
			return
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET")
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		w.Header().Set("Access-Control-Max-Age", "600")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if !g.requests.Allow() {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "demo busy", http.StatusTooManyRequests)
		return
	}
	configRaw := path == "/configs/raw"
	if r.URL.RawQuery != "" && !configRaw {
		path += "?" + r.URL.RawQuery
	}
	if stream {
		g.stream(w, r, s, path)
		return
	}
	var data []byte
	var err error
	contentType := "application/json"
	switch {
	case configRaw:
		data, err = g.publicConfig(r.Context(), s)
		contentType = "application/yaml; charset=utf-8"
	case strings.HasPrefix(path, "/configs/backups/"):
		data, err = s.read(r.Context(), path, "")
		if err == nil {
			data, err = g.publicYAML(data, "")
		}
		contentType = "application/yaml; charset=utf-8"
	case path == "/metrics":
		data, err = g.publicMetrics(r.Context(), s)
		contentType = "text/plain; version=0.0.4; charset=utf-8"
	default:
		data, err = s.get(r.Context(), path, r.Header.Get("Accept"))
		if err == nil {
			data, err = g.projectReadJSON(path, data)
		}
	}
	if err != nil {
		g.readError(w, path, err)
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(http.StatusOK)
	w.Write(data)
}

func jsonReply(w http.ResponseWriter, status int, data string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	io.WriteString(w, data)
}

// The route, not the client's Upgrade header, selects the transport. Each
// route accepts only parameters used by the monitor, never an arbitrary URL.
func publicRoute(path, raw string) (stream, allowed bool) {
	switch path {
	case "/configs/raw":
		// Dashboard requests source=1, but this read-only demo always returns
		// the same redacted active view, without editor revisions/capabilities.
		return false, raw == "" || raw == "source=1"
	case "/", "/version", "/healthz/live", "/healthz/ready", "/stats", "/drivers", "/transports", "/rules", "/alerts", "/configs", "/configs/backups":
		return false, raw == ""
	case "/transports/radio-temperature", "/transports/radio-humidity", "/transports/mqtt-edge", "/transports/http-mes", "/transports/mqtt-relay", "/transports/http-receiver":
		// Status only; never widen this to transport tests or mutations.
		return false, raw == ""
	case "/tags/snapshot", "/tags/stream":
		if raw == "" {
			return path == "/tags/stream", true
		}
		query, err := url.ParseQuery(raw)
		if err != nil || len(query) != 1 || len(query["driver"]) != 1 {
			return path == "/tags/stream", false
		}
		switch query.Get("driver") {
		case "plc", "filtered", "plant", "inspection", "radio", "derived":
			return path == "/tags/stream", true
		}
		return path == "/tags/stream", false
	case "/alerts/stream", "/logs":
		return true, raw == ""
	case "/memory", "/traffic":
		query, err := url.ParseQuery(raw)
		if err != nil {
			return true, false
		}
		for key, values := range query {
			if len(values) != 1 {
				return true, false
			}
			switch key {
			case "interval":
				d, err := time.ParseDuration(values[0])
				if err != nil || d < time.Second || d > time.Minute {
					return true, false
				}
			case "mode":
				if path != "/traffic" || values[0] != "totals" {
					return true, false
				}
			default:
				return true, false
			}
		}
		return true, true
	default:
		return false, extraReadRoute(path, raw)
	}
}

func (g *gateway) stream(w http.ResponseWriter, r *http.Request, s station, path string) {
	if r.Header.Get("Origin") != g.origin {
		http.Error(w, "origin required", http.StatusForbidden)
		return
	}
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		http.Error(w, "WebSocket required", http.StatusBadRequest)
		return
	}
	select {
	case g.streams <- struct{}{}:
		defer func() { <-g.streams }()
	default:
		http.Error(w, "demo busy", http.StatusTooManyRequests)
		return
	}
	protocols := []string{"corec.v1"}
	options := &websocket.AcceptOptions{OriginPatterns: []string{g.origin}, Subprotocols: protocols}
	if path == "/logs" {
		// Dashboard always subscribes. Only send a gateway-generated notice;
		// this branch never opens a log subscription to a CoreC process.
		c, err := websocket.Accept(w, r, options)
		if err == nil {
			defer c.CloseNow()
			ctx, stop := context.WithTimeout(c.CloseRead(r.Context()), 30*time.Minute)
			defer stop()
			demoNotices(ctx, c)
		}
		return
	}
	up, _, err := websocket.Dial(r.Context(), s.base+path, &websocket.DialOptions{
		HTTPClient: localClient, Subprotocols: protocols,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + s.secret}},
	})
	if err != nil {
		http.Error(w, "stream unavailable", http.StatusServiceUnavailable)
		return
	}
	defer up.CloseNow()
	down, err := websocket.Accept(w, r, options)
	if err != nil {
		return
	}
	defer down.CloseNow()
	// No browser application frames travel to CoreC. Bound both idle slots
	// and the time a slow viewer can block the local data source.
	ctx, stop := context.WithTimeout(down.CloseRead(r.Context()), 30*time.Minute)
	defer stop()
	for {
		kind, data, err := up.Read(ctx)
		if err != nil || kind != websocket.MessageText || !json.Valid(data) {
			return
		}
		writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err = down.Write(writeCtx, kind, data)
		cancel()
		if err != nil {
			return
		}
	}
}

func demoNotices(ctx context.Context, c *websocket.Conn) {
	ticker := time.NewTicker(25 * time.Second)
	defer ticker.Stop()
	for {
		send, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := wsjson.Write(send, c, map[string]any{
			"level": 0, "type": "CoreC-Demo", "timestamp": time.Now().UTC(),
			"payload": "Read-only demo: internal logs are not shared.",
		})
		cancel()
		if err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

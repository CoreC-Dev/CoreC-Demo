package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

// The pinned CoreC exposes numeric corec_* families, not arbitrary log/debug
// text. Validate that contract before publishing the bounded Prometheus body.
var metricSample = regexp.MustCompile(`^corec_[a-zA-Z0-9_:]+(?:\{(?:[a-zA-Z_][a-zA-Z0-9_]*="(?:[^"\\\r\n]|\\[\\"n])*"(?:,[a-zA-Z_][a-zA-Z0-9_]*="(?:[^"\\\r\n]|\\[\\"n])*")*)?\})? (?:NaN|[+-]?Inf|[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)(?: [0-9]+)?$`)
var metricHeader = regexp.MustCompile(`^# (?:HELP corec_[a-zA-Z0-9_:]+ [^\r\n]*|TYPE corec_[a-zA-Z0-9_:]+ (?:counter|gauge|histogram|summary|untyped))$`)

func (g *gateway) publicMetrics(ctx context.Context, s station) ([]byte, error) {
	data, err := s.read(ctx, "/metrics", "")
	if err != nil {
		return nil, err
	}
	// Metric labels in this fixed demo are public component/route names. Scrub
	// both managed secrets too, without changing real counter/gauge values.
	text := string(data)
	for _, station := range g.stations {
		if station.secret != "" {
			text = strings.ReplaceAll(text, station.secret, redacted)
		}
	}
	samples := 0
	for _, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		if line == "" || metricHeader.MatchString(line) {
			continue
		}
		if !metricSample.MatchString(line) {
			return nil, errors.New("metrics unavailable")
		}
		samples++
	}
	if samples == 0 {
		return nil, errors.New("metrics unavailable")
	}
	return []byte(text), nil
}

func (g *gateway) readError(w http.ResponseWriter, path string, err error) {
	var upstream *stationHTTPError
	if errors.As(err, &upstream) {
		if upstream.status == http.StatusNotFound {
			jsonReply(w, http.StatusNotFound, `{"error":"resource not found on this station"}`)
			return
		}
		if path == "/healthz/ready" && upstream.status == http.StatusServiceUnavailable {
			// Preserve a real component-level degradation, not an adapter error.
			type component struct {
				Name      string `json:"name"`
				Connected *bool  `json:"connected"`
			}
			var health struct {
				Status     string `json:"status"`
				Reason     string `json:"reason"`
				Components *struct {
					Drivers    *[]component `json:"drivers"`
					Transports *[]component `json:"transports"`
				} `json:"components"`
			}
			valid := json.Unmarshal(upstream.body, &health) == nil && health.Status == "not_ready" && health.Reason != "" && health.Components != nil && health.Components.Drivers != nil && health.Components.Transports != nil
			if valid {
				for _, components := range [][]component{*health.Components.Drivers, *health.Components.Transports} {
					for _, component := range components {
						valid = valid && component.Name != "" && component.Connected != nil
					}
				}
			}
			if valid {
				if data, redactErr := g.projectReadJSON(path, upstream.body); redactErr == nil {
					jsonReply(w, http.StatusServiceUnavailable, string(data))
					return
				}
			}
		}
	}
	if path == "/healthz/ready" {
		jsonReply(w, http.StatusServiceUnavailable, `{"status":"not_ready","reason":"station read unavailable; component state is unknown","components":{"drivers":[],"transports":[]}}`)
		return
	}
	// In particular, internal 401/403 are not browser authentication failures.
	// Do not expose an upstream parser message, credential, or response header.
	jsonReply(w, http.StatusServiceUnavailable, `{"status":"unavailable","reason":"station read unavailable"}`)
}

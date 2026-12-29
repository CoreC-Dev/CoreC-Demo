package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestReadMetricsTextContract(t *testing.T) {
	valid := "# HELP corec_reads_total Total reads\n# TYPE corec_reads_total counter\ncorec_reads_total 12345678901234567890\ncorec_read_latency_seconds_bucket{driver=\"plc\",le=\"+Inf\"} 7\ncorec_points_per_second 1.25e+02\ncorec_test{state=\"line\\nname\"} NaN\n"
	for _, role := range []string{"edge", "relay"} {
		t.Run(role, func(t *testing.T) {
			g := configurationNewTestGateway(t, func(selected string, w http.ResponseWriter, r *http.Request) {
				if selected != role || r.URL.RequestURI() != "/metrics" || r.Header.Get("Authorization") != "Bearer "+configurationSecret(role) {
					t.Error("metrics request target or server authorization mismatch")
				}
				w.Header().Set("ETag", "private-upstream-revision")
				w.Header().Set("Set-Cookie", "private=upstream")
				io.WriteString(w, valid)
			})
			w := configurationGET(g, role, "/metrics")
			configurationAssertResponse(t, g, w, http.StatusOK, "text/plain")
			if w.Body.String() != valid {
				t.Error("real metrics were replaced or counters changed")
			}
		})
	}
	for name, body := range map[string]string{
		"empty": "", "json": `{"status":"ready"}`, "html": "<script>private</script>",
		"unknown-family": "process_cpu_seconds_total 2\n", "bad-sample": "corec_reads_total no-number\n",
		"unterminated-label": "corec_reads_total{driver=\"plc} 5\n", "header-only": "# TYPE corec_reads_total counter\n",
		"oversize": strings.Repeat("x", (512<<10)+1),
	} {
		t.Run(name, func(t *testing.T) {
			g := configurationNewTestGateway(t, func(_ string, w http.ResponseWriter, _ *http.Request) { io.WriteString(w, body) })
			w := configurationGET(g, "edge", "/metrics")
			configurationAssertResponse(t, g, w, http.StatusServiceUnavailable, "")
			configurationAssertNoLeaks(t, w, "private")
		})
	}
}

func TestReadBackupUsesSelectedHistory(t *testing.T) {
	for _, role := range []string{"edge", "relay"} {
		t.Run(role, func(t *testing.T) {
			const path = "/configs/backups/1234567890123456789.yaml"
			const oldSecret = "synthetic-historical-api-secret-not-current"
			body := strings.ReplaceAll(configurationRuntimeYAML(role, 67, ""), configurationSecret(role), oldSecret)
			body += "historical-secret-alias: " + oldSecret + "\n"
			g := configurationNewTestGateway(t, func(selected string, w http.ResponseWriter, r *http.Request) {
				if selected != role || r.URL.RequestURI() != path {
					t.Error("backup read substituted current configuration or wrong history")
				}
				w.Header().Set("X-Backup-SHA256", "private-original-digest")
				io.WriteString(w, body)
			})
			w := configurationGET(g, role, path)
			configurationAssertResponse(t, g, w, http.StatusOK, "application/yaml")
			configurationAssertNoLeaks(t, w, oldSecret, "private-original-digest")
			if w.Header().Get("X-Backup-SHA256") != "" {
				t.Error("original backup restore proof was exposed")
			}
			document := configurationDecodeYAML(t, w.Body.Bytes())
			if document["historical-secret-alias"] != redacted {
				t.Error("historical API-secret aliases were not redacted")
			}
		})
	}
}

func TestReadActualNotFoundAndDegradation(t *testing.T) {
	for _, role := range []string{"edge", "relay"} {
		for _, tc := range []struct {
			name, path, body string
			upstream, want   int
		}{
			{"missing-transport", "/transports/mqtt-relay", `{"error":"transport not found"}`, 404, 404},
			{"missing-backup", "/configs/backups/1234567890123456789.yaml", `{"error":"config backup not found"}`, 404, 404},
			{"internal-auth-not-viewer-auth", "/stats", `{"error":"private internal authorization"}`, 401, 503},
			{"internal-permission-not-viewer-auth", "/stats", `{"error":"private internal permission"}`, 403, 503},
			{"server-failure", "/stats", `{"error":"private upstream details"}`, 500, 503},
			{"malformed-success", "/stats", "not-json-private", 200, 503},
			{"not-ready", "/healthz/ready", `{"status":"not_ready","reason":"broker offline","components":{"drivers":[{"name":"plc","connected":true}],"transports":[{"name":"mqtt-edge","connected":false}]}}`, 503, 503},
			{"bad-health-shape", "/healthz/ready", `{"status":"not_ready","reason":"private partial body","components":null}`, 503, 503},
		} {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				g := configurationNewTestGateway(t, func(selected string, w http.ResponseWriter, r *http.Request) {
					if selected != role || r.URL.RequestURI() != tc.path {
						t.Error("wrong read target")
					}
					w.WriteHeader(tc.upstream)
					fmt.Fprint(w, tc.body)
				})
				w := configurationGET(g, role, tc.path)
				configurationAssertResponse(t, g, w, tc.want, "application/json")
				configurationAssertNoLeaks(t, w, "private")
				if tc.name == "not-ready" {
					var before, after any
					json.Unmarshal([]byte(tc.body), &before)
					json.Unmarshal(w.Body.Bytes(), &after)
					left, _ := json.Marshal(before)
					right, _ := json.Marshal(after)
					if string(left) != string(right) {
						t.Error("real component-level degradation changed")
					}
				}
				if tc.path == "/healthz/ready" && !strings.Contains(w.Body.String(), `"components"`) {
					t.Error("not-ready response cannot be parsed by Dashboard")
				}
			})
		}
	}
}

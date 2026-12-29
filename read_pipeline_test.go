package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-yaml"
)

// Called by TestPipeline so the constrained final-image run also exercises the
// read contracts required outside the original overview/points/alerts pages.
func pipelineReadPages(t *testing.T, ctx context.Context, client *http.Client, base, origin string) {
	t.Helper()
	read := func(role, path, contentType string) []byte {
		t.Helper()
		url := base + "/" + role + path
		preflight, err := http.NewRequestWithContext(ctx, http.MethodOptions, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		preflight.Header.Set("Origin", origin)
		preflight.Header.Set("Access-Control-Request-Method", http.MethodGet)
		preflight.Header.Set("Access-Control-Request-Headers", "authorization")
		response, err := client.Do(preflight)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusNoContent || response.Header.Get("Access-Control-Allow-Origin") != origin || response.Header.Get("Access-Control-Allow-Methods") != "GET" {
			t.Fatalf("%s: read preflight status %d / headers %v", url, response.StatusCode, response.Header)
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Origin", origin)
		response, err = client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		data, err := io.ReadAll(io.LimitReader(response.Body, (512<<10)+1))
		if err != nil || len(data) > 512<<10 || response.StatusCode != http.StatusOK || response.Header.Get("Access-Control-Allow-Origin") != origin || !strings.HasPrefix(response.Header.Get("Content-Type"), contentType) {
			t.Fatalf("%s: read status %d / content-type %q / error %v", url, response.StatusCode, response.Header.Get("Content-Type"), err)
		}
		for _, header := range []string{"Set-Cookie", "ETag", "X-Config-Capabilities", "X-Backup-SHA256"} {
			if response.Header.Get(header) != "" {
				t.Fatalf("%s: private editor/authentication header exposed: %s", url, header)
			}
		}
		if contentType == "application/json" && !json.Valid(data) {
			t.Fatalf("%s: malformed JSON", url)
		}
		return data
	}
	for _, role := range []string{"edge", "relay"} {
		for _, path := range []string{
			"/drivers/paused", "/write/failed?source=engine", "/write/failed?source=ingress", "/write/history?limit=100",
			"/configs", "/configs/backups", "/configs/audit", "/configs/projection?scope=all", "/tags/catalog?limit=10",
			"/diagnostics/snapshot?include=driver_status%2Cscheduler_health%2Ctag_value&limit=20",
		} {
			read(role, path, "application/json")
		}
		metrics := read(role, "/metrics", "text/plain")
		if !strings.Contains(string(metrics), "corec_reads_total ") || !strings.Contains(string(metrics), "corec_goroutines ") {
			t.Fatalf("%s: actual CoreC metrics missing", role)
		}
		var previous []byte
		for _, path := range []string{"/configs/raw", "/configs/raw?source=1"} {
			data := read(role, path, "application/yaml")
			if previous != nil && string(previous) != string(data) {
				t.Fatalf("%s: viewer source alias differs from redacted active configuration", role)
			}
			previous = data
			var document map[string]any
			if yaml.Unmarshal(data, &document) != nil {
				t.Fatalf("%s: malformed redacted runtime YAML", role)
			}
			global, _ := document["global"].(map[string]any)
			api, _ := global["api"].(map[string]any)
			if api["secret"] != redacted || len(document) < 4 || document["transports"] == nil || document["rules"] == nil || document["derived-tags"] == nil {
				t.Fatalf("%s: configuration is missing business definitions or API-secret redaction", role)
			}
			derived, _ := document["derived-tags"].([]any)
			if len(derived) == 0 {
				t.Fatalf("%s: actual derived definitions missing", role)
			}
			for _, value := range derived {
				definition, _ := value.(map[string]any)
				if kind, ok := definition["type"].(string); !ok || kind == "" {
					t.Fatalf("%s: derived type must use its canonical name, not an enum code", role)
				}
			}
			transports, _ := document["transports"].([]any)
			for _, value := range transports {
				transport, _ := value.(map[string]any)
				name, _ := transport["name"].(string)
				if name == "" || !strings.Contains(string(data), "\n- name: "+name+"\n") {
					t.Fatalf("%s: named transport cannot be extracted by the current Dashboard", role)
				}
			}
			if role == "edge" && (!strings.Contains(string(data), "X-Webhook-Secret: REDACTED") || !strings.Contains(string(data), "tags-file:")) {
				t.Fatal("edge: actual HTTP header redaction/tag-file references missing")
			}
			if role == "relay" && !strings.Contains(string(data), "webhook-secret: REDACTED") {
				t.Fatal("relay: HTTP receiver secret was not redacted")
			}
		}
	}
	for _, name := range []string{"plc", "filtered", "plant", "inspection"} {
		var driver struct {
			Name          string `json:"name"`
			CanWrite      bool   `json:"can_write"`
			WriteRoute    string `json:"write_route"`
			WriteRevision string `json:"write_revision"`
		}
		data := read("edge", "/drivers/"+name, "application/json")
		if json.Unmarshal(data, &driver) != nil || driver.Name != name || driver.CanWrite || driver.WriteRoute != "none" || driver.WriteRevision != "" {
			t.Fatalf("edge/%s: incorrect runtime driver identity/read-only projection", name)
		}
	}
	t.Log("read-only page contracts: actual driver details/paused state, metrics, both DLQs, history, diagnostics, catalog, configuration/backup metadata and redacted YAML passed")
}

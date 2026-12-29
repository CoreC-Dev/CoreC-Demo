package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	goccyyaml "github.com/goccy/go-yaml"
)

// All credentials in these tests are synthetic. Both station addresses are
// replaced before serving requests; no running CoreC process is contacted.
const (
	configurationEdgeCanary    = "ConfigTestEdgeSecretA9z7K2m4Q6v8N3r5T1x0B7c9D2f4H6j8L0p3S5u1W"
	configurationRelayCanary   = "ConfigTestRelaySecretZ8y6J1n3P5w7M2s4U0a9C6d8E1g3I5k7O9q2R4t0V"
	configurationBrowserCanary = "configuration-browser-credentials-must-not-be-forwarded"
	configurationPrivateNote   = "configuration-upstream-private-diagnostic-must-not-be-returned"
	configurationMaxBytes      = 512 << 10
)

var configurationBrowserHeaders = []string{
	"Cookie", "Proxy-Authorization", "X-API-Key", "X-Webhook-Secret",
	"Forwarded", "X-Forwarded-For", "X-Forwarded-Host", "X-Forwarded-Proto",
	"Referer", "If-None-Match", "If-Match", "X-Browser-Only",
}

func configurationSecret(role string) string {
	if role == "edge" {
		return configurationEdgeCanary
	}
	return configurationRelayCanary
}

func configurationNewTestGateway(t *testing.T, serve func(string, http.ResponseWriter, *http.Request)) *gateway {
	t.Helper()
	g := newGateway("https://configuration-dashboard.example.invalid")
	g.stations = make(map[string]station)
	for _, role := range []string{"edge", "relay"} {
		backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet || r.ContentLength != 0 {
				t.Errorf("%s upstream received method %s, body length %d", role, r.Method, r.ContentLength)
			}
			if auth := r.Header.Values("Authorization"); len(auth) != 1 || auth[0] != "Bearer "+configurationSecret(role) {
				t.Errorf("%s upstream did not receive only its server-side Bearer", role)
			}
			for _, header := range append([]string{"Origin"}, configurationBrowserHeaders...) {
				if len(r.Header.Values(header)) != 0 {
					t.Errorf("%s upstream received browser header %s", role, header)
				}
			}
			for name, values := range r.Header {
				for _, value := range values {
					if strings.Contains(value, configurationBrowserCanary) {
						t.Errorf("%s upstream received browser credentials in %s", role, name)
					}
				}
			}
			if body, err := io.ReadAll(io.LimitReader(r.Body, 1)); err != nil || len(body) != 0 {
				t.Errorf("%s upstream received a request body or read error", role)
			}
			// None of these upstream response headers belong at the public API.
			w.Header().Set("Cache-Control", "public, max-age=3600")
			w.Header().Set("Set-Cookie", "internal="+configurationEdgeCanary)
			w.Header().Set("ETag", strconv.Quote(configurationRelayCanary))
			w.Header().Set("X-Config-Capabilities", "conditional-restore, conditional-patch, persist-retry, env-source, receipts")
			w.Header().Set("X-Config-Env", "expanded")
			w.Header().Set("X-Config-Revision", configurationPrivateNote)
			w.Header().Set("X-Upstream-Only", configurationPrivateNote)
			w.Header().Set("Access-Control-Expose-Headers", "ETag, X-Config-Capabilities, X-Config-Env")
			serve(role, w, r)
		}))
		t.Cleanup(backend.Close)
		g.stations[role] = station{base: backend.URL, secret: configurationSecret(role), requireHTTP: role == "relay"}
	}
	return g
}

func configurationBrowserRequest(g *gateway, method, path string, body io.Reader) *http.Request {
	r := httptest.NewRequest(method, path, body)
	r.Header.Set("Origin", g.origin)
	r.Header.Add("Authorization", "Bearer "+configurationBrowserCanary)
	r.Header.Add("Authorization", "Basic "+configurationBrowserCanary)
	for _, header := range configurationBrowserHeaders {
		r.Header.Set(header, configurationBrowserCanary)
	}
	r.Header.Set("Accept", "application/"+configurationBrowserCanary)
	r.Header.Set("User-Agent", configurationBrowserCanary)
	return r
}

func configurationGET(g *gateway, role, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	g.ServeHTTP(w, configurationBrowserRequest(g, http.MethodGet, "/"+role+path, nil))
	return w
}

func configurationAssertNoLeaks(t *testing.T, w *httptest.ResponseRecorder, extra ...string) {
	t.Helper()
	needles := append([]string{configurationEdgeCanary, configurationRelayCanary, configurationBrowserCanary, configurationPrivateNote}, extra...)
	check := func(where, text string) {
		for i, needle := range needles {
			if needle != "" && strings.Contains(text, needle) {
				t.Errorf("%s contains private canary #%d", where, i)
			}
		}
	}
	check("response body", w.Body.String())
	for name, values := range w.Header() {
		check("response header name", name)
		for _, value := range values {
			check("response header "+name, value)
		}
		if strings.EqualFold(name, "Set-Cookie") || strings.EqualFold(name, "ETag") || strings.EqualFold(name, "Location") || strings.HasPrefix(strings.ToLower(name), "x-config-") || strings.EqualFold(name, "X-Upstream-Only") {
			t.Errorf("upstream-only response header exposed: %s", name)
		}
	}
	if expose := strings.ToLower(w.Header().Get("Access-Control-Expose-Headers")); strings.Contains(expose, "etag") || strings.Contains(expose, "x-config-") {
		t.Error("public response advertises internal configuration headers")
	}
	// Raw byte scans alone miss JSON/YAML escape sequences and mapping keys.
	var decoded any
	if goccyyaml.Unmarshal(w.Body.Bytes(), &decoded) == nil {
		var walk func(any)
		walk = func(value any) {
			switch value := value.(type) {
			case string:
				check("decoded response scalar", value)
			case map[string]any:
				for key, child := range value {
					check("decoded response mapping key", key)
					walk(child)
				}
			case map[any]any:
				for key, child := range value {
					walk(key)
					walk(child)
				}
			case []any:
				for _, child := range value {
					walk(child)
				}
			}
		}
		walk(decoded)
	}
}

func configurationAssertResponse(t *testing.T, g *gateway, w *httptest.ResponseRecorder, status int, mediaType string) {
	t.Helper()
	configurationAssertNoLeaks(t, w)
	if w.Code != status {
		t.Fatalf("HTTP status = %d, want %d", w.Code, status)
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", w.Header().Get("Cache-Control"))
	}
	if w.Header().Get("Access-Control-Allow-Origin") != g.origin {
		t.Errorf("ACAO = %q, want configured dashboard origin", w.Header().Get("Access-Control-Allow-Origin"))
	}
	if mediaType != "" {
		got, _, err := mime.ParseMediaType(w.Header().Get("Content-Type"))
		if err != nil || got != mediaType {
			t.Errorf("Content-Type = %q, want %s", w.Header().Get("Content-Type"), mediaType)
		}
	}
}

func configurationDecodeYAML(t *testing.T, body []byte) map[string]any {
	t.Helper()
	decoder := goccyyaml.NewDecoder(bytes.NewReader(body))
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil || len(doc) == 0 {
		t.Fatalf("configuration must be a nonempty goccy/go-yaml mapping (decode error: %v)", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("configuration contains a second YAML document or trailing parse error: %v", err)
	}
	return doc
}

func configurationAt(t *testing.T, value any, path ...any) any {
	t.Helper()
	for _, part := range path {
		switch part := part.(type) {
		case string:
			mapping, ok := value.(map[string]any)
			if !ok {
				t.Fatalf("configuration path %v: expected mapping, got %T", path, value)
			}
			var found bool
			value, found = mapping[part]
			if !found {
				t.Fatalf("configuration path %v: missing key %q", path, part)
			}
		case int:
			sequence, ok := value.([]any)
			if !ok || part < 0 || part >= len(sequence) {
				t.Fatalf("configuration path %v: missing sequence index %d", path, part)
			}
			value = sequence[part]
		default:
			t.Fatalf("invalid test path component %T", part)
		}
	}
	return value
}

// This is a synthetic active document, not a read of the repository's YAML.
// CoreC raw may retain tags-file references; these must be preserved as well.
// Changes to threshold affect independent engine/settings/rule fields.
func configurationRuntimeYAML(role string, threshold int, extraSettings string) string {
	return fmt.Sprintf(`global:
  log-level: warn
  engine:
    workers: 2
    stale-threshold: %ds
    alert-active-window: 3s
  api:
    listen: 127.0.0.1:9090
    secret: %q
    allowed-origins: ["https://configuration-dashboard.example.invalid"]
    pprof-disabled: true
drivers:
  - name: %s-plc
    type: modbus-tcp
    settings:
      host: 127.0.0.1
      port: 1502
      slave-id: 1
      threshold: %d
      enabled: true
      nested-public: {scale: 1.25, label: "生产线 A", retry-interval: 250ms}
%s    tags:
      - {name: temperature, address: "40001", type: float32, interval: 1s, protect: read-only}
      - {name: reference_frame, address: "40003", type: bytes, value: "AP+AAX+lWgA=", interval: 2s, protect: read-only}
      - {name: counter, address: "40011", type: uint64, value: 18446744073709551615, interval: 3s}
      - {name: label, address: "40012", type: string, value: "VISION-QC-01", interval: 4s}
  - name: inspection
    type: opcua
    settings: {endpoint: "opc.tcp://127.0.0.1:14840", mode: polling}
    tags:
      - {name: running, address: "ns=2;s=running", type: bool, interval: 500ms}
  - name: plant
    type: modbus-tcp
    settings: {host: 127.0.0.1, port: 1503, slave-id: 1}
    tags-file: modbus-tags.yaml
derived-tags:
  - {name: margin, expr: "28 - plc.temperature", type: float64, interval: 2s, stale-guard: 8s}
  - {name: yield, expr: "plant.total_count > 0 ? 100 * plant.good_count / plant.total_count : 0", type: float64, interval: 3s}
transports:
  - name: http-mes
    type: http
    batch-size: 64
    flush-interval: 1s
    settings:
      url: "http://127.0.0.1:18202/measurements?site=west&limit=7"
      timeout: 5s
      headers: {X-Plant-Label: "ordinary-header-value", Content-Type: "application/json"}
rules:
  - {name: threshold, match: "driver == 'plc' && quality == 'good' && value > %d", action: alert, priority: 2, continue: true}
  - {name: fahrenheit, match: "tag == 'temperature'", action: transform, target: http-mes, transform: {expression: "value * 1.8 + 32", tag-rename: temperature_f}}
`, threshold, configurationSecret(role), role, threshold, extraSettings, threshold)
}

func configurationAssertBusiness(t *testing.T, got, source map[string]any) {
	t.Helper()
	paths := [][]any{
		{"global", "engine"}, {"global", "log-level"}, {"global", "api", "listen"},
		{"global", "api", "allowed-origins"}, {"global", "api", "pprof-disabled"},
		{"drivers", 0, "name"}, {"drivers", 0, "type"}, {"drivers", 0, "tags"}, {"drivers", 1}, {"drivers", 2},
		{"drivers", 0, "settings", "host"}, {"drivers", 0, "settings", "port"},
		{"drivers", 0, "settings", "slave-id"}, {"drivers", 0, "settings", "threshold"},
		{"drivers", 0, "settings", "enabled"}, {"drivers", 0, "settings", "nested-public"},
		{"derived-tags"}, {"rules"}, {"transports", 0, "name"}, {"transports", 0, "type"},
		{"transports", 0, "batch-size"}, {"transports", 0, "flush-interval"},
		{"transports", 0, "settings", "url"}, {"transports", 0, "settings", "timeout"},
	}
	for _, path := range paths {
		if !reflect.DeepEqual(configurationAt(t, got, path...), configurationAt(t, source, path...)) {
			t.Errorf("business configuration changed or lost at %v", path)
		}
	}
	if configurationAt(t, got, "global", "api", "secret") != "REDACTED" {
		t.Error("global.api.secret must be replaced by REDACTED")
	}
}

func configurationSummary(role string, revision int32) string {
	return fmt.Sprintf(`{"global":{"log-level":"warn","api":{"listen":"127.0.0.1:9090","secret-set":true}},"drivers":[{"name":%q,"type":"modbus-tcp"}],"transports":[{"name":"http-mes","type":"http"}],"rules":[{"name":"runtime-threshold","type":"","action":"alert","priority":%d}]}`, role+"-plc", revision)
}

func configurationJSONRuntime(role, path string, revision int32) string {
	if path == "/configs/backups" {
		return fmt.Sprintf(`{"backups":[{"name":%q,"timestamp":"2026-01-01T00:00:00Z","size":%d}]}`, fmt.Sprintf("%s-%d.yaml", role, revision), 1024+revision)
	}
	return configurationSummary(role, revision)
}

func TestConfigurationSummaryAndBackupsRuntimeAndIsolation(t *testing.T) {
	// A populated, changing upstream list proves that backup state is forwarded,
	// not replaced with a fabricated empty list. Errors are tested separately.
	for _, path := range []string{"/configs", "/configs/backups"} {
		t.Run(path, func(t *testing.T) {
			state := map[string]*atomic.Int32{"edge": {}, "relay": {}}
			calls := map[string]*atomic.Int32{"edge": {}, "relay": {}}
			g := configurationNewTestGateway(t, func(role string, w http.ResponseWriter, r *http.Request) {
				calls[role].Add(1)
				if r.URL.RequestURI() != path || r.URL.RawPath != "" {
					t.Errorf("JSON upstream URI = %q, want canonical %s", r.URL.RequestURI(), path)
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, configurationJSONRuntime(role, path, state[role].Load()))
			})
			for revision := int32(1); revision <= 3; revision++ {
				for i, role := range []string{"edge", "relay"} {
					t.Run(fmt.Sprintf("%s/revision-%d", role, revision), func(t *testing.T) {
						value := revision + int32(i)*100
						state[role].Store(value)
						w := configurationGET(g, role, path)
						configurationAssertResponse(t, g, w, http.StatusOK, "application/json")
						var got, want any
						if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
							t.Fatal("configuration response is not JSON")
						}
						if err := json.Unmarshal([]byte(configurationJSONRuntime(role, path, value)), &want); err != nil {
							t.Fatal(err)
						}
						if !reflect.DeepEqual(got, want) {
							t.Error("JSON configuration state is stale, from the wrong station, or not the actual upstream state")
						}
					})
				}
			}
			for role, count := range calls {
				if got := count.Load(); got != 3 {
					t.Errorf("%s JSON requests = %d, want 3 uncached upstream reads", role, got)
				}
			}
		})
	}
}

func TestConfigurationRawRuntimeAndIsolation(t *testing.T) {
	state := map[string]*atomic.Int32{"edge": {}, "relay": {}}
	calls := map[string]*atomic.Int32{"edge": {}, "relay": {}}
	g := configurationNewTestGateway(t, func(role string, w http.ResponseWriter, r *http.Request) {
		calls[role].Add(1)
		if r.URL.RequestURI() != "/configs/raw" || r.URL.RawPath != "" {
			t.Errorf("raw upstream URI = %q, want canonical /configs/raw without query", r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/yaml; charset=utf-8")
		io.WriteString(w, configurationRuntimeYAML(role, int(state[role].Load()), ""))
	})
	for revision := int32(1); revision <= 3; revision++ {
		for i, role := range []string{"edge", "relay"} {
			t.Run(fmt.Sprintf("%s/revision-%d", role, revision), func(t *testing.T) {
				threshold := 16 + revision + int32(i)*100
				state[role].Store(threshold)
				source := configurationDecodeYAML(t, []byte(configurationRuntimeYAML(role, int(threshold), "")))
				var effective map[string]any
				for _, path := range []string{"/configs/raw", "/configs/raw?source=1"} {
					t.Run(path, func(t *testing.T) {
						w := configurationGET(g, role, path)
						configurationAssertResponse(t, g, w, http.StatusOK, "application/yaml")
						if json.Valid(w.Body.Bytes()) {
							t.Error("raw response must be re-encoded YAML, not JSON disguised as YAML")
						}
						doc := configurationDecodeYAML(t, w.Body.Bytes())
						configurationAssertBusiness(t, doc, source)
						if effective != nil && !reflect.DeepEqual(effective, doc) {
							t.Error("source=1 must return the same sanitized effective configuration, not an editor/source snapshot")
						}
						effective = doc
					})
				}
			})
		}
	}
	for role, count := range calls {
		if got := count.Load(); got != 6 {
			t.Errorf("%s raw requests = %d, want 6 uncached upstream reads across both query forms", role, got)
		}
	}
}

func configurationServeRaw(t *testing.T, role, source string) (*gateway, *httptest.ResponseRecorder) {
	t.Helper()
	var calls atomic.Int32
	g := configurationNewTestGateway(t, func(selected string, w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if selected != role || r.URL.RequestURI() != "/configs/raw" {
			t.Errorf("raw request went to wrong station or noncanonical URI: %s %s", selected, r.URL.RequestURI())
		}
		w.Header().Set("Content-Type", "application/yaml")
		io.WriteString(w, source)
	})
	w := configurationGET(g, role, "/configs/raw")
	if calls.Load() != 1 {
		t.Errorf("upstream raw requests = %d, want 1", calls.Load())
	}
	return g, w
}

func TestConfigurationRawSensitiveKeysAndNestedSettings(t *testing.T) {
	keys := []string{
		"secret", "SeCrEt", "api-secret", "API_SECRET", "apiKey", "API-KEY", "Api_Key",
		"password", "PASS-WORD", "pass_word", "passwd", "pass", "passphrase", "Access-Token", "access_token",
		"refresh_token", "client-secret", "private_key", "signing_key", "authorization",
		"Proxy-Authorization", "cookie", "webhook-secret", "credential", "credentials",
	}
	for _, role := range []string{"edge", "relay"} {
		t.Run(role, func(t *testing.T) {
			var settings strings.Builder
			privateValues := make([]string, 0, len(keys)+3)
			for i, key := range keys {
				value := fmt.Sprintf("synthetic-sensitive-setting-value-%02d", i)
				privateValues = append(privateValues, value)
				fmt.Fprintf(&settings, "      %q: %q\n", key, value)
			}
			settings.WriteString("      nested-settings:\n        - label: keep-this-label\n          options:\n            API_SeCrEt: synthetic-nested-api-value\n            deeper:\n              - Password: synthetic-deep-password-value\n              - public-label: keep-this-too\n")
			settings.WriteString("      credential-container: {opaque: synthetic-container-credential-value}\n")
			privateValues = append(privateValues, "synthetic-nested-api-value", "synthetic-deep-password-value", "synthetic-container-credential-value")
			source := configurationRuntimeYAML(role, 27, settings.String())
			original := configurationDecodeYAML(t, []byte(source))
			g, w := configurationServeRaw(t, role, source)
			configurationAssertResponse(t, g, w, http.StatusOK, "application/yaml")
			configurationAssertNoLeaks(t, w, privateValues...)
			doc := configurationDecodeYAML(t, w.Body.Bytes())
			configurationAssertBusiness(t, doc, original)
			for _, key := range keys {
				if configurationAt(t, doc, "drivers", 0, "settings", key) != "REDACTED" {
					t.Errorf("sensitive setting %q must be REDACTED", key)
				}
			}
			for _, path := range [][]any{
				{"drivers", 0, "settings", "nested-settings", 0, "options", "API_SeCrEt"},
				{"drivers", 0, "settings", "nested-settings", 0, "options", "deeper", 0, "Password"},
			} {
				if configurationAt(t, doc, path...) != "REDACTED" {
					t.Errorf("nested sensitive setting at %v must be REDACTED", path)
				}
			}
			for _, path := range [][]any{
				{"drivers", 0, "settings", "nested-settings", 0, "label"},
				{"drivers", 0, "settings", "nested-settings", 0, "options", "deeper", 1, "public-label"},
			} {
				if !reflect.DeepEqual(configurationAt(t, doc, path...), configurationAt(t, original, path...)) {
					t.Errorf("non-sensitive nested setting lost at %v", path)
				}
			}
		})
	}
}

func TestConfigurationRawEveryHTTPHeaderValueIsRedacted(t *testing.T) {
	for _, role := range []string{"edge", "relay"} {
		t.Run(role, func(t *testing.T) {
			settings := `      nested-request:
        Headers:
          X-Completely-Ordinary: synthetic-arbitrary-header-value
          Accept: text/plain
          X-Empty: ""
        deeper:
          headers:
            X-Plant-Trace: synthetic-nested-trace-value
`
			source := configurationRuntimeYAML(role, 31, settings)
			original := configurationDecodeYAML(t, []byte(source))
			g, w := configurationServeRaw(t, role, source)
			configurationAssertResponse(t, g, w, http.StatusOK, "application/yaml")
			configurationAssertNoLeaks(t, w, "synthetic-arbitrary-header-value", "synthetic-nested-trace-value", "ordinary-header-value", "text/plain", "application/json")
			doc := configurationDecodeYAML(t, w.Body.Bytes())
			configurationAssertBusiness(t, doc, original)
			paths := [][]any{
				{"transports", 0, "settings", "headers"},
				{"drivers", 0, "settings", "nested-request", "Headers"},
				{"drivers", 0, "settings", "nested-request", "deeper", "headers"},
			}
			for _, path := range paths {
				before := configurationAt(t, original, path...).(map[string]any)
				after, ok := configurationAt(t, doc, path...).(map[string]any)
				if !ok || len(after) != len(before) {
					t.Errorf("HTTP header names must remain intact at %v", path)
					continue
				}
				for name := range before {
					if after[name] != "REDACTED" {
						t.Errorf("HTTP header %q at %v must have value REDACTED", name, path)
					}
				}
			}
		})
	}
}

func TestConfigurationRawURLCredentialsAndPublicParts(t *testing.T) {
	cases := []struct {
		name, address string
		sensitive     []string
	}{
		{"userinfo-and-token", "https://synthetic-user:synthetic-url-password@127.0.0.1:18202/measurements/v1?token=synthetic-url-token&site=west&limit=7#public-fragment", []string{"token"}},
		{"query-key-variants", "https://127.0.0.1:18202/measurements?access_token=synthetic-access-token&API-Key=synthetic-query-api-key&client_secret=synthetic-query-secret&site=west", []string{"access_token", "API-Key", "client_secret"}},
		{"encoded-and-repeated-token", "https://127.0.0.1:18202/a%20b/%E4%B8%AD?%74oken=synthetic-token-one&token=synthetic-token-two&ToKeN=synthetic-token-three&limit=7", []string{"token", "ToKeN"}},
		{"username-only", "mqtt://synthetic-mqtt-user@127.0.0.1:1883/public/topic?site=west", nil},
		{"public-url", "http://127.0.0.1:18202/measurements?site=west&limit=7#public-fragment", nil},
	}
	for _, role := range []string{"edge", "relay"} {
		for _, tc := range cases {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				source := configurationRuntimeYAML(role, 33, fmt.Sprintf("      endpoint-url: %q\n", tc.address))
				original := configurationDecodeYAML(t, []byte(source))
				g, w := configurationServeRaw(t, role, source)
				configurationAssertResponse(t, g, w, http.StatusOK, "application/yaml")
				doc := configurationDecodeYAML(t, w.Body.Bytes())
				configurationAssertBusiness(t, doc, original)
				value, ok := configurationAt(t, doc, "drivers", 0, "settings", "endpoint-url").(string)
				if !ok {
					t.Fatal("sanitized endpoint must remain a URL string")
				}
				before, err := url.Parse(tc.address)
				if err != nil {
					t.Fatal(err)
				}
				after, err := url.Parse(value)
				if err != nil {
					t.Fatal("sanitized endpoint is not a valid URL")
				}
				if before.Scheme != after.Scheme || before.Host != after.Host || before.Path != after.Path || before.EscapedPath() != after.EscapedPath() || before.Fragment != after.Fragment {
					t.Error("URL scheme/host/port/path/fragment was damaged by redaction")
				}
				if before.User != nil {
					configurationAssertNoLeaks(t, w, before.User.Username())
					if password, set := before.User.Password(); set {
						configurationAssertNoLeaks(t, w, password)
					}
					if after.User == nil {
						t.Error("URL userinfo must retain the REDACTED marker")
					} else {
						password, set := after.User.Password()
						if after.User.Username() != "REDACTED" || (set && password != "REDACTED") {
							t.Error("URL userinfo must be REDACTED")
						}
					}
				} else if after.User != nil {
					t.Error("public URL gained userinfo")
				}
				beforeQuery, afterQuery := before.Query(), after.Query()
				if len(beforeQuery) != len(afterQuery) {
					t.Error("URL query keys must be preserved")
				}
				for key, values := range beforeQuery {
					sensitive := false
					for _, candidate := range tc.sensitive {
						sensitive = sensitive || candidate == key
					}
					if !sensitive {
						if !reflect.DeepEqual(afterQuery[key], values) {
							t.Errorf("non-sensitive URL query %q was changed", key)
						}
						continue
					}
					for _, value := range values {
						configurationAssertNoLeaks(t, w, value)
					}
					if len(afterQuery[key]) != len(values) {
						t.Errorf("sensitive URL query %q changed its value count", key)
					}
					for _, value := range afterQuery[key] {
						if value != "REDACTED" {
							t.Errorf("sensitive URL query %q must be REDACTED", key)
						}
					}
				}
			})
		}
	}
}

func configurationEscapedYAML(value string, unicode bool) string {
	var out strings.Builder
	out.WriteByte('"')
	for _, ch := range []byte(value) {
		if unicode {
			fmt.Fprintf(&out, "\\u%04x", ch)
		} else {
			fmt.Fprintf(&out, "\\x%02x", ch)
		}
	}
	out.WriteByte('"')
	return out.String()
}

func TestConfigurationRawBothStationSecretsInYAMLForms(t *testing.T) {
	cases := []struct{ name, settings string }{
		{"ordinary-values", fmt.Sprintf("      edge-note: prefix-%s-suffix\n      relay-note: prefix-%s-suffix\n", configurationEdgeCanary, configurationRelayCanary)},
		{"ordinary-keys", fmt.Sprintf("      edge-%s-label: keep-edge-value\n      relay-%s-label: keep-relay-value\n", configurationEdgeCanary, configurationRelayCanary)},
		{"comments", fmt.Sprintf("      public-label: keep-comment-neighbor # %s\n      # embedded-%s-comment\n", configurationEdgeCanary, configurationRelayCanary)},
		{"quoted-and-escaped", fmt.Sprintf("      single-quoted: 'prefix-%s-suffix'\n      double-quoted: %s\n      unicode-key-%s: %s\n      %s: keep-escaped-key-value\n", configurationEdgeCanary, configurationEscapedYAML("prefix-"+configurationRelayCanary+"-suffix", false), "public", configurationEscapedYAML("prefix-"+configurationEdgeCanary+"-suffix", true), configurationEscapedYAML("key-"+configurationRelayCanary, true))},
		{"literal-and-folded", fmt.Sprintf("      literal: |\n        prefix-%s-suffix\n      folded: >\n        prefix-%s-suffix\n", configurationEdgeCanary, configurationRelayCanary)},
		{"anchors-and-aliases", fmt.Sprintf("      anchor-note: &anchor_%s prefix-%s-suffix\n      alias-note: *anchor_%s\n      defaults: &runtime_defaults\n        note: prefix-%s-suffix\n        interval: 250ms\n      merged: {<<: *runtime_defaults, enabled: true}\n", configurationEdgeCanary, configurationRelayCanary, configurationEdgeCanary, configurationEdgeCanary)},
	}
	for _, role := range []string{"edge", "relay"} {
		for _, tc := range cases {
			t.Run(role+"/"+tc.name, func(t *testing.T) {
				source := configurationRuntimeYAML(role, 37, tc.settings)
				original := configurationDecodeYAML(t, []byte(source))
				g, w := configurationServeRaw(t, role, source)
				configurationAssertResponse(t, g, w, http.StatusOK, "application/yaml")
				doc := configurationDecodeYAML(t, w.Body.Bytes())
				configurationAssertBusiness(t, doc, original)
				configurationAssertNoLeaks(t, w)
			})
		}
	}
}

func TestConfigurationRawFailsClosed(t *testing.T) {
	for _, role := range []string{"edge", "relay"} {
		base := configurationRuntimeYAML(role, 41, "")
		other := configurationEdgeCanary
		if role == "edge" {
			other = configurationRelayCanary
		}
		cases := []struct {
			name, body string
			status     int
		}{
			{"upstream-500", base, http.StatusInternalServerError},
			{"upstream-302", base, http.StatusFound},
			{"invalid-yaml", base + "broken: [unterminated\n", http.StatusOK},
			{"multiple-mappings", base + "---\n" + base, http.StatusOK},
			{"second-scalar-document", base + "---\n" + other + "\n", http.StatusOK},
			{"second-empty-document", base + "---\n", http.StatusOK},
			{"sequence-root", "- global: {api: {secret: " + configurationSecret(role) + "}}\n", http.StatusOK},
			{"scalar-root", strconv.Quote(configurationSecret(role)) + "\n", http.StatusOK},
			{"null-root", "null\n", http.StatusOK},
			{"empty-root", "", http.StatusOK},
			{"missing-global", "drivers: []\n", http.StatusOK},
			{"wrong-global-shape", "global: []\n", http.StatusOK},
			{"missing-api", "global: {log-level: warn}\n", http.StatusOK},
			{"wrong-api-shape", "global: {api: null}\n", http.StatusOK},
			{"missing-api-secret", "global: {api: {listen: '127.0.0.1:9090'}}\n", http.StatusOK},
			{"empty-api-secret", "global: {api: {secret: ''}}\n", http.StatusOK},
			{"numeric-api-secret", "global: {api: {secret: 12345}}\n", http.StatusOK},
			{"mapping-api-secret", "global: {api: {secret: {nested: value}}}\n", http.StatusOK},
			{"other-station-api-secret", strings.Replace(base, configurationSecret(role), other, 1), http.StatusOK},
			{"unknown-api-secret", strings.Replace(base, configurationSecret(role), "synthetic-unselected-api-secret", 1), http.StatusOK},
			{"over-512-KiB", base + "#" + strings.Repeat("x", configurationMaxBytes-len(base)-1) + "\n", http.StatusOK},
		}
		for _, path := range []string{"/configs/raw", "/configs/raw?source=1"} {
			for _, tc := range cases {
				t.Run(role+path+"/"+tc.name, func(t *testing.T) {
					var calls, redirects atomic.Int32
					g := configurationNewTestGateway(t, func(selected string, w http.ResponseWriter, r *http.Request) {
						calls.Add(1)
						if r.URL.Path == "/configuration-redirect-target" {
							redirects.Add(1)
							io.WriteString(w, base)
							return
						}
						if selected != role || r.URL.RequestURI() != "/configs/raw" {
							t.Errorf("unexpected upstream target: %s %s", selected, r.URL.RequestURI())
						}
						w.Header().Set("Content-Type", "application/yaml")
						if tc.status == http.StatusFound {
							// A local sink catches redirect following without external I/O.
							w.Header().Set("Location", "/configuration-redirect-target?token="+configurationSecret(role))
						}
						w.WriteHeader(tc.status)
						io.WriteString(w, tc.body)
						fmt.Fprintf(w, "\n# %s %s %s\n", configurationPrivateNote, configurationEdgeCanary, configurationRelayCanary)
					})
					w := configurationGET(g, role, path)
					configurationAssertNoLeaks(t, w, "synthetic-unselected-api-secret")
					configurationAssertResponse(t, g, w, http.StatusServiceUnavailable, "")
					if calls.Load() != 1 || redirects.Load() != 0 {
						t.Errorf("upstream calls = %d, redirects followed = %d; want 1 and 0", calls.Load(), redirects.Load())
					}
				})
			}
		}
	}
}

func TestConfigurationRawSizeBoundary(t *testing.T) {
	for _, role := range []string{"edge", "relay"} {
		for _, size := range []int{configurationMaxBytes, configurationMaxBytes + 1} {
			t.Run(fmt.Sprintf("%s/%d-bytes", role, size), func(t *testing.T) {
				base := configurationRuntimeYAML(role, 43, "")
				source := base + "#" + strings.Repeat("x", size-len(base)-2) + "\n"
				if len(source) != size {
					t.Fatal("incorrect test fixture size")
				}
				original := configurationDecodeYAML(t, []byte(source))
				g, w := configurationServeRaw(t, role, source)
				if size > configurationMaxBytes {
					configurationAssertResponse(t, g, w, http.StatusServiceUnavailable, "")
					return
				}
				configurationAssertResponse(t, g, w, http.StatusOK, "application/yaml")
				configurationAssertBusiness(t, configurationDecodeYAML(t, w.Body.Bytes()), original)
			})
		}
	}
}

func TestConfigurationSummaryAndBackupsFailClosed(t *testing.T) {
	for _, path := range []string{"/configs", "/configs/backups"} {
		for _, role := range []string{"edge", "relay"} {
			for _, tc := range []struct {
				name, body string
				status     int
			}{
				{"upstream-500", configurationEdgeCanary + configurationRelayCanary, http.StatusInternalServerError},
				{"upstream-302", configurationEdgeCanary + configurationRelayCanary, http.StatusFound},
				{"invalid-json", "{\"error\":\"" + configurationRelayCanary, http.StatusOK},
				{"over-512-KiB", strconv.Quote(strings.Repeat("x", configurationMaxBytes) + configurationEdgeCanary), http.StatusOK},
			} {
				t.Run(role+path+"/"+tc.name, func(t *testing.T) {
					var calls atomic.Int32
					g := configurationNewTestGateway(t, func(selected string, w http.ResponseWriter, r *http.Request) {
						calls.Add(1)
						if selected != role || r.URL.RequestURI() != path {
							t.Errorf("unexpected summary upstream: %s %s", selected, r.URL.RequestURI())
						}
						w.Header().Set("Content-Type", "application/json")
						if tc.status == http.StatusFound {
							w.Header().Set("Location", "/configuration-redirect-target")
						}
						w.WriteHeader(tc.status)
						io.WriteString(w, tc.body)
					})
					w := configurationGET(g, role, path)
					configurationAssertResponse(t, g, w, http.StatusServiceUnavailable, "")
					if calls.Load() != 1 {
						t.Errorf("summary/backups upstream calls = %d, want 1 without redirect following", calls.Load())
					}
				})
			}
		}
	}
}

func TestConfigurationCORSAndOriginBoundary(t *testing.T) {
	var calls atomic.Int32
	g := configurationNewTestGateway(t, func(_ string, w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	for _, role := range []string{"edge", "relay"} {
		for _, path := range []string{"/configs", "/configs/raw", "/configs/raw?source=1", "/configs/backups"} {
			for _, tc := range []struct {
				name, method, origin, requested string
				status                          int
			}{
				{"allowed-preflight", http.MethodOptions, g.origin, http.MethodGet, http.StatusNoContent},
				{"foreign-preflight", http.MethodOptions, "https://other.example.invalid", http.MethodGet, http.StatusForbidden},
				{"missing-origin-preflight", http.MethodOptions, "", http.MethodGet, http.StatusForbidden},
				{"write-preflight", http.MethodOptions, g.origin, http.MethodPost, http.StatusForbidden},
				{"foreign-get", http.MethodGet, "https://other.example.invalid", "", http.StatusForbidden},
				{"null-origin-get", http.MethodGet, "null", "", http.StatusForbidden},
				{"wildcard-origin-get", http.MethodGet, "*", "", http.StatusForbidden},
				{"multiple-origins-get", http.MethodGet, g.origin, "", http.StatusForbidden},
			} {
				t.Run(role+path+"/"+tc.name, func(t *testing.T) {
					r := configurationBrowserRequest(g, tc.method, "/"+role+path, nil)
					r.Header.Del("Origin")
					if tc.origin != "" {
						r.Header.Set("Origin", tc.origin)
					}
					if tc.name == "multiple-origins-get" {
						r.Header.Add("Origin", "https://other.example.invalid")
					}
					if tc.method == http.MethodOptions {
						r.Header.Set("Access-Control-Request-Method", tc.requested)
						r.Header.Set("Access-Control-Request-Headers", "authorization, content-type")
					}
					w := httptest.NewRecorder()
					g.ServeHTTP(w, r)
					configurationAssertNoLeaks(t, w)
					if w.Code != tc.status {
						t.Errorf("HTTP status = %d, want %d", w.Code, tc.status)
					}
					if w.Header().Get("Cache-Control") != "no-store" {
						t.Error("preflight/rejection must be no-store")
					}
					wantOrigin := ""
					if tc.origin == g.origin && tc.name != "multiple-origins-get" {
						wantOrigin = g.origin
					}
					if w.Header().Get("Access-Control-Allow-Origin") != wantOrigin {
						t.Error("origin rejection or preflight has incorrect ACAO")
					}
					if tc.status != http.StatusNoContent {
						if w.Header().Get("Access-Control-Allow-Methods") != "" || w.Header().Get("Access-Control-Allow-Headers") != "" {
							t.Error("denied request advertises preflight permissions")
						}
						return
					}
					if w.Body.Len() != 0 || w.Header().Get("Access-Control-Allow-Methods") != http.MethodGet {
						t.Error("preflight must have empty body and allow only GET")
					}
					allowed := strings.ToLower(strings.ReplaceAll(w.Header().Get("Access-Control-Allow-Headers"), " ", ""))
					for _, header := range []string{"authorization", "content-type"} {
						if !strings.Contains(","+allowed+",", ","+header+",") {
							t.Errorf("preflight does not allow requested header %s", header)
						}
					}
				})
			}
		}
	}
	if calls.Load() != 0 {
		t.Errorf("CORS preflight/origin rejection reached upstream %d times", calls.Load())
	}
}

func TestConfigurationWriteAndAdministrativeRoutesNeverReachUpstream(t *testing.T) {
	var calls atomic.Int32
	g := configurationNewTestGateway(t, func(_ string, w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	paths := []string{
		"/configs", "/configs/raw", "/configs/raw?source=1", "/configs/validate", "/configs/backup", "/configs/backups", "/configs/restore",
		"/configs/backups/321.yaml", "/configs/backups/321.yaml/restore", "/configs/persist", "/configs/audit", "/configs/projection",
	}
	for _, role := range []string{"edge", "relay"} {
		for _, path := range paths {
			for _, method := range []string{http.MethodPut, http.MethodPatch, http.MethodPost, http.MethodDelete} {
				t.Run(role+"/"+method+path, func(t *testing.T) {
					r := configurationBrowserRequest(g, method, "/"+role+path, strings.NewReader(`{"payload":"synthetic-write-must-not-reach-upstream"}`))
					w := httptest.NewRecorder()
					g.ServeHTTP(w, r)
					configurationAssertResponse(t, g, w, http.StatusMethodNotAllowed, "")
					if allow := w.Header().Get("Allow"); allow != "GET, OPTIONS" {
						t.Errorf("Allow = %q, want GET, OPTIONS", allow)
					}
				})
			}
			// The authorized read surface now includes summary/projection/audit,
			// the real backup list, and numeric historical YAML previews. Only
			// mutation/probe routes below remain nonpublic for GET and OPTIONS.
			if path == "/configs" || path == "/configs/raw" || path == "/configs/raw?source=1" || path == "/configs/backups" || path == "/configs/audit" || path == "/configs/projection" || path == "/configs/backups/321.yaml" {
				continue
			}
			for _, method := range []string{http.MethodGet, http.MethodOptions} {
				t.Run(role+"/nonpublic/"+method+path, func(t *testing.T) {
					r := configurationBrowserRequest(g, method, "/"+role+path, nil)
					if method == http.MethodOptions {
						r.Header.Set("Access-Control-Request-Method", http.MethodGet)
					}
					w := httptest.NewRecorder()
					g.ServeHTTP(w, r)
					configurationAssertResponse(t, g, w, http.StatusNotFound, "")
				})
			}
		}
	}
	if calls.Load() != 0 {
		t.Errorf("write/administrative requests reached upstream %d times", calls.Load())
	}
}

func TestConfigurationRawRejectsNoncanonicalQueriesWithoutUpstream(t *testing.T) {
	var calls atomic.Int32
	g := configurationNewTestGateway(t, func(_ string, w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	queries := []string{
		"source", "source=", "source=0", "source=01", "source=true", "Source=1",
		"source=1&source=1", "source=1&source=0", "source=0&source=1",
		"source=1&%73ource=1", "source=1&unknown=1", "unknown=1&source=1", "unknown=1",
		"source=1&url=http%3A%2F%2F127.0.0.1%3A1", "source=1;unknown=1", "source=%zz", "source=1%00",
	}
	for _, role := range []string{"edge", "relay"} {
		for _, query := range queries {
			for _, method := range []string{http.MethodGet, http.MethodOptions} {
				t.Run(role+"/"+method+"/"+query, func(t *testing.T) {
					r := configurationBrowserRequest(g, method, "/"+role+"/configs/raw?"+query, nil)
					if method == http.MethodOptions {
						r.Header.Set("Access-Control-Request-Method", http.MethodGet)
					}
					w := httptest.NewRecorder()
					g.ServeHTTP(w, r)
					configurationAssertResponse(t, g, w, http.StatusNotFound, "")
				})
			}
		}
	}
	if calls.Load() != 0 {
		t.Errorf("invalid raw queries reached upstream %d times", calls.Load())
	}
}

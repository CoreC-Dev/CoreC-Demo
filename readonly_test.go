package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestExtraReadRouteAllowlist(t *testing.T) {
	cases := []struct{ path, raw string }{
		{"/drivers/paused", ""},
		{"/drivers/plc", ""}, {"/drivers/filtered", ""},
		{"/drivers/plant", ""}, {"/drivers/inspection", ""},
		{"/drivers/plc/tags", ""}, {"/drivers/filtered/tags", ""},
		{"/drivers/plant/tags", ""}, {"/drivers/inspection/tags", ""},
		{"/metrics", ""}, {"/write/failed", ""},
		{"/write/failed", "source="}, {"/write/failed", "source=engine"},
		{"/write/failed", "source=ingress"}, {"/write/failed", "source=%65ngine"},
		{"/write/history", ""}, {"/write/history", "limit=1"},
		{"/write/history", "limit=100"},
		{"/write/history", "driver=plc&tag=plant.temperature&request_id=req-01.A_B:2&since=2026-01-01T00%3A00%3A00Z&limit=100"},
		{"/write/history", "driver=" + strings.Repeat("a", 128) + "&tag=" + strings.Repeat("b", 256) + "&request_id=" + strings.Repeat("c", 128)},
		{"/write/history", "tag=" + url.QueryEscape("温度.点-1:值")},
		{"/configs/backups", ""}, {"/configs/audit", ""},
		{"/configs/backups/1.yaml", ""},
		{"/configs/backups/9223372036854775807.yaml", ""},
		{"/configs/backups/0000000000000000000000001.yaml", ""},
		{"/configs/projection", ""}, {"/configs/projection", "scope=all"},
		{"/configs/projection", "scope=global"}, {"/configs/projection", "scope=drivers&name=plc"},
		{"/configs/projection", "scope=transports&name=uplink"},
		{"/configs/projection", "scope=rules&name=plant.temperature"},
		{"/configs/projection", "scope=global&name=plc"}, {"/configs/projection", "name=inspection"},
		{"/diagnostics/snapshot", ""}, {"/diagnostics/snapshot", "limit=1"},
		{"/diagnostics/snapshot", "limit=200"},
		{"/diagnostics/snapshot", "driver=plc&transport=radio&tag=plant.temperature&include=driver_status%2Ctransport_status%2Cengine_stats%2Cscheduler_health%2Ctag_value%2Calerts%2Crules%2Cdead_letters%2Cwrite_history%2Clogs%2Clatency%2Cdata_age&limit=200"},
		{"/diagnostics/snapshot", "include=stats,dlq"},
		{"/diagnostics/snapshot", "since=2026-01-01T00:00:00.123456789Z&until=2026-01-01T01:00:00.123456789%2B01:00"},
		{"/tags/catalog", ""}, {"/tags/catalog", "driver=plc&limit=1&cursor=0"},
		{"/tags/catalog", "driver=inspection&limit=500&cursor=9223372036854775807"},
	}
	for _, tc := range cases {
		t.Run(tc.path+"?"+tc.raw, func(t *testing.T) {
			if !extraReadRoute(tc.path, tc.raw) {
				t.Fatal("valid fixed-backend GET was rejected")
			}
		})
	}
}

func TestExtraReadRouteRejectsNonReadPaths(t *testing.T) {
	paths := []string{
		"", "/", "/drivers", "/stats", "/tags/snapshot", "/tags/stream", "/memory", "/traffic",
		"/configs/raw", "/drivers/radio", "/drivers/derived", "/drivers/radio/tags", "/drivers/plc/stats",
		"/drivers/plc/pause", "/drivers/plc/resume", "/drivers/plc/test", "/drivers/plc/control",
		"/drivers/plc/write", "/drivers/plc/tags/write", "/drivers/plc/restore", "/control", "/test", "/restore",
		"/write", "/write/batch", "/write/failed/retry", "/write/failed/clear", "/write/failed/replay",
		"/configs/reload", "/configs/backups/create", "/configs/backups/1.yaml/restore",
		"/rules/preview", "/diagnostics", "/diagnostics/snapshot/control", "/tags/catalog/export",
		"/metrics/", "//metrics", "/METRICS", "/metrics?x=1", "http://localhost/metrics",
		"/configs/backups/../edge.yaml", "/configs/backups/%2e%2e%2fedge.yaml",
		"/configs/backups/..%5Cedge.yaml", "/configs/backups/1.yaml/..", "/configs/backups/1.yaml%00",
		"/configs/backups/+1.yaml", "/configs/backups/-1.yaml", "/configs/backups/0.yaml",
		"/configs/backups/0000000000000000000000000.yaml", "/configs/backups/10000000000000000000000000.yaml",
		"/configs/backups/9223372036854775808.yaml", "/configs/backups/1.yml", "/configs/backups/1.YAML",
		"/configs/backups/1.yaml.bak", "/configs/backups/１.yaml", "/configs/backups/1.yaml\n",
	}
	for _, path := range paths {
		if extraReadRoute(path, "") {
			t.Errorf("unexpected authorization for %q", path)
		}
	}
	for _, path := range []string{"/drivers/paused", "/drivers/plc", "/drivers/plc/tags", "/metrics", "/configs/backups", "/configs/audit", "/configs/backups/1.yaml"} {
		for _, raw := range []string{"x=1", "source=1", "download=1", "", "&"} {
			if raw != "" && extraReadRoute(path, raw) {
				t.Errorf("query was authorized for no-query path %q?%s", path, raw)
			}
		}
	}
}

func TestExtraReadRouteQueryMatrix(t *testing.T) {
	cases := []struct {
		path string
		bad  []string
	}{
		{"/write/failed", []string{
			"source=all", "source=ENGINE", "source=engine&source=engine", "source=&source=ingress",
			"driver=plc", "tag=x", "source=engine&limit=1", "source", "%73ource=engine", "source=engine&%73ource=engine",
			"source=ingress%00", "source=engine+", "source=engine;source=ingress", "source=%ZZ", "&source=engine", "source=engine&",
		}},
		{"/write/history", []string{
			"unknown=1", "source=engine", "driver=plc&driver=plc", "tag=x&tag=y", "since=2026-01-01T00:00:00Z&since=2026-01-01T00:00:00Z",
			"limit=1&limit=1", "request_id=r&request_id=r", "%64river=plc", "driver", "tag=", "driver=", "request_id=", "since=", "limit=",
			"limit=0", "limit=101", "limit=-1", "limit=+1", "limit=%2B1", "limit=01", "limit=1.0", "limit=1e2", "limit=18446744073709551616",
			"request_id=a/b", "request_id=a%26b", "request_id=" + strings.Repeat("r", 129), "request_id=中文",
			"driver=" + strings.Repeat("d", 129), "tag=" + strings.Repeat("t", 257),
			"tag=" + url.QueryEscape(strings.Repeat("温", 86)),
			"tag=../secret", "driver=%2e%2e", "tag=x%2Fy", "tag=x%5Cy", "tag=x%3Fy", "tag=x%26y", "tag=x%3Dy", "tag=x%00y", "tag=%FF", "tag=x+y",
			"tag=%252e%252e", "driver=a%0Ab", "tag=%3Cscript%3E", "tag=x%3By", "tag=%24%7Benv%7D",
		}},
		{"/configs/projection", []string{
			"scope=", "scope=GLOBAL", "scope=raw", "scope=all&scope=all", "name=", "name=plc&name=plc", "scope=all&source=1", "name=../edge", "name=plc%2Ftags",
			"name=" + strings.Repeat("n", 129), "%73cope=all", "scope", "scope=all&", "scope=all&&name=plc",
		}},
		{"/diagnostics/snapshot", []string{
			"limit=0", "limit=201", "limit=01", "limit=-1", "limit=NaN", "limit=18446744073709551616", "limit=1&limit=2",
			"include=", "include=unknown", "include=driver_status,", "include=,driver_status", "include=driver_status,,logs",
			"include=logs,logs", "include=engine_stats,stats", "include=dlq,dead_letters", "include=driver_status&include=logs", "include=Logs", "include=logs,+rules",
			"driver=plc&driver=plc", "transport=radio&transport=radio", "tag=x&tag=x", "driver=", "transport=", "tag=", "unknown=1", "device=1", "group=1",
			"driver=" + strings.Repeat("d", 129), "transport=" + strings.Repeat("t", 129), "tag=" + strings.Repeat("a", 257),
			"since=2026-01-02T00:00:00Z&until=2026-01-01T00:00:00Z", "since=2026-01-01T00:00:00Z&until=2026-01-01T00:00:00%2B01:00",
			"until=", "since=2026-01-01T00:00:00Z&since=2026-01-01T00:00:00Z", "until=2026-01-01T00:00:00Z&until=2026-01-01T00:00:00Z",
		}},
		{"/tags/catalog", []string{
			"device=plc", "group=g", "tag=t", "driver=", "driver=plc&driver=plc", "limit=0", "limit=501", "limit=-1", "limit=01", "limit=1.0",
			"cursor=-1", "cursor=+1", "cursor=%2B1", "cursor=00", "cursor=1e2", "cursor=1.0", "cursor=9223372036854775808", "cursor=18446744073709551616", "cursor=", "cursor=0&cursor=0", "limit=1&limit=1",
			"driver=" + strings.Repeat("d", 129), "driver=../plc", "cursor=1;limit=2", "%63ursor=0",
		}},
	}
	for _, tc := range cases {
		for _, raw := range tc.bad {
			t.Run(tc.path+"?"+raw, func(t *testing.T) {
				if extraReadRoute(tc.path, raw) {
					t.Fatal("unsafe/ambiguous query authorized")
				}
			})
		}
	}
	badTimes := []string{
		"2026-01-01", "2026-1-01T00:00:00Z", "2026-01-01T0:00:00Z", "2026-01-01t00:00:00z",
		"2026-01-01T00:00:00", "2026-02-30T00:00:00Z", "2026-01-01T24:00:00Z", "2026-01-01T00:60:00Z", "2026-01-01T00:00:60Z",
		"2026-01-01T00:00:00,5Z", "2026-01-01T00:00:00.1234567890Z", "2026-01-01T00:00:00+24:00", "2026-01-01T00:00:00+00:60",
		"2026-01-01T00:00:00Z ", "2026-01-01T00:00:00Z\n",
	}
	for _, value := range badTimes {
		for _, path := range []string{"/write/history", "/diagnostics/snapshot"} {
			if extraReadRoute(path, "since="+url.QueryEscape(value)) {
				t.Errorf("invalid timestamp authorized: %s %q", path, value)
			}
		}
	}
	if extraReadRoute("/diagnostics/snapshot", "include="+strings.Repeat("a", 2041)) {
		t.Fatal("raw query >2048 bytes authorized")
	}
}

const readonlyEdgeCanary = "ReadJSONEdgeCanaryH7J9K2M4"
const readonlyRelayCanary = "ReadJSONRelayCanaryR8S6T5V3"

func readonlyTestGateway() *gateway {
	return &gateway{stations: map[string]station{
		"edge":  {secret: readonlyEdgeCanary},
		"relay": {secret: readonlyRelayCanary},
	}}
}

func readonlyDecode(t testing.TB, data []byte) any {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

func readonlyObject(t testing.TB, value any) map[string]any {
	t.Helper()
	object, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("expected object, got %T", value)
	}
	return object
}

func readonlyArray(t testing.TB, value any) []any {
	t.Helper()
	array, ok := value.([]any)
	if !ok {
		t.Fatalf("expected array, got %T", value)
	}
	return array
}

func readonlyProject(t testing.TB, path, raw string) ([]byte, map[string]any) {
	t.Helper()
	data, err := readonlyTestGateway().projectReadJSON(path, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	readonlyAssertNoSecrets(t, data)
	return data, readonlyObject(t, readonlyDecode(t, data))
}

func readonlyAssertNoSecrets(t testing.TB, data []byte, additional ...string) {
	t.Helper()
	for _, secret := range append([]string{readonlyEdgeCanary, readonlyRelayCanary}, additional...) {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatalf("public JSON leaked a credential canary (%d bytes)", len(secret))
		}
	}
}

func TestReadJSONNonemptyDeadLetters(t *testing.T) {
	raw := `{
		"failed_writes":[
			{"command":{"driver":"plc","device":"rack-1","tag":"setpoint","value":18446744073709551615,"type":"uint64","source":"command","remote":"192.0.2.10:4321","request_id":"dlq-1","raw":true,"write_revision":"private-revision"},"error":"` + readonlyEdgeCanary + ` failed; ` + readonlyRelayCanary + ` unavailable","failed_at":"2026-01-01T01:00:00Z","attempts":7,"transport":"uplink"},
			{"command":{"driver":"plant","device":"tank-1","tag":"valve","value":{"password":"nested-value-secret","arbitrary":"payload-secret"},"type":"json","request_id":"dlq-2"},"error":"http://url-user:url-password@peer.invalid/path?token=query-secret&safe=1","failed_at":"2026-01-01T02:00:00Z","attempts":2}
		],"count":2,"command_retry_count":9,"targets":["plc/setpoint","plant/valve"],"timestamp":"2026-01-01T03:00:00Z","retry":{"enabled":false,"remaining":5}}
	`
	for _, path := range []string{"/write/failed", "/write/failed?source=ingress"} {
		data, object := readonlyProject(t, path, raw)
		readonlyAssertNoSecrets(t, data, "nested-value-secret", "payload-secret", "url-user", "url-password", "query-secret", "192.0.2.10", "private-revision")
		rows := readonlyArray(t, object["failed_writes"])
		if object["count"] != json.Number("2") || len(rows) != 2 || object["command_retry_count"] != json.Number("9") {
			t.Fatal("nonempty DLQ count/retry budget changed")
		}
		for i, value := range rows {
			row := readonlyObject(t, value)
			command := readonlyObject(t, row["command"])
			if command["value"] != redacted || command["request_id"] != fmt.Sprintf("dlq-%d", i+1) {
				t.Fatal("write value not explicitly redacted, or identity lost")
			}
			if _, exists := command["write_revision"]; exists {
				t.Fatal("writable revision leaked")
			}
			if row["error"] == "" || row["failed_at"] == "" {
				t.Fatal("error/time removed instead of sanitized")
			}
		}
		first := readonlyObject(t, rows[0])
		if first["attempts"] != json.Number("7") || first["transport"] != "uplink" || readonlyObject(t, first["command"])["remote"] != redacted {
			t.Fatal("attempts/transport/remote projection incorrect")
		}
		// Struct field types mirror Dashboard's DeadLetterEntry / WriteCommand.
		var frontend struct {
			FailedWrites []struct {
				Command struct {
					Driver, Device, Tag, Type string
					Value                     any
					Raw                       bool
					RequestID                 string `json:"request_id"`
				} `json:"command"`
				Error     string `json:"error"`
				FailedAt  string `json:"failed_at"`
				Attempts  int    `json:"attempts"`
				Transport string `json:"transport"`
			} `json:"failed_writes"`
			Count int `json:"count"`
		}
		if err := json.Unmarshal(data, &frontend); err != nil || frontend.Count != len(frontend.FailedWrites) || frontend.FailedWrites[0].Command.Value != redacted {
			t.Fatalf("Dashboard DLQ shape is not parseable: %v", err)
		}
	}
}

func TestReadJSONNonemptyWriteHistory(t *testing.T) {
	raw := `{
		"writes":[
			{"timestamp":"2026-01-01T01:00:00Z","driver":"plc","device":"rack-1","tag":"setpoint","value":9223372036854775807,"type":"int64","success":true,"source":"api","remote":"198.51.100.1:123","raw":true,"request_id":"history-1"},
			{"timestamp":"2026-01-01T02:00:00Z","driver":"plant","device":"tank-1","tag":"valve","value":false,"type":"bool","success":false,"error":"` + readonlyEdgeCanary + ` failed","source":"command","request_id":"history-2"},
			{"timestamp":"2026-01-01T03:00:00Z","driver":"inspection","device":"camera-1","tag":"capture","value":"` + readonlyRelayCanary + `","type":"string","success":false,"outcome_unknown":true,"error":"delivery unknown","source":"api-batch","remote":"http://private-user:private-pass@peer.invalid/","request_id":"history-3"}
		],"count":3,"total":19,"has_more":true,"limit":3,"capacity":1000,"persistence_configured":false}
	`
	data, object := readonlyProject(t, "/write/history", raw)
	readonlyAssertNoSecrets(t, data, "198.51.100.1", "private-user", "private-pass")
	rows := readonlyArray(t, object["writes"])
	if len(rows) != 3 || object["count"] != json.Number("3") || object["total"] != json.Number("19") || object["has_more"] != true || object["persistence_configured"] != false {
		t.Fatal("history pagination/persistence evidence changed")
	}
	before := readonlyObject(t, readonlyDecode(t, []byte(raw)))
	originalRows := readonlyArray(t, before["writes"])
	for i, value := range rows {
		row := readonlyObject(t, value)
		original := readonlyObject(t, originalRows[i])
		for _, field := range []string{"timestamp", "driver", "device", "tag", "type", "success", "source", "raw", "request_id", "outcome_unknown"} {
			if !reflect.DeepEqual(row[field], original[field]) {
				t.Fatalf("history[%d].%s changed", i, field)
			}
		}
		if row["value"] != redacted {
			t.Fatal("history write value not redacted")
		}
		if _, exists := original["remote"]; exists && row["remote"] != redacted {
			t.Fatal("history remote not redacted")
		}
	}
	var frontend struct {
		Writes []struct {
			Timestamp, Driver, Device, Tag, Value, Type, Source string
			Success, Raw                                        bool
			OutcomeUnknown                                      bool   `json:"outcome_unknown"`
			RequestID                                           string `json:"request_id"`
		}
		Count, Total, Limit, Capacity int
		HasMore                       bool `json:"has_more"`
		PersistenceConfigured         bool `json:"persistence_configured"`
	}
	if err := json.Unmarshal(data, &frontend); err != nil || len(frontend.Writes) != 3 || frontend.Writes[0].Value != redacted || !frontend.Writes[0].Success || !frontend.Writes[2].OutcomeUnknown {
		t.Fatalf("Dashboard history shape is not parseable: %v", err)
	}
}

func TestReadJSONDriversReadonlyWithoutInventingStatus(t *testing.T) {
	status := `{"name":"plc","type":"modbus","state":3,"last_read":"2026-01-01T00:00:00Z","last_error":"` + readonlyEdgeCanary + ` disconnected","tag_count":17,"read_count":18446744073709551615,"error_count":9223372036854775807,"reconnect_count":4,"can_write":true,"write_route":"direct","write_revision":"must-not-publish","capabilities":{"can_read":true,"can_write":false,"can_subscribe":false,"batch_read":true,"max_batch_size":128},"extension":{"connected":false,"enabled":true}}`
	cases := []struct{ path, raw string }{
		{"/drivers", `{"drivers":[` + status + `]}`},
		{"/drivers/plc", status}, {"/drivers/filtered", strings.ReplaceAll(status, `"name":"plc"`, `"name":"filtered"`)},
		{"/drivers/plant", strings.ReplaceAll(status, `"name":"plc"`, `"name":"plant"`)},
		{"/drivers/inspection", strings.ReplaceAll(status, `"name":"plc"`, `"name":"inspection"`)},
		{"/stats", `{"read_count":18446744073709551615,"driver_stats":{"plc":` + status + `},"transport_stats":{"uplink":{"connected":false,"sent_count":18446744073709551615}},"runtime_extension":{"enabled":false}}`},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			data, object := readonlyProject(t, tc.path, tc.raw)
			readonlyAssertNoSecrets(t, data, "must-not-publish")
			var driver map[string]any
			switch tc.path {
			case "/drivers":
				rows := readonlyArray(t, object["drivers"])
				if len(rows) != 1 {
					t.Fatal("invented or omitted drivers")
				}
				driver = readonlyObject(t, rows[0])
			case "/stats":
				drivers := readonlyObject(t, object["driver_stats"])
				if len(drivers) != 1 || object["read_count"] != json.Number("18446744073709551615") {
					t.Fatal("stats inventory/counters changed")
				}
				driver = readonlyObject(t, drivers["plc"])
			default:
				driver = object
			}
			if driver["can_write"] != false || driver["write_route"] != "none" {
				t.Fatal("driver not read-only")
			}
			if _, exists := driver["write_revision"]; exists {
				t.Fatal("driver write_revision present")
			}
			if driver["state"] != json.Number("3") || driver["read_count"] != json.Number("18446744073709551615") || driver["error_count"] != json.Number("9223372036854775807") || driver["last_error"] == "" {
				t.Fatal("driver health/counters were falsified")
			}
			capabilities := readonlyObject(t, driver["capabilities"])
			if capabilities["can_read"] != true || capabilities["can_subscribe"] != false || capabilities["batch_read"] != true || capabilities["max_batch_size"] != json.Number("128") {
				t.Fatal("typed capabilities changed")
			}
			var frontend struct {
				Name           string `json:"name"`
				State          int    `json:"state"`
				CanWrite       bool   `json:"can_write"`
				WriteRoute     string `json:"write_route"`
				ReadCount      uint64 `json:"read_count"`
				ErrorCount     uint64 `json:"error_count"`
				ReconnectCount uint64 `json:"reconnect_count"`
			}
			body, _ := json.Marshal(driver)
			if err := json.Unmarshal(body, &frontend); err != nil || frontend.CanWrite || frontend.State != 3 || frontend.ReadCount != ^uint64(0) {
				t.Fatalf("Dashboard DriverStatus shape is not parseable: %v", err)
			}
		})
	}
}

func TestReadJSONAuditRetainsEvidenceAndRedactsContext(t *testing.T) {
	raw := `{"changes":[{"at":"2026-01-01T00:00:00Z","action":"patch","remote":"203.0.113.4:4567","keys":["drivers.plc","/private/deployment/edge.yaml","` + readonlyEdgeCanary + `"],"details":"operator-context-password=private-value ` + readonlyRelayCanary + `"},{"at":"2026-01-02T00:00:00Z","action":"reload","details":"","keys":[]}],"count":2}`
	data, object := readonlyProject(t, "/configs/audit", raw)
	readonlyAssertNoSecrets(t, data, "203.0.113.4", "/private/deployment", "operator-context-password", "private-value")
	changes := readonlyArray(t, object["changes"])
	first := readonlyObject(t, changes[0])
	if len(changes) != 2 || object["count"] != json.Number("2") || first["at"] != "2026-01-01T00:00:00Z" || first["action"] != "patch" || first["remote"] != redacted || first["details"] != redacted {
		t.Fatal("audit evidence changed or sensitive context retained")
	}
	keys := readonlyArray(t, first["keys"])
	if len(keys) != 3 || keys[0] != "drivers.plc" || keys[1] != redacted || keys[2] != redacted {
		t.Fatal("audit key list shape/context incorrect")
	}
	var frontend struct {
		Changes []struct {
			At, Action, Remote, Details string
			Keys                        []string
		}
		Count int
	}
	if err := json.Unmarshal(data, &frontend); err != nil || len(frontend.Changes) != 2 {
		t.Fatalf("Dashboard audit shape is not parseable: %v", err)
	}
}

func TestReadJSONConfigMetadataAndGeneralRedaction(t *testing.T) {
	for _, path := range []string{"/configs", "/configs/projection"} {
		for _, flag := range []bool{true, false} {
			raw := fmt.Sprintf(`{"schema_version":"corec.config_projection.v1","global":{"api":{"secret-set":%t,"secret_set":%t,"secret":"%s","tls_enabled":false,"enabled":true}},"credentials":{"password":"unknown-pass","api_key":"unknown-key","authorization":"Bearer unknown-bearer","cookie":"unknown-cookie","nested":{"refresh_token":"unknown-token"}},"headers":{"X-Custom-Credential":"unknown-header","X-Other":"unknown-header-two"},"url":"https://url-user:url-pass@peer.invalid/path?password=query-pass&safe=public","message":"%s plus %s","%s":{"enabled":false},"unchanged":{"can_read":true,"can_subscribe":false,"batch_read":true,"capacity":1000}}`, flag, flag, readonlyEdgeCanary, readonlyEdgeCanary, readonlyRelayCanary, readonlyRelayCanary)
			data, object := readonlyProject(t, path, raw)
			readonlyAssertNoSecrets(t, data, "unknown-pass", "unknown-key", "unknown-bearer", "unknown-cookie", "unknown-token", "unknown-header", "url-user", "url-pass", "query-pass")
			api := readonlyObject(t, readonlyObject(t, object["global"])["api"])
			if api["secret-set"] != flag || api["secret_set"] != flag || api["tls_enabled"] != false || api["enabled"] != true || api["secret"] != redacted {
				t.Fatal("config boolean metadata stringified or secret leaked")
			}
			if !strings.Contains(object["url"].(string), "safe=public") {
				t.Fatal("non-sensitive URL query removed")
			}
			for _, value := range readonlyObject(t, object["headers"]) {
				if value != redacted {
					t.Fatal("a custom HTTP header value was not redacted")
				}
			}
			if object["credentials"] != redacted {
				for key, value := range readonlyObject(t, object["credentials"]) {
					if key != "nested" && value != redacted {
						t.Fatal("a sensitive credential field was not redacted")
					}
				}
			}
			if _, exists := object[redacted]; !exists {
				t.Fatal("station secret in object key was not scrubbed")
			}
		}
	}
}

func TestReadJSONEscapedSecretsAreDecodedBeforeRedaction(t *testing.T) {
	escape := func(value string) string {
		var output strings.Builder
		for _, r := range value {
			fmt.Fprintf(&output, `\u%04x`, r)
		}
		return output.String()
	}
	raw := `{"message":"` + escape(readonlyEdgeCanary) + `/` + escape(readonlyRelayCanary) + `","` + escape(readonlyEdgeCanary) + `":{"enabled":false},"counter":18446744073709551615}`
	_, object := readonlyProject(t, "/ordinary", raw)
	if object["message"] != redacted+"/"+redacted || object["counter"] != json.Number("18446744073709551615") {
		t.Fatal("escaped station secrets survived decoding, or counter rounded")
	}
	if _, exists := object[redacted]; !exists {
		t.Fatal("escaped station secret in object key survived decoding")
	}
}

func TestReadJSONTelemetryNumberTokensAndBytesUnchanged(t *testing.T) {
	// These number lexemes must survive even when a nearby field is redacted.
	raw := `{"tags":{"plc":{"counter":{"value":18446744073709551615,"type":"uint64","quality":0,"timestamp":9223372036854775807},"negative":{"value":-9223372036854775808},"fraction":{"value":1.2300},"exponent":{"value":1E+02},"negative_zero":{"value":-0},"bytes":{"value":"AP+A/w==","type":"bytes"}}},"complete":false,"secret":"force-a-real-projection","extension":[null,false,{},[]]}`
	for _, path := range []string{"/tags/snapshot", "/drivers/plc/tags"} {
		data, object := readonlyProject(t, path, raw)
		for _, token := range []string{"18446744073709551615", "9223372036854775807", "-9223372036854775808", "1.2300", "1E+02", "-0"} {
			if !bytes.Contains(data, []byte(`"value":`+token)) && !bytes.Contains(data, []byte(`"timestamp":`+token)) {
				t.Fatalf("numeric lexeme changed: %s", token)
			}
		}
		plc := readonlyObject(t, readonlyObject(t, object["tags"])["plc"])
		if readonlyObject(t, plc["bytes"])["value"] != "AP+A/w==" || object["complete"] != false {
			t.Fatal("non-write bytes/boolean metadata changed")
		}
		original := readonlyObject(t, readonlyDecode(t, []byte(raw)))
		original["secret"] = redacted
		if !reflect.DeepEqual(object, original) {
			t.Fatal("unrelated telemetry shape/value changed")
		}
	}
}

func TestReadJSONUnchangedBodiesRetainEveryValue(t *testing.T) {
	cases := []struct{ path, raw string }{
		{"/transports/uplink", "{\n  \"name\":\"uplink\", \"runtime_status\":{\"connected\":false,\"reconnect_count\":18446744073709551615,\"unknown\":[{},[],null,false]}, \"enabled\":true\n}\n"},
		{"/tags/catalog", ` {"tags":[{"driver":"plc","name":"temperature","address":"D1","type":"float64","protect":"read-only"}],"total":1,"next_cursor":"1"} `},
		{"/drivers/paused", `{"paused":["plc"]}`},
		{"/configs/backups", `{"backups":[{"name":"1.yaml","timestamp":9223372036854775807,"size":18446744073709551615}],"count":1}`},
		{"/ordinary", " [null, {}, [], false, 18446744073709551615, 1.2300, \"AP+A/w==\"]\n"},
		{"/ordinary", "null"}, {"/ordinary", "true"},
		{"/write/failed", `{"failed_writes":[],"count":0,"command_retry_count":0}`},
		{"/write/history", `{"writes":[],"count":0,"total":0,"has_more":false,"capacity":1000,"persistence_configured":false}`},
		{"/configs/audit", `{"changes":[],"count":0}`},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			data, err := readonlyTestGateway().projectReadJSON(tc.path, []byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(readonlyDecode(t, data), readonlyDecode(t, []byte(tc.raw))) {
				t.Fatal("public body lost a field, shape, or exact numeric token")
			}
		})
	}
}

func TestReadJSONDiagnosticsMasksOnlyWriteValues(t *testing.T) {
	raw := `{"schema_version":"corec.diagnostics.snapshot.v1","captured_at":"2026-01-01T00:00:00Z","evidence":[
		{"id":"write-1","kind":"write_history","timestamp":"2026-01-01T00:00:00Z","values":{"value":true,"value_redacted":false,"success":false,"outcome_unknown":true,"request_id":"diag-1"}},
		{"id":"dlq-1","kind":"dead_letters","timestamp":"2026-01-01T00:00:00Z","values":{"value":18446744073709551615,"value_redacted":false,"attempts":8,"error":"` + readonlyRelayCanary + ` failed"}},
		{"id":"tag-1","kind":"tag_value","values":{"value":18446744073709551615,"type":"uint64","quality":0}},
		{"id":"driver-1","kind":"driver_status","values":{"state":"error","has_error":true,"read_count":18446744073709551615,"paused":false}},
		{"id":"driver-2","kind":"driver_status","values":{"state":"disconnected","can_write":true,"write_route":"direct","write_revision":"private-revision"}},
		{"id":"stats-1","kind":"engine_stats","values":{"driver_stats":{"plc":{"state":0,"can_write":true,"write_route":"direct","write_revision":"private-revision"}}}}
	],"gaps":[{"kind":"logs","status":"unavailable","reason":"logs not retained"}],"evidence_total":6}`
	data, object := readonlyProject(t, "/diagnostics/snapshot", raw)
	readonlyAssertNoSecrets(t, data, "private-revision")
	evidence := readonlyArray(t, object["evidence"])
	if len(evidence) != 6 || object["evidence_total"] != json.Number("6") {
		t.Fatal("diagnostic evidence omitted or synthesized")
	}
	for i := 0; i < 2; i++ {
		values := readonlyObject(t, readonlyObject(t, evidence[i])["values"])
		if values["value"] != redacted || values["value_redacted"] != true {
			t.Fatal("diagnostic write value not clearly redacted")
		}
	}
	values := readonlyObject(t, readonlyObject(t, evidence[2])["values"])
	if values["value"] != json.Number("18446744073709551615") {
		t.Fatal("ordinary telemetry redacted or rounded")
	}
	values = readonlyObject(t, readonlyObject(t, evidence[3])["values"])
	if values["state"] != "error" || values["has_error"] != true || values["paused"] != false {
		t.Fatal("diagnostic real driver state changed")
	}
	if _, exists := values["can_write"]; exists {
		t.Fatal("fabricated a previously absent diagnostic capability")
	}
	values = readonlyObject(t, readonlyObject(t, evidence[4])["values"])
	if values["can_write"] != false || values["write_route"] != "none" || values["state"] != "disconnected" {
		t.Fatal("diagnostic capabilities contradict read-only gateway")
	}
	gap := readonlyObject(t, readonlyArray(t, object["gaps"])[0])
	if gap["status"] != "unavailable" || gap["reason"] != "logs not retained" {
		t.Fatal("unavailable diagnostics falsely made successful")
	}
}

func TestReadJSONAlertIdentityIsNotAnAPIKey(t *testing.T) {
	raw := `{"alerts":[{"key":"rule-a|plc|temperature","rule":"rule-a","driver":"plc","tag":"temperature","message":"` + readonlyEdgeCanary + ` failed","active":true}],"history":[{"alert":{"key":"rule-b|plant|level","message":"` + readonlyRelayCanary + ` failed","active":false},"action":"resolved","timestamp":"2026-01-01T00:00:00Z"}],"extension":{"key":"private-generic-key"}}`
	_, object := readonlyProject(t, "/alerts", raw)
	alert := readonlyObject(t, readonlyArray(t, object["alerts"])[0])
	history := readonlyObject(t, readonlyArray(t, object["history"])[0])
	if alert["key"] != "rule-a|plc|temperature" || readonlyObject(t, history["alert"])["key"] != "rule-b|plant|level" || readonlyObject(t, object["extension"])["key"] != redacted {
		t.Fatal("alert identities erased, or unrelated credential key unmasked")
	}
}

func TestReadJSONFailsClosedWithoutReturningSource(t *testing.T) {
	cases := []struct{ path, raw string }{
		{"/ordinary", ""}, {"/ordinary", "{\"secret\":\"" + readonlyEdgeCanary + "\""},
		{"/ordinary", `{"a":1} {"a":2}`}, {"/ordinary", `{"a":NaN}`}, {"/ordinary", `{"a":01}`},
		{"/ordinary", `{"a":1,"a":2}`}, {"/ordinary", `{"a":1,"\u0061":2}`},
		{"/ordinary", "\"\xff\""}, {"/ordinary", strings.Repeat("[", 66) + "0" + strings.Repeat("]", 66)},
		{"/ordinary", `{"` + readonlyEdgeCanary + `":1,"` + redacted + `":2}`},
		{"/write/failed", `[]`}, {"/write/failed", `{"count":1,"failed_writes":null}`},
		{"/write/failed", `{"count":1,"failed_writes":[]}`}, {"/write/failed", `{"count":1,"failed_writes":[{"command":{}}]}`},
		{"/write/failed", `{"count":1,"failed_writes":[{"command":{"value":1,"remote":false}}]}`},
		{"/write/history", `{"count":1,"writes":[{"timestamp":"2026-01-01T00:00:00Z"}]}`},
		{"/write/history", `{"count":1,"writes":[{"value":null,"remote":123}]}`},
		{"/configs/audit", `{"count":1,"changes":[{"details":false}]}`},
		{"/configs/audit", `{"count":1,"changes":[{"keys":[1]}]}`},
		{"/stats", `{"driver_stats":{"plc":true}}`},
		{"/drivers/plc", `[]`}, {"/drivers", `{"drivers":[null]}`},
		{"/diagnostics/snapshot", `{"evidence":[{"kind":"write_history","values":[]}]}`},
	}
	for i, tc := range cases {
		t.Run(fmt.Sprintf("%d%s", i, tc.path), func(t *testing.T) {
			data, err := readonlyTestGateway().projectReadJSON(tc.path, []byte(tc.raw))
			if err == nil || data != nil {
				t.Fatal("invalid/unsafe evidence did not fail closed")
			}
			readonlyAssertNoSecrets(t, []byte(err.Error()))
		})
	}
	for _, path := range []string{"/drivers/plc", "/write/failed", "/write/history", "/configs/audit"} {
		_, object := readonlyProject(t, path, `{"error":"`+readonlyEdgeCanary+` unavailable"}`)
		if len(object) != 1 || object["error"] == "" {
			t.Fatal("an error was converted into fake empty success")
		}
	}
}

func TestReadJSONRootViewerCapabilityPreservesRuntime(t *testing.T) {
	for _, existingFlag := range []bool{false, true} {
		input, _ := json.Marshal(map[string]any{
			"service": "CoreC", "status": "degraded", "connected": false, "read_only": existingFlag,
			"runtime_extension": map[string]any{"read_count": json.Number("18446744073709551615"), "enabled": true},
		})
		_, object := readonlyProject(t, "/", string(input))
		expected := readonlyObject(t, readonlyDecode(t, input))
		expected["read_only"] = true
		if !reflect.DeepEqual(object, expected) {
			t.Fatal("gateway viewer flag missing, or upstream runtime evidence changed")
		}
	}
	_, object := readonlyProject(t, "/", `{"service":"CoreC","status":"running","count":0}`)
	if object["read_only"] != true || object["status"] != "running" || object["count"] != json.Number("0") {
		t.Fatal("viewer flag was not added to an unannotated root object")
	}
}

func TestReadJSONOpaqueURLFieldsRedactWithoutLosingStatus(t *testing.T) {
	const user = "OpaqueViewerUserCanary"
	const password = "OpaqueViewerPassCanary"
	for i, message := range []string{
		"dial:http://" + user + ":" + password + "@peer.invalid/path",
		"error:mongodb://" + user + ":" + password + "@peer.invalid/database?token=" + password,
		"dial:http://" + user + ":" + password + " @peer.invalid/path",
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			input, _ := json.Marshal(map[string]any{
				"message": message, "state": "error", "connected": false, "enabled": true,
				"runtime_status": map[string]any{"read_count": json.Number("18446744073709551615"), "reconnect_count": 7},
			})
			data, err := readonlyTestGateway().projectReadJSON("/transports/uplink", input)
			if err != nil {
				t.Fatal("an opaque URL field made the entire readable status unavailable")
			}
			readonlyAssertNoSecrets(t, data, user, password)
			expected := readonlyObject(t, readonlyDecode(t, input))
			expected["message"] = redacted
			if !reflect.DeepEqual(readonlyDecode(t, data), expected) {
				t.Fatal("opaque URL was not wholly redacted, or real state/counters changed")
			}
		})
	}
}

func TestReadJSONRelativeURLCredentialsPreserveRuntime(t *testing.T) {
	const user = "RelativeViewerUserCanary"
	const password = "RelativeViewerPassCanary"
	cases := []struct{ name, endpoint, want string }{
		{"scheme-relative", "//" + user + ":" + password + "@peer.invalid/path?safe=public&token=" + password, "//" + redacted + "@peer.invalid/path?safe=public&token=" + redacted},
		{"absolute-path", "/relative/path?token=" + password + "&safe=public", "/relative/path?safe=public&token=" + redacted},
		{"relative-path", "relative/path?password=" + password + "&safe=public", "relative/path?password=" + redacted + "&safe=public"},
		{"query-only", "?api_key=" + password + "&safe=public", "?api_key=" + redacted + "&safe=public"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			input, _ := json.Marshal(map[string]any{
				"endpoint": tc.endpoint, "connected": false, "state": "disconnected",
				"runtime_extension": map[string]any{"sent_count": json.Number("18446744073709551615"), "enabled": true},
			})
			data, err := readonlyTestGateway().projectReadJSON("/transports/uplink", input)
			if err != nil {
				t.Fatal("a safely separable relative URL made runtime status unavailable")
			}
			readonlyAssertNoSecrets(t, data, user, password)
			expected := readonlyObject(t, readonlyDecode(t, input))
			expected["endpoint"] = tc.want
			if !reflect.DeepEqual(readonlyDecode(t, data), expected) {
				t.Fatal("relative URL credentials survived, or unrelated runtime evidence changed")
			}
		})
	}
}

func TestReadJSONNestedURLCredentialsFailClosedOrRedact(t *testing.T) {
	const user = "NestedViewerUserCanary"
	const password = "NestedViewerPassCanary"
	input, _ := json.Marshal(map[string]any{
		"message": "http://peer.invalid/redirect?target=http://" + user + ":" + password + "@private.invalid/",
		"state":   "error", "read_count": json.Number("18446744073709551615"),
	})
	data, err := readonlyTestGateway().projectReadJSON("/ordinary", input)
	if err != nil {
		if data != nil {
			t.Fatal("failed closed but still returned sensitive data")
		}
		return
	}
	readonlyAssertNoSecrets(t, data, user, password)
	object := readonlyObject(t, readonlyDecode(t, data))
	if object["state"] != "error" || object["read_count"] != json.Number("18446744073709551615") {
		t.Fatal("safe nested-URL redaction changed real state/counters")
	}
}

func TestExtraReadRouteOverallQueryLimit(t *testing.T) {
	encoded := func(value string) string {
		var output strings.Builder
		for _, b := range []byte(value) {
			fmt.Fprintf(&output, "%%%02X", b)
		}
		return output.String()
	}
	raw := "driver=" + strings.Repeat("%61", 128) + "&transport=" + strings.Repeat("%62", 128) + "&tag=" + strings.Repeat("%63", 256) +
		"&since=" + encoded("2026-01-01T00:00:00.123456789+00:00") + "&until=" + encoded("2026-01-02T00:00:00.123456789+00:00")
	if len(raw) > 2048 || !extraReadRoute("/diagnostics/snapshot", raw) {
		t.Fatal("valid bounded selectors below total query cap were rejected")
	}
	raw += "&include=" + encoded("driver_status,transport_status,engine_stats,scheduler_health,tag_value,alerts,rules,dead_letters,write_history,logs,latency,data_age")
	if len(raw) <= 2048 {
		t.Fatal("test did not reach the overall raw-query bound")
	}
	if extraReadRoute("/diagnostics/snapshot", raw) {
		t.Fatal("individually valid fields bypassed total raw-query cap")
	}
}

func FuzzExtraReadRouteRejectsUnexpectedParameters(f *testing.F) {
	for _, seed := range []string{"", "limit=1", "driver=plc", "include=stats,dlq", "cursor=0", "%00", "&&", "source=ingress"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		for _, path := range []string{"/write/failed", "/write/history", "/configs/projection", "/diagnostics/snapshot", "/tags/catalog"} {
			if extraReadRoute(path, raw+"&readonly_unknown_parameter=1") {
				t.Fatal("unknown query parameter was authorized")
			}
		}
	})
}

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type pipelinePoint struct {
	Driver    string          `json:"driver"`
	Device    string          `json:"device,omitempty"`
	Tag       string          `json:"tag"`
	Type      string          `json:"type"`
	Quality   *int            `json:"quality,omitempty"`
	Stale     bool            `json:"is_stale"`
	Timestamp time.Time       `json:"timestamp"`
	Value     json.RawMessage `json:"value,omitempty"`
}

func (p pipelinePoint) key() string { return p.Driver + "/" + p.Device + "/" + p.Tag }

type pipelineSnapshot struct {
	Scope struct {
		Driver string `json:"driver"`
	} `json:"scope"`
	Complete bool            `json:"complete"`
	Points   []pipelinePoint `json:"points"`
}

// These tokens exercise real JSON forms, not just the type labels. In
// particular, no integer (including int8/uint8) passes through float64.
var pipelineTypeValues = map[string]string{
	"bool": "true", "int8": "-8", "int16": "-120", "int32": "-125000",
	"int64": "-123456789012", "uint8": "2", "uint16": "3", "uint32": "4500",
	"uint64": "1234567890123", "float32": "28.25", "float64": "0.15",
	"string": `"VISION-QC-01"`, "bytes": `"AP+AAX+lWgA="`,
}

func pipelineValue(kind string, raw json.RawMessage) (string, error) {
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if !json.Valid(raw) || d.Decode(&v) != nil || v == nil {
		return "", fmt.Errorf("%s: missing/null/invalid value %s", kind, raw)
	}
	switch kind {
	case "bool":
		if b, ok := v.(bool); ok {
			return strconv.FormatBool(b), nil
		}
	case "string", "bytes":
		if s, ok := v.(string); ok {
			if kind == "string" {
				return s, nil
			}
			b, err := base64.StdEncoding.Strict().DecodeString(s)
			return string(b), err
		}
	default:
		if n, ok := v.(json.Number); ok {
			if strings.HasPrefix(kind, "uint") {
				bits, err := strconv.Atoi(strings.TrimPrefix(kind, "uint"))
				if err == nil && (bits == 8 || bits == 16 || bits == 32 || bits == 64) {
					x, err := strconv.ParseUint(n.String(), 10, bits)
					return strconv.FormatUint(x, 10), err
				}
			} else if strings.HasPrefix(kind, "int") {
				bits, err := strconv.Atoi(strings.TrimPrefix(kind, "int"))
				if err == nil && (bits == 8 || bits == 16 || bits == 32 || bits == 64) {
					x, err := strconv.ParseInt(n.String(), 10, bits)
					return strconv.FormatInt(x, 10), err
				}
			} else if kind == "float32" || kind == "float64" {
				bits, _ := strconv.Atoi(strings.TrimPrefix(kind, "float"))
				x, err := strconv.ParseFloat(n.String(), bits)
				return strconv.FormatFloat(x, 'g', -1, bits), err
			}
		}
	}
	return "", fmt.Errorf("%s: wrong JSON shape %s", kind, raw)
}

type pipelineReference struct{ kind, value string }

// Read the two deliberately inline point tables with a narrow syntax check.
// Fail if their syntax changes instead of silently undercounting.
// XML is the oracle for every static OPC UA value; native --populate nodes are
// additional points, so the inspection snapshot/stream count is never fixed.
func pipelineFixtures(t *testing.T) (map[string]map[string]string, map[string]pipelineReference) {
	t.Helper()
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	want := map[string]string{
		"plc//counter": "uint16", "plc//temperature": "float32", "filtered//temperature": "float32",
		"radio/warehouse-01/temperature_c": "float64", "radio/warehouse-01/humidity_pct": "float64",
	}
	inspectionIDs := make(map[string]string)
	tagLine := regexp.MustCompile(`(?m)^\s*-\s*\{name:\s*([\w]+),\s*address:\s*"([^"]+)",\s*type:\s*([\w]+)[,}]`)
	entries := regexp.MustCompile(`(?m)^\s*-\s+`)
	for driver, path := range map[string]string{"plant": "configs/modbus-tags.yaml", "inspection": "configs/inspection.yaml"} {
		data := read(path)
		matches := tagLine.FindAllSubmatch(data, -1)
		if len(matches) == 0 || len(matches) != len(entries.FindAll(data, -1)) || driver == "plant" && len(matches) != 48 {
			t.Fatalf("%s: incomplete inline point-table parser (%d entries)", path, len(matches))
		}
		for _, m := range matches {
			key := driver + "//" + string(m[1])
			if _, exists := want[key]; exists {
				t.Fatalf("%s: duplicate %s", path, key)
			}
			want[key] = string(m[3])
			if driver == "inspection" {
				_, id, ok := strings.Cut(string(m[2]), ";")
				if !ok || inspectionIDs[id] != "" {
					t.Fatalf("%s: invalid/duplicate node %s", path, m[2])
				}
				inspectionIDs[id] = key
			}
		}
	}
	var nodes struct {
		Variables []struct {
			ID    string `xml:"NodeId,attr"`
			Value struct {
				Scalar struct {
					XMLName xml.Name
					Text    string `xml:",chardata"`
				} `xml:",any"`
			} `xml:"Value"`
		} `xml:"UAVariable"`
	}
	if err := xml.Unmarshal(read("devices/inspection.xml"), &nodes); err != nil {
		t.Fatal(err)
	}
	xmlTypes := map[string]string{
		"Boolean": "bool", "SByte": "int8", "Int16": "int16", "Int32": "int32", "Int64": "int64",
		"Byte": "uint8", "UInt16": "uint16", "UInt32": "uint32", "UInt64": "uint64",
		"Float": "float32", "Double": "float64", "String": "string", "ByteString": "bytes",
	}
	refs, kinds := make(map[string]pipelineReference), make(map[string]bool)
	for _, node := range nodes.Variables {
		_, id, _ := strings.Cut(node.ID, ";") // XML ns=1 is imported at runtime as ns=2.
		key := inspectionIDs[id]
		kind := xmlTypes[node.Value.Scalar.XMLName.Local]
		if key == "" || kind == "" || want[key] != kind {
			t.Fatalf("XML node %s missing from point table or mistyped (%s, %s)", node.ID, key, kind)
		}
		raw := json.RawMessage(node.Value.Scalar.Text)
		if kind == "string" || kind == "bytes" {
			raw, _ = json.Marshal(node.Value.Scalar.Text)
		}
		value, err := pipelineValue(kind, raw)
		if err != nil {
			t.Fatalf("XML %s: %v", node.ID, err)
		}
		refs[key], kinds[kind] = pipelineReference{kind, value}, true
	}
	if len(refs) < 20 || len(kinds) != len(pipelineTypeValues) {
		t.Fatalf("XML: got %d static values / %d types, want at least 20 / 13", len(refs), len(kinds))
	}
	binary := refs["inspection//inspection_reference_frame_bytes"].value
	if binary != string([]byte{0, 0xff, 0x80, 1, 0x7f, 0xa5, 0x5a, 0}) || utf8.ValidString(binary) {
		t.Fatal("XML ByteString must retain the actual eight non-UTF-8 binary bytes")
	}
	derivedLine := regexp.MustCompile(`^\s*-\s*\{name:\s*([\w]+),.*\btype:\s*([\w]+)[,}]`)
	addDerived := func(path string, target map[string]string) {
		t.Helper()
		active, count := false, 0
		for _, line := range strings.Split(string(read(path)), "\n") {
			if line == "derived-tags:" {
				active = true
				continue
			}
			if !active || strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
				continue
			}
			if line[0] != ' ' && line[0] != '\t' {
				break
			}
			m := derivedLine.FindStringSubmatch(line)
			if len(m) != 3 || target["derived//"+m[1]] != "" {
				t.Fatalf("%s: unsupported/duplicate derived entry %s", path, line)
			}
			target["derived//"+m[1]] = m[2]
			count++
		}
		if count == 0 {
			t.Fatalf("%s: no derived points parsed", path)
		}
	}
	addDerived("configs/edge.yaml", want)
	relay := make(map[string]string)
	for key, kind := range want {
		if !strings.HasPrefix(key, "filtered/") {
			relay[key] = kind
		}
	}
	relay["plc//temperature_f"] = "float32"
	addDerived("configs/relay.yaml", relay)
	return map[string]map[string]string{"edge": want, "relay": relay}, refs
}

func checkPipelinePoint(p pipelinePoint, want map[string]string, refs map[string]pipelineReference) (string, error) {
	if want[p.key()] == "" || want[p.key()] != p.Type {
		return "", fmt.Errorf("unexpected identity/type: %s (%s)", p.key(), p.Type)
	}
	if p.Stale || p.Timestamp.IsZero() || time.Since(p.Timestamp) > 15*time.Second || time.Until(p.Timestamp) > 5*time.Second || p.Quality == nil {
		return "", fmt.Errorf("%s: missing quality or stale/invalid timestamp %s", p.key(), p.Timestamp)
	}
	// The real alternating coil intentionally suppresses motor_current. Its
	// uncertain/null (or last-known-good) reading is not a readiness failure.
	gated := p.key() == "plant//motor_current" && *p.Quality == 2
	if *p.Quality != 0 && !gated {
		return "", fmt.Errorf("%s: quality %d", p.key(), *p.Quality)
	}
	if gated && (len(p.Value) == 0 || string(p.Value) == "null") {
		return "", nil
	}
	value, err := pipelineValue(p.Type, p.Value)
	if err != nil {
		return "", fmt.Errorf("%s: %w", p.key(), err)
	}
	if ref, ok := refs[p.key()]; ok && (p.Type != ref.kind || value != ref.value) {
		return "", fmt.Errorf("%s: XML value mismatch: got %s", p.key(), p.Value)
	}
	if p.Driver == "radio" {
		x, _ := strconv.ParseFloat(value, 64)
		lo, hi := 19.0, 25.0
		if p.Tag == "humidity_pct" {
			lo, hi = 45, 65
		}
		if x < lo || x > hi || p.Timestamp.Nanosecond() != 0 {
			return "", fmt.Errorf("%s: not a native LoRa sample: %s at %s", p.key(), p.Value, p.Timestamp)
		}
	}
	return value, nil
}

func checkPipelineSnapshot(s pipelineSnapshot, want map[string]string, refs map[string]pipelineReference) error {
	if !s.Complete || s.Scope.Driver != "" || len(s.Points) != len(want) {
		return fmt.Errorf("incomplete snapshot: complete=%t scope=%q count=%d, want %d", s.Complete, s.Scope.Driver, len(s.Points), len(want))
	}
	seen, kinds := make(map[string]bool), make(map[string]bool)
	for _, p := range s.Points {
		if seen[p.key()] {
			return fmt.Errorf("duplicate point %s", p.key())
		}
		seen[p.key()] = true
		if _, err := checkPipelinePoint(p, want, refs); err != nil {
			return err
		}
		if *p.Quality == 0 {
			kinds[p.Type] = true
		}
	}
	for kind := range pipelineTypeValues {
		if !kinds[kind] {
			return fmt.Errorf("snapshot missing good %s value", kind)
		}
	}
	return nil
}

func TestPipelineValues(t *testing.T) {
	pipelineFixtures(t) // Also verify the XML/table oracle when DEMO_URL is unset.
	for kind, raw := range pipelineTypeValues {
		if _, err := pipelineValue(kind, json.RawMessage(raw)); err != nil {
			t.Errorf("%s: %v", kind, err)
		}
		for _, wrong := range []string{"null", "{}", "[]"} {
			if _, err := pipelineValue(kind, json.RawMessage(wrong)); err == nil {
				t.Errorf("%s accepted %s", kind, wrong)
			}
		}
	}
	for _, tc := range []struct{ kind, raw string }{
		{"int8", "-128"}, {"uint8", "255"}, {"int64", "-9223372036854775808"},
		{"int64", "9007199254740993"}, {"uint64", "18446744073709551615"},
	} {
		if got, err := pipelineValue(tc.kind, json.RawMessage(tc.raw)); err != nil || got != tc.raw {
			t.Errorf("%s lost exact integer %s: %q, %v", tc.kind, tc.raw, got, err)
		}
	}
	for _, tc := range []struct{ kind, raw string }{
		{"bool", "1"}, {"string", "42"}, {"bytes", "[0,255,128]"}, {"bytes", `"not base64!"`},
		{"int8", "128"}, {"int8", "-129"}, {"uint8", "256"}, {"uint8", "-1"},
		{"int16", "32768"}, {"uint16", "65536"}, {"int32", "2147483648"}, {"uint32", "4294967296"},
		{"int64", "9223372036854775808"}, {"uint64", "18446744073709551616"},
		{"int64", `"9007199254740993"`}, {"uint64", "1.5"}, {"int8", "1e1"},
		{"float32", `"28.25"`}, {"float64", "true"}, {"float32", "1e50"}, {"float64", "1e400"},
		{"unknown", "1"}, {"int64", "1 2"},
	} {
		if _, err := pipelineValue(tc.kind, json.RawMessage(tc.raw)); err == nil {
			t.Errorf("%s accepted wrong shape/range %s", tc.kind, tc.raw)
		}
	}
}

func TestPipelineSnapshots(t *testing.T) {
	wants, refs := pipelineFixtures(t)
	fixture := func(role string) pipelineSnapshot {
		s := pipelineSnapshot{Complete: true}
		for key, kind := range wants[role] {
			parts, good := strings.Split(key, "/"), 0
			raw := json.RawMessage(pipelineTypeValues[kind])
			if ref, ok := refs[key]; ok {
				raw = json.RawMessage(ref.value)
				if kind == "bytes" {
					raw, _ = json.Marshal(base64.StdEncoding.EncodeToString([]byte(ref.value)))
				} else if kind == "string" {
					raw, _ = json.Marshal(ref.value)
				}
			}
			if key == "radio/warehouse-01/temperature_c" {
				raw = json.RawMessage(`22.5`)
			} else if key == "radio/warehouse-01/humidity_pct" {
				raw = json.RawMessage(`55`)
			}
			s.Points = append(s.Points, pipelinePoint{
				Driver: parts[0], Device: parts[1], Tag: parts[2], Type: kind, Quality: &good,
				Timestamp: time.Now().UTC().Truncate(time.Second), Value: raw,
			})
		}
		return s
	}
	for role, want := range wants {
		if err := checkPipelineSnapshot(fixture(role), want, refs); err != nil {
			t.Fatalf("%s positive fixture: %v", role, err)
		}
		t.Logf("%s expected inventory: %d points (%d static XML values)", role, len(want), len(refs))
	}
	for _, raw := range []string{"null", "12.5"} {
		s := fixture("edge")
		for i := range s.Points {
			if s.Points[i].key() == "plant//motor_current" {
				uncertain := 2
				s.Points[i].Quality, s.Points[i].Value = &uncertain, json.RawMessage(raw)
			}
		}
		if err := checkPipelineSnapshot(s, wants["edge"], refs); err != nil {
			t.Fatalf("legitimate gated motor_current (%s): %v", raw, err)
		}
	}
	for name, mutate := range map[string]func(*pipelineSnapshot){
		"incomplete": func(s *pipelineSnapshot) { s.Complete = false },
		"scope":      func(s *pipelineSnapshot) { s.Scope.Driver = "plc" },
		"count":      func(s *pipelineSnapshot) { s.Points = s.Points[1:] },
		"duplicate":  func(s *pipelineSnapshot) { s.Points[1] = s.Points[0] },
		"identity":   func(s *pipelineSnapshot) { s.Points[0].Device += "wrong" },
		"label-only": func(s *pipelineSnapshot) { s.Points[0].Type = "not-a-type" },
		"null":       func(s *pipelineSnapshot) { s.Points[0].Value = json.RawMessage(`null`) },
		"stale":      func(s *pipelineSnapshot) { s.Points[0].Stale = true },
		"old-time":   func(s *pipelineSnapshot) { s.Points[0].Timestamp = time.Now().Add(-time.Minute) },
		"bad":        func(s *pipelineSnapshot) { bad := 1; s.Points[0].Quality = &bad },
	} {
		t.Run(name, func(t *testing.T) {
			s := fixture("edge")
			mutate(&s)
			if err := checkPipelineSnapshot(s, wants["edge"], refs); err == nil {
				t.Fatal("accepted corrupted snapshot")
			}
		})
	}
	for key, ref := range refs {
		t.Run("wrong-XML-value/"+key, func(t *testing.T) {
			s := fixture("edge")
			for i := range s.Points {
				p := &s.Points[i]
				if p.key() != key {
					continue
				}
				p.Value = json.RawMessage(`0`)
				switch ref.kind {
				case "bool":
					p.Value = json.RawMessage(`false`)
				case "string":
					p.Value = json.RawMessage(`"wrong"`)
				case "bytes":
					p.Value = json.RawMessage(`"aGVsbG8="`) // Valid base64, but UTF-8 text, not the binary frame.
				default:
					if ref.value == "0" {
						p.Value = json.RawMessage(`1`)
					}
				}
			}
			if err := checkPipelineSnapshot(s, wants["edge"], refs); err == nil {
				t.Fatal("type label/JSON shape alone passed without the XML value")
			}
		})
	}
}

// Run against the published gateway only. This test never starts services or
// sends application frames, POSTs, credentials, or requests to child APIs.
func TestPipeline(t *testing.T) {
	base := strings.TrimRight(os.Getenv("DEMO_URL"), "/")
	if base == "" {
		t.Skip("set DEMO_URL to run the real-device pipeline test")
	}
	origin := os.Getenv("DASHBOARD_ORIGIN")
	if origin == "" {
		origin = defaultOrigin
	}
	ctx, cancel := context.WithTimeout(t.Context(), 180*time.Second)
	defer cancel()
	client := &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	get := func(ctx context.Context, path string, value any) error {
		r, err := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		if err != nil {
			return err
		}
		r.Header.Set("Origin", origin)
		res, err := client.Do(r)
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK || res.Header.Get("Access-Control-Allow-Origin") != origin {
			return fmt.Errorf("%s: status %d / CORS %q", path, res.StatusCode, res.Header.Get("Access-Control-Allow-Origin"))
		}
		return json.NewDecoder(res.Body).Decode(value)
	}
	wants, refs := pipelineFixtures(t)
	edgeWant, relayWant := wants["edge"], wants["relay"]
	snapshots := func(ctx context.Context) error {
		for _, role := range []string{"edge", "relay"} {
			var s pipelineSnapshot
			if err := get(ctx, "/"+role+"/tags/snapshot", &s); err != nil {
				return err
			}
			if err := checkPipelineSnapshot(s, wants[role], refs); err != nil {
				return fmt.Errorf("%s: %w", role, err)
			}
		}
		return nil
	}
	// Readiness may precede the last optional point's first poll. Wait for
	// both complete inventories as well, within the same 120 s startup budget.
	startup, stopStartup := context.WithTimeout(ctx, 120*time.Second)
	defer stopStartup()
	var last error
	for {
		var health struct{ Status string }
		last = get(startup, "/healthz/ready", &health)
		if last == nil && health.Status != "ready" {
			last = fmt.Errorf("health status %q", health.Status)
		}
		if last == nil {
			last = snapshots(startup)
		}
		if last == nil {
			break
		}
		select {
		case <-startup.Done():
			stopStartup()
			t.Fatalf("demo not ready within 120s: %v (%v)", last, startup.Err())
		case <-time.After(500 * time.Millisecond):
		}
	}
	stopStartup()
	t.Logf("complete snapshots: edge=%d relay=%d; XML static=%d, all 13 value shapes", len(edgeWant), len(relayWant), len(refs))
	pipelineReadPages(t, ctx, client, base, origin)
	type transport struct {
		Name, Type          string
		Received, Published uint64
	}
	transports := func() map[string]transport {
		result := make(map[string]transport)
		for _, role := range []string{"edge", "relay"} {
			var body struct{ Transports []transport }
			if err := get(ctx, "/"+role+"/transports", &body); err != nil {
				t.Fatal(err)
			}
			for _, tr := range body.Transports {
				path := "/" + role + "/transports/" + tr.Name
				r, err := http.NewRequestWithContext(ctx, http.MethodOptions, base+path, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Origin", origin)
				r.Header.Set("Access-Control-Request-Method", "GET")
				r.Header.Set("Access-Control-Request-Headers", "authorization")
				res, err := client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				res.Body.Close()
				if res.StatusCode != http.StatusNoContent || res.Header.Get("Access-Control-Allow-Origin") != origin || res.Header.Get("Access-Control-Allow-Methods") != "GET" || !strings.Contains(res.Header.Get("Access-Control-Allow-Headers"), "Authorization") {
					t.Fatalf("transport detail preflight %s: status %d / headers %v", path, res.StatusCode, res.Header)
				}
				var detail transport
				if err := get(ctx, path, &detail); err != nil {
					t.Fatalf("transport detail %s: %v", path, err)
				}
				if detail.Name != tr.Name || detail.Type != tr.Type {
					t.Fatalf("transport detail %s: incorrect identity/type", path)
				}
				result[role+"/"+tr.Name] = tr
			}
		}
		return result
	}
	before := transports()
	observe, stopObserve := context.WithTimeout(ctx, 50*time.Second)
	defer stopObserve()
	var conns []*websocket.Conn
	var readers sync.WaitGroup
	defer func() {
		stopObserve()
		for _, c := range conns {
			c.CloseNow()
		}
		readers.Wait()
	}()
	open := func(path string) *websocket.Conn {
		c, res, err := websocket.Dial(observe, base+path, &websocket.DialOptions{
			HTTPClient: client, HTTPHeader: http.Header{"Origin": {origin}}, Subprotocols: []string{"corec.v1"},
		})
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		conns = append(conns, c)
		if c.Subprotocol() != "corec.v1" || res.Header.Get("Access-Control-Allow-Origin") != origin {
			t.Fatalf("%s: missing subprotocol or CORS", path)
		}
		return c
	}
	type frame struct {
		role, driver string
		data         json.RawMessage
		err          error
	}
	frames := make(chan frame, 256)
	watch := func(role, driver, path string) {
		c := open(path)
		readers.Go(func() {
			for {
				f := frame{role: role, driver: driver}
				f.err = wsjson.Read(observe, c, &f.data)
				select {
				case frames <- f:
				case <-observe.Done():
					return
				}
				if f.err != nil {
					return
				}
			}
		})
	}
	watch("relay", "", "/relay/alerts/stream")
	for _, role := range []string{"edge", "relay"} {
		for _, driver := range []string{"plc", "inspection", "radio"} {
			watch(role, driver, "/"+role+"/tags/stream?driver="+driver)
		}
		for _, route := range []string{"/", "/healthz/ready", "/stats", "/drivers", "/rules", "/alerts", "/write/failed"} {
			if err := get(ctx, "/"+role+route, new(map[string]json.RawMessage)); err != nil {
				t.Fatalf("monitor endpoint /%s%s: %v", role, route, err)
			}
		}
	}
	for _, path := range []string{"/edge/traffic?interval=1s", "/relay/memory?interval=1s", "/edge/logs"} {
		c := open(path)
		var f map[string]json.RawMessage
		if err := wsjson.Read(observe, c, &f); err != nil || len(f) == 0 {
			t.Fatalf("%s: no chart/status frame: %v", path, err)
		}
		c.CloseNow()
	}
	type sample struct {
		key, kind, value string
		at               time.Time
	}
	seen := map[string]map[sample]bool{"edge": {}, "relay": {}}
	matched := make(map[string]map[string]bool)
	temperatures := [2]map[time.Time]string{{}, {}}
	converted := make(map[time.Time]bool)
	var fired, firedAt time.Time
	var firedValue string
	cleared := false
	pending := func() []string {
		var missing []string
		for key := range edgeWant {
			n := 0
			switch {
			case strings.HasPrefix(key, "plc/"):
				n = 3
			case strings.HasPrefix(key, "radio/"):
				n = 2
			case strings.HasPrefix(key, "inspection/"):
				n = 1
				if _, static := refs[key]; !static {
					n = 2 // Native dynamic nodes must actually change.
				}
			}
			if len(matched[key]) < n {
				missing = append(missing, fmt.Sprintf("%s=%d/%d", key, len(matched[key]), n))
			}
		}
		if len(converted) < 3 || !cleared || !matched["plc//temperature"][firedValue] {
			missing = append(missing, fmt.Sprintf("HTTP conversions=%d/3, high-temp fired=%t cleared=%t matched=%t", len(converted), !fired.IsZero(), cleared, matched["plc//temperature"][firedValue]))
		}
		return missing
	}
	for len(pending()) != 0 {
		select {
		case <-observe.Done():
			t.Fatalf("pipeline observation incomplete: %v: %v", observe.Err(), pending())
		case f := <-frames:
			if f.err != nil {
				t.Fatalf("%s/%s stream: %v; pending %v", f.role, f.driver, f.err, pending())
			}
			if f.driver == "" {
				var ev struct {
					Type  string
					At    time.Time
					Alert struct {
						Key, Rule, Driver, Tag string
						Quality                *int
						Value                  json.RawMessage
						FirstFired             time.Time `json:"first_fired"`
					}
				}
				if err := json.Unmarshal(f.data, &ev); err != nil {
					t.Fatal(err)
				}
				a := ev.Alert
				if a.Rule != "high-temp" || a.Driver != "plc" || a.Tag != "temperature" {
					continue // Random plant/radio alarms cannot satisfy or block this cycle.
				}
				v, err := pipelineValue("float32", a.Value)
				x, _ := strconv.ParseFloat(v, 32)
				if err != nil || x <= 28 || a.Key != "high-temp|plc|temperature" || a.Quality == nil || *a.Quality != 0 || a.FirstFired.IsZero() || ev.At.IsZero() {
					t.Fatalf("invalid native PLC high-temp event: %s", f.data)
				}
				if ev.Type == "fired" {
					fired, firedAt, firedValue = a.FirstFired, ev.At, v
					cleared = false
				}
				if ev.Type == "cleared" && !fired.IsZero() && a.FirstFired.Equal(fired) && ev.At.After(firedAt) {
					cleared = true
				}
				continue
			}
			var p pipelinePoint
			if err := json.Unmarshal(f.data, &p); err != nil {
				t.Fatal(err)
			}
			value, err := checkPipelinePoint(p, wants[f.role], refs)
			if err != nil || p.Driver != f.driver {
				t.Fatalf("%s/%s: %v; point %s", f.role, f.driver, err, f.data)
			}
			s := sample{p.key(), p.Type, value, p.Timestamp.UTC()}
			other := "edge"
			if f.role == "edge" {
				other = "relay"
			}
			seen[f.role][s] = true
			if seen[other][s] {
				if matched[s.key] == nil {
					matched[s.key] = make(map[string]bool)
				}
				matched[s.key][s.value] = true // Duplicate HTTP/MQTT mirror frames do not count twice.
			}
			if f.role == "edge" && p.key() == "plc//temperature" {
				temperatures[0][s.at] = value
			}
			if f.role == "relay" && p.key() == "plc//temperature_f" {
				temperatures[1][s.at] = value
			}
			c, cok := temperatures[0][s.at]
			fahrenheit, fok := temperatures[1][s.at]
			if cok && fok {
				x, _ := strconv.ParseFloat(c, 32)
				want := strconv.FormatFloat(float64(float32(x*1.8+32)), 'g', -1, 32)
				if fahrenheit != want {
					t.Fatalf("HTTP Fahrenheit at %s: got %s, want %s from Celsius %s", s.at, fahrenheit, want, c)
				}
				converted[s.at] = true
			}
		}
	}
	if err := snapshots(ctx); err != nil {
		t.Fatal(err)
	}
	after := transports()
	for key, kind := range map[string]string{
		"edge/mqtt-edge": "mqtt", "relay/mqtt-relay": "mqtt", "edge/http-mes": "http", "relay/http-receiver": "http",
		"edge/radio-temperature": "mqtt", "edge/radio-humidity": "mqtt",
	} {
		a, b := before[key], after[key]
		x, y := a.Received, b.Received
		if key == "edge/mqtt-edge" || key == "edge/http-mes" {
			x, y = a.Published, b.Published
		}
		if a.Type != kind || b.Type != kind || y <= x {
			t.Errorf("%s: missing/wrong transport or no traffic growth: %+v -> %+v", key, a, b)
		}
		t.Logf("%s: traffic %d -> %d", key, x, y)
	}
	t.Logf("MQTT: counter=%d temperature=%d distinct matching values+timestamps; inspection=%d static plus native dynamic nodes, all 13 types; HTTP conversions=%d; native PLC high-temp fired → cleared", len(matched["plc//counter"]), len(matched["plc//temperature"]), len(refs), len(converted))
}

package main

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// Pinned to CoreC core/types.go at bef0b6c, not a second enum inferred
// from the serializer under test. Native YAML uses these DataType iota codes.
var configurationCompatTypeNames = [...]string{
	"bool", "int8", "int16", "int32", "int64",
	"uint8", "uint16", "uint32", "uint64",
	"float32", "float64", "string", "bytes",
}

var configurationCompatSources = [...]struct {
	name, documentSecret, currentSecret string
}{
	{"runtime", configurationEdgeCanary, configurationEdgeCanary},
	{"historical-backup", "configuration-compat-retired-api-credential", ""},
}

func configurationCompatPublicYAML(t *testing.T, source, currentSecret string) []byte {
	t.Helper()
	g := &gateway{stations: map[string]station{
		"edge":  {secret: configurationEdgeCanary},
		"relay": {secret: configurationRelayCanary},
	}}
	public, err := g.publicYAML([]byte(source), currentSecret)
	if err != nil {
		t.Fatalf("publicYAML rejected inspectable configuration: %v", err)
	}
	return public
}

func configurationCompatExpected(t *testing.T, source string) map[string]any {
	t.Helper()
	want := configurationDecodeYAML(t, []byte(source))
	configurationAt(t, want, "global", "api").(map[string]any)["secret"] = "REDACTED"
	return want
}

func configurationCompatAssertDocument(t *testing.T, got, want map[string]any) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("publicYAML root field count = %d, want %d", len(got), len(want))
	}
	for key, value := range want {
		if !reflect.DeepEqual(got[key], value) {
			t.Errorf("publicYAML changed root field %q: got %#v, want %#v", key, got[key], value)
		}
	}
}

func TestConfigurationPublicYAMLCanonicalDerivedTypes(t *testing.T) {
	for _, mode := range configurationCompatSources {
		t.Run(mode.name, func(t *testing.T) {
			var source strings.Builder
			fmt.Fprintf(&source, "global: {api: {secret: %q}}\nderived-tags:\n", mode.documentSecret)
			for code, name := range configurationCompatTypeNames {
				fmt.Fprintf(&source, "  - {name: native-%s, expr: 'plc.value', type: %d, interval: 1s, stale-guard: 8s}\n", name, code)
				fmt.Fprintf(&source, "  - {name: string-%s, expr: 'plc.value', type: %q, interval: 2s, stale-guard: 9s}\n", name, name)
			}
			want := configurationCompatExpected(t, source.String())
			for code, name := range configurationCompatTypeNames {
				configurationAt(t, want, "derived-tags", 2*code).(map[string]any)["type"] = name
			}
			public := configurationCompatPublicYAML(t, source.String(), mode.currentSecret)
			got := configurationDecodeYAML(t, public)
			for code, name := range configurationCompatTypeNames {
				t.Run(name, func(t *testing.T) {
					for offset, kind := range []string{"native-code", "existing-string"} {
						value := configurationAt(t, got, "derived-tags", 2*code+offset, "type")
						if value != name {
							t.Errorf("%s derived type = %#v (%T), want canonical string %q", kind, value, value, name)
						}
					}
				})
			}
			configurationCompatAssertDocument(t, got, want)
		})
	}
}

func TestConfigurationPublicYAMLDerivedTypeScopeAndInvalidValues(t *testing.T) {
	invalid := []struct{ name, value string }{
		{"unknown-next-code", "13"},
		{"unknown-negative-code", "-1"},
		{"signed-min", "-9223372036854775808"},
		{"signed-max", "9223372036854775807"},
		{"unsigned-max", "18446744073709551615"},
		{"narrowing-would-wrap", "4294967306"},
		{"fractional-code", "10.5"},
		{"integral-float", "10.0"},
		{"numeric-string", `"10"`},
		{"unknown-string", "future-type"},
		{"wrong-case-string", "Float64"},
		{"empty-string", `""`},
		{"null-type", "null"},
		{"boolean-type", "true"},
		{"sequence-type", "[10, {type: 10}]"},
		{"mapping-type", "{type: 10, code: 10}"},
	}
	for _, mode := range configurationCompatSources {
		t.Run(mode.name, func(t *testing.T) {
			var source strings.Builder
			fmt.Fprintf(&source, `global:
  api:
    secret: &private_api %q
  engine: {type: 10, workers: 10, stale-threshold: 30s}
type: 10
metadata:
  type: 10
  api-alias: *private_api
  derived-tags: [{name: metadata-record, type: 10}]
  exact-integers: [9007199254740991, 9007199254740992, 9007199254740993, 9223372036854775807, 9223372036854775808, 18446744073709551615, -9223372036854775808]
drivers:
  - name: plc
    type: modbus-tcp
    settings:
      type: 10
      metadata: {type: 12, enum-code: 10, ratio: 1.25, label: "生产线 A"}
      derived-tags: [{name: settings-record, type: 10}]
      point: {type: 10, value: 10}
    tags:
      - {name: raw-numeric, address: "40001", type: 10, value: 10}
      - {name: counter, address: "40002", type: uint64, value: 18446744073709551615}
      - {name: minimum, address: "40003", type: int64, value: -9223372036854775808}
      - {name: precise, address: "40004", type: uint64, value: 9007199254740993}
      - {name: frame, address: "40005", type: bytes, value: "AP+AAX+lWgA="}
  - {name: numeric-driver-type, type: 10, settings: {type: 9}, tags-file: modbus-tags.yaml}
transports:
  - name: http-mes
    type: http
    batch-size: 64
    settings: {type: 10, timeout: 5s, url: "http://127.0.0.1:18202/measurements?site=west&limit=7"}
  - {name: numeric-transport-type, type: 10, settings: {type: 12}}
rules:
  - {name: threshold, type: 10, action: alert, priority: 10, continue: true, match: "value > 10", metadata: {type: 10}}
derived-tags:
  - {name: margin, expr: "28 - plc.temperature", type: 10, interval: 2s, stale-guard: 8s, value: 10, metadata: {type: 10}}
`, mode.documentSecret)
			for _, value := range invalid {
				fmt.Fprintf(&source, "  - {name: %s, expr: 'plc.value', type: %s}\n", value.name, value.value)
			}
			// Historical malformed entries must remain visible, not be dropped or
			// given a fabricated default type while rendering the rest of the list.
			source.WriteString("  - {name: missing-type, expr: 'plc.value'}\n  - 10\n  - null\n")
			want := configurationCompatExpected(t, source.String())
			configurationAt(t, want, "metadata").(map[string]any)["api-alias"] = "REDACTED"
			configurationAt(t, want, "derived-tags", 0).(map[string]any)["type"] = "float64"
			public := configurationCompatPublicYAML(t, source.String(), mode.currentSecret)
			got := configurationDecodeYAML(t, public)
			for i, value := range invalid {
				t.Run(value.name, func(t *testing.T) {
					before := configurationAt(t, want, "derived-tags", i+1, "type")
					after := configurationAt(t, got, "derived-tags", i+1, "type")
					if !reflect.DeepEqual(after, before) {
						t.Errorf("invalid/unknown type changed: got %#v (%T), want %#v (%T)", after, after, before, before)
					}
				})
			}
			configurationCompatAssertDocument(t, got, want)
		})
	}
}

// Model only the existing extractor's relevant text contract: a root list item
// is recognized if its first line starts with "- name:". No Dashboard code or
// newer YAML-aware extractor is needed to catch the browser regression.
func configurationCompatRootNames(public []byte, section string) []string {
	var names []string
	inside, itemIndent := false, -1
	for _, line := range strings.Split(string(public), "\n") {
		if line == section+":" {
			inside = true
			continue
		}
		if !inside {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if line == trimmed && !strings.HasPrefix(trimmed, "- ") {
			break
		}
		if !strings.HasPrefix(trimmed, "- ") {
			continue
		}
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if itemIndent < 0 {
			itemIndent = indent
		}
		if indent == itemIndent && strings.HasPrefix(trimmed, "- name: ") {
			names = append(names, strings.TrimPrefix(trimmed, "- name: "))
		}
	}
	return names
}

func TestConfigurationPublicYAMLNamedItemOrderingAndStability(t *testing.T) {
	for _, mode := range configurationCompatSources {
		t.Run(mode.name, func(t *testing.T) {
			// Input names deliberately come after settings/tags/address/batch-size;
			// list order is deliberately not alphabetical. Address/action/expr and
			// batch-size sort before name under ordinary yaml.Marshal(map).
			source := fmt.Sprintf(`global: {api: {secret: %q}}
drivers:
  - settings: {type: 10, host: 127.0.0.1, port: 1502}
    address: "127.0.0.1:1502"
    tags:
      - {address: "40001", type: float32, name: z-temperature, interval: 1s, value: 1.25}
      - {address: "40002", name: a-counter, type: uint64, value: 18446744073709551615}
    name: z-driver
    type: modbus-tcp
  - tags: []
    settings: {endpoint: "opc.tcp://127.0.0.1:14840", label: "生产线 A"}
    name: a-driver
    type: opcua
transports:
  - batch-size: 64
    settings: {url: "http://127.0.0.1:18202/measurements?site=west&limit=7", timeout: 5s}
    name: http-mes
    type: http
  - settings: {type: 10, topic: plant/archive}
    address: "127.0.0.1:1883"
    name: archive
    type: mqtt
rules:
  - action: alert
    match: "value > 10"
    name: z-rule
    priority: 10
    continue: true
  - action: forward
    name: a-rule
    match: "quality == 'good'"
    target: http-mes
derived-tags:
  - expr: "28 - plc.temperature"
    interval: 1s
    name: z-derived
    type: 10
    stale-guard: 8s
  - interval: 2s
    name: a-derived
    expr: "plc.counter + 1"
    type: float64
`, mode.documentSecret)
			public := configurationCompatPublicYAML(t, source, mode.currentSecret)
			want := configurationCompatExpected(t, source)
			configurationAt(t, want, "derived-tags", 0).(map[string]any)["type"] = "float64"
			configurationCompatAssertDocument(t, configurationDecodeYAML(t, public), want)
			for _, section := range []struct {
				name  string
				names []string
			}{
				{"drivers", []string{"z-driver", "a-driver"}},
				{"transports", []string{"http-mes", "archive"}},
				{"rules", []string{"z-rule", "a-rule"}},
				{"derived-tags", []string{"z-derived", "a-derived"}},
			} {
				if names := configurationCompatRootNames(public, section.name); !reflect.DeepEqual(names, section.names) {
					t.Errorf("%s names visible to '- name:' extractor = %v, want %v", section.name, names, section.names)
				}
			}
			// This fixture contains only named mapping list items, including nested
			// driver tags. They must not regress to '- address:' either.
			for _, line := range strings.Split(string(public), "\n") {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "- ") && !strings.HasPrefix(trimmed, "- name: ") {
					t.Errorf("named item does not begin with name: %q", line)
				}
			}
			for i := 0; i < 5; i++ {
				if again := configurationCompatPublicYAML(t, source, mode.currentSecret); !bytes.Equal(again, public) {
					t.Errorf("publicYAML output changed on repeat %d", i+1)
				}
			}
			if again := configurationCompatPublicYAML(t, string(public), ""); !bytes.Equal(again, public) {
				t.Error("rendering already-public YAML is not byte-stable")
			}
		})
	}
}

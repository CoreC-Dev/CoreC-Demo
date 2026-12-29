package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// These are demo policy bounds, not claims about the upstream API. In
// particular, upstream history accepts limit=0 and has no request limit cap;
// its retained ring is bounded at 1000. An omitted limit is forwarded as-is,
// and the projection never truncates a response or recomputes its counts.
const (
	readQueryMaxBytes = 2048
	readNameMaxBytes  = 128
	readTagMaxBytes   = 256
	readHistoryLimit  = 100
)

var readRequestIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
var readTimestampPattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,9})?(Z|[+-]\d{2}:\d{2})$`)
var readURLUserinfoPattern = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/?#]*@`)

// extraReadRoute only decides whether an additional GET is public. It must
// never be used to authorize another method. The gateway owns HTTP, status
// preservation, YAML/text responses, and the existing streaming routes.
func extraReadRoute(path, raw string) bool {
	if len(raw) > readQueryMaxBytes {
		return false
	}
	switch path {
	case "/drivers/paused", "/metrics", "/configs/backups", "/configs/audit":
		return raw == ""
	case "/drivers/plc", "/drivers/filtered", "/drivers/plant", "/drivers/inspection",
		"/drivers/plc/tags", "/drivers/filtered/tags", "/drivers/plant/tags", "/drivers/inspection/tags":
		// radio/derived are data sources, not registered physical drivers.
		return raw == ""
	case "/write/failed":
		q, ok := readQuery(raw, "source")
		return ok && (q.Get("source") == "" || q.Get("source") == "engine" || q.Get("source") == "ingress")
	case "/write/history":
		q, ok := readQuery(raw, "driver", "tag", "request_id", "since", "limit")
		if !ok || !readOptionalSelector(q, "driver", readNameMaxBytes) || !readOptionalSelector(q, "tag", readTagMaxBytes) {
			return false
		}
		if q.Has("request_id") && !readRequestIDPattern.MatchString(q.Get("request_id")) {
			return false
		}
		if q.Has("since") {
			if _, ok := readTimestamp(q.Get("since")); !ok {
				return false
			}
		}
		return !q.Has("limit") || readDecimal(q.Get("limit"), 1, readHistoryLimit)
	case "/configs/projection":
		q, ok := readQuery(raw, "scope", "name")
		if !ok || !readOptionalSelector(q, "name", readNameMaxBytes) {
			return false
		}
		if q.Has("scope") {
			switch q.Get("scope") {
			case "all", "global", "drivers", "transports", "rules":
			default:
				return false
			}
		}
		return true
	case "/diagnostics/snapshot":
		q, ok := readQuery(raw, "driver", "transport", "tag", "since", "until", "include", "limit")
		if !ok || !readOptionalSelector(q, "driver", readNameMaxBytes) ||
			!readOptionalSelector(q, "transport", readNameMaxBytes) || !readOptionalSelector(q, "tag", readTagMaxBytes) {
			return false
		}
		var since, until time.Time
		if q.Has("since") {
			if since, ok = readTimestamp(q.Get("since")); !ok {
				return false
			}
		}
		if q.Has("until") {
			if until, ok = readTimestamp(q.Get("until")); !ok {
				return false
			}
		}
		if q.Has("since") && q.Has("until") && until.Before(since) {
			return false
		}
		if q.Has("include") && !readEvidenceKinds(q.Get("include")) {
			return false
		}
		return !q.Has("limit") || readDecimal(q.Get("limit"), 1, 200)
	case "/tags/catalog":
		// Fixed backend hub/route/tags_catalog.go only consumes these three
		// fields. device/group/tag filters would silently do nothing there.
		q, ok := readQuery(raw, "driver", "limit", "cursor")
		return ok && readOptionalSelector(q, "driver", readNameMaxBytes) &&
			(!q.Has("limit") || readDecimal(q.Get("limit"), 1, 500)) &&
			(!q.Has("cursor") || readDecimal(q.Get("cursor"), 0, 1<<63-1))
	default:
		const prefix = "/configs/backups/"
		return raw == "" && strings.HasPrefix(path, prefix) && readBackupName(strings.TrimPrefix(path, prefix))
	}
}

// Reject duplicate (including escaped aliases), unknown, malformed, and bare
// parameters. Empty segments and encoded parameter names are also rejected;
// values still use standard URL encoding, as Dashboard's URLSearchParams do.
func readQuery(raw string, allowed ...string) (url.Values, bool) {
	if len(raw) > readQueryMaxBytes {
		return nil, false
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return nil, false
	}
	if raw == "" {
		return q, true
	}
	for _, pair := range strings.Split(raw, "&") {
		key, _, hasEquals := strings.Cut(pair, "=")
		known := false
		for _, name := range allowed {
			known = known || key == name
		}
		if !hasEquals || !known || len(q[key]) != 1 {
			return nil, false
		}
	}
	return q, true
}

// Selectors are literal names/substrings, never paths, expressions, URLs, or
// arbitrary query fragments. Bounds are UTF-8 byte bounds. Internal Unicode
// letters/digits are supported; whitespace and punctuation outside ._:- are
// intentionally outside this demo's surface.
func readSelector(value string, maxBytes int) bool {
	if value == "" || len(value) > maxBytes || !utf8.ValidString(value) || strings.Contains(value, "..") {
		return false
	}
	for _, r := range value {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._:-", r) {
			return false
		}
	}
	return true
}

func readOptionalSelector(q url.Values, key string, maxBytes int) bool {
	return !q.Has(key) || readSelector(q.Get(key), maxBytes)
}

// Canonical decimal avoids signs, whitespace, exponent notation, leading-zero
// aliases, and overflow before the original query reaches upstream Atoi.
func readDecimal(raw string, min, max uint64) bool {
	if len(raw) == 0 || len(raw) > 19 {
		return false
	}
	n, err := strconv.ParseUint(raw, 10, 64)
	return err == nil && n >= min && n <= max && strconv.FormatUint(n, 10) == raw
}

func readTimestamp(raw string) (time.Time, bool) {
	if len(raw) > 35 || !readTimestampPattern.MatchString(raw) {
		return time.Time{}, false
	}
	if !strings.HasSuffix(raw, "Z") {
		hours, _ := strconv.Atoi(raw[len(raw)-5 : len(raw)-3])
		minutes, _ := strconv.Atoi(raw[len(raw)-2:])
		if hours > 23 || minutes > 59 {
			return time.Time{}, false
		}
	}
	t, err := time.Parse(time.RFC3339Nano, raw)
	return t, err == nil
}

func readEvidenceKinds(raw string) bool {
	if raw == "" || len(raw) > 256 {
		return false
	}
	seen := make(map[string]bool)
	for _, kind := range strings.Split(raw, ",") {
		switch kind {
		case "stats":
			kind = "engine_stats"
		case "dlq":
			kind = "dead_letters"
		case "driver_status", "transport_status", "engine_stats", "scheduler_health", "tag_value",
			"alerts", "rules", "dead_letters", "write_history", "logs", "latency", "data_age":
		default:
			return false
		}
		if seen[kind] {
			return false
		}
		seen[kind] = true
	}
	return true
}

func readBackupName(name string) bool {
	// Match executor/backups.go: 1..25 decimal digits, positive int64,
	// followed by exactly .yaml. Leading zeroes are accepted upstream too.
	if !strings.HasSuffix(name, ".yaml") {
		return false
	}
	stamp := strings.TrimSuffix(name, ".yaml")
	if len(stamp) == 0 || len(stamp) > 25 {
		return false
	}
	for _, b := range []byte(stamp) {
		if b < '0' || b > '9' {
			return false
		}
	}
	n, err := strconv.ParseInt(stamp, 10, 64)
	return err == nil && n > 0
}

var errReadJSON = errors.New("public JSON unavailable")

// projectReadJSON is a projection, never a data source. Its only operational
// overrides describe the gateway's write capability. States, names, inventory,
// counts, retry budgets, time windows and retained rows all come from upstream.
func (g *gateway) projectReadJSON(path string, data []byte) ([]byte, error) {
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, errReadJSON
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := readJSONValue(decoder, 0)
	if err != nil {
		return nil, errReadJSON
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, errReadJSON
	}
	path, _, _ = strings.Cut(path, "?")
	if err := prepareReadJSON(path, value); err != nil {
		return nil, errReadJSON
	}
	public, err := g.redactValue(value, "", 0)
	if err != nil {
		return nil, errReadJSON
	}
	// The config redactor treats secret-like keys conservatively. These
	// exact boolean metadata flags are not credentials (both config APIs
	// expose them), and must remain booleans for the frontend schema.
	g.restoreReadFlags(value, public)
	if path == "/alerts" {
		// Alert.key is a public rule|driver|tag identity, not an API key.
		g.restoreReadAlertKeys(value, public)
	}
	if !readURLCredentialsRemoved(public) {
		return nil, errReadJSON
	}
	result, err := json.Marshal(public)
	if err != nil {
		return nil, errReadJSON
	}
	return result, nil
}

// redactString owns credential removal. Fail closed if it cannot safely
// interpret an embedded/opaque URL (e.g. "dial:http://user:pass@host"). Such a
// string is not necessarily parsed as URL userinfo by net/url. Never publish
// those credentials just because ordinary JSON and whole-URL parsing passed.
func readURLCredentialsRemoved(value any) bool {
	switch value := value.(type) {
	case string:
		for _, match := range readURLUserinfoPattern.FindAllString(value, -1) {
			_, userinfo, _ := strings.Cut(match, "://")
			if userinfo != redacted+"@" {
				return false
			}
		}
	case map[string]any:
		for key, child := range value {
			if !readURLCredentialsRemoved(key) || !readURLCredentialsRemoved(child) {
				return false
			}
		}
	case []any:
		for _, child := range value {
			if !readURLCredentialsRemoved(child) {
				return false
			}
		}
	}
	return true
}

// Decode explicitly so duplicate object members cannot silently become an
// apparently valid, last-key-wins response. UseNumber preserves the original
// numeric token, including int64/uint64 boundaries and fractional notation.
func readJSONValue(decoder *json.Decoder, depth int) (any, error) {
	if depth > 64 {
		return nil, errReadJSON
	}
	token, err := decoder.Token()
	if err != nil {
		return nil, errReadJSON
	}
	switch token {
	case json.Delim('{'):
		object := make(map[string]any)
		for decoder.More() {
			key, err := decoder.Token()
			if err != nil {
				return nil, errReadJSON
			}
			name, ok := key.(string)
			if !ok {
				return nil, errReadJSON
			}
			if _, exists := object[name]; exists {
				return nil, errReadJSON
			}
			if object[name], err = readJSONValue(decoder, depth+1); err != nil {
				return nil, errReadJSON
			}
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim('}') {
			return nil, errReadJSON
		}
		return object, nil
	case json.Delim('['):
		array := make([]any, 0)
		for decoder.More() {
			child, err := readJSONValue(decoder, depth+1)
			if err != nil {
				return nil, errReadJSON
			}
			array = append(array, child)
		}
		end, err := decoder.Token()
		if err != nil || end != json.Delim(']') {
			return nil, errReadJSON
		}
		return array, nil
	default:
		return token, nil
	}
}

func prepareReadJSON(path string, value any) error {
	object, ok := value.(map[string]any)
	if !ok {
		switch path {
		case "/drivers", "/stats", "/write/failed", "/write/history", "/configs/audit", "/diagnostics/snapshot":
			return errReadJSON
		}
		if readDriverDetail(path) {
			return errReadJSON
		}
		return nil
	}
	// Error payloads keep their actual shape; the HTTP layer retains the
	// original non-success status. Do not turn them into empty success rows.
	if _, hasError := object["error"]; hasError {
		if len(object) == 1 {
			return nil
		}
	}
	switch path {
	case "/":
		// This is the public gateway's viewer capability, not a fabricated
		// CoreC operating state or an upstream configuration override.
		object["read_only"] = true
		return nil
	case "/drivers":
		return readEachObject(object["drivers"], readonlyDriverStatus)
	case "/stats":
		return readonlyDriverStats(object)
	case "/write/failed":
		return readCountedObjects(object, "failed_writes", func(row map[string]any) error {
			command, ok := row["command"].(map[string]any)
			if !ok {
				return errReadJSON
			}
			if _, exists := command["value"]; !exists {
				return errReadJSON
			}
			command["value"] = redacted
			delete(command, "write_revision")
			return readonlyRemote(command)
		})
	case "/write/history":
		return readCountedObjects(object, "writes", func(row map[string]any) error {
			if _, exists := row["value"]; !exists {
				return errReadJSON
			}
			row["value"] = redacted
			return readonlyRemote(row)
		})
	case "/configs/audit":
		return readCountedObjects(object, "changes", func(row map[string]any) error {
			if err := readonlyRemote(row); err != nil {
				return err
			}
			// Details is arbitrary operator-authored text, not a typed public
			// status. Loaded filesystem paths also occur in keys. Publish
			// explicit redactions rather than pretend those contexts are empty.
			if details, exists := row["details"]; exists {
				text, ok := details.(string)
				if !ok {
					return errReadJSON
				}
				if text != "" {
					row["details"] = redacted
				}
			}
			if keys, exists := row["keys"]; exists && keys != nil {
				items, ok := keys.([]any)
				if !ok {
					return errReadJSON
				}
				for i, item := range items {
					text, ok := item.(string)
					if !ok {
						return errReadJSON
					}
					if !readSelector(text, readNameMaxBytes) {
						items[i] = redacted
					}
				}
			}
			return nil
		})
	case "/diagnostics/snapshot":
		return readEachObject(object["evidence"], func(row map[string]any) error {
			values, ok := row["values"].(map[string]any)
			if !ok {
				return errReadJSON
			}
			switch row["kind"] {
			case "dead_letters", "write_history":
				if _, exists := values["value"]; exists {
					values["value"] = redacted
					values["value_redacted"] = true
				}
			case "driver_status":
				// The pinned snapshot omits write capabilities. If present,
				// never contradict the status/detail read-only projection.
				for _, key := range []string{"can_write", "write_route", "write_revision"} {
					if _, exists := values[key]; exists {
						return readonlyDriverStatus(values)
					}
				}
			case "engine_stats":
				return readonlyDriverStats(values)
			}
			return nil
		})
	default:
		if readDriverDetail(path) {
			return readonlyDriverStatus(object)
		}
		return nil
	}
}

func readDriverDetail(path string) bool {
	switch path {
	case "/drivers/plc", "/drivers/filtered", "/drivers/plant", "/drivers/inspection":
		return true
	}
	return false
}

func readonlyDriverStatus(status map[string]any) error {
	status["can_write"] = false
	status["write_route"] = "none"
	delete(status, "write_revision")
	return nil
}

func readonlyDriverStats(object map[string]any) error {
	value, exists := object["driver_stats"]
	if !exists || value == nil {
		return nil
	}
	statuses, ok := value.(map[string]any)
	if !ok {
		return errReadJSON
	}
	for _, value := range statuses {
		status, ok := value.(map[string]any)
		if !ok {
			return errReadJSON
		}
		readonlyDriverStatus(status)
	}
	return nil
}

func readCountedObjects(object map[string]any, field string, visit func(map[string]any) error) error {
	rows, ok := object[field].([]any)
	if !ok {
		return errReadJSON
	}
	count, ok := object["count"].(json.Number)
	if !ok {
		return errReadJSON
	}
	n, err := count.Int64()
	if err != nil || n != int64(len(rows)) {
		// Inconsistent evidence is unavailable, not a verified empty queue.
		return errReadJSON
	}
	return readEachObject(rows, visit)
}

func readEachObject(value any, visit func(map[string]any) error) error {
	if value == nil {
		return nil // Retain upstream null, never replace it with an empty array.
	}
	rows, ok := value.([]any)
	if !ok {
		return errReadJSON
	}
	for _, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			return errReadJSON
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	return nil
}

func readonlyRemote(object map[string]any) error {
	if remote, exists := object["remote"]; exists {
		text, ok := remote.(string)
		if !ok {
			return errReadJSON
		}
		if text != "" {
			object["remote"] = redacted
		}
	}
	return nil
}

func (g *gateway) restoreReadFlags(original, public any) {
	switch original := original.(type) {
	case map[string]any:
		object, ok := public.(map[string]any)
		if !ok {
			return
		}
		for key, value := range original {
			name := g.redactString(key)
			if key == "secret-set" || key == "secret_set" {
				if flag, ok := value.(bool); ok {
					object[name] = flag
					continue
				}
			}
			g.restoreReadFlags(value, object[name])
		}
	case []any:
		array, ok := public.([]any)
		if !ok || len(array) != len(original) {
			return
		}
		for i, value := range original {
			g.restoreReadFlags(value, array[i])
		}
	}
}

func (g *gateway) restoreReadAlertKeys(original, public any) {
	source, ok := original.(map[string]any)
	if !ok {
		return
	}
	object, ok := public.(map[string]any)
	if !ok {
		return
	}
	restore := func(source, public map[string]any) {
		if key, ok := source["key"].(string); ok {
			public["key"] = g.redactString(key)
		}
	}
	for _, field := range []string{"alerts", "history"} {
		sources, ok := source[field].([]any)
		if !ok {
			continue
		}
		rows, ok := object[field].([]any)
		if !ok || len(rows) != len(sources) {
			continue
		}
		for i, value := range sources {
			source, sourceOK := value.(map[string]any)
			row, publicOK := rows[i].(map[string]any)
			if !sourceOK || !publicOK {
				continue
			}
			if field == "history" {
				source, sourceOK = source["alert"].(map[string]any)
				row, publicOK = row["alert"].(map[string]any)
			}
			if sourceOK && publicOK {
				restore(source, row)
			}
		}
	}
}

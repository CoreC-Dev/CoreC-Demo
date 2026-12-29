package main

import (
	"context"
	"errors"
	"net/url"
	"sort"
	"strings"

	"github.com/goccy/go-yaml"
	"github.com/goccy/go-yaml/parser"
)

const redacted = "REDACTED"

// Publish the active document with resolved environment values, not a source
// template or writable editor revision. External tag-file references remain
// references, as in CoreC's own raw API. Re-encoding removes comments/aliases.
func (g *gateway) publicConfig(ctx context.Context, s station) ([]byte, error) {
	if s.secret == "" {
		return nil, errors.New("configuration unavailable")
	}
	data, err := s.read(ctx, "/configs/raw", "")
	if err != nil {
		return nil, err
	}
	return g.publicYAML(data, s.secret)
}

// Historical backups use this same projection, but are fetched from their own
// exact backup path. They need not contain the current process's API secret.
func (g *gateway) publicYAML(data []byte, currentSecret string) ([]byte, error) {
	file, err := parser.ParseBytes(data, 0)
	if err != nil || len(file.Docs) != 1 || file.Docs[0].Body == nil {
		return nil, errors.New("configuration unavailable")
	}
	var document map[string]any
	if yaml.NodeToValue(file.Docs[0].Body, &document) != nil || document == nil {
		return nil, errors.New("configuration unavailable")
	}
	global, _ := document["global"].(map[string]any)
	api, _ := global["api"].(map[string]any)
	secret, ok := api["secret"].(string)
	if !ok || (currentSecret != "" && secret != currentSecret) {
		return nil, errors.New("configuration unavailable")
	}
	canonicalDerivedTypes(document)
	secrets := make(map[string]bool)
	if err := collectConfigSecrets(document, false, 0, secrets); err != nil {
		return nil, err
	}
	sanitizer := &gateway{stations: g.stations}
	for secret := range secrets {
		sanitizer.redactions = append(sanitizer.redactions, secret)
	}
	public, err := sanitizer.redactValue(document, "", 0)
	if err != nil {
		return nil, err
	}
	data, err = yaml.Marshal(orderedConfigYAML(public))
	const notice = "# Read-only demo configuration; credentials and HTTP header values are REDACTED.\n# External tag files remain references. Changes, reloads, and control operations are disabled.\n"
	if err != nil || len(data)+len(notice) > 512<<10 {
		return nil, errors.New("configuration unavailable")
	}
	return append([]byte(notice), data...), nil
}

// The pinned CoreC marshals DerivedTagConfig.Type as its integer enum even
// though normal tag configurations and Dashboard use the canonical names.
// Only normalize this typed location; arbitrary settings and values are not
// enum codes. Unknown historical values remain inspectable, never invented.
func canonicalDerivedTypes(document map[string]any) {
	names := [...]string{"bool", "int8", "int16", "int32", "int64", "uint8", "uint16", "uint32", "uint64", "float32", "float64", "string", "bytes"}
	tags, _ := document["derived-tags"].([]any)
	for _, value := range tags {
		tag, ok := value.(map[string]any)
		if !ok {
			continue
		}
		var code uint64
		switch value := tag["type"].(type) {
		case int:
			if value < 0 {
				continue
			}
			code = uint64(value)
		case int64:
			if value < 0 {
				continue
			}
			code = uint64(value)
		case uint64:
			code = value
		default:
			continue
		}
		if code < uint64(len(names)) {
			tag["type"] = names[code]
		}
	}
}

// YAML mappings are semantically unordered. Keep named entities name-first
// for readable snippets and existing consumers without changing any values.
// MapSlice is the YAML library's ordered mapping, not a hand-written emitter.
func orderedConfigYAML(value any) any {
	switch value := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			if key != "name" {
				keys = append(keys, key)
			}
		}
		sort.Strings(keys)
		ordered := make(yaml.MapSlice, 0, len(value))
		if name, exists := value["name"]; exists {
			ordered = append(ordered, yaml.MapItem{Key: "name", Value: orderedConfigYAML(name)})
		}
		for _, key := range keys {
			ordered = append(ordered, yaml.MapItem{Key: key, Value: orderedConfigYAML(value[key])})
		}
		return ordered
	case []any:
		ordered := make([]any, len(value))
		for i, child := range value {
			ordered[i] = orderedConfigYAML(child)
		}
		return ordered
	default:
		return value
	}
}

func collectConfigSecrets(value any, sensitive bool, depth int, secrets map[string]bool) error {
	if depth > 64 {
		return errors.New("configuration unavailable")
	}
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			if err := collectConfigSecrets(child, sensitive || credentialKey(key) || normalizedKey(key) == "headers", depth+1, secrets); err != nil {
				return err
			}
		}
	case []any:
		for _, child := range value {
			if err := collectConfigSecrets(child, sensitive, depth+1, secrets); err != nil {
				return err
			}
		}
	case string:
		if sensitive && value != "" {
			secrets[value] = true
		}
		// Credentials in endpoint URLs may also be referenced by an alias or
		// ordinary metadata field elsewhere in the same document.
		if endpoint, err := url.Parse(value); err == nil {
			if endpoint.User != nil {
				if user := endpoint.User.Username(); user != "" {
					secrets[user] = true
				}
				if pass, ok := endpoint.User.Password(); ok && pass != "" {
					secrets[pass] = true
				}
			}
			query, _ := url.ParseQuery(endpoint.RawQuery)
			for key, values := range query {
				if credentialKey(key) {
					for _, value := range values {
						if value != "" {
							secrets[value] = true
						}
					}
				}
			}
		}
	}
	return nil
}

func normalizedKey(key string) string {
	return strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(key))
}

func credentialKey(key string) bool {
	key = normalizedKey(key)
	return strings.Contains(key, "secret") || strings.Contains(key, "pass") ||
		strings.Contains(key, "token") || strings.Contains(key, "credential") ||
		key == "authorization" || key == "proxyauthorization" || key == "cookie" ||
		key == "key" || key == "apikey" || key == "accesskey" || key == "privatekey" ||
		key == "clientkey" || key == "signingkey" || key == "passwd" || key == "passphrase" || key == "smtppass"
}

// No environment or browser-provided credentials enter this public projection.
// In addition to credential fields, scrub both managed station secrets wherever
// they occur, including keys, ordinary strings, URLs, and diagnostic messages.
func (g *gateway) redactString(value string) string {
	secrets := append([]string(nil), g.redactions...)
	for _, station := range g.stations {
		if station.secret != "" {
			secrets = append(secrets, station.secret)
		}
	}
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		// A short placeholder such as "x" must not corrupt every config key.
		// Exact scalar copies (including aliases) are still redacted.
		if value == secret {
			return redacted
		}
		if len(secret) >= 8 {
			value = strings.ReplaceAll(value, secret, redacted)
		}
	}
	u, err := url.Parse(value)
	if err != nil && strings.Contains(value, "://") {
		return redacted
	}
	if err != nil {
		return value
	}
	// Do not turn a readable status into a gateway failure just because an
	// opaque diagnostic string embeds a URL that cannot be safely separated.
	if u.Opaque != "" && strings.Contains(value, "://") {
		return redacted
	}
	changed := false
	if u.User != nil {
		u.User = url.User(redacted)
		changed = true
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		// Invalid query syntax must not bypass credential filtering.
		if u.RawQuery != "" {
			u.RawQuery = redacted
			changed = true
		}
	} else {
		for key, values := range query {
			if credentialKey(key) {
				for i := range values {
					values[i] = redacted
				}
				changed = true
			}
		}
		if changed {
			u.RawQuery = query.Encode()
		}
	}
	if changed {
		return u.String()
	}
	return value
}

func (g *gateway) redactValue(value any, key string, depth int) (any, error) {
	if depth > 64 {
		return nil, errors.New("public data unavailable")
	}
	if normalizedKey(key) == "secretset" {
		if _, ok := value.(bool); ok {
			return value, nil
		}
	}
	if credentialKey(key) && value != nil && value != "" {
		return redacted, nil
	}
	switch value := value.(type) {
	case map[string]any:
		public := make(map[string]any, len(value))
		for field, child := range value {
			name := g.redactString(field)
			if _, exists := public[name]; exists {
				return nil, errors.New("public data unavailable")
			}
			var err error
			if normalizedKey(key) == "headers" {
				public[name] = redacted
			} else {
				public[name], err = g.redactValue(child, field, depth+1)
			}
			if err != nil {
				return nil, err
			}
		}
		return public, nil
	case []any:
		public := make([]any, len(value))
		for i, child := range value {
			var err error
			public[i], err = g.redactValue(child, "", depth+1)
			if err != nil {
				return nil, err
			}
		}
		return public, nil
	case string:
		return g.redactString(value), nil
	default:
		return value, nil
	}
}

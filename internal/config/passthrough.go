package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/aoci-spec/aoci-code/internal/jsonstrict"
	"github.com/aoci-spec/aoci-code/textassets"
)

// maxTeamConfigBytes bounds .aoci/config.json reads and writes so a hostile
// multi-megabyte payload cannot exhaust memory or produce an unreadable file.
const maxTeamConfigBytes = 4 << 20

// TeamConfigSizeError reports that .aoci/config.json exceeds maxTeamConfigBytes
// (4 MiB) on either read or write.
type TeamConfigSizeError struct {
	Path   string
	Actual int
	Limit  int
}

func (e *TeamConfigSizeError) Error() string {
	if e == nil {
		return ""
	}
	if msg, err := textassets.Message(textassets.ActiveLocale(), "config.error.too_large", e.Actual, e.Limit); err == nil {
		return msg
	}
	return fmt.Sprintf("Team configuration exceeds 4 MiB (%d bytes > %d bytes limit).", e.Actual, e.Limit)
}

type teamConfigDuplicateKeyError struct {
	dup *jsonstrict.DuplicateKeyError
}

func (e *teamConfigDuplicateKeyError) Unwrap() error { return e.dup }

func (e *teamConfigDuplicateKeyError) Error() string {
	if e == nil || e.dup == nil {
		return ""
	}
	if e.dup.Conflicts != "" {
		if msg, err := textassets.Message(textassets.ActiveLocale(), "config.error.duplicate_key_fold", e.dup.Path, e.dup.Conflicts); err == nil {
			return msg
		}
		return fmt.Sprintf("Team configuration JSON contains duplicate key %s (conflicts with %s differing only in case).", e.dup.Path, e.dup.Conflicts)
	}
	if msg, err := textassets.Message(textassets.ActiveLocale(), "config.error.duplicate_key", e.dup.Path); err == nil {
		return msg
	}
	return fmt.Sprintf("Team configuration JSON contains duplicate key %s.", e.dup.Path)
}

type knownStructField struct {
	canonicalName string
	fieldType     reflect.Type
}

var structFieldsCache sync.Map // map[reflect.Type][]knownStructField

func knownStructFields(t reflect.Type) []knownStructField {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	if cached, ok := structFieldsCache.Load(t); ok {
		return cached.([]knownStructField)
	}
	fields := make([]knownStructField, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name := strings.Split(tag, ",")[0]
		if name == "" {
			name = field.Name
		}
		fields = append(fields, knownStructField{
			canonicalName: name,
			fieldType:     field.Type,
		})
	}
	structFieldsCache.Store(t, fields)
	return fields
}

func lookupKnownStructField(t reflect.Type, key string) (knownStructField, bool) {
	for _, field := range knownStructFields(t) {
		if strings.EqualFold(key, field.canonicalName) {
			return field, true
		}
	}
	return knownStructField{}, false
}

func joinObjectPath(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}

func collectUnknownObjectFields(path string, structType reflect.Type, objData []byte, out map[string]map[string]json.RawMessage) error {
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(objData, &rawFields); err != nil {
		return err
	}
	for key, raw := range rawFields {
		trimmed := bytes.TrimSpace(raw)
		info, known := lookupKnownStructField(structType, key)
		if !known {
			if out[path] == nil {
				out[path] = make(map[string]json.RawMessage)
			}
			out[path][key] = append(json.RawMessage(nil), trimmed...)
			continue
		}
		elemType := info.fieldType
		for elemType.Kind() == reflect.Ptr {
			elemType = elemType.Elem()
		}
		if elemType.Kind() == reflect.Struct && len(trimmed) > 0 && trimmed[0] == '{' {
			subPath := joinObjectPath(path, info.canonicalName)
			if err := collectUnknownObjectFields(subPath, elemType, trimmed, out); err != nil {
				return err
			}
		}
	}
	return nil
}

func readTeamConfigFile(configPath string) ([]byte, error) {
	file, err := os.Open(configPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	limited := io.LimitReader(file, maxTeamConfigBytes+1)
	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, err
	}
	if len(data) > maxTeamConfigBytes {
		return nil, &TeamConfigSizeError{Path: configPath, Actual: len(data), Limit: maxTeamConfigBytes}
	}
	return data, nil
}

// decodeTeamConfigBytes parses .aoci/config.json strictly (rejecting duplicate
// and case-colliding keys at every nesting level), decodes known fields into
// cfg, and preserves unrecognized keys at both the top level and every nested
// struct-object layer with their exact raw JSON value bytes.
//
// Array-of-object fields (database_sources, managed_scope.rules,
// cognition_budget.r/s) are intentionally not re-attached by index because
// array elements may be reordered, replaced, or lack a uniform immutable key.
// decodeMinAOCIVersionOnly validates the top-level JSON object envelope and
// extracts only min_aoci_version without unmarshaling known Config struct
// fields, so a newer AOCI generation that changes an existing field's type
// alongside min_aoci_version still triggers GenerationStatusBlocked cleanly.
func decodeMinAOCIVersionOnly(configPath string, data []byte) (*Config, error) {
	if len(data) > maxTeamConfigBytes {
		return nil, &TeamConfigSizeError{Path: configPath, Actual: len(data), Limit: maxTeamConfigBytes}
	}
	if !json.Valid(data) {
		var probe any
		if err := json.Unmarshal(data, &probe); err != nil {
			return nil, fmt.Errorf("configuration JSON is invalid %s (check the file): %w", configPath, err)
		}
		return nil, fmt.Errorf("configuration JSON is invalid %s (check the file)", configPath)
	}
	if err := jsonstrict.RejectDuplicateKeysFold(data); err != nil {
		var dup *jsonstrict.DuplicateKeyError
		if errors.As(err, &dup) {
			return nil, &teamConfigDuplicateKeyError{dup: dup}
		}
		return nil, fmt.Errorf("configuration JSON is invalid %s (check the file): %w", configPath, err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, fmt.Errorf("configuration JSON is invalid %s (check the file): top-level value must be a JSON object", configPath)
	}
	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawFields); err != nil {
		return nil, fmt.Errorf("configuration JSON is invalid %s (check the file): %w", configPath, err)
	}
	probe := DefaultConfig()
	for key, raw := range rawFields {
		if strings.EqualFold(key, "min_aoci_version") {
			probe.minAOCIVersionPresent = true
			var parsed string
			if err := json.Unmarshal(raw, &parsed); err != nil {
				probe.minAOCIVersionInvalid = true
				probe.MinAOCIVersion = string(bytes.TrimSpace(raw))
			} else {
				probe.MinAOCIVersion = parsed
			}
		}
	}
	return probe, nil
}

func decodeTeamConfigBytes(configPath string, data []byte, cfg *Config) (bool, error) {
	if len(data) > maxTeamConfigBytes {
		return false, &TeamConfigSizeError{Path: configPath, Actual: len(data), Limit: maxTeamConfigBytes}
	}
	// Run stdlib JSON validation first so deeply nested payloads (>10000
	// containers) and syntax errors fail immediately in O(n) time before any
	// recursive scan.
	if !json.Valid(data) {
		var probe any
		if err := json.Unmarshal(data, &probe); err != nil {
			return false, fmt.Errorf("configuration JSON is invalid %s (check the file): %w", configPath, err)
		}
		return false, fmt.Errorf("configuration JSON is invalid %s (check the file)", configPath)
	}
	if err := jsonstrict.RejectDuplicateKeysFold(data); err != nil {
		var dup *jsonstrict.DuplicateKeyError
		if errors.As(err, &dup) {
			return false, &teamConfigDuplicateKeyError{dup: dup}
		}
		return false, fmt.Errorf("configuration JSON is invalid %s (check the file): %w", configPath, err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false, fmt.Errorf("configuration JSON is invalid %s (check the file): top-level value must be a JSON object", configPath)
	}

	var rawFields map[string]json.RawMessage
	if err := json.Unmarshal(data, &rawFields); err != nil {
		return false, fmt.Errorf("configuration JSON is invalid %s (check the file): %w", configPath, err)
	}
	if err := json.Unmarshal(data, cfg); err != nil {
		return false, fmt.Errorf("configuration JSON is invalid %s (check the file): %w", configPath, err)
	}

	hasLocale := false
	cfg.MinAOCIVersion = ""
	cfg.minAOCIVersionPresent = false
	cfg.minAOCIVersionInvalid = false
	for key, raw := range rawFields {
		if strings.EqualFold(key, "locale") {
			hasLocale = true
		}
		if strings.EqualFold(key, "min_aoci_version") {
			cfg.minAOCIVersionPresent = true
			var parsed string
			if err := json.Unmarshal(raw, &parsed); err != nil {
				cfg.minAOCIVersionInvalid = true
				cfg.MinAOCIVersion = string(bytes.TrimSpace(raw))
			} else {
				cfg.MinAOCIVersion = parsed
			}
		}
	}

	unknownByPath := map[string]map[string]json.RawMessage{}
	if err := collectUnknownObjectFields("", reflect.TypeOf(Config{}), trimmed, unknownByPath); err != nil {
		return false, fmt.Errorf("configuration JSON is invalid %s (check the file): %w", configPath, err)
	}
	if len(unknownByPath) == 0 {
		cfg.unknownObjectFields = nil
	} else {
		cfg.unknownObjectFields = unknownByPath
	}
	return hasLocale, nil
}

type orderedJSONMember struct {
	key string
	raw json.RawMessage
}

func decodeOrderedJSONObject(objBytes []byte) ([]orderedJSONMember, error) {
	dec := json.NewDecoder(bytes.NewReader(objBytes))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("expected JSON object")
	}
	var members []orderedJSONMember
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("expected JSON object key")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		members = append(members, orderedJSONMember{key: key, raw: raw})
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
		return nil, fmt.Errorf("expected closing brace")
	}
	return members, nil
}

func emitMergedJSONObject(objBytes []byte, path string, depth int, unknown map[string]map[string]json.RawMessage, out *bytes.Buffer) error {
	members, err := decodeOrderedJSONObject(objBytes)
	if err != nil {
		return err
	}
	extras := unknown[path]
	if len(members) == 0 && len(extras) == 0 {
		out.WriteString("{}")
		return nil
	}
	extraKeys := make([]string, 0, len(extras))
	for k := range extras {
		extraKeys = append(extraKeys, k)
	}
	sort.Strings(extraKeys)

	indentStr := strings.Repeat("  ", depth)
	memberIndent := strings.Repeat("  ", depth+1)
	out.WriteString("{\n")
	total := len(members) + len(extraKeys)
	emitted := 0

	for _, member := range members {
		encodedKey, err := json.Marshal(member.key)
		if err != nil {
			return err
		}
		out.WriteString(memberIndent)
		out.Write(encodedKey)
		out.WriteString(": ")
		trimmedVal := bytes.TrimSpace(member.raw)
		if len(trimmedVal) > 0 && trimmedVal[0] == '{' {
			subPath := joinObjectPath(path, member.key)
			if err := emitMergedJSONObject(trimmedVal, subPath, depth+1, unknown, out); err != nil {
				return err
			}
		} else {
			if err := json.Indent(out, trimmedVal, memberIndent, "  "); err != nil {
				return err
			}
		}
		emitted++
		if emitted < total {
			out.WriteString(",\n")
		} else {
			out.WriteString("\n")
		}
	}

	for _, key := range extraKeys {
		raw := bytes.TrimSpace(extras[key])
		if !json.Valid(raw) {
			return fmt.Errorf("preserved key %q has invalid JSON value", joinObjectPath(path, key))
		}
		encodedKey, err := json.Marshal(key)
		if err != nil {
			return err
		}
		out.WriteString(memberIndent)
		out.Write(encodedKey)
		out.WriteString(": ")
		out.Write(raw)
		emitted++
		if emitted < total {
			out.WriteString(",\n")
		} else {
			out.WriteString("\n")
		}
	}

	out.WriteString(indentStr)
	out.WriteString("}")
	return nil
}

// marshalBase encodes cfg identically to json.MarshalIndent(cfg, "", "  ")+"\n"
// when no unknown keys are present, and deterministically merges preserved
// unknown keys (top-level and nested object layers) in sorted UTF-8 key order
// with verbatim value bytes after the known fields of each owning object.
func marshalBase(cfg *Config) ([]byte, error) {
	known, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("configuration serialization failed: %w", err)
	}
	var encoded []byte
	if len(cfg.unknownObjectFields) == 0 {
		encoded = append(known, '\n')
	} else {
		var out bytes.Buffer
		out.Grow(len(known) + 128)
		if err := emitMergedJSONObject(known, "", 0, cfg.unknownObjectFields, &out); err != nil {
			return nil, fmt.Errorf("configuration serialization failed: %w", err)
		}
		out.WriteByte('\n')
		encoded = out.Bytes()
	}
	if len(encoded) > maxTeamConfigBytes {
		return nil, &TeamConfigSizeError{Actual: len(encoded), Limit: maxTeamConfigBytes}
	}
	return encoded, nil
}

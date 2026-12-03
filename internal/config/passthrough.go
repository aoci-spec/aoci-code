package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/jsonstrict"
)

// maxTeamConfigBytes bounds .aoci/config.json reads so a hostile multi-megabyte
// payload cannot exhaust memory during configuration parsing.
const maxTeamConfigBytes = 4 << 20

var knownTopLevelConfigKeys = collectKnownTopLevelConfigKeys()

func collectKnownTopLevelConfigKeys() []string {
	cfgType := reflect.TypeOf(Config{})
	keys := make([]string, 0, cfgType.NumField())
	for i := 0; i < cfgType.NumField(); i++ {
		field := cfgType.Field(i)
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
		keys = append(keys, name)
	}
	return keys
}

func isKnownTopLevelConfigKey(key string) bool {
	for _, known := range knownTopLevelConfigKeys {
		if strings.EqualFold(key, known) {
			return true
		}
	}
	return false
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
		return nil, fmt.Errorf("configuration file %s exceeds maximum size (%d bytes)", configPath, maxTeamConfigBytes)
	}
	return data, nil
}

// decodeTeamConfigBytes parses .aoci/config.json strictly (rejecting duplicate
// and case-colliding keys), decodes known fields into cfg, and preserves any
// unknown top-level keys with their exact raw JSON value bytes.
func decodeTeamConfigBytes(configPath string, data []byte, cfg *Config) (bool, error) {
	if len(data) > maxTeamConfigBytes {
		return false, fmt.Errorf("configuration file %s exceeds maximum size (%d bytes)", configPath, maxTeamConfigBytes)
	}
	if err := jsonstrict.RejectDuplicateKeysFold(data); err != nil {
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
	var unknown map[string]json.RawMessage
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
		if isKnownTopLevelConfigKey(key) {
			continue
		}
		if unknown == nil {
			unknown = make(map[string]json.RawMessage)
		}
		trimmedRaw := bytes.TrimSpace(raw)
		unknown[key] = append(json.RawMessage(nil), trimmedRaw...)
	}
	cfg.unknownTopLevel = unknown
	return hasLocale, nil
}

// marshalBase encodes cfg identically to json.MarshalIndent(cfg, "", "  ")+"\n"
// when no unknown top-level keys are present, and deterministically appends any
// preserved unknown top-level keys in sorted UTF-8 key order with verbatim value
// bytes after the known fields.
func marshalBase(cfg *Config) ([]byte, error) {
	known, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("configuration serialization failed: %w", err)
	}
	if len(cfg.unknownTopLevel) == 0 {
		return append(known, '\n'), nil
	}

	keys := make([]string, 0, len(cfg.unknownTopLevel))
	for key := range cfg.unknownTopLevel {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var out bytes.Buffer
	out.Grow(len(known) + len(keys)*32)
	if bytes.Equal(known, []byte("{}")) {
		out.WriteString("{\n")
	} else {
		if !bytes.HasSuffix(known, []byte("\n}")) {
			return nil, fmt.Errorf("configuration serialization failed: unexpected JSON object framing")
		}
		out.Write(known[:len(known)-2])
		out.WriteString(",\n")
	}

	for i, key := range keys {
		raw := bytes.TrimSpace(cfg.unknownTopLevel[key])
		if !json.Valid(raw) {
			return nil, fmt.Errorf("configuration serialization failed: preserved key %q has invalid JSON value", key)
		}
		encodedKey, keyErr := json.Marshal(key)
		if keyErr != nil {
			return nil, fmt.Errorf("configuration serialization failed: %w", keyErr)
		}
		out.WriteString("  ")
		out.Write(encodedKey)
		out.WriteString(": ")
		out.Write(raw)
		if i < len(keys)-1 {
			out.WriteString(",\n")
		} else {
			out.WriteString("\n")
		}
	}
	out.WriteString("}\n")
	return out.Bytes(), nil
}

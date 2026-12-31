package mcptools

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/cognitiontxn"
	"github.com/aoci-spec/aoci-code/internal/jsonstrict"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

type mcpToolDescriptions map[textassets.ID]string
type mcpInputSchemas map[string]any

var mcpInputSchemaFields = map[string][]string{
	"aoci_overview": {
		"scope", "cognition_state_version", "cognition_receipt", "model_cognition_state", "scope_covered", "check_only",
		"refresh_reasons", "refresh_event_id", "stable_checkpoint", "host_delivery_confirmation", "model_cognition_attestation",
		"cursor", "probe", "probe_answers", "delta_since",
	},
	"aoci_get_entries": {"paths", "dir", "volume_id", "object_refs"},
	"aoci_search":      {"keyword", "tag_filter", "scope"},
	"aoci_update_entry": {
		"new_entry", "batch_id", "code_batch_id", "entries", "removals", "observe_review", "root_overview",
		"entries[].path", "entries[].object_ref", "entries[].new_entry", "entries[].source_sha256", "entries[].candidate_id", "removals[].path",
	},
	"aoci_maintain":     {"scope", "intent", "object_refs", "filter", "approval_request", "observe_review", "include_instructions", "batch_id"},
	"aoci_report":       {"path", "note"},
	"aoci_remove_entry": {"path"},
}

func loadMCPToolDescriptions(locales ...string) (mcpToolDescriptions, error) {
	locale := textassets.ActiveLocale()
	if len(locales) > 0 && strings.TrimSpace(locales[0]) != "" {
		locale = locales[0]
	}
	ids := []textassets.ID{
		textassets.ContractMCPRulesDescription,
		textassets.ContractMCPOverviewDescription,
		textassets.ContractMCPGetEntriesDescription,
		textassets.ContractMCPSearchDescription,
		textassets.ContractMCPHeaderDescription,
		textassets.ContractMCPUpdateDescription,
		textassets.ContractMCPReportDescription,
		textassets.ContractMCPRemoveDescription,
		textassets.ContractMaintainToolDescription,
	}
	descriptions := make(mcpToolDescriptions, len(ids))
	for _, id := range ids {
		value, err := textassets.RenderScalar(locale, id, nil)
		if err != nil {
			return nil, fmt.Errorf("%s", mcpMessageForLocale(
				locale,
				"mcp.asset.tool_description_failed",
				id,
				localeSafeMCPDetailForLocale(locale, err.Error()),
			))
		}
		descriptions[id] = value
	}

	return descriptions, nil
}

func loadMCPInputSchemas(locales ...string) (mcpInputSchemas, error) {
	locale := textassets.ActiveLocale()
	if len(locales) > 0 && strings.TrimSpace(locales[0]) != "" {
		locale = locales[0]
	}
	content, err := textassets.Render(
		locale,
		textassets.ContractMCPInputSchemaDescriptions,
		struct {
			RootOverviewProjectMaxChars    int
			RootOverviewInvariantsMaxChars int
		}{
			RootOverviewProjectMaxChars:    machinecontract.RootOverviewProjectMaxChars,
			RootOverviewInvariantsMaxChars: machinecontract.RootOverviewInvariantsMaxChars,
		},
	)
	if err != nil {
		return nil, fmt.Errorf("%s", mcpMessageForLocale(
			locale,
			"mcp.asset.input_schema_load_failed",
			localeSafeMCPDetailForLocale(locale, err.Error()),
		))
	}
	// Exact scan on purpose: the embedded asset lands in map[string]map[string]string, which keys by bytes rather than by encoding/json's folded struct-field match.
	if err := jsonstrict.RejectDuplicateKeys([]byte(content)); err != nil {
		return nil, fmt.Errorf("%s", mcpMessageForLocale(
			locale,
			"mcp.asset.input_schema_decode_failed",
			localeSafeMCPDetailForLocale(locale, err.Error()),
		))
	}
	var descriptions map[string]map[string]string
	if err := json.Unmarshal([]byte(content), &descriptions); err != nil {
		return nil, fmt.Errorf("%s", mcpMessageForLocale(
			locale,
			"mcp.asset.input_schema_decode_failed",
			localeSafeMCPDetailForLocale(locale, err.Error()),
		))
	}
	if err := validateMCPInputSchemaDescriptionsForLocale(locale, descriptions); err != nil {
		return nil, err
	}

	schemas := make(mcpInputSchemas, len(descriptions))
	for toolName, values := range descriptions {
		schema, buildErr := localizedMCPSchema(toolName, values)
		if buildErr != nil {
			return nil, fmt.Errorf("%s", mcpMessageForLocale(
				locale,
				"mcp.asset.input_schema_build_failed",
				toolName,
				localeSafeMCPDetailForLocale(locale, buildErr.Error()),
			))
		}
		schemas[toolName] = schema
	}
	return schemas, nil
}

func validateMCPInputSchemaDescriptionsForLocale(locale string, values map[string]map[string]string) error {
	if len(values) != len(mcpInputSchemaFields) {
		return fmt.Errorf("%s", mcpMessageForLocale(locale, "mcp.asset.input_schema_toolset_incomplete"))
	}
	for toolName, fields := range mcpInputSchemaFields {
		toolValues, exists := values[toolName]
		if !exists || len(toolValues) != len(fields) {
			return fmt.Errorf("%s", mcpMessageForLocale(locale, "mcp.asset.input_schema_tool_incomplete", toolName))
		}
		for _, field := range fields {
			if strings.TrimSpace(toolValues[field]) == "" {
				return fmt.Errorf("%s", mcpMessageForLocale(locale, "mcp.asset.input_schema_field_missing", toolName, field))
			}
		}
	}
	for toolName := range values {
		if _, exists := mcpInputSchemaFields[toolName]; !exists {
			return fmt.Errorf("%s", mcpMessageForLocale(locale, "mcp.asset.input_schema_unknown_tool", toolName))
		}
	}
	return nil
}

func localizedMCPSchema(toolName string, descriptions map[string]string) (map[string]any, error) {
	stringProperty := func(key string) map[string]any {
		return map[string]any{"type": "string", "description": descriptions[key]}
	}
	booleanProperty := func(key string) map[string]any {
		return map[string]any{"type": "boolean", "description": descriptions[key]}
	}
	// Function-declaration APIs such as Gemini reject JSON Schema type arrays.
	// anyOf preserves nullable input semantics across those hosts.
	nullableProperty := func(description string, schema map[string]any) map[string]any {
		return map[string]any{
			"description": description,
			"anyOf": []any{
				map[string]any{"type": "null"},
				schema,
			},
		}
	}
	scopeProperty := func(key string) map[string]any {
		return map[string]any{
			"type": "string", "description": descriptions[key],
			"enum": []string{cognition.ScopeAll, cognition.ScopeProject, cognition.ScopeMeta, cognition.ScopeCode, cognition.ScopeDatabase},
		}
	}
	object := func(properties map[string]any, required ...string) map[string]any {
		result := map[string]any{
			"type":                 "object",
			"additionalProperties": false,
			"properties":           properties,
		}
		if len(required) > 0 {
			result["required"] = required
		}
		return result
	}

	describedObject := func(description string, properties map[string]any, required ...string) map[string]any {
		result := object(properties, required...)
		result["description"] = description
		return result
	}

	switch toolName {
	case "aoci_get_entries":
		paths := nullableProperty(descriptions["paths"], map[string]any{
			"type":  "array",
			"items": map[string]any{"type": "string"},
		})
		objectRefs := nullableProperty(descriptions["object_refs"], map[string]any{
			"type":  "array",
			"items": map[string]any{"type": "string"},
		})
		return object(map[string]any{
			"paths": paths, "dir": stringProperty("dir"),
			"volume_id": map[string]any{"type": "string", "enum": []string{"code", "database"}, "description": descriptions["volume_id"]}, "object_refs": objectRefs,
		}), nil

	case "aoci_search":
		return object(map[string]any{
			"keyword":    stringProperty("keyword"),
			"tag_filter": stringProperty("tag_filter"),
			"scope":      scopeProperty("scope"),
		}), nil

	case "aoci_report":
		return object(map[string]any{
			"path": stringProperty("path"),
			"note": stringProperty("note"),
		}, "path", "note"), nil

	case "aoci_remove_entry":
		return object(map[string]any{"path": stringProperty("path")}, "path"), nil

	case "aoci_update_entry":
		item := object(map[string]any{
			"path":          stringProperty("entries[].path"),
			"object_ref":    stringProperty("entries[].object_ref"),
			"new_entry":     stringProperty("entries[].new_entry"),
			"source_sha256": stringProperty("entries[].source_sha256"),
			"candidate_id":  stringProperty("entries[].candidate_id"),
		}, "new_entry")
		// An item names its object one way; the bindings beside it are optional
		// since the server completes them from the issued batch.
		item["oneOf"] = []any{
			map[string]any{"required": []string{"path"}, "not": map[string]any{"required": []string{"object_ref"}}},
			map[string]any{"required": []string{"object_ref"}, "not": map[string]any{"required": []string{"path"}}},
		}
		entries := nullableProperty(descriptions["entries"], map[string]any{
			"type":  "array",
			"items": item,
		})
		removals := nullableProperty(descriptions["removals"], map[string]any{
			"type":  "array",
			"items": object(map[string]any{"path": stringProperty("removals[].path")}, "path"),
		})
		// The single-Entry compatibility fields share their meaning with the
		// entries[] item fields, so only new_entry names the mode.
		plainString := map[string]any{"type": "string"}
		return object(map[string]any{
			"path":          plainString,
			"object_ref":    plainString,
			"new_entry":     stringProperty("new_entry"),
			"source_sha256": plainString,
			"candidate_id":  plainString,
			"batch_id":      stringProperty("batch_id"),
			"code_batch_id": stringProperty("code_batch_id"),
			"entries":       entries,
			"removals":      removals,
			"observe_review": describedObject(descriptions["observe_review"], map[string]any{
				"review_digest": map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"},
				"reviewed_by": map[string]any{
					"type":      "string",
					"minLength": cognitiontxn.AuditActorMinLength,
					"maxLength": cognitiontxn.AuditActorMaxLength,
					"pattern":   cognitiontxn.AuditActorPattern,
				},
			}, "review_digest", "reviewed_by"),
			"root_overview": describedObject(descriptions["root_overview"], map[string]any{
				"project":           map[string]any{"type": "string", "maxLength": 4 * machinecontract.RootOverviewProjectMaxChars},
				"global_invariants": map[string]any{"type": "string", "maxLength": 4 * machinecontract.RootOverviewInvariantsMaxChars},
				"root_sha256":       map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"},
			}, "project", "global_invariants", "root_sha256"),
		}), nil

	case "aoci_maintain":
		return object(map[string]any{
			"scope": map[string]any{"type": "string", "description": descriptions["scope"], "enum": []string{cognition.ScopeCode, cognition.ScopeDatabase, cognition.ScopeAll}},
			"intent": map[string]any{
				"type": "string", "description": descriptions["intent"],
				"enum": []string{"cognition_optimization", machinecontract.MaintainIntentHumanApproval, machinecontract.MaintainIntentObserveReview},
			},
			"object_refs": map[string]any{
				"type": "array", "description": descriptions["object_refs"],
				"items": map[string]any{"type": "string", "pattern": `^code:.+`},
			},
			"filter": map[string]any{
				"type": "string", "description": descriptions["filter"],
				"enum": machinecontract.OptimizationFilters(),
			},
			// One description on the object: the two fields are named by it, and
			// tools/list pays for every description on every session.
			"approval_request": describedObject(descriptions["approval_request"], map[string]any{
				"kind":         map[string]any{"type": "string", "enum": machinecontract.HumanApprovalKinds()},
				"preview_file": map[string]any{"type": "string"},
			}, "kind"),
			"observe_review": describedObject(descriptions["observe_review"], map[string]any{
				"review_digest": map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"},
				"reviewed_by": map[string]any{
					"type":      "string",
					"minLength": cognitiontxn.AuditActorMinLength,
					"maxLength": cognitiontxn.AuditActorMaxLength,
					"pattern":   cognitiontxn.AuditActorPattern,
				},
				"offset": map[string]any{"type": "integer", "minimum": 0},
			}, "review_digest"),
			"include_instructions": map[string]any{"type": "boolean", "description": descriptions["include_instructions"]},
			"batch_id":             map[string]any{"type": "string", "description": descriptions["batch_id"], "pattern": `^[0-9a-f]{64}$`},
		}), nil

	case "aoci_overview":
		volumeReceipt := object(map[string]any{
			"id": map[string]any{"type": "string"}, "kind": map[string]any{"type": "string"},
			"path": map[string]any{"type": "string"}, "asset_state": map[string]any{"type": "string"},
			"sha256": map[string]any{"type": "string"}, "object_count": map[string]any{"type": "integer"},
		}, "id", "kind", "path", "asset_state", "object_count")
		refreshReasonProperty := map[string]any{
			"type":  "array",
			"items": map[string]any{"type": "string", "enum": machinecontract.RefreshReasons()},
		}
		receiptV1Properties := map[string]any{
			"version":                       map[string]any{"type": "integer"},
			"runtime_repository_root":       map[string]any{"type": "string"},
			"index_sha256":                  map[string]any{"type": "string"},
			"mcp_service_version":           map[string]any{"type": "string"},
			"cognition_scope":               map[string]any{"type": "string"},
			"cognition_state":               map[string]any{"type": "string"},
			"state_owner":                   map[string]any{"type": "string"},
			"model_full_cognition_reliable": map[string]any{"type": "boolean"},
			"refresh_generation":            map[string]any{"type": "integer"},
			"last_refresh_event_id":         map[string]any{"type": "string"},
			"pending_refresh_reasons":       refreshReasonProperty,
		}
		receiptV2Properties := map[string]any{
			"version":                        map[string]any{"type": "integer"},
			"runtime_repository_root":        map[string]any{"type": "string"},
			"mcp_service_version":            map[string]any{"type": "string"},
			"cognition_scope":                map[string]any{"type": "string"},
			"cognition_state":                map[string]any{"type": "string"},
			"state_owner":                    map[string]any{"type": "string"},
			"model_full_cognition_reliable":  map[string]any{"type": "boolean"},
			"refresh_generation":             map[string]any{"type": "integer"},
			"last_refresh_event_id":          map[string]any{"type": "string"},
			"pending_refresh_reasons":        refreshReasonProperty,
			"layout_mode":                    map[string]any{"type": "string"},
			"requested_scope":                map[string]any{"type": "string"},
			"effective_scope":                map[string]any{"type": "string"},
			"scope_available":                map[string]any{"type": "boolean"},
			"asset_state":                    map[string]any{"type": "string", "enum": []string{cognition.AssetAbsent, cognition.AssetPresent, cognition.AssetInvalid}},
			"root_sha256":                    map[string]any{"type": "string"},
			"meta_sha256":                    map[string]any{"type": "string"},
			"delivered_volumes":              map[string]any{"type": "array", "items": volumeReceipt},
			"scope_object_count":             map[string]any{"type": "integer"},
			"scope_identity":                 map[string]any{"type": "string"},
			"composite_identity":             map[string]any{"type": "string"},
			"model_scope_cognition_reliable": map[string]any{"type": "boolean"},
		}
		receiptV1 := object(receiptV1Properties,
			"version", "runtime_repository_root", "index_sha256", "mcp_service_version",
			"cognition_scope", "cognition_state", "state_owner", "model_full_cognition_reliable",
		)
		receiptV2 := object(receiptV2Properties,
			"version", "runtime_repository_root", "mcp_service_version",
			"cognition_scope", "cognition_state", "state_owner", "layout_mode",
			"requested_scope", "effective_scope", "scope_available", "asset_state", "root_sha256", "meta_sha256",
			"delivered_volumes", "scope_object_count", "scope_identity", "composite_identity",
			"model_scope_cognition_reliable", "model_full_cognition_reliable",
			"refresh_generation", "pending_refresh_reasons",
		)
		receipt := map[string]any{
			"description": descriptions["cognition_receipt"],
			"anyOf":       []any{map[string]any{"type": "null"}, receiptV1, receiptV2},
		}
		scopeCovered := nullableProperty(
			descriptions["scope_covered"],
			map[string]any{"type": "boolean"},
		)
		refreshReasons := map[string]any{
			"type":        "array",
			"description": descriptions["refresh_reasons"],
			"items": map[string]any{
				"type": "string",
				"enum": []string{
					machinecontract.RefreshReasonContextCompaction,
					machinecontract.RefreshReasonPhaseTransition,
				},
			},
			"uniqueItems": true,
		}
		stableCheckpoint := nullableProperty(
			descriptions["stable_checkpoint"],
			map[string]any{"type": "boolean"},
		)
		return object(map[string]any{
			"scope": scopeProperty("scope"),
			"cognition_state_version": map[string]any{
				"type": "string", "const": machinecontract.CognitionStateV2,
				"description": descriptions["cognition_state_version"],
			},
			"cognition_receipt":     receipt,
			"model_cognition_state": stringProperty("model_cognition_state"),
			"scope_covered":         scopeCovered,
			"check_only":            booleanProperty("check_only"),
			"refresh_reasons":       refreshReasons,
			"refresh_event_id":      stringProperty("refresh_event_id"),
			"stable_checkpoint":     stableCheckpoint,
			"host_delivery_confirmation": object(map[string]any{
				"version": map[string]any{"type": "string"}, "body_sha256": map[string]any{"type": "string"},
				"body_bytes": map[string]any{"type": "integer"}, "end_marker_observed": map[string]any{"type": "boolean"},
			}, "version", "body_sha256", "body_bytes", "end_marker_observed"),
			"model_cognition_attestation": describedObject(descriptions["model_cognition_attestation"], map[string]any{
				"version":                   map[string]any{"type": "string", "const": modelCognitionAttestationV1},
				"index_sha256":              map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"},
				"entry_sequence_sha256":     map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"},
				"entry_count":               map[string]any{"type": "integer", "minimum": 0},
				"challenge_digest":          map[string]any{"type": "string", "maxLength": 128},
				"reported_entry_count":      map[string]any{"type": "integer", "minimum": 0},
				"reported_estimated_tokens": map[string]any{"type": "integer", "minimum": 0},
				"coverage_percent":          percentSchema(),
				"system_mastery_percent":    percentSchema(),
				"confidence_percent":        percentSchema(),
				"truncation_detected":       map[string]any{"type": "boolean"},
				"unseen_sections":           stringArraySchema(),
				"uncertainty_reasons":       stringArraySchema(),
				"challenge_answers": map[string]any{
					"type": "array", "maxItems": 12,
					"items": object(map[string]any{
						"ordinal":         map[string]any{"type": "integer", "minimum": 1},
						"object_identity": map[string]any{"type": "string", "maxLength": 4096},
						"tag":             map[string]any{"type": "string", "maxLength": 256},
						"core_f":          map[string]any{"type": "string", "maxLength": 16384},
					}, "ordinal", "object_identity", "tag", "core_f"),
				},
			}, "version", "index_sha256", "entry_sequence_sha256", "entry_count", "challenge_digest", "reported_entry_count", "reported_estimated_tokens", "coverage_percent", "system_mastery_percent", "confidence_percent", "truncation_detected", "unseen_sections", "uncertainty_reasons", "challenge_answers"),
			"cursor": stringProperty("cursor"),
			"probe":  booleanProperty("probe"),
			"probe_answers": describedObject(descriptions["probe_answers"], map[string]any{
				"version": map[string]any{"type": "string", "const": cognitionProbeV1},
				"digest":  map[string]any{"type": "string", "pattern": "^[0-9a-f]{64}$"},
				"answers": map[string]any{
					"type": "array", "maxItems": 4,
					"items": object(map[string]any{
						"ordinal":         map[string]any{"type": "integer", "minimum": 1},
						"object_identity": map[string]any{"type": "string", "maxLength": 4096},
						"tag":             map[string]any{"type": "string", "maxLength": 256},
						"core_f":          map[string]any{"type": "string", "maxLength": 16384},
					}, "ordinal", "object_identity", "tag", "core_f"),
				},
			}, "version", "digest", "answers"),
			"delta_since": map[string]any{"type": "string", "description": descriptions["delta_since"], "pattern": "^[0-9a-f]{64}$"},
		}), nil
	}

	return nil, fmt.Errorf("%s", mcpMessage("mcp.asset.input_schema_unknown_tool", toolName))
}

// advertisedMCPInputSchemas returns, per tool, the schema tools/list shows
// when it differs from the closed schema the SDK validates every call against.
// Only two Overview members differ, and only in how much they spell out: a
// Host passes cognition_receipt back exactly as a previous response returned
// it, and probe_answers answers the probe that check_only just issued, so
// listing their full shapes cost every session about 2.9 KB of tools/list
// while a call that breaks the closed shapes is still refused unchanged.
func advertisedMCPInputSchemas(strict mcpInputSchemas) map[string]any {
	overview, ok := strict["aoci_overview"].(map[string]any)
	if !ok {
		return nil
	}
	properties, ok := overview["properties"].(map[string]any)
	if !ok {
		return nil
	}
	compact := make(map[string]any, len(properties))
	for name, property := range properties {
		compact[name] = property
	}
	receiptDescription, _ := properties["cognition_receipt"].(map[string]any)["description"].(string)
	compact["cognition_receipt"] = map[string]any{
		"description": receiptDescription,
		"anyOf":       []any{map[string]any{"type": "null"}, map[string]any{"type": "object"}},
	}
	probeDescription, _ := properties["probe_answers"].(map[string]any)["description"].(string)
	compact["probe_answers"] = map[string]any{"type": "object", "description": probeDescription}
	advertised := make(map[string]any, len(overview))
	for key, value := range overview {
		advertised[key] = value
	}
	advertised["properties"] = compact
	return map[string]any{"aoci_overview": advertised}
}

func percentSchema() map[string]any {
	return map[string]any{"type": "number", "minimum": 0, "maximum": 100}
}

func stringArraySchema() map[string]any {
	return map[string]any{
		"type": "array", "maxItems": 64,
		"items": map[string]any{"type": "string", "maxLength": 1024},
	}
}

// mcpContract loads one scalar host contract at its real point of use. The production path must call
// validateMCPContracts before any side effect; this function itself still does not panic and does not fall back to the old body.
func mcpContract(id textassets.ID) string {
	value, err := textassets.RenderScalar(textassets.ActiveLocale(), id, nil)
	if err != nil {
		return mcpMessage("mcp.asset.load_failed", id, localeSafeMCPDetail(err.Error()))
	}

	return value
}

func validateMCPContracts(ids ...textassets.ID) error {
	for _, id := range ids {
		if _, err := textassets.RenderScalar(textassets.ActiveLocale(), id, nil); err != nil {
			return fmt.Errorf("%s", mcpMessage("mcp.asset.load_failed", id, localeSafeMCPDetail(err.Error())))
		}
	}

	return nil
}

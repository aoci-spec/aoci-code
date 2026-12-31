// The public call surface, MCP registration, and result rendering of single-entry write-back.
package mcptools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/codebatch"
	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbcognition"
	afs "github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/ledger"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/textassets"
)

type updateEntryIn struct {
	Path         string              `json:"path,omitempty"`
	ObjectRef    string              `json:"object_ref,omitempty"`
	NewEntry     string              `json:"new_entry,omitempty"`
	SourceSHA256 string              `json:"source_sha256,omitempty"`
	CandidateID  string              `json:"candidate_id,omitempty"`
	BatchID      string              `json:"batch_id,omitempty"`
	CodeBatchID  string              `json:"code_batch_id,omitempty"`
	Entries      []updateEntryItemIn `json:"entries,omitempty"`
	// Removals are the Code orphans this batch drops beside the Entries it
	// writes, each as the path aoci_maintain listed under
	// orphan_remove_candidates (with or without its code: prefix).
	Removals []updateRemovalIn `json:"removals,omitempty"`
	// ObserveReview confirms, on the way into the batch, the Observe evidence
	// Maintain listed beside it: the same review_digest and reviewer the
	// observe_review intent takes, acknowledged before the Entries are planned.
	ObserveReview *observeReviewRequest `json:"observe_review,omitempty"`
	// RootOverview authors the Root's two overview lines an aligned result
	// invited. It stands alone: no Entries, removals, or review beside it.
	RootOverview *rootOverviewIn `json:"root_overview,omitempty"`
}

type updateRemovalIn struct {
	Path string `json:"path"`
}

var requiredEntryWriteMessages = map[string][]any{
	"entry.write.localized_detail_unavailable":                          nil,
	"entry.write.localized_detail_with_facts":                           {"facts"},
	"entry.write.cas_failure_facts":                                     {"facts"},
	"entry.write.context_empty":                                         nil,
	"entry.write.hint.reload":                                           nil,
	"entry.write.validation_failed":                                     {"detail"},
	"entry.write.hint.validation":                                       nil,
	"entry.write.dictionary_failed":                                     {"detail"},
	"entry.write.hint.dictionary":                                       nil,
	"entry.write.budget_failed":                                         {"code", "projection"},
	"entry.write.hint.budget_reauthor":                                  nil,
	"entry.write.warning.normalized_filename":                           nil,
	"entry.write.warning.escale_mismatch":                               {5, "T", "L"},
	"entry.write.action.replace":                                        nil,
	"entry.write.action.insert":                                         nil,
	"entry.write.action.remove":                                         nil,
	"entry.write.hint.refresh_entry":                                    nil,
	"entry.write.hint.lock_failed":                                      nil,
	"entry.write.hint.disk_permissions":                                 nil,
	"entry.write.preview_heading":                                       {"replace", "path"},
	"entry.write.applied_heading":                                       {"replace", "path"},
	"entry.write.warning":                                               {"detail"},
	"entry.write.diff_new":                                              nil,
	"entry.write.mcp.mixed_fields":                                      nil,
	"entry.write.mcp.incomplete_input":                                  nil,
	"entry.write.hint.contract_assets":                                  nil,
	"entry.write.mcp.source_binding_required":                           {"path"},
	"entry.write.mcp.hint.source_binding":                               nil,
	"entry.write.diff.insert_note":                                      nil,
	"entry.volume.impact_failed":                                        {"detail"},
	"entry.volume.hint.regenerate_candidate":                            nil,
	"entry.volume.cross_write_not_supported":                            nil,
	"entry.volume.target_not_supported":                                 {"volume"},
	"entry.volume.cross_guard_required":                                 {"volume"},
	"entry.volume.hint.cross_guard_required":                            nil,
	"entry.volume.source_conflict":                                      {"object"},
	"entry.volume.target_conflict":                                      {"volume"},
	"entry.volume.guard_unavailable":                                    {"volume"},
	"entry.volume.guard_stale":                                          {"volume"},
	"entry.volume.guard_changed_after_write":                            {"volume"},
	"entry.volume.projected_invalid":                                    {"detail"},
	"entry.volume.recovery_required":                                    nil,
	"entry.volume.baseline_advanced":                                    {1, "volumes"},
	"entry.batch.empty":                                                 nil,
	"entry.batch.path_invalid":                                          {1, "path", "detail"},
	"entry.batch.hint.paths_relative":                                   nil,
	"entry.batch.duplicate_path":                                        {"path"},
	"entry.batch.hint.unique_paths":                                     nil,
	"entry.batch.source_cas_conflict":                                   {"path"},
	"entry.batch.hint.refresh_binding":                                  nil,
	"entry.batch.lock_timeout_holder":                                   {"10s", 1234, "2026-01-01T00:00:00Z"},
	"entry.batch.lock_timeout_holder_pid":                               {"10s", 1234},
	"entry.batch.lock_timeout_wait":                                     {"10s"},
	"entry.batch.lock_timeout_dead_holder_wait":                         {"10s", 1234, 45},
	"entry.batch.lock_timeout_dead_holder":                              {"10s", 1234},
	"entry.batch.lock_timeout_unobservable_holder_wait":                 {"10s", 1234, 45},
	"entry.batch.lock_timeout_unobservable_holder":                      {"10s", 1234},
	"entry.batch.lock_timeout_holder_long":                              {"10s", 1234, 10},
	"entry.batch.lock_timeout_long":                                     {"10s", 10},
	"entry.batch.lock_timeout_stale_dir":                                nil,
	"entry.batch.lock_timeout_generic":                                  nil,
	"entry.batch.hint.lock_timeout":                                     nil,
	"entry.batch.hint.lock_timeout_dead_wait":                           {45},
	"entry.batch.hint.lock_timeout_dead":                                nil,
	"entry.batch.hint.lock_timeout_unobservable_wait":                   {45},
	"entry.batch.hint.lock_timeout_unobservable":                        nil,
	"entry.batch.hint.lock_timeout_long":                                {1234, 10},
	"entry.batch.hint.lock_timeout_long_generic":                        {10},
	"entry.batch.hint.lock_timeout_stale_dir":                           nil,
	"entry.batch.next_action.concurrent_plan_stale":                     nil,
	"entry.batch.action.concurrent_plan_stale":                          nil,
	"entry.batch.next_action.concurrent_lock_timeout":                   nil,
	"entry.batch.action.concurrent_lock_timeout":                        nil,
	"entry.batch.next_action.concurrent_lock_timeout_dead_wait":         {45},
	"entry.batch.next_action.concurrent_lock_timeout_dead":              nil,
	"entry.batch.action.concurrent_lock_timeout_dead":                   nil,
	"entry.batch.next_action.concurrent_lock_timeout_unobservable_wait": {45},
	"entry.batch.next_action.concurrent_lock_timeout_unobservable":      nil,
	"entry.batch.action.concurrent_lock_timeout_unobservable":           nil,
	"entry.batch.next_action.concurrent_lock_timeout_long":              {1234, 10},
	"entry.batch.next_action.concurrent_lock_timeout_long_generic":      {10},
	"entry.batch.action.concurrent_lock_timeout_long":                   nil,
	"entry.batch.next_action.lock_timeout_stale_dir":                    nil,
	"entry.batch.action.lock_timeout_stale_dir":                         nil,
	"entry.batch.pending_atomic_write":                                  {"aoci.code.txt"},
	"entry.batch.hint.pending_atomic_write":                             nil,
	"entry.batch.next_action.pending_atomic_write":                      nil,
	"entry.batch.action.pending_atomic_write":                           nil,
	"entry.batch.action.restore_formal_assets":                          nil,
	"entry.batch.lock_failed":                                           {"detail"},
	"entry.batch.lock_release_warning":                                  {"detail"},
	"entry.batch.hint.replan":                                           nil,
	"entry.batch.baseline_read_failed":                                  {"detail"},
	"entry.batch.hint.baseline_read":                                    nil,
	"entry.batch.prewrite_source_conflict":                              {"path"},
	"entry.batch.recovery_save_failed":                                  {"detail"},
	"entry.batch.index_write_failed":                                    {"detail"},
	"entry.batch.postimage_unconfirmed":                                 nil,
	"entry.batch.baseline_save_failed":                                  {"detail"},
	"entry.batch.source_drift":                                          {"paths"},
	"entry.batch.recovery_cleanup_completed_failed":                     {"detail"},
	"entry.batch.reconcile_lock_failed":                                 {"detail"},
	"entry.batch.reconcile_baseline_read_failed":                        {"detail"},
	"entry.batch.reconcile_postimage_changed":                           nil,
	"entry.batch.generation_plan_stale":                                 nil,
	"entry.batch.hint.generation_plan_stale":                            nil,
	"entry.batch.preview_item":                                          nil,
	"entry.batch.preview_complete":                                      nil,
	"entry.batch.recovery_cleanup_failed":                               {"detail"},
	"entry.batch.duplicate_heading":                                     nil,
	"entry.repair.cause.too_many_items":                                 {"A", 7, 6},
	"entry.repair.cause.too_long":                                       {"A", 401, 400},
	"entry.repair.cause.empty":                                          {"A"},
	"entry.repair.cause.structure":                                      nil,
	"entry.repair.cause.tag":                                            nil,
	"entry.repair.cause.tag_compact":                                    {"C.G.7.T"},
	"entry.repair.cause.relation_canonical":                             {"main.go"},
	"entry.repair.cause.field_budget":                                   {"S", 82, 80},
	"entry.repair.action.field_budget":                                  {"S", 80},
	"entry.repair.cause.identity":                                       nil,
	"entry.repair.cause.identity_code_filename":                         {"index.tsx", "Stats/index.tsx"},
	"entry.repair.cause.volume":                                         nil,
	"entry.repair.cause.tag_dictionary":                                 nil,
	"entry.repair.cause.duplicate":                                      nil,
	"entry.repair.cause.code_path":                                      nil,
	"entry.repair.cause.directory_unspellable":                          {"directory"},
	"entry.repair.cause.root_unspellable":                               {"directory"},
	"entry.repair.cause.code_candidate_id":                              nil,
	"entry.repair.cause.code_source_sha256":                             nil,
	"entry.repair.cause.code_batch_id":                                  nil,
	"entry.repair.cause.code_batch_incomplete":                          {50, 49, 1, "pkg/a.go"},
	"entry.repair.cause.code_batch_incomplete_many":                     {50, 35, 15, 10, "pkg/a.go", 5},
	"entry.repair.cause.database_batch_incomplete":                      {3, 2, 1, "database://primary/public/users"},
	"entry.repair.cause.database_batch_incomplete_many":                 {15, 3, 12, 10, "database://primary/public/t1", 2},
	"entry.repair.cause.optimization_batch_incomplete":                  {3, 2, 1, "pkg/a.go"},
	"entry.repair.cause.optimization_batch_incomplete_many":             {15, 3, 12, 10, "pkg/a.go", 2},
	"entry.repair.action.f_runes":                                       {160},
	"entry.repair.action.r_items":                                       {8},
	"entry.repair.action.r_runes":                                       {360},
	"entry.repair.action.a_items":                                       {6},
	"entry.repair.action.a_runes":                                       {400},
	"entry.repair.action.s_runes":                                       {200},
	"entry.repair.action.structure":                                     {"FRAS"},
	"entry.repair.action.tag":                                           nil,
	"entry.repair.action.r_relation":                                    nil,
	"entry.repair.action.identity":                                      nil,
	"entry.repair.action.identity_code_filename":                        {"index.tsx"},
	"entry.repair.action.volume":                                        nil,
	"entry.repair.action.duplicate":                                     nil,
	"entry.repair.action.code_path":                                     nil,
	"entry.repair.cause.code_object_ref":                                nil,
	"entry.repair.action.code_object_ref":                               nil,
	"entry.repair.action.directory_unspellable":                         nil,
	"entry.repair.action.root_unspellable":                              nil,
	"entry.repair.action.code_candidate_id":                             nil,
	"entry.repair.action.database_candidate_id":                         nil,
	"entry.repair.action.database_batch_id":                             nil,
	"entry.repair.cause.database_candidate_id":                          nil,
	"entry.repair.cause.database_batch_id":                              nil,
	"entry.repair.action.code_source_sha256":                            nil,
	"entry.repair.action.code_batch_id":                                 nil,
	"entry.repair.action.code_batch_incomplete":                         nil,
	"entry.repair.next_action.batch_incomplete":                         nil,
	"entry.repair.action.candidate":                                     {"FRAS"},
	"entry.repair.action.candidate_whole":                               nil,
	"entry.repair.action.object_missing":                                nil,
	"entry.repair.action.object_present":                                nil,
	"entry.transaction.read_failed":                                     {"detail"},
	"entry.transaction.pending_header":                                  nil,
	"entry.transaction.hint.recover_header":                             nil,
	"entries.recovery_receipt.postimage_mismatch":                       nil,
	"entries.recovery_receipt.invalid":                                  {"detail"},
	"entries.governance_receipt.persist_failed":                         {"detail"},
	"entries.recovery_receipt.governance_persist_failed":                {"detail"},
}

var requiredReportMessages = map[string][]any{
	"entry.write.localized_detail_unavailable": nil,
	"entry.write.localized_detail_with_facts":  {"facts"},
	"report.path_rejected":                     {"path", "detail"},
	"report.hint.relative_path":                nil,
	"report.note_empty":                        nil,
	"ledger.localized_detail_unavailable":      nil,
	"ledger.localized_detail_with_facts":       {"facts"},
	"ledger.marshal_failed":                    {"detail"},
	"ledger.mkdir_failed":                      {"detail"},
	"ledger.open_failed":                       {"detail"},
	"ledger.write_failed":                      {"detail"},
}

var requiredRemoveMessages = map[string][]any{
	"remove.recovery_superseded":               {"code:a.go", "a.go[CD5T]: F:x | R:- | A:- | S:-"},
	"remove.preview_superseded":                {"code:a.go", "a.go[CD5T]: F:x | R:- | A:- | S:-"},
	"remove.stale_receipt_discarded":           {"code:a.go"},
	"entry.write.localized_detail_unavailable": nil,
	"entry.write.localized_detail_with_facts":  {"facts"},
	"entry.write.cas_failure_facts":            {"facts"},
	"remove.path_invalid":                      {"detail"},
	"remove.hint.relative_path":                nil,
	"remove.recovery_read_failed":              {"detail"},
	"remove.recovery_entry_reappeared":         nil,
	"remove.hint.new_decision":                 nil,
	"remove.recovery_postimage_drift":          nil,
	"remove.hint.inspect_recovery":             nil,
	"remove.entry_missing":                     {"path"},
	"remove.transform_failed":                  {"detail"},
	"remove.hint.ledger_disabled":              nil,
	"root_overview.invite":                     nil,
	"root_overview.too_long":                   {"project", 201, 200},
	"remove.orphan_blocked_by_scope_change":    {"path", "command"},
	"remove.lock_failed":                       {"detail"},
	"remove.cas_read_failed":                   {"detail"},
	"remove.cas_stale":                         nil,
	"remove.hint.replan":                       nil,
	"remove.recovery_save_failed":              {"detail"},
	"entry.batch.pending_atomic_write":         {"aoci.code.txt"},
	"entry.batch.hint.pending_atomic_write":    nil,
	"remove.index_write_failed":                {"detail"},
	"remove.completion_marker_failed":          {"detail"},
	"remove.hint.retry_recovery":               nil,
	"remove.recovery_invalid":                  nil,
	"remove.completed_recovery_read_failed":    {"detail"},
	"remove.completed_recovery_cleanup_failed": {"detail"},
	"remove.preview":                           {"path", "entry"},
	"remove.applied":                           {"path", "entry"},
	"remove.ownership_repair_applied":          {"path", "owner", true, true, "entry"},
	"ledger.localized_detail_unavailable":      nil,
	"ledger.localized_detail_with_facts":       {"facts"},
	"ledger.marshal_failed":                    {"detail"},
	"ledger.mkdir_failed":                      {"detail"},
	"ledger.open_failed":                       {"detail"},
	"ledger.write_failed":                      {"detail"},
}

var requiredMaintainWriteMessages = map[string][]any{
	"entry.write.localized_detail_unavailable": nil,
	"entry.write.localized_detail_with_facts":  {"facts"},
	"entry.write.hint.contract_assets":         nil,
	"maintain.snapshot_failed":                 {"detail"},
	"maintain.curation_invalid":                {"detail"},
	"maintain.auto.marshal_failed":             nil,
	"ledger.localized_detail_unavailable":      nil,
	"ledger.localized_detail_with_facts":       {"facts"},
	"ledger.marshal_failed":                    {"detail"},
	"ledger.mkdir_failed":                      {"detail"},
	"ledger.open_failed":                       {"detail"},
	"ledger.write_failed":                      {"detail"},
}

// validateEntryWriteMessages resolves the complete Entry-write catalog before
// planning or side effects. This makes a missing key, unknown Locale, malformed
// bundle, or format-signature mismatch a structured fail-closed result.
func validateEntryWriteMessages() *Fail {
	return validateWriteMessages(requiredEntryWriteMessages)
}

func validateWriteMessages(required map[string][]any) *Fail {
	for key, args := range required {
		if _, err := textassets.Message(textassets.ActiveLocale(), key, args...); err != nil {
			return &Fail{Code: errInternal, Msg: "entry_write_text_catalog_invalid:" + key}
		}
	}
	return nil
}

// writeMessage resolves one user-visible Entry-write message from the active
// Locale. Catalog defects are programming errors: panicking keeps the write
// path fail-closed, and the MCP guard converts the panic into a classified
// internal error instead of continuing with mixed or partial text.
func writeMessage(key string, args ...any) string {
	value, err := textassets.Message(textassets.ActiveLocale(), key, args...)
	if err != nil {
		panic("entry_write_text_asset_error:" + key)
	}
	return value
}

// localeSafeWriteDetail preserves diagnostics already valid for the active
// Locale. en-US suppresses Han-bearing component diagnostics because exposing
// an untranslated validator or filesystem message would create a mixed-Locale
// response. Stable codes, paths, hashes, and ASCII diagnostics remain intact.
// localizeRelPathError renders a NormalizeRelPath refusal in the active
// locale; any other error keeps the locale-safe detail treatment.
func localizeRelPathError(err error) string {
	// Literal keys: the locale consumer contract scans them statically.
	switch key, _ := afs.RelPathMessageKey(err); key {
	case "path.rejected.empty":
		return writeMessage("path.rejected.empty")
	case "path.rejected.absolute":
		return writeMessage("path.rejected.absolute")
	case "path.rejected.drive":
		return writeMessage("path.rejected.drive")
	case "path.rejected.unc":
		return writeMessage("path.rejected.unc")
	case "path.rejected.no_target":
		return writeMessage("path.rejected.no_target")
	case "path.rejected.escape":
		return writeMessage("path.rejected.escape")
	}
	return localeSafeWriteDetail(err.Error())
}

func localeSafeWriteDetail(detail string) string {
	hasHan := strings.ContainsFunc(detail, func(character rune) bool {
		return unicode.Is(unicode.Han, character)
	})
	hasASCII := strings.ContainsFunc(detail, func(character rune) bool {
		return (character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z')
	})
	if (textassets.ActiveLocale() == textassets.DefaultLocale && hasHan) ||
		(textassets.ActiveLocale() == textassets.LegacyLocale && !hasHan && hasASCII) {
		if facts := textassets.DiagnosticFacts(detail); facts != "" {
			return writeMessage("entry.write.localized_detail_with_facts", facts)
		}
		return writeMessage("entry.write.localized_detail_unavailable")
	}
	return detail
}

type updateEntryItemIn struct {
	Path         string `json:"path,omitempty"`
	ObjectRef    string `json:"object_ref,omitempty"`
	NewEntry     string `json:"new_entry"`
	SourceSHA256 string `json:"source_sha256,omitempty"`
	CandidateID  string `json:"candidate_id,omitempty"`
	BatchID      string `json:"-"`
	Remove       bool   `json:"-"`
	// sourceGiven and candidateGiven record that the request carried the
	// field at all: only a field left out is completed from the issued batch,
	// while an empty or blank value that was sent stays the refusal it was.
	sourceGiven    bool
	candidateGiven bool
	// noCompletion marks the single-Entry compatibility mode, whose bindings
	// are whatever was sent.
	noCompletion bool
}

func (item *updateEntryItemIn) UnmarshalJSON(data []byte) error {
	type plain updateEntryItemIn
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	var present map[string]json.RawMessage
	if err := json.Unmarshal(data, &present); err != nil {
		return err
	}
	*item = updateEntryItemIn(decoded)
	_, item.sourceGiven = present["source_sha256"]
	_, item.candidateGiven = present["candidate_id"]
	return nil
}

// withRemovals appends the batch's removals to its Entries as items the
// planner recognizes; the code: prefix Maintain prints is accepted and
// dropped, so a listed orphan_remove_candidate can be passed as printed.
func withRemovals(entries []updateEntryItemIn, removals []updateRemovalIn) []updateEntryItemIn {
	result := append([]updateEntryItemIn{}, entries...)
	for _, removal := range removals {
		result = append(result, updateEntryItemIn{Path: strings.TrimPrefix(strings.TrimSpace(removal.Path), "code:"), Remove: true})
	}
	return result
}

func RenderOutcome(
	outcome *UpdateOutcome,
) string {
	var builder strings.Builder

	if outcome.DryRun {
		builder.WriteString(writeMessage("entry.write.preview_heading", outcome.Action, outcome.Rel) + "\n")
	} else {
		builder.WriteString(writeMessage("entry.write.applied_heading", outcome.Action, outcome.Rel) + "\n")
	}

	builder.WriteString(
		outcome.Diff,
	)

	if outcome.BaselineNote != "" {
		builder.WriteString(
			outcome.BaselineNote +
				"\n",
		)
	}

	for _, warning := range outcome.Warnings {
		builder.WriteString(writeMessage("entry.write.warning", localeSafeWriteDetail(warning)) + "\n")
	}

	return builder.String()
}

func registerWriteTools(
	server *mcp.Server,
	root,
	mcpServiceVersion string,
	descriptions mcpToolDescriptions,
	inputSchemas mcpInputSchemas,
	refreshSession *cognitionRefreshSession,
) {
	mcp.AddTool(
		server,
		&mcp.Tool{
			Name:        "aoci_update_entry",
			Description: descriptions[textassets.ContractMCPUpdateDescription],
			InputSchema: inputSchemas["aoci_update_entry"],
		},
		func(
			ctx context.Context,
			request *mcp.CallToolRequest,
			in updateEntryIn,
		) (*mcp.CallToolResult, any, error) {
			var rolled rootOverviewProgress
			result := guard(func() *mcp.CallToolResult {
				if check, blocked := checkMCPGenerationGuard(root, mcpServiceVersion); blocked {
					return failResult(generationGuardFail(check))
				}
				// The overview path finishes a cut write itself and reports it; any
				// other submission rolls it forward here first.
				if in.RootOverview == nil {
					var recoveryFail *Fail
					if rolled, recoveryFail = completeRootOverviewRecovery(root, ledger.SourceAgent); recoveryFail != nil {
						return failResult(recoveryFail)
					}
				}
				owner := volumeOwner(request)
				if in.RootOverview != nil {
					if len(in.Entries) > 0 || len(in.Removals) > 0 || in.ObserveReview != nil || in.Path != "" || in.ObjectRef != "" ||
						in.NewEntry != "" || in.SourceSHA256 != "" || in.CandidateID != "" || in.BatchID != "" || in.CodeBatchID != "" {
						// Refused before anything was read: every root_overview
						// response still states that nothing was recovered or written.
						return rootOverviewProgressFields(failResult(&Fail{Code: errBadArgs, Msg: "root_overview_stands_alone"}), rootOverviewProgress{})
					}
					return handleRootOverviewUpdate(root, mcpServiceVersion, *in.RootOverview, refreshSession, owner)
				}
				if len(in.Entries) > 0 || len(in.Removals) > 0 ||
					((strings.TrimSpace(in.CodeBatchID) != "" || strings.TrimSpace(in.BatchID) != "") && in.Path == "" && in.ObjectRef == "" && in.NewEntry == "") {
					if in.Path != "" || in.ObjectRef != "" || in.NewEntry != "" || in.SourceSHA256 != "" || in.CandidateID != "" {
						return failResult(&Fail{Code: errBadArgs, Msg: writeMessage("entry.write.mcp.mixed_fields")})
					}
					items := withVolumeBatchIDs(withRemovals(in.Entries, in.Removals), in.CodeBatchID, in.BatchID)
					return handleMCPUpdateBatchReviewed(
						root,
						mcpServiceVersion,
						items,
						&in,
						refreshSession,
						owner,
					)
				}
				if in.ObserveReview != nil {
					return failResult(&Fail{Code: errBadArgs, Msg: writeMessage("entry.write.mcp.incomplete_input")})
				}
				if (in.Path == "") == (in.ObjectRef == "") || in.NewEntry == "" {
					return failResult(&Fail{Code: errBadArgs, Msg: writeMessage("entry.write.mcp.incomplete_input")})
				}
				return handleMCPUpdateSingle(
					root,
					mcpServiceVersion,
					in,
					refreshSession,
					owner,
				)
			})
			return withRootOverviewProgress(result, rolled), nil, nil
		},
	)

	mcp.AddTool(
		server,
		&mcp.Tool{
			Name:        "aoci_report",
			Description: descriptions[textassets.ContractMCPReportDescription],
			InputSchema: inputSchemas["aoci_report"],
		},
		func(
			ctx context.Context,
			request *mcp.CallToolRequest,
			in reportIn,
		) (*mcp.CallToolResult, any, error) {
			return guard(func() *mcp.CallToolResult {
				if check, blocked := checkMCPGenerationGuard(root, mcpServiceVersion); blocked {
					return failResult(generationGuardFail(check))
				}
				return handleReport(
					root,
					in,
				)
			}), nil, nil
		},
	)
}

func handleMCPUpdateSingle(
	root,
	mcpServiceVersion string,
	in updateEntryIn,
	refreshSession *cognitionRefreshSession,
	owner volumeDeliveryOwner,
) *mcp.CallToolResult {
	return handleMCPUpdateBatchReviewed(root, mcpServiceVersion, []updateEntryItemIn{{
		Path:         in.Path,
		ObjectRef:    in.ObjectRef,
		NewEntry:     in.NewEntry,
		SourceSHA256: in.SourceSHA256,
		CandidateID:  in.CandidateID,
		BatchID:      map[bool]string{true: in.CodeBatchID, false: in.BatchID}[in.Path != "" || misnamedCodeObjectRef(in.ObjectRef)],
		// The single-Entry compatibility mode keeps its contract: its
		// bindings are whatever was sent, never completed.
		noCompletion: true,
	}}, &in, refreshSession, owner)
}

// Only an archived, guarded postimage can finish a checkpoint without Apply.
// A new pass after a revert can repeat both the batch ID and the submitted text.
func cognitionOptimizationTransactionComplete(
	root string,
	items []AtomicUpdateItem,
	batchID string,
) (bool, error) {
	normalized, err := normalizeAtomicRecoveryItems(items)
	if err != nil {
		return false, err
	}
	_, recovery, err := resolveBatchRecovery(root, nil, normalized)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("cognition_optimization_transaction_invalid: %w", err)
	}
	if !recovery.archived {
		return false, nil // Resume the active generation through normal Apply.
	}
	if recovery.Version != 4 || recovery.CodeBatchID != batchID || recoveryGuardMismatch(root, recovery) != "" {
		return false, fmt.Errorf("cognition_optimization_transaction_postimage_invalid")
	}
	switch inspectVolumeTargetStates(root, recoveryVolumeTargets(recovery)) {
	case "postimage":
		return true, nil
	case "preimage":
		// The planner revalidates the submission and allocates the next generation.
		return false, nil
	default:
		return false, fmt.Errorf("cognition_optimization_transaction_postimage_invalid")
	}
}

// fillIssuedBindings completes a batch item that names only its object and
// its Entry: the source digest and candidate id it leaves out are the ones
// the issued receipt of its batch holds, and the planner then checks them
// exactly as it checks copied ones. A value the model did send is never
// replaced, so a wrong copy still answers its binding finding. A Code item
// whose batch is not on record, or any item its batch never issued, has
// nothing to be completed from: that is a stale plan, answered before
// anything is planned.
func fillIssuedBindings(root string, input []updateEntryItemIn) ([]updateEntryItemIn, []cognition.RepairFinding, *Fail) {
	result := append([]updateEntryItemIn{}, input...)
	codeTargets := map[string]map[string]codebatch.Target{}
	databaseTargets := map[string]map[string]string{}
	stale := func(detail string) *Fail {
		return &Fail{Code: errWriteConflict, Msg: detail, Hint: writeMessage("entry.batch.hint.replan")}
	}
	// A Code object sent as object_ref (#192) is answered as a Finding under
	// the identity its path normalizes to, so retry_scope matches what
	// Maintain issued. The item then continues as the path item it meant to
	// be, so the rest of the batch is still validated in the same answer; the
	// caller refuses the batch whenever misnamed is nonempty. A path that does
	// not normalize is the path error it would be under path.
	var misnamed []cognition.RepairFinding
	for index, item := range result {
		if !misnamedCodeObjectRef(item.ObjectRef) {
			continue
		}
		raw := strings.TrimPrefix(strings.TrimSpace(item.ObjectRef), "code:")
		rel, err := afs.NormalizeRelPath(raw)
		if err != nil {
			return result, nil, &Fail{Code: errPathUnsafe, Msg: writeMessage("entry.batch.path_invalid", index+1, raw, localizeRelPathError(err)),
				Hint: writeMessage("entry.batch.hint.paths_relative")}
		}
		misnamed = append(misnamed, cognition.RepairFinding{CandidateIndex: index + 1, Path: rel,
			CanonicalObjectIdentity: "code:" + rel, Domain: cognition.ScopeCode, Field: "object_ref",
			RuleCode: "code_object_ref_requires_path", Code: "code_object_ref_requires_path",
			Expected: "field=path", Actual: "field=object_ref", Cause: writeMessage("entry.repair.cause.code_object_ref")})
		result[index].Path, result[index].ObjectRef = rel, ""
	}
	for index, item := range result {
		batchID := strings.ToLower(strings.TrimSpace(item.BatchID))
		if item.Remove || item.noCompletion || batchID == "" {
			continue
		}
		switch {
		case item.Path != "" && item.ObjectRef == "":
			needSource := !item.sourceGiven && item.SourceSHA256 == ""
			needCandidate := !item.candidateGiven && item.CandidateID == ""
			if !needSource && !needCandidate {
				continue
			}
			rel, err := afs.NormalizeRelPath(item.Path)
			if err != nil {
				continue
			}
			targets, loaded := codeTargets[batchID]
			if !loaded {
				receipt, loadErr := codebatch.LoadReceipt(root, batchID)
				if loadErr != nil {
					return result, misnamed, stale(localeSafeWriteDetail(loadErr.Error()))
				}
				targets = make(map[string]codebatch.Target, len(receipt.Targets))
				for _, target := range receipt.Targets {
					targets[target.Path] = target
				}
				codeTargets[batchID] = targets
			}
			target, issued := targets[rel]
			if !issued {
				return result, misnamed, stale("code_candidate_batch_mismatch")
			}
			if needSource {
				result[index].SourceSHA256 = target.SourceSHA256
			}
			if needCandidate {
				result[index].CandidateID = target.CandidateID
			}
		case item.ObjectRef != "" && item.Path == "":
			if item.candidateGiven || item.sourceGiven || item.CandidateID != "" || item.SourceSHA256 != "" {
				continue
			}
			targets, loaded := databaseTargets[batchID]
			if !loaded {
				receipt, loadErr := dbcognition.LoadReceipt(root, batchID)
				if loadErr != nil {
					// A copied candidate_id can still close an interrupted
					// write of this batch after its receipt is gone, so the
					// refusal names the receipt and both ways on.
					return result, misnamed, &Fail{Code: errWriteConflict,
						Msg:  writeMessage("entry.batch.database_receipt_missing", loadErr.Error()),
						Hint: writeMessage("entry.batch.hint.replan")}
				}
				targets = make(map[string]string, len(receipt.Targets))
				for _, target := range receipt.Targets {
					targets[target.ObjectRef] = target.CandidateID
				}
				databaseTargets[batchID] = targets
			}
			candidateID, issued := targets[strings.TrimSpace(item.ObjectRef)]
			if !issued {
				return result, misnamed, stale("database_candidate_batch_mismatch")
			}
			result[index].CandidateID = candidateID
		}
	}
	return result, misnamed, nil
}

func handleMCPUpdateBatch(
	root,
	mcpServiceVersion string,
	input []updateEntryItemIn,
	refreshSessions ...*cognitionRefreshSession,
) *mcp.CallToolResult {
	var refreshSession *cognitionRefreshSession
	if len(refreshSessions) > 0 {
		refreshSession = refreshSessions[0]
	}
	return handleMCPUpdateBatchReviewed(root, mcpServiceVersion, input, nil, refreshSession)
}

// handleMCPUpdateBatchReviewed validates the optional Observe review without
// writing it, and confirms it only after a successful Entries transaction.
func handleMCPUpdateBatchReviewed(
	root,
	mcpServiceVersion string,
	input []updateEntryItemIn,
	request *updateEntryIn,
	refreshSession *cognitionRefreshSession,
	owners ...volumeDeliveryOwner,
) *mcp.CallToolResult {
	var owner volumeDeliveryOwner
	if len(owners) > 0 {
		owner = owners[0]
	}
	if err := validateMCPContracts(
		textassets.ContractMaintainActionUpdateRepair,
		textassets.ContractMaintainActionUpdateStopped,
		textassets.ContractMaintainActionBaselineReplay,
		textassets.ContractMaintainActionApplyRemaining,
		textassets.ContractMaintainActionApplyDuplicate,
		textassets.ContractMaintainActionApplyFinalProof,
		textassets.ContractMaintainActionApplyFinalProofDatabase,
		textassets.ContractMaintainActionApplyDuplicateFinalProof,
		textassets.ContractMaintainActionAligned,
	); err != nil {
		return errResult(errInternal, localeSafeWriteDetail(err.Error()), writeMessage("entry.write.hint.contract_assets"))
	}
	start := time.Now()
	items := make([]AtomicUpdateItem, 0, len(input))
	var observeRequest *observeReviewRequest
	var explicitBatches explicitVolumeBatchIDs
	if request != nil {
		observeRequest = request.ObserveReview
		explicitBatches = explicitVolumeBatchIDs{
			Code:     strings.ToLower(strings.TrimSpace(request.CodeBatchID)),
			Database: strings.ToLower(strings.TrimSpace(request.BatchID)),
		}
	}
	input, misnamed, bindingFail := fillIssuedBindings(root, input)
	for _, item := range input {
		if bindingFail != nil {
			break
		}
		item.SourceSHA256 = strings.ToLower(strings.TrimSpace(item.SourceSHA256))
		item.CandidateID = strings.ToLower(strings.TrimSpace(item.CandidateID))
		if item.Remove {
			items = append(items, AtomicUpdateItem{Path: item.Path, Remove: true})
			continue
		}
		codeReceipt := item.Path != "" && item.SourceSHA256 != "" && item.CandidateID != "" && item.BatchID != ""
		databaseReceipt := item.ObjectRef != "" && item.CandidateID != "" && item.BatchID != ""
		legacyBinding := len(item.SourceSHA256) == 64 && strings.Trim(item.SourceSHA256, "0123456789abcdef") == ""
		if !codeReceipt && !databaseReceipt && !legacyBinding {
			bindingFail = &Fail{
				Code: errBadArgs,
				Msg:  writeMessage("entry.write.mcp.source_binding_required", item.Path),
				Hint: writeMessage("entry.write.mcp.hint.source_binding"),
			}
			break
		}
		if databaseReceipt && (item.SourceSHA256 != "" || item.sourceGiven) {
			bindingFail = &Fail{Code: errBadArgs, Msg: "database_candidate_binding_fields_conflict"}
			break
		}
		items = append(items, AtomicUpdateItem{
			Path: item.Path, ObjectRef: item.ObjectRef, NewEntry: item.NewEntry,
			SourceSHA256: item.SourceSHA256, CandidateID: item.CandidateID, BatchID: strings.ToLower(strings.TrimSpace(item.BatchID)),
		})
	}
	var outcome *AtomicBatchOutcome
	fail := bindingFail
	if len(misnamed) > 0 {
		fail = withMisnamedCodeFindings(root, items, misnamed, fail)
	}
	var optimizationContext *cognitionOptimizationUpdateContext
	optimizationTransactionComplete := false
	optimizationRecoveryNeedsCompletion := false
	optimizationFormalWritesStarted := false
	if fail == nil {
		var optimizationErr error
		optimizationContext, optimizationErr = prepareCognitionOptimizationUpdate(root, input)
		if optimizationErr != nil {
			var submissionErr *codebatch.SubmissionError
			if errors.As(optimizationErr, &submissionErr) {
				findings := codeSubmissionRepairFindings(root, submissionErr)
				fail = &Fail{Code: errCandidateInvalid, Msg: submissionErr.Error(),
					Findings: findings, Repairable: len(findings) > 0}
			} else if errors.Is(optimizationErr, codebatch.ErrPlanStale) {
				fail = &Fail{Code: errWriteConflict, Msg: localeSafeWriteDetail(optimizationErr.Error()),
					Hint: writeMessage("entry.batch.hint.replan"), ConflictKind: writeConflictPlanStale}
			} else {
				fail = &Fail{Code: errCandidateInvalid, Msg: optimizationErr.Error()}
			}
		}
	}
	if fail == nil && optimizationContext != nil && !optimizationContext.AlreadyAdvanced && optimizationContext.Replaced > 0 {
		var transactionErr error
		optimizationTransactionComplete, transactionErr = cognitionOptimizationTransactionComplete(
			root, items, optimizationContext.BatchID,
		)
		if transactionErr != nil {
			fail = &Fail{Code: errWriteConflict, Msg: transactionErr.Error()}
		}
	}
	if fail == nil && observeRequest != nil {
		var blocked *autoResult
		_, blocked, fail = inspectObserveReviewForBatchSession(root, mcpServiceVersion, observeRequest, false, refreshSession, owner)
		if blocked != nil {
			return textResult(renderAutoResult(*blocked))
		}
	}
	if fail == nil {
		// Keep the existing Entries recovery active until the optimization
		// checkpoint has advanced. If that final draft CAS fails after the formal
		// postimage is durable, retrying the same machine batch can then use the
		// existing recovery proof instead of inventing a second transaction.
		if optimizationContext != nil {
			if optimizationContext.AlreadyAdvanced {
				// The exact normalized submission was already applied and its draft
				// progress was durably advanced. Do not enter the formal Apply path
				// again. This minimal outcome only scopes the existing read-only
				// Volumes alignment inspector to Code; it does not claim a write.
				outcome = &AtomicBatchOutcome{Items: make([]*UpdateOutcome, len(input)), Volume: cognition.ScopeCode,
					Volumes: []string{cognition.ScopeCode}, BaselineComplete: true, AlreadyApplied: true}
			} else if optimizationContext.Replaced == 0 || optimizationTransactionComplete {
				// Classification and all current source/candidate/CAS bindings still
				// pass through the existing Update planner, but an all-no_change
				// batch and an already archived exact postimage must not reconcile or
				// rewrite the formal Index/Baseline.
				outcome, fail = applyUpdateEntriesAtomicWithBatches(root, items, ledger.SourceAgent, true, "", false, explicitBatches)
				if fail == nil && optimizationTransactionComplete {
					outcome.AlreadyApplied = true
				}
			} else {
				outcome, fail = applyUpdateEntriesAtomicWithBatches(root, items, ledger.SourceAgent, false, "", true, explicitBatches)
				if fail == nil {
					optimizationRecoveryNeedsCompletion = true
					// A replacement entered the formal transaction path. This remains
					// true for postimage recovery where only a Baseline participant may
					// need completion.
					optimizationFormalWritesStarted = true
				}
			}
		} else {
			outcome, fail = applyUpdateEntriesAtomicWithBatches(root, items, ledger.SourceAgent, false, "", false, explicitBatches)
		}
	}
	if fail != nil {
		status := autoStatusStopped
		if fail.Repairable || fail.Code == errBadArgs || fail.Code == errPathUnsafe || fail.Code == errCandidateInvalid {
			status = autoStatusRepairRequired
		}
		findings := fail.Findings
		if len(findings) == 0 && fail.GlobalStop == nil {
			findings = []cognition.RepairFinding{genericMachineFinding(fail.Code, "["+fail.Code+"] "+fail.Msg)}
		}
		findings = LocalizeRepairFindings(findings)
		retryScope := []string{}
		preserveOtherCandidates := false
		remaining := 0
		if status == autoStatusRepairRequired {
			retryScope = repairRetryScope(findings)
			preserveOtherCandidates = len(fail.Findings) > 0
			remaining = len(input)
		}
		metrics := autoMetrics{DeterministicMs: elapsedMilliseconds(start), AOCIToolCalls: 1, SemanticFiles: len(input)}
		appendAutoFinalizeEvent(root, status, metrics)
		nextAction := map[bool]string{
			true:  mcpContract(textassets.ContractMaintainActionUpdateRepair),
			false: mcpContract(textassets.ContractMaintainActionUpdateStopped),
		}[status == autoStatusRepairRequired]
		// A batch issued before a merge or manual edit of formal assets is
		// refused before any write. Check restoration blockers BEFORE applying
		// concurrent conflict guidance so finding safe_repair_action and
		// next_action agree on restoration instead of contradicting each other.
		afterBatchWriteFailUnlocked(root)
		var nextCommands []string
		restoreBlocked := false
		if status == autoStatusStopped && !fail.FormalWritesStarted && fail.GlobalStop == nil {
			if fail.LockedAssessed {
				if fail.LockedRestoreBlocked {
					restoreBlocked = true
					nextAction, nextCommands = machinecontract.MaintainActionRestoreFormalAssets, fail.LockedRestoreCommands
					restoreAction := writeMessage("entry.batch.action.restore_formal_assets")
					for i := range findings {
						findings[i].SafeRepairAction = restoreAction
					}
				}
			} else if _, facts := BuildTerminalProof(root); facts != nil {
				if _, action := blockingFinding(facts, nil); action == machinecontract.MaintainActionRestoreFormalAssets {
					restoreBlocked = true
					nextAction, nextCommands = action, blockedNextCommands(root, facts, nil)
					restoreAction := writeMessage("entry.batch.action.restore_formal_assets")
					for i := range findings {
						findings[i].SafeRepairAction = restoreAction
					}
				}
			}
		}
		if status == autoStatusStopped && !restoreBlocked {
			nextAction = applyStoppedConflictGuidance(fail, findings, nextAction)
		}
		if status == autoStatusRepairRequired && hasIncompleteBatchFinding(findings) {
			nextAction = writeMessage("entry.repair.next_action.batch_incomplete")
		}
		if fail.GlobalStop != nil {
			nextAction = fail.GlobalStop.SafeNextAction
		}
		if fail.CodePlan != nil {
			status = autoStatusStopped
			nextAction = fail.CodePlan.NextAction
			remaining = fail.CodePlan.TotalTargets
			preserveOtherCandidates = true
		}
		return textResult(renderAutoResult(autoResult{
			NextCommands:            nextCommands,
			Version:                 1,
			Status:                  status,
			Aligned:                 false,
			Attempted:               len(input),
			Applied:                 0,
			Remaining:               remaining,
			FormalWritesStarted:     fail.FormalWritesStarted,
			Receipt:                 currentWriteCognitionReceipt(root, mcpServiceVersion),
			Metrics:                 metrics,
			Findings:                machineFindings(findings),
			PreserveOtherCandidates: preserveOtherCandidates,
			RetryScope:              retryScope,
			NextAction:              nextAction,
			CodePlan:                transportCodePlanPtr(fail.CodePlan),
			Stop:                    fail.GlobalStop,
		}))
	}
	if outcome != nil && !outcome.BaselineComplete {
		metrics := autoMetrics{
			DeterministicMs: elapsedMilliseconds(start),
			AOCIToolCalls:   1,
			SemanticFiles:   len(input),
		}
		appendAutoFinalizeEvent(root, autoStatusStopped, metrics)
		return textResult(renderAutoResult(autoResult{
			Version:             1,
			Status:              autoStatusStopped,
			Aligned:             false,
			Attempted:           len(input),
			Applied:             outcome.AppliedCount,
			FormalWritesStarted: outcome.FormalWritesStarted || outcome.AppliedCount > 0 || optimizationFormalWritesStarted,
			Receipt:             currentWriteCognitionReceipt(root, mcpServiceVersion),
			Metrics:             metrics,
			Audit:               buildAutoAudit(input, outcome),
			Findings:            machineFindings{genericMachineFinding("baseline_incomplete", outcome.BaselineNote)},
			NextAction: mcpContract(
				textassets.ContractMaintainActionBaselineReplay,
			),
		}))
	}
	if optimizationContext != nil && !optimizationContext.AlreadyAdvanced && optimizationRecoveryNeedsCompletion {
		// Entries and Baseline are already durable at the proven postimage.
		// Archive the retained Entries transaction into history/ BEFORE
		// acknowledging any attached Observe review or advancing the draft
		// checkpoint: otherwise the active entries-<key>.json blocks
		// scopechange.Build (managed_scope_other_transaction_pending) and
		// deadlocks optimization+observe_review batches. Because
		// cognitionOptimizationTransactionComplete verifies the archived
		// receipt in history/, any subsequent crash or checkpoint CAS failure
		// remains idempotently recoverable on same-batch retry.
		if cleanupErr := CompleteUpdateEntriesAtomicRecovery(root, items); cleanupErr != nil {
			metrics := autoMetrics{DeterministicMs: elapsedMilliseconds(start), AOCIToolCalls: 1, SemanticFiles: len(input)}
			appendAutoFinalizeEvent(root, autoStatusStopped, metrics)
			checkpoint := optimizationContext.Checkpoint.Checkpoint
			return textResult(renderAutoResult(autoResult{
				Version:             1,
				Status:              autoStatusStopped,
				Aligned:             false,
				Attempted:           len(input),
				Applied:             optimizationContext.Replaced,
				FormalWritesStarted: optimizationFormalWritesStarted,
				Receipt:             currentWriteCognitionReceipt(root, mcpServiceVersion),
				Metrics:             metrics,
				Findings:            machineFindings{genericMachineFinding("cognition_optimization_recovery_cleanup_failed", cleanupErr.Error())},
				NextAction:          "retry_same_cognition_optimization_batch",
				Optimization: &cognitionOptimizationStatus{Version: cognitionOptimizationVersion,
					OptimizationID: checkpoint.OptimizationID, SelectionFilter: checkpoint.SelectionFilter, State: "recovery_cleanup_required",
					CurrentBatchID: checkpoint.CurrentBatchID,
					TotalTargets:   checkpoint.ReviewedCount + len(checkpoint.RemainingObjectRefs), Included: len(input),
					Reviewed: checkpoint.ReviewedCount, NoChange: checkpoint.NoChangeCount, Replaced: checkpoint.ReplacedCount,
					Remaining: len(checkpoint.RemainingObjectRefs), ContinuationRequired: true},
			}))
		}
	}
	var review *batchObserveReview
	var reviewBlocked *autoResult
	var reviewFail *Fail
	if observeRequest != nil {
		review, reviewBlocked, reviewFail = inspectObserveReviewForBatchSession(root, mcpServiceVersion, observeRequest, true, refreshSession, owner)
	}
	reviewWrote := (review != nil && review.Status == machinecontract.ObserveReviewStatusAcknowledged) ||
		(reviewFail != nil && reviewFail.FormalWritesStarted)
	if outcome != nil && (reviewWrote || optimizationContext != nil) {
		outcome.committedSnapshot = nil
	}
	alignment := inspectAutoAlignment(root, mcpServiceVersion, outcome, optimizationContext == nil)
	if reviewBlocked != nil || reviewFail != nil {
		alignment.aligned, alignment.terminalProof, alignment.rootOverview = false, nil, nil
	}
	var optimization *cognitionOptimizationStatus
	var optimizationErr error
	ordinaryDriftAfterOptimization := false
	if optimizationContext != nil && !alignment.aligned {
		// Name the facts the inspector saw; a bare sentence sent one user
		// through the same retry five times without learning why (#90).
		sample := alignment.findings
		if alignment.snapshotLockFailure != "" {
			sample = []string{alignment.snapshotLockFailure}
		}
		if len(sample) > 5 {
			sample = append(append([]string{}, sample[:5]...), fmt.Sprintf("(+%d more)", len(sample)-5))
		}
		if alignment.snapshotLockFailure == "" && reviewBlocked == nil && reviewFail == nil {
			// The Entries write is durable and its receipt is already archived
			// in history/. Ordinary governance drift (such as an outside file
			// edited mid-batch) cannot be cleared by replaying this same
			// optimization batch (#257).
			ordinaryDriftAfterOptimization = true
			optimizationErr = errors.New(mcpMessage("optimization.stop.ordinary_drift", strings.Join(sample, "; ")))
		} else {
			optimizationErr = fmt.Errorf("ordinary governance is not aligned after the optimization batch: %s", strings.Join(sample, "; "))
		}
	}
	if optimizationErr == nil {
		optimization, optimizationErr = advanceCognitionOptimizationUpdate(root, optimizationContext)
	}
	if optimizationErr != nil {
		metrics := autoMetrics{DeterministicMs: elapsedMilliseconds(start), AOCIToolCalls: 1, SemanticFiles: len(input)}
		applied := 0
		if optimizationContext != nil && (outcome == nil || !outcome.AlreadyApplied) {
			applied = optimizationContext.Replaced
		} else if outcome != nil {
			applied = outcome.AppliedCount
		}
		appendAutoFinalizeEvent(root, autoStatusStopped, metrics)
		checkpoint := optimizationContext.Checkpoint.Checkpoint
		var observeCurrent *observeReviewListing
		var nextCommands []string
		nextAction := "retry_same_cognition_optimization_batch"
		findings := make(machineFindings, 0, 2)
		if reviewBlocked != nil {
			// Keep structured review findings (such as observe_review_stale)
			// outside alignment truncation and reuse the review next_action.
			findings = append(findings, reviewBlocked.Findings...)
			observeCurrent = reviewBlocked.ObserveReviewCurrent
			if reviewBlocked.NextAction != "" {
				nextAction = reviewBlocked.NextAction
			}
			nextCommands = reviewBlocked.NextCommands
		} else if reviewFail != nil {
			findings = append(findings, genericMachineFinding(reviewFail.Code, "["+reviewFail.Code+"] "+reviewFail.Msg))
			if scopeIDs, scopeCommands := pendingScopeRecoveryCommands(root); len(scopeIDs) > 0 {
				nextAction = machinecontract.MaintainActionClosePendingRecovery
				nextCommands = scopeCommands
			}
		} else if ordinaryDriftAfterOptimization {
			nextAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
		}
		findings = append(findings, genericMachineFinding("cognition_optimization_checkpoint_advance_failed", optimizationErr.Error()))
		return textResult(renderAutoResult(autoResult{
			ObserveReview:        review,
			ObserveReviewCurrent: observeCurrent,
			Version:              1, Status: autoStatusStopped, Aligned: false, Attempted: len(input), Applied: applied,
			FormalWritesStarted: optimizationFormalWritesStarted || reviewWrote, Receipt: currentWriteCognitionReceipt(root, mcpServiceVersion), Metrics: metrics,
			Findings:     findings,
			NextAction:   nextAction,
			NextCommands: nextCommands,
			Optimization: &cognitionOptimizationStatus{Version: cognitionOptimizationVersion,
				OptimizationID: checkpoint.OptimizationID, SelectionFilter: checkpoint.SelectionFilter, State: "checkpoint_recovery_required",
				CurrentBatchID: checkpoint.CurrentBatchID,
				TotalTargets:   checkpoint.ReviewedCount + len(checkpoint.RemainingObjectRefs), Included: len(input),
				Reviewed: checkpoint.ReviewedCount, NoChange: checkpoint.NoChangeCount, Replaced: checkpoint.ReplacedCount,
				Remaining: len(checkpoint.RemainingObjectRefs), ContinuationRequired: true},
		}))
	}
	duplicate := 0
	applied := 0
	if outcome != nil {
		applied = outcome.AppliedCount
		if outcome.AlreadyApplied {
			duplicate = 1
		}
	}
	if optimizationContext != nil {
		// The existing transaction reports every submitted item when a mixed
		// Code Volume postimage is committed. Optimization exposes the narrower
		// semantic replacement count while retaining the original atomic batch
		// and audit evidence internally.
		if optimizationContext.AlreadyAdvanced {
			applied = 0
			duplicate = 1
		} else if outcome == nil || !outcome.AlreadyApplied {
			applied = optimizationContext.Replaced
		} else {
			applied = 0
		}
	}
	metrics := autoMetrics{
		DeterministicMs:  elapsedMilliseconds(start),
		AOCIToolCalls:    1,
		SemanticFiles:    len(input),
		DuplicateApplies: duplicate,
	}
	audit := buildAutoAudit(input, outcome)
	appendAutoFinalizeEvent(root, autoStatusApplied, metrics)
	formalWritesStarted := reviewWrote || applied > 0
	if optimizationContext != nil {
		formalWritesStarted = reviewWrote || optimizationFormalWritesStarted
	} else if outcome != nil && outcome.FormalWritesStarted {
		formalWritesStarted = true
	}
	result := autoResult{
		ObserveReview:       review,
		Version:             1,
		Status:              autoStatusApplied,
		Aligned:             alignment.aligned,
		Attempted:           len(input),
		Applied:             applied,
		Remaining:           alignment.remaining,
		FormalWritesStarted: formalWritesStarted,
		Receipt:             alignment.receipt,
		Metrics:             metrics,
		Audit:               audit,
		NextAction: autoApplyNextAction(
			outcome != nil && len(outcome.Volumes) > 0,
			alignment.aligned,
			applied,
			duplicate,
			formalWritesStarted,
			alignment.hasDatabaseEvidence,
		),
		Optimization:  optimization,
		TerminalProof: alignment.terminalProof,
		RootOverview:  alignment.rootOverview,
		NextCommands:  alignment.nextCommands,
	}
	if alignment.finishSiblings {
		result.NextAction = mcpMessage("maintain.finish_parallel_wave")
	}
	if alignment.snapshotLockFailure != "" {
		result.omitRemaining = true
		const code = "alignment_snapshot_unavailable"
		result.Findings = machineFindings{genericMachineFinding(code, "["+code+"] "+alignment.snapshotLockFailure)}
		result.NextAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
	}
	if optimization != nil {
		result.Remaining = optimization.Remaining
		if optimization.ContinuationRequired {
			result.NextAction = "call_aoci_maintain_with_cognition_optimization"
		} else {
			result.NextAction = "none"
		}
	}
	if reviewBlocked != nil {
		result.ObserveReviewCurrent = reviewBlocked.ObserveReviewCurrent
		result.NextAction, result.NextCommands = reviewBlocked.NextAction, reviewBlocked.NextCommands
		result.Findings = append(append(machineFindings(nil), reviewBlocked.Findings...), result.Findings...)
	} else if reviewFail != nil {
		// Entries are already durable. Report the outstanding review failure
		// and point to Scope recovery whenever a Scope receipt remains pending.
		result.Findings = append(machineFindings{genericMachineFinding(reviewFail.Code, "["+reviewFail.Code+"] "+reviewFail.Msg)}, result.Findings...)
		if scopeIDs, scopeCommands := pendingScopeRecoveryCommands(root); len(scopeIDs) > 0 {
			result.NextAction = machinecontract.MaintainActionClosePendingRecovery
			result.NextCommands = scopeCommands
		} else {
			result.NextAction = machinecontract.ActionCallNoArgumentMaintainForCurrentMachineBatch
		}
	}
	applyAutoRefreshOutcome(&result, refreshSession, owner, alignment.semanticRemaining > 0, alignment.hasDatabaseEvidence)
	if optimizationContext == nil && alignment.transportBudget > 0 {
		return textResult(renderBoundedApplyResult(result, alignment.findings, alignment.transportBudget))
	}
	if alignment.snapshotLockFailure == "" {
		result.Findings = append(result.Findings, genericMachineFindings(alignment.findings)...)
	}
	return textResult(renderAutoResult(result))
}

// applyStoppedConflictGuidance maps a classified write conflict onto its
// localized next_action and finding safe_repair_action. Non-concurrent stops
// (ConflictKind == writeConflictNone) keep defaultNextAction untouched.
func applyStoppedConflictGuidance(fail *Fail, findings []cognition.RepairFinding, defaultNextAction string) string {
	if fail == nil {
		return defaultNextAction
	}
	nextAction := defaultNextAction
	action := ""
	switch fail.ConflictKind {
	case writeConflictPlanStale:
		nextAction = writeMessage("entry.batch.next_action.concurrent_plan_stale")
		action = writeMessage("entry.batch.action.concurrent_plan_stale")
	case writeConflictLockTimeout:
		nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout")
		action = writeMessage("entry.batch.action.concurrent_lock_timeout")
	case writeConflictLockTimeoutDeadOwner:
		if fail.LockStaleRemainingSeconds > 0 {
			nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout_dead_wait", fail.LockStaleRemainingSeconds)
		} else {
			nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout_dead")
		}
		action = writeMessage("entry.batch.action.concurrent_lock_timeout_dead")
	case writeConflictLockTimeoutUnobservableOwner:
		if fail.LockStaleRemainingSeconds > 0 {
			nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout_unobservable_wait", fail.LockStaleRemainingSeconds)
		} else {
			nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout_unobservable")
		}
		action = writeMessage("entry.batch.action.concurrent_lock_timeout_unobservable")
	case writeConflictLockTimeoutLongLive:
		if fail.LockHolderPID > 0 {
			nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout_long", fail.LockHolderPID, fail.LockAgeMinutes)
		} else {
			nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout_long_generic", fail.LockAgeMinutes)
		}
		action = writeMessage("entry.batch.action.concurrent_lock_timeout_long")
	case writeConflictLockTimeoutLongUnverified:
		if fail.LockHolderPID > 0 {
			nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout_long_unverified", fail.LockHolderPID, fail.LockAgeMinutes)
		} else {
			nextAction = writeMessage("entry.batch.next_action.concurrent_lock_timeout_long_unverified_generic", fail.LockAgeMinutes)
		}
		action = writeMessage("entry.batch.action.concurrent_lock_timeout_long_unverified")
	case writeConflictLockTimeoutStaleDir:
		nextAction = writeMessage("entry.batch.next_action.lock_timeout_stale_dir")
		action = writeMessage("entry.batch.action.lock_timeout_stale_dir")
	case writeConflictPendingAtomicWrite:
		nextAction = writeMessage("entry.batch.next_action.pending_atomic_write")
		action = writeMessage("entry.batch.action.pending_atomic_write")
	default:
		return defaultNextAction
	}
	for i := range findings {
		findings[i].SafeRepairAction = action
	}
	return nextAction
}

func withVolumeBatchIDs(input []updateEntryItemIn, codeBatchID, databaseBatchID string) []updateEntryItemIn {
	result := append([]updateEntryItemIn{}, input...)
	for index := range result {
		if result[index].ObjectRef != "" && !misnamedCodeObjectRef(result[index].ObjectRef) {
			result[index].BatchID = databaseBatchID
		} else if misnamedCodeObjectRef(result[index].ObjectRef) {
			result[index].BatchID = codeBatchID
		} else if result[index].Path != "" {
			result[index].BatchID = codeBatchID
		}
	}
	return result
}

func appendAutoFinalizeEvent(root, status string, metrics autoMetrics) {
	cfg, err := config.LoadReadOnly(root)
	if err != nil || cfg == nil {
		return
	}
	result := ledger.ResultOK
	if status == autoStatusRepairRequired {
		result = ledger.ResultRepairRequired
	} else if status == autoStatusStopped {
		result = ledger.ResultError
	}
	ledger.Append(root, cfg.LedgerEnabled, ledger.Event{
		Op:                "auto_finalize",
		DurationMs:        metrics.DeterministicMs,
		Source:            ledger.SourceAgent,
		Result:            result,
		AOCIToolCalls:     metrics.AOCIToolCalls,
		ShellAOCICalls:    metrics.ShellAOCICalls,
		OverviewReads:     metrics.OverviewReads,
		LocalRecalls:      metrics.LocalRecalls,
		SemanticFiles:     metrics.SemanticFiles,
		FormatOnlyFiles:   metrics.FormatOnlyFiles,
		DuplicateApplies:  metrics.DuplicateApplies,
		RepeatedMaintains: metrics.RepeatedMaintains,
	})
}

// withMisnamedCodeFindings refuses a batch that sent a Code object as
// object_ref. The rest of the batch is validated by a zero-write preview, so
// its independently repairable Findings arrive in the same answer; a refusal
// without Findings yields to the misnamed ones, which are repaired first.
func withMisnamedCodeFindings(root string, items []AtomicUpdateItem, misnamed []cognition.RepairFinding, fail *Fail) *Fail {
	if fail == nil {
		_, fail = ApplyUpdateEntriesAtomicBound(root, items, ledger.SourceAgent, true, "")
	}
	findings := LocalizeRepairFindings(misnamed)
	if fail != nil {
		findings = append(findings, fail.Findings...)
	}
	cognition.SortRepairFindings(findings)
	return &Fail{Code: errBadArgs, Msg: misnamed[0].Cause, Repairable: true, Findings: findings}
}

// misnamedCodeObjectRef reports a Code object sent in object_ref (#192): it
// belongs to the Code batch it was meant for, and fillIssuedBindings answers
// the field.
func misnamedCodeObjectRef(objectRef string) bool {
	return strings.HasPrefix(strings.TrimSpace(objectRef), "code:")
}

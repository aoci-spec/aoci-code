package mcptools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aoci-spec/aoci-code/internal/cognition"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// Locks: the delta is the comparison of two digest sequences: a changed line
// is changed, an identity the base lacks is added, an identity the current
// sequence lacks is removed, in sequence order; the share bound counts the
// changed and added objects against the current count.
func TestComputeOverviewDeltaAndShare(t *testing.T) {
	base := &overviewDeltaBase{Objects: []deltaObjectDigest{{"code:a.go", "1"}, {"code:b.go", "2"}, {"code:c.go", "3"}, {"code:d.go", "4"}}}
	current := &overviewDeltaBase{Objects: []deltaObjectDigest{{"code:a.go", "1"}, {"code:b.go", "22"}, {"code:e.go", "5"}, {"code:d.go", "4"}}}
	plan := computeOverviewDelta(base, current)
	if !plan.changed["code:b.go"] || len(plan.changed) != 1 || !plan.added["code:e.go"] || len(plan.added) != 1 ||
		strings.Join(plan.removed, ",") != "code:c.go" || plan.deltaCount() != 2 {
		t.Fatalf("delta = %+v", plan)
	}
	if plan.exceedsShare(4) {
		t.Fatal("2 of 4 is within the 50 percent share")
	}
	if !plan.exceedsShare(3) {
		t.Fatal("2 of 3 is past the 50 percent share")
	}
	if same := computeOverviewDelta(base, base); same.deltaCount() != 0 || len(same.removed) != 0 {
		t.Fatalf("an unchanged sequence has no delta: %+v", same)
	}
}

// Locks: the delta Challenge draws its ordinals from the delivered objects
// only, reported at their current ordinals, while the identity facts the
// Attestation must echo stay the complete sequence's.
func TestDeltaChallengeBindsTheCurrentSequenceAndDeltaOrdinals(t *testing.T) {
	full := make([]overviewChallengeTarget, 0, 30)
	for index := 0; index < 30; index++ {
		full = append(full, overviewChallengeTarget{Ordinal: index + 1, ObjectIdentity: fmt.Sprintf("code:f%02d.go", index), Tag: "CD5T", CoreF: fmt.Sprintf("unit %02d", index)})
	}
	delta := []overviewChallengeTarget{full[4], full[11], full[27]}
	challenge := buildDeltaChallenge(strings.Repeat("a", 64), full, delta)
	if challenge.EntryCount != 30 || challenge.EntrySequenceSHA256 != overviewEntrySequenceSHA256(full) || challenge.IndexSHA256 != strings.Repeat("a", 64) {
		t.Fatalf("the Challenge echoes the complete sequence facts: %+v", challenge)
	}
	if fmt.Sprint(challenge.Ordinals) != "[5 12 28]" {
		t.Fatalf("ordinals are the delivered objects' current ordinals: %v", challenge.Ordinals)
	}
	for _, ordinal := range challenge.Ordinals {
		if challenge.Targets[ordinal].ObjectIdentity != full[ordinal-1].ObjectIdentity {
			t.Fatalf("target %d is not the current object", ordinal)
		}
	}
	report := completeAttestation(challenge, 3, 100)
	if result := assessOverviewAttestation(challenge, 3, 100, hostDeliveryConfirmed, true, report); result.ModelAttestation != modelAttestationPass {
		t.Fatalf("answers at the current ordinals pass: %+v", result)
	}
}

// Locks: delta_since is refused with check_only, a probe, a cursor, a proof
// half, or a scope other than all, and must be a scope identity digest.
func TestDeltaSinceInputFaults(t *testing.T) {
	identity := strings.Repeat("b", 64)
	for name, input := range map[string]overviewIn{
		"check_only": {DeltaSince: identity, CheckOnly: true},
		"probe":      {DeltaSince: identity, CheckOnly: true, Probe: true},
		"cursor":     {DeltaSince: identity, Cursor: "v2:x"},
		"proof":      {DeltaSince: identity, HostConfirmation: &overviewHostConfirmation{}},
		"scope":      {DeltaSince: identity, Scope: "code"},
	} {
		if deltaSinceInputFault(input) != "overview_delta_since_invalid_combination" {
			t.Fatalf("%s: combination accepted", name)
		}
	}
	if deltaSinceInputFault(overviewIn{DeltaSince: "short"}) != "overview_delta_since_invalid" {
		t.Fatal("a malformed identity accepted")
	}
	if deltaSinceInputFault(overviewIn{DeltaSince: identity, Scope: "all"}) != "" {
		t.Fatal("a well-formed all-scope request refused")
	}
	root := buildRepo(t)
	session := connectMCPClient(t, root)
	if out := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": identity}); !strings.Contains(out, "overview_delta_requires_volumes_v1") {
		t.Fatalf("a Legacy layout served a delta: %s", out[:200])
	}
}

// deltaVolumesFixture builds a small aligned Volumes repository whose complete
// Overview fits one response, so every delivery in the flow is full-form.
func deltaVolumesFixture(t *testing.T, files int) (string, *mcp.ClientSession) {
	t.Helper()
	root := buildManyFileVolumesRepo(t, files)
	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	cfg.OverviewDelivery.ChunkTokens = machinecontract.OverviewChunkTokensMax
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	session := connectMCPClient(t, root)
	alignVolumes(t, session, fixtureEntryLine)
	return root, session
}

// alignVolumes authors every issued batch with lineFor until Maintain reports
// aligned.
func alignVolumes(t *testing.T, session *mcp.ClientSession, lineFor func(string) string) {
	t.Helper()
	for round := 0; round < 20; round++ {
		response := maintainJSON(t, session, map[string]any{})
		if response["status"] == autoStatusApplied && response["aligned"] == true {
			return
		}
		if response["status"] != autoStatusRepairRequired {
			t.Fatalf("maintain did not issue a batch: status=%v next=%v", response["status"], response["next_action"])
		}
		plan := codePlanOf(t, response)
		entries := []map[string]any{}
		for _, candidate := range response["candidates"].([]any) {
			item := candidate.(map[string]any)
			entries = append(entries, map[string]any{"path": item["path"], "source_sha256": item["source_sha256"],
				"candidate_id": item["candidate_id"], "new_entry": lineFor(item["path"].(string))})
		}
		applied := decodeMaintainJSON(t, callVolumeTool(t, session, "aoci_update_entry", map[string]any{"code_batch_id": plan["batch_id"], "entries": entries}))
		if applied["status"] != autoStatusApplied {
			t.Fatalf("apply failed: %v", applied)
		}
	}
	t.Fatal("the fixture did not align")
}

func currentVolumeSequence(t *testing.T, root string) []overviewChallengeTarget {
	t.Helper()
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		t.Fatal(fail.Msg)
	}
	view, err := loaded.set.Scope("all")
	if err != nil {
		t.Fatal(err)
	}
	_, sequence, err := buildVolumeOverviewBody(view)
	if err != nil {
		t.Fatal(err)
	}
	return sequence
}

func parseOrdinalList(value string) []int {
	ordinals := []int{}
	for _, part := range strings.Split(value, ",") {
		if number, err := strconv.Atoi(strings.TrimSpace(part)); err == nil {
			ordinals = append(ordinals, number)
		}
	}
	return ordinals
}

func metadataInt(t *testing.T, output, key string) int {
	t.Helper()
	value, err := strconv.Atoi(overviewMetadataValue(t, output, key))
	if err != nil {
		t.Fatalf("%s is not an integer in %q", key, overviewMetadataValue(t, output, key))
	}
	return value
}

// attestDelivered submits both proof halves for a full-form delivery, answering
// the Challenge from the current in-process sequence, with wrong core F answers
// when wrong is set; it returns the proof response.
func attestDelivered(t *testing.T, session *mcp.ClientSession, root, delivered string, wrong bool) string {
	t.Helper()
	sequence := currentVolumeSequence(t, root)
	answers := []map[string]any{}
	for _, ordinal := range parseOrdinalList(overviewMetadataValue(t, delivered, "challenge_ordinals")) {
		target := sequence[ordinal-1]
		coreF := target.CoreF
		if wrong {
			coreF = "something entirely different and unrelated"
		}
		answers = append(answers, map[string]any{"ordinal": ordinal, "object_identity": target.ObjectIdentity, "tag": target.Tag, "core_f": coreF})
	}
	attestation := map[string]any{
		"version":               modelCognitionAttestationV1,
		"index_sha256":          overviewMetadataValue(t, delivered, "challenge_index_sha256"),
		"entry_sequence_sha256": overviewMetadataValue(t, delivered, "challenge_entry_sequence_sha256"),
		"entry_count":           metadataInt(t, delivered, "challenge_entry_count"),
		"challenge_digest":      overviewMetadataValue(t, delivered, "challenge_digest"),
		// The model's own count and token estimate decide nothing, for a
		// deletion-only delta included: report values that match no delivery.
		"reported_entry_count":      metadataInt(t, delivered, "entry_count") + 700,
		"reported_estimated_tokens": metadataInt(t, delivered, "estimated_tokens") + 90_000,
		"coverage_percent":          100, "system_mastery_percent": 90, "confidence_percent": 90,
		"truncation_detected": false, "unseen_sections": []string{}, "uncertainty_reasons": []string{},
		"challenge_answers": answers,
	}
	confirmation := map[string]any{
		"version": overviewDeliveryReceiptV1, "body_sha256": overviewMetadataValue(t, delivered, "body_sha256"),
		"body_bytes": metadataInt(t, delivered, "body_utf8_bytes"), "end_marker_observed": true,
	}
	return callVolumeTool(t, session, "aoci_overview", map[string]any{"host_delivery_confirmation": confirmation, "model_cognition_attestation": attestation})
}

// passProbe asks for the two-question probe and answers it from the current
// in-process sequence.
func passProbe(t *testing.T, session *mcp.ClientSession, root string) {
	t.Helper()
	var issued struct {
		Probe *cognitionProbe `json:"cognition_probe"`
	}
	if err := json.Unmarshal([]byte(callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true, "probe": true})), &issued); err != nil || issued.Probe == nil {
		t.Fatalf("probe not issued: %v", err)
	}
	sequence := currentVolumeSequence(t, root)
	answers := []map[string]any{}
	for _, ordinal := range issued.Probe.Ordinals {
		target := sequence[ordinal-1]
		answers = append(answers, map[string]any{"ordinal": ordinal, "object_identity": target.ObjectIdentity, "tag": target.Tag, "core_f": target.CoreF})
	}
	var graded struct {
		Result *cognitionProbeResult `json:"probe_result"`
	}
	raw := callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true,
		"probe_answers": map[string]any{"version": cognitionProbeV1, "digest": issued.Probe.Digest, "answers": answers}})
	if err := json.Unmarshal([]byte(raw), &graded); err != nil || graded.Result == nil || graded.Result.Result != probeResultPass {
		t.Fatalf("probe did not pass: %s", raw[:200])
	}
}

// reviseSources rewrites the named fixture files (and creates the ones that
// do not exist), dated out of the fingerprint-cache window, then aligns the
// index with lineFor.
func reviseSources(t *testing.T, session *mcp.ClientSession, root string, lineFor func(string) string, rels ...string) {
	t.Helper()
	when := time.Now().Add(-10 * time.Second)
	for index, rel := range rels {
		path := filepath.Join(root, filepath.FromSlash(rel))
		body := fmt.Sprintf("package mod000\n\n// revised %d at %d\nfunc Revised%d() int { return %d }\n", index, when.UnixNano(), index, index)
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	alignVolumes(t, session, lineFor)
}

func ordinalOf(t *testing.T, sequence []overviewChallengeTarget, identity string) int {
	t.Helper()
	for index, target := range sequence {
		if target.ObjectIdentity == identity {
			return index + 1
		}
	}
	t.Fatalf("%s is not in the sequence", identity)
	return 0
}

func TestOverviewDeletionOnlyDeltaReanchors(t *testing.T) {
	root, session := deltaVolumesFixture(t, 10)
	full := callVolumeTool(t, session, "aoci_overview", map[string]any{})
	base := overviewMetadataValue(t, full, "index_sha256")
	if proof := attestDelivered(t, session, root, full, false); overviewMetadataValue(t, proof, "model_attestation") != "pass" {
		t.Fatal("complete Attestation did not pass")
	}
	const path = "pkg/mod000/file004.go"
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(path))); err != nil {
		t.Fatal(err)
	}
	applied := decodeMaintainJSON(t, callVolumeTool(t, session, "aoci_update_entry", map[string]any{
		"removals": []map[string]any{{"path": "code:" + path}},
	}))
	if applied["aligned"] != true {
		t.Fatalf("orphan removal did not align: %v", applied)
	}
	passProbe(t, session, root)
	delta := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": base})
	if overviewMetadataValue(t, delta, "delivery_mode") != overviewDeliveryDelta ||
		overviewMetadataValue(t, delta, "delta_removed_identities") != "[\"code:"+path+"\"]" ||
		metadataInt(t, delta, "challenge_count") != 0 {
		t.Fatalf("unexpected deletion delta: %s", delta)
	}
	proof := attestDelivered(t, session, root, delta, false)
	if overviewMetadataValue(t, proof, "model_attestation") != "pass" ||
		overviewMetadataValue(t, proof, "model_full_cognition_reliable") != "true" {
		t.Fatalf("deletion Attestation did not pass: %s", proof)
	}
	passProbe(t, session, root)
	next := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": overviewMetadataValue(t, delta, "index_sha256")})
	if overviewMetadataValue(t, next, "delivery_mode") != overviewDeliveryDelta || strings.Contains(next, "challenge_digest") {
		t.Fatalf("the new base did not produce an empty delta: %s", next)
	}
	// The v2 projection of an empty delta agrees with its legacy fields: the
	// protocol is complete and the attested base carries over (audit G3-04).
	passProbe(t, session, root)
	v2 := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": overviewMetadataValue(t, delta, "index_sha256"),
		"cognition_state_version": "cognition-state/v2"})
	state := overviewMetadataValue(t, v2, "cognition_state_v2")
	if !strings.Contains(state, `"protocol_completed":true`) || !strings.Contains(state, `"model_cognition_usable":true`) ||
		strings.Contains(state, "attestation_not_provided") {
		t.Fatalf("empty delta v2 state contradicts its legacy fields: %s", state)
	}
	// An empty delta sends no body, so it supersedes nothing: the delivery
	// just proven is still the current one and its proof still stands.
	again := attestDelivered(t, session, root, delta, false)
	if overviewMetadataValue(t, again, "host_delivery_status") != hostDeliveryConfirmed ||
		overviewMetadataValue(t, again, "model_attestation") != "pass" {
		t.Fatalf("an empty delta superseded the delivery it re-anchored on: %s", again)
	}
}

// Locks the L5 contract end to end on one Host session: a delta is served only
// after a passing complete Attestation and a probe pass over the current
// identity; it carries exactly the changed and added Entries at their current
// ordinals and nothing else; its Attestation passes against the complete
// identity facts and re-anchors the base; a second delta covers only the newer
// writes; an empty delta re-anchors without a proof; a partial delta
// Attestation drops the base; a pending compaction and a delta past half the
// objects answer the complete scope with the named reason; and the
// combination faults are refused.
func TestOverviewDeltaDeliversOnlyWhatChangedSinceTheAttestedBase(t *testing.T) {
	root, session := deltaVolumesFixture(t, 10)
	revised := func(path string) string {
		base := filepath.Base(path)
		return fmt.Sprintf("%s[CD5T]: F:Provides the revised fixture unit %s | R:- | A:- | S:-", base, strings.TrimSuffix(base, ".go"))
	}

	full := callVolumeTool(t, session, "aoci_overview", map[string]any{})
	if overviewMetadataValue(t, full, "delivery_mode") != overviewDeliveryFull || overviewMetadataValue(t, full, "full_text_included") != "true" {
		t.Fatalf("the fixture must deliver full-form: %s", full[:300])
	}
	if root := overviewMetadataValue(t, full, "section_root"); root != machinecontract.OverviewSectionRootNeutral && root != machinecontract.OverviewSectionRootRecorded {
		t.Fatalf("a complete delivery reports its section root: %s", full[:strings.Index(full, "<<<AOCI_OVERVIEW_BODY_BEGIN")])
	}
	base := overviewMetadataValue(t, full, "index_sha256")
	if proof := attestDelivered(t, session, root, full, false); !strings.Contains(proof, "model_attestation: pass") || !strings.Contains(proof, "model_full_cognition_reliable: true") {
		t.Fatalf("the complete Attestation did not pass: %s", proof[:400])
	} else if strings.Contains(proof, "\nsection_root:") {
		t.Fatalf("an attestation response carries section_root: %s", proof[:400])
	}

	// Without a probe pass the request answers the complete scope.
	noProbe := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": base})
	if overviewMetadataValue(t, noProbe, "delivery_mode") != overviewDeliveryFull || overviewMetadataValue(t, noProbe, "fallback_reason") != machinecontract.OverviewFallbackDeltaProbeRequired {
		t.Fatalf("no probe pass must fall back to the complete scope: mode=%s reason=%s", overviewMetadataValue(t, noProbe, "delivery_mode"), overviewMetadataValue(t, noProbe, "fallback_reason"))
	}

	// Nothing changed: an empty delta, no body, no Challenge, no proof.
	passProbe(t, session, root)
	empty := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": base})
	if overviewMetadataValue(t, empty, "delivery_mode") != overviewDeliveryDelta || overviewMetadataValue(t, empty, "full_text_included") != "false" || overviewMetadataValue(t, empty, "delta_object_count") != "0" ||
		overviewMetadataValue(t, empty, "completed") != "true" || strings.Contains(empty, "challenge_digest") || strings.Contains(empty, "<<<AOCI_OVERVIEW_BODY_BEGIN") ||
		overviewMetadataValue(t, empty, "model_full_cognition_reliable") != "true" {
		t.Fatalf("an unchanged base answers an empty delta: %s", empty[:400])
	}
	if strings.Contains(empty, "\nsection_root:") {
		t.Fatalf("an empty delta carries section_root: %s", empty[:400])
	}

	// One Entry revised and one added: the delta is exactly those two.
	reviseSources(t, session, root, revised, "pkg/mod000/file000.go", "pkg/mod000/file010.go")
	sequence := currentVolumeSequence(t, root)
	changedOrdinal := ordinalOf(t, sequence, "code:pkg/mod000/file000.go")
	addedOrdinal := ordinalOf(t, sequence, "code:pkg/mod000/file010.go")
	passProbe(t, session, root)
	delta := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": base})
	if overviewMetadataValue(t, delta, "delivery_mode") != overviewDeliveryDelta || overviewMetadataValue(t, delta, "full_text_included") != "false" {
		t.Fatalf("the delta was not served: %s", delta[:400])
	}
	if strings.Contains(delta[:strings.Index(delta, "<<<AOCI_OVERVIEW_BODY_BEGIN")], "\nsection_root:") {
		t.Fatalf("a delta carries section_root: %s", delta[:400])
	}
	if overviewMetadataValue(t, delta, "delta_object_count") != "2" || metadataInt(t, delta, "entry_count") != 2 ||
		overviewMetadataValue(t, delta, "delta_changed_ordinals") != strconv.Itoa(changedOrdinal) ||
		overviewMetadataValue(t, delta, "delta_added_ordinals") != strconv.Itoa(addedOrdinal) ||
		overviewMetadataValue(t, delta, "delta_removed_identities") != "[]" ||
		metadataInt(t, delta, "scope_object_count") != len(sequence) || metadataInt(t, delta, "challenge_entry_count") != len(sequence) ||
		overviewMetadataValue(t, delta, "delta_base_scope_identity") != base {
		t.Fatalf("delta facts are wrong: %s", delta[:900])
	}
	body := delta[strings.Index(delta, "<<<AOCI_OVERVIEW_BODY_BEGIN"):]
	if !strings.Contains(body, "file000.go[CD5T]: F:Provides the revised fixture unit file000") || !strings.Contains(body, "file010.go[CD5T]") {
		t.Fatalf("the delta body misses a delivered Entry:\n%s", body)
	}
	if strings.Contains(body, "file001.go[") || strings.Contains(body, "file005.go[") {
		t.Fatalf("the delta body carries an unchanged Entry:\n%s", body)
	}
	for _, ordinal := range parseOrdinalList(overviewMetadataValue(t, delta, "challenge_ordinals")) {
		if ordinal != changedOrdinal && ordinal != addedOrdinal {
			t.Fatalf("the Challenge drew ordinal %d outside the delta", ordinal)
		}
	}
	afterFirst := overviewMetadataValue(t, delta, "index_sha256")
	if proof := attestDelivered(t, session, root, delta, false); !strings.Contains(proof, "model_attestation: pass") || !strings.Contains(proof, "model_full_cognition_reliable: true") || !strings.Contains(proof, "delivery_mode: attestation") {
		t.Fatalf("the delta Attestation did not pass: %s", proof[:500])
	}

	// A second write after the re-anchor: the next delta covers only it.
	reviseSources(t, session, root, revised, "pkg/mod000/file001.go")
	sequence = currentVolumeSequence(t, root)
	passProbe(t, session, root)
	second := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": afterFirst})
	if overviewMetadataValue(t, second, "delivery_mode") != overviewDeliveryDelta || overviewMetadataValue(t, second, "delta_object_count") != "1" ||
		overviewMetadataValue(t, second, "delta_changed_ordinals") != strconv.Itoa(ordinalOf(t, sequence, "code:pkg/mod000/file001.go")) {
		t.Fatalf("the second delta is not computed from the new base: %s", second[:600])
	}
	// The old base identity is no longer the base.
	stale := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": base})
	if overviewMetadataValue(t, stale, "fallback_reason") != machinecontract.OverviewFallbackDeltaBaseUnknown {
		t.Fatalf("a superseded base must read unknown: %s", overviewMetadataValue(t, stale, "fallback_reason"))
	}
	// A partial delta Attestation drops the base.
	passProbe(t, session, root)
	second = callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": afterFirst})
	if proof := attestDelivered(t, session, root, second, true); !strings.Contains(proof, "model_attestation: partial") && !strings.Contains(proof, "model_attestation: fail") {
		t.Fatalf("wrong answers must not pass: %s", proof[:400])
	}
	var checkpoint overviewCheckpointEnvelope
	rawCheckpoint := callVolumeTool(t, session, "aoci_overview", map[string]any{
		"check_only": true, "cognition_state_version": machinecontract.CognitionStateV2,
	})
	if err := json.Unmarshal([]byte(rawCheckpoint), &checkpoint); err != nil {
		t.Fatal(err)
	}
	assertCheckpointSourceBound(t, checkpoint.Assessment)
	passProbe(t, session, root)
	dropped := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": afterFirst})
	if overviewMetadataValue(t, dropped, "delivery_mode") != overviewDeliveryFull || overviewMetadataValue(t, dropped, "fallback_reason") != machinecontract.OverviewFallbackDeltaBaseUnknown {
		t.Fatalf("a partial delta Attestation must drop the base: %s", dropped[:300])
	}

	// Re-establish, then a pending compaction takes the complete reload.
	if proof := attestDelivered(t, session, root, dropped, false); !strings.Contains(proof, "model_attestation: pass") {
		t.Fatalf("re-establishing the base failed: %s", proof[:300])
	}
	current := overviewMetadataValue(t, dropped, "index_sha256")
	callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true, "refresh_reasons": []string{"context_compaction"}, "refresh_event_id": "delta-compaction-1"})
	compaction := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": current})
	if overviewMetadataValue(t, compaction, "fallback_reason") != machinecontract.OverviewFallbackDeltaBaseUnknown {
		t.Fatalf("a pending compaction must take the complete reload: %s", overviewMetadataValue(t, compaction, "fallback_reason"))
	}
	if proof := attestDelivered(t, session, root, compaction, false); !strings.Contains(proof, "model_attestation: pass") {
		t.Fatalf("the compaction reload did not attest: %s", proof[:300])
	}
	current = overviewMetadataValue(t, compaction, "index_sha256")

	// Past half the objects the complete body is the answer.
	reviseSources(t, session, root, revised, "pkg/mod000/file002.go", "pkg/mod000/file003.go", "pkg/mod000/file004.go",
		"pkg/mod000/file005.go", "pkg/mod000/file006.go", "pkg/mod000/file007.go", "pkg/mod000/file008.go")
	passProbe(t, session, root)
	share := callVolumeTool(t, session, "aoci_overview", map[string]any{"delta_since": current})
	if overviewMetadataValue(t, share, "delivery_mode") != overviewDeliveryFull || overviewMetadataValue(t, share, "fallback_reason") != machinecontract.OverviewFallbackDeltaExceedsShare {
		t.Fatalf("a delta past the share must answer the complete scope: mode=%s reason=%s", overviewMetadataValue(t, share, "delivery_mode"), overviewMetadataValue(t, share, "fallback_reason"))
	}

	// Combination faults are refused before anything is read.
	for name, arguments := range map[string]map[string]any{
		"check_only": {"delta_since": current, "check_only": true},
		"cursor":     {"delta_since": current, "cursor": "v2:deadbeef"},
		"scope":      {"delta_since": current, "scope": "code"},
	} {
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "aoci_overview", Arguments: arguments})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError || !strings.Contains(resText(t, result), "overview_delta_since_invalid_combination") {
			t.Fatalf("%s: the combination was served: %s", name, resText(t, result)[:200])
		}
	}
}

// Two Host sessions of one server share its refresh state, but the delta
// base and the probe pass are each session's own: a session that received no
// body holds no base, and another session's probe proves nothing about it.
func TestDeltaBaseAndProbeBelongToOneHostSession(t *testing.T) {
	root, _ := deltaVolumesFixture(t, 10)
	session := newCognitionRefreshSession()
	full := resText(t, sessionOverview(t, root, session, "first", overviewIn{Scope: cognition.ScopeAll}))
	identity := overviewMetadataValue(t, full, "index_sha256")
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		t.Fatal(fail.Msg)
	}
	view, err := loaded.set.Scope(cognition.ScopeAll)
	if err != nil {
		t.Fatal(err)
	}
	body, sequence, err := buildVolumeOverviewBody(view)
	if err != nil {
		t.Fatal(err)
	}
	framed := frameOverviewBody(root, view.EffectiveScope, view.ScopeIdentity, view.ObjectCount, body)
	report := completeAttestation(buildOverviewChallenge(view.ScopeIdentity, sequence), view.ObjectCount, volumeScopeBytes(view)/3)
	encoded, err := json.Marshal(map[string]any{"scope": cognition.ScopeAll, "model_cognition_attestation": attestationMap(t, report),
		"host_delivery_confirmation": map[string]any{"version": overviewDeliveryReceiptV1, "body_sha256": framed.Receipt.BodySHA256,
			"body_bytes": framed.Receipt.BodyUTF8Bytes, "end_marker_observed": true}})
	if err != nil {
		t.Fatal(err)
	}
	var proof overviewIn
	if err := json.Unmarshal(encoded, &proof); err != nil {
		t.Fatal(err)
	}
	if out := resText(t, sessionOverview(t, root, session, "first", proof)); !strings.Contains(out, "model_full_cognition_reliable: true") {
		t.Fatalf("the first session's proof must anchor its base:\n%s", out)
	}
	reason := func(owner string) string {
		t.Helper()
		out := resText(t, sessionOverview(t, root, session, owner, overviewIn{Scope: cognition.ScopeAll, DeltaSince: identity}))
		return overviewMetadataValue(t, out, "fallback_reason")
	}
	if got := reason("first"); got != machinecontract.OverviewFallbackDeltaProbeRequired {
		t.Fatalf("the session that holds the base only lacks a probe pass: %s", got)
	}
	if got := reason("second"); got != machinecontract.OverviewFallbackDeltaBaseUnknown {
		t.Fatalf("a session that received no body holds no base: %s", got)
	}

	first, second := volumeDeliveryOwner{direct: "first"}, volumeDeliveryOwner{direct: "second"}
	generation := session.generation
	session.anchorDeltaBase(second, session.deltaBases[first])
	session.noteProbePass(first, identity, generation)
	if got := session.deltaFallbackReason(second, identity, identity, generation); got != machinecontract.OverviewFallbackDeltaBaseUnreliable {
		t.Fatalf("another session's reliable receipt counted for an unestablished session: %q", got)
	}
	firstReceipt, _ := session.lastReceiptFor(first)
	session.setOwnerReceiptLocked(second, firstReceipt)
	if got := session.deltaFallbackReason(second, identity, identity, generation); got != machinecontract.OverviewFallbackDeltaProbeRequired {
		t.Fatalf("another session's probe pass counted: %q", got)
	}
	if got := session.deltaFallbackReason(first, identity, identity, generation); got != "" {
		t.Fatalf("the session's own base and probe pass must serve a delta: %q", got)
	}
}

func connectMultiDeltaClients(t *testing.T, root string) (*mcp.ClientSession, *mcp.ClientSession) {
	t.Helper()
	server, err := NewServer(root, "delta-owner-test")
	if err != nil {
		t.Fatal(err)
	}
	connect := func(name string) *mcp.ClientSession {
		t.Helper()
		ct, st := mcp.NewInMemoryTransports()
		ss, err := server.Connect(context.Background(), st, nil)
		if err != nil {
			t.Fatal(err)
		}
		client := mcp.NewClient(&mcp.Implementation{Name: name, Version: "0.0.1"}, nil)
		cs, err := client.Connect(context.Background(), ct, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cs.Close()
			_ = ss.Close()
		})
		return cs
	}
	return connect("delta-host-a"), connect("delta-host-b")
}

// Locks: delta eligibility checks the calling Host session's own receipt
// (lastReceiptFor(owner)), never the process-wide lastReceipt. Another
// session's failed Attestation must not strip a proven session of delta
// delivery, and another session's passing Attestation must not grant delta
// delivery to an unreliable session.
func TestDeltaReceiptIsolationAcrossHostSessions(t *testing.T) {
	revised := func(path string) string {
		base := filepath.Base(path)
		return fmt.Sprintf("%s[CD5T]: F:Provides the revised fixture unit %s | R:- | A:- | S:-", base, strings.TrimSuffix(base, ".go"))
	}

	t.Run("unreliable_other_session_does_not_block_delta", func(t *testing.T) {
		root, _ := deltaVolumesFixture(t, 10)
		clientA, clientB := connectMultiDeltaClients(t, root)

		fullA := callVolumeTool(t, clientA, "aoci_overview", map[string]any{})
		baseA := overviewMetadataValue(t, fullA, "index_sha256")
		if proofA := attestDelivered(t, clientA, root, fullA, false); !strings.Contains(proofA, "model_attestation: pass") || !strings.Contains(proofA, "model_full_cognition_reliable: true") {
			t.Fatalf("session A complete Attestation did not pass: %s", proofA[:400])
		}

		reviseSources(t, clientA, root, revised, "pkg/mod000/file000.go")

		// Session B fails an Attestation, overwriting the process-wide lastReceipt
		// with an unreliable receipt while leaving session A's owner receipt intact.
		fullB := callVolumeTool(t, clientB, "aoci_overview", map[string]any{})
		if proofB := attestDelivered(t, clientB, root, fullB, true); !strings.Contains(proofB, "model_attestation: partial") && !strings.Contains(proofB, "model_attestation: fail") {
			t.Fatalf("session B wrong answers must not pass: %s", proofB[:400])
		}

		passProbe(t, clientA, root)
		deltaA := callVolumeTool(t, clientA, "aoci_overview", map[string]any{"delta_since": baseA})
		if overviewMetadataValue(t, deltaA, "delivery_mode") != overviewDeliveryDelta ||
			overviewMetadataValue(t, deltaA, "delta_object_count") != "1" {
			t.Fatalf("session B's unreliable receipt blocked session A's delta: mode=%s fallback=%s\n%s",
				overviewMetadataValue(t, deltaA, "delivery_mode"),
				overviewMetadataValue(t, deltaA, "fallback_reason"),
				deltaA[:min(len(deltaA), 500)])
		}
		if proofDelta := attestDelivered(t, clientA, root, deltaA, false); !strings.Contains(proofDelta, "model_attestation: pass") || !strings.Contains(proofDelta, "model_full_cognition_reliable: true") {
			t.Fatalf("session A delta Attestation did not pass: %s", proofDelta[:400])
		}
	})

	t.Run("reliable_other_session_does_not_enable_unreliable_owner_delta", func(t *testing.T) {
		root, _ := deltaVolumesFixture(t, 10)
		clientA, clientB := connectMultiDeltaClients(t, root)

		// Session B establishes a delta base first, then fails a subsequent full
		// Attestation so its own receipt becomes unreliable while its old base stays.
		fullB1 := callVolumeTool(t, clientB, "aoci_overview", map[string]any{})
		baseB := overviewMetadataValue(t, fullB1, "index_sha256")
		if proofB1 := attestDelivered(t, clientB, root, fullB1, false); !strings.Contains(proofB1, "model_attestation: pass") {
			t.Fatalf("session B initial Attestation did not pass: %s", proofB1[:400])
		}

		reviseSources(t, clientB, root, revised, "pkg/mod000/file000.go")

		fullB2 := callVolumeTool(t, clientB, "aoci_overview", map[string]any{})
		if proofB2 := attestDelivered(t, clientB, root, fullB2, true); !strings.Contains(proofB2, "model_attestation: partial") && !strings.Contains(proofB2, "model_attestation: fail") {
			t.Fatalf("session B wrong answers must not pass: %s", proofB2[:400])
		}

		// Session A now passes a full Attestation, making the process-wide
		// lastReceipt reliable while session B's own owner receipt stays unreliable.
		fullA := callVolumeTool(t, clientA, "aoci_overview", map[string]any{})
		if proofA := attestDelivered(t, clientA, root, fullA, false); !strings.Contains(proofA, "model_attestation: pass") {
			t.Fatalf("session A Attestation did not pass: %s", proofA[:400])
		}

		passProbe(t, clientB, root)
		fallbackB := callVolumeTool(t, clientB, "aoci_overview", map[string]any{"delta_since": baseB})
		if overviewMetadataValue(t, fallbackB, "delivery_mode") != overviewDeliveryFull ||
			overviewMetadataValue(t, fallbackB, "fallback_reason") != machinecontract.OverviewFallbackDeltaBaseUnreliable {
			t.Fatalf("session A's reliable receipt let unreliable session B take a delta: mode=%s fallback=%s\n%s",
				overviewMetadataValue(t, fallbackB, "delivery_mode"),
				overviewMetadataValue(t, fallbackB, "fallback_reason"),
				fallbackB[:min(len(fallbackB), 500)])
		}
	})
}

func attestDeliveredScope(t *testing.T, session *mcp.ClientSession, root, scope, delivered string, wrong bool) string {
	t.Helper()
	loaded, fail := loadCognitionCtx(root)
	if fail != nil {
		t.Fatal(fail.Msg)
	}
	view, err := loaded.set.Scope(scope)
	if err != nil {
		t.Fatal(err)
	}
	_, sequence, err := buildVolumeOverviewBody(view)
	if err != nil {
		t.Fatal(err)
	}
	answers := []map[string]any{}
	for _, ordinal := range parseOrdinalList(overviewMetadataValue(t, delivered, "challenge_ordinals")) {
		target := sequence[ordinal-1]
		coreF := target.CoreF
		if wrong {
			coreF = "something entirely different and unrelated"
		}
		answers = append(answers, map[string]any{"ordinal": ordinal, "object_identity": target.ObjectIdentity, "tag": target.Tag, "core_f": coreF})
	}
	attestation := map[string]any{
		"version":                   modelCognitionAttestationV1,
		"index_sha256":              overviewMetadataValue(t, delivered, "challenge_index_sha256"),
		"entry_sequence_sha256":     overviewMetadataValue(t, delivered, "challenge_entry_sequence_sha256"),
		"entry_count":               metadataInt(t, delivered, "challenge_entry_count"),
		"challenge_digest":          overviewMetadataValue(t, delivered, "challenge_digest"),
		"reported_entry_count":      metadataInt(t, delivered, "entry_count") + 700,
		"reported_estimated_tokens": metadataInt(t, delivered, "estimated_tokens") + 90_000,
		"coverage_percent":          100, "system_mastery_percent": 90, "confidence_percent": 90,
		"truncation_detected": false, "unseen_sections": []string{}, "uncertainty_reasons": []string{},
		"challenge_answers": answers,
	}
	confirmation := map[string]any{
		"version": overviewDeliveryReceiptV1, "body_sha256": overviewMetadataValue(t, delivered, "body_sha256"),
		"body_bytes": metadataInt(t, delivered, "body_utf8_bytes"), "end_marker_observed": true,
	}
	return callVolumeTool(t, session, "aoci_overview", map[string]any{
		"scope":                       scope,
		"host_delivery_confirmation":  confirmation,
		"model_cognition_attestation": attestation,
	})
}

// Locks: a failed complete all-scope Attestation under aligned governance marks
// the Host session's delta base unreliable independently of subsequent scoped
// Attestations. A passing scoped Attestation (e.g. scope=code or scope=database)
// sets model_scope_cognition_reliable=true on the owner's latest receipt, but
// must never restore full-base reliability for either an empty or non-empty
// delta. Conversely, when the full base itself remains reliable, a passing
// scoped Attestation must not break normal empty or single-entry delta delivery.
func TestScopedAttestationCannotRestoreUnreliableFullDeltaBase(t *testing.T) {
	revised := func(path string) string {
		base := filepath.Base(path)
		return fmt.Sprintf("%s[CD5T]: F:Provides the revised fixture unit %s | R:- | A:- | S:-", base, strings.TrimSuffix(base, ".go"))
	}

	t.Run("empty_delta_refused_after_failed_all_then_passing_scoped", func(t *testing.T) {
		root, session := deltaVolumesFixture(t, 10)

		// 1. Establish a reliable all-scope delta base.
		full1 := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll})
		base := overviewMetadataValue(t, full1, "index_sha256")
		if proof := attestDelivered(t, session, root, full1, false); !strings.Contains(proof, "model_attestation: pass") || !strings.Contains(proof, "model_full_cognition_reliable: true") {
			t.Fatalf("initial all Attestation did not pass: %s", proof[:min(len(proof), 400)])
		}

		// 2. Re-deliver full all-scope and submit a failing Attestation (delivery confirmed, aligned).
		full2 := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll})
		if proofFail := attestDelivered(t, session, root, full2, true); !strings.Contains(proofFail, "model_attestation: partial") && !strings.Contains(proofFail, "model_attestation: fail") {
			t.Fatalf("wrong all answers must fail: %s", proofFail[:min(len(proofFail), 400)])
		}

		// 3. Complete a passing scoped Attestation (scope=code): scope reliable, full still false.
		scoped := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeCode})
		scopedProof := attestDeliveredScope(t, session, root, cognition.ScopeCode, scoped, false)
		if !strings.Contains(scopedProof, "model_attestation: pass") ||
			!strings.Contains(scopedProof, "model_scope_cognition_reliable: true") ||
			!strings.Contains(scopedProof, "model_full_cognition_reliable: false") {
			t.Fatalf("scoped Attestation precondition mismatch: %s", scopedProof[:min(len(scopedProof), 500)])
		}

		// 4. Pass probe and request empty delta from old base: must fall back to full / delta_base_unreliable.
		passProbe(t, session, root)
		out := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll, "delta_since": base})
		if overviewMetadataValue(t, out, "delivery_mode") != overviewDeliveryFull ||
			overviewMetadataValue(t, out, "fallback_reason") != machinecontract.OverviewFallbackDeltaBaseUnreliable {
			t.Fatalf("scoped pass restored unreliable full base for empty delta: mode=%s fallback=%s\n%s",
				overviewMetadataValue(t, out, "delivery_mode"),
				overviewMetadataValue(t, out, "fallback_reason"),
				out[:min(len(out), 600)])
		}
	})

	t.Run("single_entry_delta_refused_after_failed_all_then_passing_scoped", func(t *testing.T) {
		root, session := deltaVolumesFixture(t, 10)

		// 1. Establish a reliable all-scope delta base.
		full1 := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll})
		base := overviewMetadataValue(t, full1, "index_sha256")
		if proof := attestDelivered(t, session, root, full1, false); !strings.Contains(proof, "model_attestation: pass") {
			t.Fatalf("initial all Attestation did not pass: %s", proof[:min(len(proof), 400)])
		}

		// 2. Revise one Code Entry, then fail a fresh all-scope Attestation.
		reviseSources(t, session, root, revised, "pkg/mod000/file000.go")
		full2 := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll})
		if proofFail := attestDelivered(t, session, root, full2, true); !strings.Contains(proofFail, "model_attestation: partial") && !strings.Contains(proofFail, "model_attestation: fail") {
			t.Fatalf("wrong all answers must fail: %s", proofFail[:min(len(proofFail), 400)])
		}

		// 3. Complete a passing scoped Attestation (scope=code).
		scoped := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeCode})
		if scopedProof := attestDeliveredScope(t, session, root, cognition.ScopeCode, scoped, false); !strings.Contains(scopedProof, "model_attestation: pass") {
			t.Fatalf("scoped Attestation did not pass: %s", scopedProof[:min(len(scopedProof), 400)])
		}

		// 4. Pass probe and request 1-entry delta from old base: must fall back to full / delta_base_unreliable.
		passProbe(t, session, root)
		out := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll, "delta_since": base})
		if overviewMetadataValue(t, out, "delivery_mode") != overviewDeliveryFull ||
			overviewMetadataValue(t, out, "fallback_reason") != machinecontract.OverviewFallbackDeltaBaseUnreliable {
			t.Fatalf("scoped pass restored unreliable full base for 1-entry delta: mode=%s fallback=%s\n%s",
				overviewMetadataValue(t, out, "delivery_mode"),
				overviewMetadataValue(t, out, "fallback_reason"),
				out[:min(len(out), 600)])
		}

		// 5. Passing Attestation on that fallback full body restores full reliability and delta eligibility.
		if recovered := attestDelivered(t, session, root, out, false); !strings.Contains(recovered, "model_attestation: pass") || !strings.Contains(recovered, "model_full_cognition_reliable: true") {
			t.Fatalf("fallback full Attestation did not restore full reliability: %s", recovered[:min(len(recovered), 400)])
		}
		newBase := overviewMetadataValue(t, out, "index_sha256")
		passProbe(t, session, root)
		emptyAfterRecovery := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll, "delta_since": newBase})
		if overviewMetadataValue(t, emptyAfterRecovery, "delivery_mode") != overviewDeliveryDelta ||
			overviewMetadataValue(t, emptyAfterRecovery, "delta_object_count") != "0" {
			t.Fatalf("expected delta delivery after fresh all pass, got mode=%s fallback=%s",
				overviewMetadataValue(t, emptyAfterRecovery, "delivery_mode"),
				overviewMetadataValue(t, emptyAfterRecovery, "fallback_reason"))
		}
	})

	t.Run("reliable_full_base_followed_by_passing_scoped_still_serves_empty_and_single_delta", func(t *testing.T) {
		root, session := deltaVolumesFixture(t, 10)

		// 1. Establish a reliable all-scope base.
		full1 := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll})
		base := overviewMetadataValue(t, full1, "index_sha256")
		if proof := attestDelivered(t, session, root, full1, false); !strings.Contains(proof, "model_attestation: pass") {
			t.Fatalf("initial all Attestation did not pass: %s", proof[:min(len(proof), 400)])
		}

		// 2. Passing scoped Attestation while full base is still reliable must NOT block empty delta.
		scoped1 := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeCode})
		if scopedProof := attestDeliveredScope(t, session, root, cognition.ScopeCode, scoped1, false); !strings.Contains(scopedProof, "model_attestation: pass") {
			t.Fatalf("scoped Attestation 1 did not pass: %s", scopedProof[:min(len(scopedProof), 400)])
		}
		passProbe(t, session, root)
		emptyDelta := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll, "delta_since": base})
		if overviewMetadataValue(t, emptyDelta, "delivery_mode") != overviewDeliveryDelta ||
			overviewMetadataValue(t, emptyDelta, "delta_object_count") != "0" {
			t.Fatalf("normal scoped pass wrongly broke empty delta: mode=%s fallback=%s\n%s",
				overviewMetadataValue(t, emptyDelta, "delivery_mode"),
				overviewMetadataValue(t, emptyDelta, "fallback_reason"),
				emptyDelta[:min(len(emptyDelta), 500)])
		}

		// 3. Revise one Code Entry, complete another passing scoped Attestation, then request 1-entry delta.
		reviseSources(t, session, root, revised, "pkg/mod000/file000.go")
		scoped2 := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeCode})
		if scopedProof := attestDeliveredScope(t, session, root, cognition.ScopeCode, scoped2, false); !strings.Contains(scopedProof, "model_attestation: pass") {
			t.Fatalf("scoped Attestation 2 did not pass: %s", scopedProof[:min(len(scopedProof), 400)])
		}
		passProbe(t, session, root)
		singleDelta := callVolumeTool(t, session, "aoci_overview", map[string]any{"scope": cognition.ScopeAll, "delta_since": base})
		if overviewMetadataValue(t, singleDelta, "delivery_mode") != overviewDeliveryDelta ||
			overviewMetadataValue(t, singleDelta, "delta_object_count") != "1" {
			t.Fatalf("normal scoped pass wrongly broke 1-entry delta: mode=%s fallback=%s\n%s",
				overviewMetadataValue(t, singleDelta, "delivery_mode"),
				overviewMetadataValue(t, singleDelta, "fallback_reason"),
				singleDelta[:min(len(singleDelta), 500)])
		}
		if deltaProof := attestDelivered(t, session, root, singleDelta, false); !strings.Contains(deltaProof, "model_attestation: pass") || !strings.Contains(deltaProof, "model_full_cognition_reliable: true") {
			t.Fatalf("1-entry delta Attestation did not pass: %s", deltaProof[:min(len(deltaProof), 400)])
		}
	})
}

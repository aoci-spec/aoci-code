package mcptools

import (
	"encoding/json"
	"fmt"
	"go/format"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/aoci-spec/aoci-code/internal/baseline"
	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/dbevidence"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

func buildSemanticRefreshRepo(t *testing.T, existing int) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".aoci"), 0o755); err != nil {
		t.Fatal(err)
	}

	var indexText strings.Builder
	indexText.WriteString("# AOCI test index\n===Sources " + filepath.ToSlash(root) + "/src/===\n")
	for number := 0; number < existing; number++ {
		name := fmt.Sprintf("file-%03d.txt", number)
		if err := os.WriteFile(
			filepath.Join(root, "src", name),
			[]byte(fmt.Sprintf("baseline %03d\n", number)),
			0o644,
		); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&indexText, "%s[X.Y.5.T]: F:test | R:- | A:- | S:-\n", name)
	}
	if err := os.WriteFile(
		filepath.Join(root, ".aoci", "index.txt"),
		[]byte(indexText.String()),
		0o644,
	); err != nil {
		t.Fatal(err)
	}

	cfg := legacyTestConfig()
	cfg.IndexPath = ".aoci/index.txt"
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	snapshot, warnings, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil || len(warnings) != 0 {
		t.Fatalf("snapshot: warnings=%v err=%v", warnings, err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	return root
}

func inspectRefreshFactsForTest(t *testing.T, root string) semanticChangeFacts {
	t.Helper()
	repository, fail := loadRepoCtx(root)
	if fail != nil {
		t.Fatal(fail.Msg)
	}
	facts, fail := inspectSemanticChanges(root, repository)
	if fail != nil {
		t.Fatal(fail.Msg)
	}
	return facts
}

func TestSemanticChangeCountDefaultThresholdMatrix(t *testing.T) {
	t.Run("29 modified", func(t *testing.T) {
		root := buildSemanticRefreshRepo(t, 30)
		for number := 0; number < 29; number++ {
			path := filepath.Join(root, "src", fmt.Sprintf("file-%03d.txt", number))
			if err := os.WriteFile(path, []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		facts := inspectRefreshFactsForTest(t, root)
		if facts.Count != 29 || facts.Threshold != 30 {
			t.Fatalf("facts = %+v", facts)
		}
	})

	t.Run("30 modified", func(t *testing.T) {
		root := buildSemanticRefreshRepo(t, 30)
		for number := 0; number < 30; number++ {
			path := filepath.Join(root, "src", fmt.Sprintf("file-%03d.txt", number))
			if err := os.WriteFile(path, []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		facts := inspectRefreshFactsForTest(t, root)
		if facts.Count != 30 || facts.SemanticStale != 30 {
			t.Fatalf("facts = %+v", facts)
		}
	})

	t.Run("30 new", func(t *testing.T) {
		root := buildSemanticRefreshRepo(t, 1)
		for number := 0; number < 30; number++ {
			path := filepath.Join(root, "src", fmt.Sprintf("new-%03d.txt", number))
			if err := os.WriteFile(path, []byte("new semantic file\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		facts := inspectRefreshFactsForTest(t, root)
		if facts.Count != 30 || facts.ActionableMissing != 30 {
			t.Fatalf("facts = %+v", facts)
		}
	})

	t.Run("20 modified plus 10 new", func(t *testing.T) {
		root := buildSemanticRefreshRepo(t, 20)
		for number := 0; number < 20; number++ {
			path := filepath.Join(root, "src", fmt.Sprintf("file-%03d.txt", number))
			if err := os.WriteFile(path, []byte("changed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		for number := 0; number < 10; number++ {
			path := filepath.Join(root, "src", fmt.Sprintf("new-%03d.txt", number))
			if err := os.WriteFile(path, []byte("new\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		facts := inspectRefreshFactsForTest(t, root)
		if facts.Count != 30 || facts.SemanticStale != 20 || facts.ActionableMissing != 10 {
			t.Fatalf("facts = %+v", facts)
		}
	})
}

func TestSemanticChangeCountDeduplicatesRestoresAndExcludes(t *testing.T) {
	root := buildSemanticRefreshRepo(t, 1)
	target := filepath.Join(root, "src", "file-000.txt")
	for edit := 0; edit < 30; edit++ {
		if err := os.WriteFile(target, []byte(fmt.Sprintf("edit %d\n", edit)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := inspectRefreshFactsForTest(t, root).Count; got != 1 {
		t.Fatalf("30 edits of one path counted as %d", got)
	}
	if err := os.WriteFile(target, []byte("baseline 000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := inspectRefreshFactsForTest(t, root).Count; got != 0 {
		t.Fatalf("restored Baseline path counted as %d", got)
	}

	for _, path := range []string{
		filepath.Join(root, "build", "generated.txt"),
		filepath.Join(root, ".aoci", "runtime.tmp"),
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("ignored\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got := inspectRefreshFactsForTest(t, root).Count; got != 0 {
		t.Fatalf("technical or runtime assets counted as %d", got)
	}
}

func TestSemanticChangeCountExcludesFormatOnly(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".aoci"), 0o755); err != nil {
		t.Fatal(err)
	}
	var indexText strings.Builder
	indexText.WriteString("# AOCI test index\n===Sources " + filepath.ToSlash(root) + "/src/===\n")
	formattedByPath := map[string][]byte{}
	for number := 0; number < 30; number++ {
		name := fmt.Sprintf("format-%03d.go", number)
		unformatted := []byte(fmt.Sprintf("package p\nfunc f%d(){println(%d)}\n", number, number))
		formatted, err := format.Source(unformatted)
		if err != nil {
			t.Fatal(err)
		}
		formattedByPath[name] = formatted
		if err := os.WriteFile(filepath.Join(root, "src", name), unformatted, 0o644); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&indexText, "%s[X.Y.5.T]: F:test | R:- | A:- | S:-\n", name)
	}
	if err := os.WriteFile(filepath.Join(root, ".aoci", "index.txt"), []byte(indexText.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := legacyTestConfig()
	cfg.IndexPath = ".aoci/index.txt"
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}
	snapshot, _, err := baseline.Snapshot(root, cfg.WalkOptions())
	if err != nil {
		t.Fatal(err)
	}
	if err := baseline.Save(root, baseline.NewBaseline(snapshot)); err != nil {
		t.Fatal(err)
	}
	for name, formatted := range formattedByPath {
		if err := os.WriteFile(filepath.Join(root, "src", name), formatted, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	facts := inspectRefreshFactsForTest(t, root)
	if facts.Count != 0 || facts.FormatOnly != 30 {
		t.Fatalf("facts = %+v", facts)
	}
}

func TestSemanticChangeCountCurationBoundaries(t *testing.T) {
	t.Run("pending curation counts", func(t *testing.T) {
		root := buildSemanticRefreshRepo(t, 1)
		if err := os.WriteFile(filepath.Join(root, "src", "empty.bin"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		facts := inspectRefreshFactsForTest(t, root)
		if facts.Count != 1 || facts.PendingCuration != 1 || facts.TechnicalSkipped != 0 {
			t.Fatalf("pending Curation facts = %+v", facts)
		}
	})

	t.Run("team curation exclusion does not count", func(t *testing.T) {
		root := buildSemanticRefreshRepo(t, 1)
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		cfg.CurationExclude = []string{"docs"}
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(root, "docs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(
			filepath.Join(root, "docs", "excluded.md"),
			[]byte("# excluded\n"),
			0o644,
		); err != nil {
			t.Fatal(err)
		}
		facts := inspectRefreshFactsForTest(t, root)
		if facts.Count != 0 || facts.CurationExcluded != 1 {
			t.Fatalf("Curation exclusion facts = %+v", facts)
		}
	})
}

func TestSemanticChangeCountExcludesLineEndingOnly(t *testing.T) {
	root := buildSemanticRefreshRepo(t, 30)
	for number := 0; number < 30; number++ {
		path := filepath.Join(root, "src", fmt.Sprintf("file-%03d.txt", number))
		content := fmt.Sprintf("baseline %03d\r\n", number)
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	facts := inspectRefreshFactsForTest(t, root)
	if facts.Count != 0 || facts.LineEndingOnly != 30 {
		t.Fatalf("line-ending-only facts = %+v", facts)
	}
}

func deliveredTestSession() (*cognitionRefreshSession, cognitionReceipt, semanticChangeFacts) {
	session := newCognitionRefreshSession()
	current := newCognitionReceipt("/repo", "v1", "index", cognitionScopeRepositoryFull)
	clean := semanticChangeFacts{
		Threshold:         30,
		PathSetSHA256:     strings.Repeat("0", 64),
		GovernanceAligned: true,
	}
	initial := session.evaluate(overviewIn{}, current, clean, nil, "")
	receipt := session.deliveredReceipt(current, "")
	session.markDeliveryAttempt(receipt)
	if initial.RefreshStatus != machinecontract.RefreshStatusReadyForOverview {
		panic("test setup did not establish initial cognition")
	}
	return session, current, clean
}

func TestRefreshSessionThresholdAndMergedReasons(t *testing.T) {
	session, current, clean := deliveredTestSession()
	below := clean
	below.Count = 29
	below.SemanticStale = 29
	below.GovernanceAligned = false
	below.GovernanceBlockerCount = 29
	assessment := session.evaluate(overviewIn{CheckOnly: true}, current, below, nil, "")
	if assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired {
		t.Fatalf("29 changes unexpectedly triggered refresh: %+v", assessment)
	}

	atThreshold := below
	atThreshold.Count = 30
	atThreshold.SemanticStale = 30
	atThreshold.GovernanceBlockerCount = 30
	assessment = session.evaluate(overviewIn{CheckOnly: true}, current, atThreshold, nil, "")
	if assessment.RefreshStatus != machinecontract.RefreshStatusDeferredUntilStable ||
		!containsRefreshReason(assessment.RefreshReasons, machinecontract.RefreshReasonSemanticThreshold) {
		t.Fatalf("threshold did not defer until stable: %+v", assessment)
	}

	stable := true
	hostReasons := []string{
		machinecontract.RefreshReasonContextCompaction,
		machinecontract.RefreshReasonPhaseTransition,
	}
	assessment = session.evaluate(
		overviewIn{CheckOnly: true, StableCheckpoint: &stable},
		current,
		atThreshold,
		hostReasons,
		"merged-1",
	)
	if assessment.RefreshStatus != machinecontract.RefreshStatusRequired ||
		len(assessment.RefreshReasons) != 3 {
		t.Fatalf("merged trigger did not require one maintenance: %+v", assessment)
	}

	assessment = session.evaluate(overviewIn{}, current, clean, nil, "")
	if assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview ||
		len(assessment.RefreshReasons) != 3 {
		t.Fatalf("aligned pending trigger not ready: %+v", assessment)
	}
	receipt := session.deliveredReceipt(current, "")
	session.markDeliveryAttempt(receipt)
	repeated := session.evaluate(overviewIn{}, current, clean, hostReasons, "merged-1")
	if repeated.RefreshStatus != machinecontract.RefreshStatusNotRequired {
		t.Fatalf("repeated merged event retransmitted: %+v", repeated)
	}
}

func TestRefreshSessionCustomThresholds(t *testing.T) {
	for _, current := range []struct {
		threshold int
		count     int
		want      string
	}{
		{threshold: 5, count: 5, want: machinecontract.RefreshStatusDeferredUntilStable},
		{threshold: 50, count: 49, want: machinecontract.RefreshStatusNotRequired},
	} {
		session, receipt, facts := deliveredTestSession()
		facts.Threshold = current.threshold
		facts.Count = current.count
		facts.SemanticStale = current.count
		facts.GovernanceAligned = false
		facts.GovernanceBlockerCount = current.count
		assessment := session.evaluate(overviewIn{CheckOnly: true}, receipt, facts, nil, "")
		if assessment.RefreshStatus != current.want {
			t.Fatalf("threshold=%d count=%d assessment=%+v", current.threshold, current.count, assessment)
		}
	}
}

func TestNormalizeRefreshInputRejectsHostContractViolations(t *testing.T) {
	tests := []overviewIn{
		{RefreshReasons: []string{machinecontract.RefreshReasonSemanticThreshold}, RefreshEventID: "host-cannot-declare"},
		{RefreshReasons: []string{machinecontract.RefreshReasonContextCompaction}},
		{RefreshReasons: []string{machinecontract.RefreshReasonPhaseTransition}, RefreshEventID: "bad\nevent"},
		{RefreshReasons: []string{machinecontract.RefreshReasonPhaseTransition}, RefreshEventID: "bad\x00event"},
	}
	for _, input := range tests {
		if _, _, fail := normalizeRefreshInput(input); fail == nil {
			t.Fatalf("invalid refresh input accepted: %+v", input)
		}
	}

	reasons, eventID, fail := normalizeRefreshInput(overviewIn{
		RefreshReasons: []string{
			machinecontract.RefreshReasonPhaseTransition,
			machinecontract.RefreshReasonContextCompaction,
			machinecontract.RefreshReasonPhaseTransition,
		},
		RefreshEventID: "merged-event",
	})
	if fail != nil || eventID != "merged-event" || len(reasons) != 2 {
		t.Fatalf("valid merged input = reasons=%v event=%q fail=%+v", reasons, eventID, fail)
	}
}

func TestLegacyInvalidOnlyDeclaresCompactionFromReliableReceipt(t *testing.T) {
	reasons, eventID, fail := normalizeRefreshInput(overviewIn{
		ModelState: cognitionStateInvalid,
	})
	if fail != nil || len(reasons) != 0 || eventID != "" {
		t.Fatalf("initial invalid assessment invented compaction: reasons=%v event=%q fail=%+v", reasons, eventID, fail)
	}

	uncertain := newCognitionReceipt("/repo", "v1", "index", cognitionScopeRepositoryFull)
	reasons, eventID, fail = normalizeRefreshInput(overviewIn{
		Receipt:    &uncertain,
		ModelState: cognitionStateInvalid,
	})
	if fail != nil || len(reasons) != 0 || eventID != "" {
		t.Fatalf("governance receipt invented compaction: reasons=%v event=%q fail=%+v", reasons, eventID, fail)
	}

	reliable := receiptWithState(uncertain, cognitionStateValid, true)
	reasons, eventID, fail = normalizeRefreshInput(overviewIn{
		Receipt:    &reliable,
		ModelState: cognitionStateInvalid,
	})
	if fail != nil || len(reasons) != 1 ||
		reasons[0] != machinecontract.RefreshReasonContextCompaction ||
		!strings.HasPrefix(eventID, "legacy-") {
		t.Fatalf("reliable legacy receipt did not declare compaction: reasons=%v event=%q fail=%+v", reasons, eventID, fail)
	}
}

func TestRefreshSessionCompactionAndPhaseTransition(t *testing.T) {
	t.Run("clean compaction once", func(t *testing.T) {
		session, current, clean := deliveredTestSession()
		reasons := []string{machinecontract.RefreshReasonContextCompaction}
		assessment := session.evaluate(overviewIn{}, current, clean, reasons, "compact-1")
		if assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview {
			t.Fatalf("clean compaction = %+v", assessment)
		}
		session.markDeliveryAttempt(session.deliveredReceipt(current, "compact-1"))
		repeated := session.evaluate(overviewIn{}, current, clean, reasons, "compact-1")
		if repeated.RefreshStatus != machinecontract.RefreshStatusNotRequired {
			t.Fatalf("duplicate compaction = %+v", repeated)
		}
	})

	t.Run("clean phase does not refresh", func(t *testing.T) {
		session, current, clean := deliveredTestSession()
		assessment := session.evaluate(
			overviewIn{},
			current,
			clean,
			[]string{machinecontract.RefreshReasonPhaseTransition},
			"phase-1",
		)
		if assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired {
			t.Fatalf("clean phase = %+v", assessment)
		}
	})

	t.Run("dirty phase waits for maintenance", func(t *testing.T) {
		session, current, clean := deliveredTestSession()
		dirty := clean
		dirty.Count = 1
		dirty.SemanticStale = 1
		dirty.GovernanceBlockerCount = 1
		dirty.GovernanceAligned = false
		stable := true
		assessment := session.evaluate(
			overviewIn{StableCheckpoint: &stable},
			current,
			dirty,
			[]string{machinecontract.RefreshReasonPhaseTransition},
			"phase-dirty",
		)
		if assessment.RefreshStatus != machinecontract.RefreshStatusRequired {
			t.Fatalf("dirty phase = %+v", assessment)
		}
	})
}

func TestRefreshSessionPartialAttestationConsumesEventWithoutGrantingReliability(t *testing.T) {
	session, current, clean := deliveredTestSession()
	reasons := []string{machinecontract.RefreshReasonContextCompaction}
	assessment := session.evaluate(overviewIn{}, current, clean, reasons, "compact-partial")
	if assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview {
		t.Fatalf("clean compaction = %+v", assessment)
	}
	delivered := session.deliveredReceipt(current, "compact-partial")
	session.recordAttestedDelivery(
		volumeDeliveryOwner{}, true,
		delivered,
		overviewAttestationResult{
			ReportProvided:        true,
			DeliveryIntegrity:     deliveryIntegrityConfirmed,
			ModelAttestation:      modelAttestationFail,
			CognitionAssimilation: cognitionAssimilationUncertain,
		},
		true,
	)

	repeated := session.evaluate(overviewIn{}, current, clean, reasons, "compact-partial")
	if repeated.RefreshStatus != machinecontract.RefreshStatusNotRequired ||
		repeated.State != cognitionStateUncertain ||
		repeated.Receipt.ModelFullReliable ||
		repeated.Receipt.RefreshGeneration != delivered.RefreshGeneration {
		t.Fatalf("partial Attestation did not consume one generation safely: %+v", repeated)
	}
}

func TestRefreshSessionDoesNotAdoptUnreliableReceiptAsValidIdentity(t *testing.T) {
	current := newCognitionReceipt("/repo", "v1", "index", cognitionScopeRepositoryFull)
	uncertain := receiptWithRefresh(
		receiptWithState(current, cognitionStateUncertain, false),
		3,
		"failed-refresh",
		nil,
	)
	clean := semanticChangeFacts{Threshold: 30, GovernanceAligned: true}
	session := newCognitionRefreshSession()
	assessment := session.evaluate(
		overviewIn{Receipt: &uncertain, ModelState: cognitionStateUncertain},
		current,
		clean,
		nil,
		"",
	)
	if !assessment.InitialCognition || assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview {
		t.Fatalf("unreliable receipt was adopted as established cognition: %+v", assessment)
	}
}

func TestRefreshReceiptSuppressesConsumedEventAfterSessionRestart(t *testing.T) {
	current := newCognitionReceipt("/repo", "v1", "index", cognitionScopeRepositoryFull)
	receipt := receiptWithRefresh(
		receiptWithState(current, cognitionStateValid, true),
		4,
		"compaction-before-restart",
		nil,
	)
	clean := semanticChangeFacts{
		Threshold:         30,
		PathSetSHA256:     strings.Repeat("0", 64),
		GovernanceAligned: true,
	}
	session := newCognitionRefreshSession()
	assessment := session.evaluate(
		overviewIn{Receipt: &receipt, ModelState: cognitionStateValid},
		current,
		clean,
		[]string{machinecontract.RefreshReasonContextCompaction},
		"compaction-before-restart",
	)
	if assessment.RefreshStatus != machinecontract.RefreshStatusNotRequired ||
		assessment.Receipt.RefreshGeneration != 4 {
		t.Fatalf("receipt did not preserve event idempotency: %+v", assessment)
	}
}

func TestMergedPendingEventReceiptIDIsDeterministic(t *testing.T) {
	left := newCognitionRefreshSession()
	left.pendingEvents["event-b"] = true
	left.pendingEvents["event-a"] = true
	right := newCognitionRefreshSession()
	right.pendingEvents["event-a"] = true
	right.pendingEvents["event-b"] = true
	if got, want := left.pendingEventReceiptID(), right.pendingEventReceiptID(); got == "" || got != want || !strings.HasPrefix(got, "merged-") {
		t.Fatalf("merged receipt ids differ: got=%q want=%q", got, want)
	}
}

func containsRefreshReason(values []string, wanted string) bool {
	position := sort.SearchStrings(values, wanted)
	return position < len(values) && values[position] == wanted
}

// invalid is an identity verdict, not a drift verdict. A session that delivered
// and attested keeps a reliable identity-matching receipt; when the working
// tree then defers a refresh, or governance falls out of alignment, the
// cognition is under drift — the contract describes that state, it does not
// demote it to no-cognition. This defaulted to invalid once: a host that had
// just passed a 10/10 attestation read cognition_state=invalid the moment its
// feature branch carried in-flight edits, which invites a pointless full
// redelivery instead of the maintain cycle the status field was pointing at.
func TestPendingRefreshKeepsReliableReceiptUncertainNotInvalid(t *testing.T) {
	session, current, clean := deliveredTestSession()

	dirty := clean
	dirty.Count = 30
	dirty.SemanticStale = 30
	dirty.GovernanceAligned = false
	dirty.GovernanceBlockerCount = 30
	deferred := session.evaluate(overviewIn{CheckOnly: true}, current, dirty, nil, "")
	if deferred.RefreshStatus != machinecontract.RefreshStatusDeferredUntilStable {
		t.Fatalf("setup did not defer: %+v", deferred)
	}
	if deferred.State != cognitionStateUncertain || deferred.Receipt.State != cognitionStateUncertain {
		t.Fatalf("identity-matching receipt under deferred refresh must be uncertain, got state=%q receipt=%q",
			deferred.State, deferred.Receipt.State)
	}

	stable := true
	required := session.evaluate(overviewIn{CheckOnly: true, StableCheckpoint: &stable}, current, dirty, nil, "")
	if required.RefreshStatus != machinecontract.RefreshStatusRequired {
		t.Fatalf("setup did not require refresh: %+v", required)
	}
	if required.State != cognitionStateUncertain {
		t.Fatalf("identity-matching receipt under required refresh must be uncertain, got %q", required.State)
	}

	// The contrast that keeps invalid meaningful: a receipt whose index no
	// longer matches is an identity break, and stays invalid.
	moved := newCognitionReceipt("/repo", "v1", "index-2", cognitionScopeRepositoryFull)
	broken := session.evaluate(overviewIn{CheckOnly: true}, moved, clean, nil, "")
	if broken.State != cognitionStateInvalid {
		t.Fatalf("an identity break must stay invalid, got %q", broken.State)
	}
}

func TestMultiBatchAuthoringApplyDefersRefreshUntilAlignedAndMatchesCheckOnly(t *testing.T) {
	t.Run("sequential_multi_batch", func(t *testing.T) {
		root := buildVolumeRepo(t, true, false)
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		const batchSize = 5
		if err := cfg.SetCognitionRefreshThreshold(batchSize); err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetCodeCognitionBatchEntries(batchSize); err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetCodeCognitionParallelBatches(1); err != nil {
			t.Fatal(err)
		}
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		totalFiles := batchSize * 2
		for i := 0; i < totalFiles; i++ {
			rel := fmt.Sprintf("item_%02d.go", i)
			writeVolumeTestFile(t, root, rel, fmt.Sprintf("package main\n\nfunc Item%02d() int { return %d }\n", i, i))
		}

		session := connectMCPClient(t, root)
		buildEntries := func(maintain volumeMaintainResult) []map[string]any {
			entries := make([]map[string]any, 0, len(maintain.Candidates))
			for _, candidate := range maintain.Candidates {
				name := filepath.Base(candidate.Path)
				entries = append(entries, map[string]any{
					"path":          candidate.Path,
					"source_sha256": candidate.SourceSHA256,
					"new_entry":     name + "[CD7S]: F:provide deterministic multi-batch test behavior | R:- | A:- | S:-",
				})
			}
			return entries
		}

		// Batch 1: Maintain observes >= cognition_refresh_threshold candidates and
		// records semantic_threshold in the session. Apply leaves governance unaligned.
		firstMaintainRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		var firstMaintain volumeMaintainResult
		if err := json.Unmarshal([]byte(firstMaintainRaw), &firstMaintain); err != nil {
			t.Fatal(err)
		}
		if len(firstMaintain.Candidates) != batchSize || firstMaintain.Batch.Remaining != batchSize {
			t.Fatalf("batch 1 unexpected size: candidates=%d remaining=%d", len(firstMaintain.Candidates), firstMaintain.Batch.Remaining)
		}
		firstApplyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"entries": buildEntries(firstMaintain),
		})
		var firstApply autoResult
		if err := json.Unmarshal([]byte(firstApplyRaw), &firstApply); err != nil {
			t.Fatal(err)
		}
		if firstApply.Status != autoStatusApplied || firstApply.Aligned || firstApply.Remaining != batchSize {
			t.Fatalf("batch 1 apply did not stay unaligned with remaining=%d: %#v", batchSize, firstApply)
		}
		if firstApply.RefreshStatus != machinecontract.RefreshStatusDeferredUntilStable {
			t.Fatalf("intermediate unaligned Apply must report %q, got %q (reasons=%v)",
				machinecontract.RefreshStatusDeferredUntilStable, firstApply.RefreshStatus, firstApply.RefreshReasons)
		}
		if !containsRefreshReason(firstApply.RefreshReasons, machinecontract.RefreshReasonSemanticThreshold) {
			t.Fatalf("intermediate unaligned Apply lost semantic_threshold reason: %v", firstApply.RefreshReasons)
		}

		// check_only at the exact same intermediate point shares the same decision.
		midCheckRaw := callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true})
		var midCheck struct {
			Assessment cognitionRefreshAssessment `json:"assessment"`
		}
		if err := json.Unmarshal([]byte(midCheckRaw), &midCheck); err != nil {
			t.Fatal(err)
		}
		if midCheck.Assessment.RefreshStatus != machinecontract.RefreshStatusDeferredUntilStable {
			t.Fatalf("intermediate check_only refresh_status=%q, want %q (parity with Apply)",
				midCheck.Assessment.RefreshStatus, machinecontract.RefreshStatusDeferredUntilStable)
		}

		// Batch 2: completes remaining authoring and aligns governance; Apply now
		// reports refresh_ready_for_overview.
		secondMaintainRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		var secondMaintain volumeMaintainResult
		if err := json.Unmarshal([]byte(secondMaintainRaw), &secondMaintain); err != nil {
			t.Fatal(err)
		}
		if len(secondMaintain.Candidates) != batchSize || secondMaintain.Batch.Remaining != 0 {
			t.Fatalf("batch 2 unexpected size: candidates=%d remaining=%d", len(secondMaintain.Candidates), secondMaintain.Batch.Remaining)
		}
		secondApplyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"entries": buildEntries(secondMaintain),
		})
		var secondApply autoResult
		if err := json.Unmarshal([]byte(secondApplyRaw), &secondApply); err != nil {
			t.Fatal(err)
		}
		if secondApply.Status != autoStatusApplied || !secondApply.Aligned || secondApply.Remaining != 0 {
			t.Fatalf("batch 2 apply did not align governance: %#v", secondApply)
		}
		if secondApply.RefreshStatus != machinecontract.RefreshStatusReadyForOverview {
			t.Fatalf("aligned Apply must report %q, got %q (reasons=%v)",
				machinecontract.RefreshStatusReadyForOverview, secondApply.RefreshStatus, secondApply.RefreshReasons)
		}
		if !containsRefreshReason(secondApply.RefreshReasons, machinecontract.RefreshReasonSemanticThreshold) {
			t.Fatalf("aligned Apply lost semantic_threshold reason: %v", secondApply.RefreshReasons)
		}

		// check_only after alignment agrees with the aligned Apply.
		finalCheckRaw := callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true})
		var finalCheck struct {
			Assessment cognitionRefreshAssessment `json:"assessment"`
		}
		if err := json.Unmarshal([]byte(finalCheckRaw), &finalCheck); err != nil {
			t.Fatal(err)
		}
		if finalCheck.Assessment.RefreshStatus != machinecontract.RefreshStatusReadyForOverview {
			t.Fatalf("aligned check_only refresh_status=%q, want %q",
				finalCheck.Assessment.RefreshStatus, machinecontract.RefreshStatusReadyForOverview)
		}
	})

	t.Run("parallel_sibling_wave", func(t *testing.T) {
		root := buildVolumeRepo(t, true, false)
		cfg, err := config.LoadBase(root)
		if err != nil {
			t.Fatal(err)
		}
		const batchSize = 5
		if err := cfg.SetCognitionRefreshThreshold(batchSize); err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetCodeCognitionBatchEntries(batchSize); err != nil {
			t.Fatal(err)
		}
		if err := cfg.SetCodeCognitionParallelBatches(2); err != nil {
			t.Fatal(err)
		}
		if err := config.Save(root, cfg); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < batchSize*2; i++ {
			rel := fmt.Sprintf("par_%02d.go", i)
			writeVolumeTestFile(t, root, rel, fmt.Sprintf("package main\n\nfunc Par%02d() int { return %d }\n", i, i))
		}
		session := connectMCPClient(t, root)
		buildEntries := func(maintain volumeMaintainResult) []map[string]any {
			entries := make([]map[string]any, 0, len(maintain.Candidates))
			for _, candidate := range maintain.Candidates {
				name := filepath.Base(candidate.Path)
				entries = append(entries, map[string]any{
					"path":          candidate.Path,
					"source_sha256": candidate.SourceSHA256,
					"new_entry":     name + "[CD7S]: F:provide deterministic parallel-batch test behavior | R:- | A:- | S:-",
				})
			}
			return entries
		}
		firstRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
		var first volumeMaintainResult
		if err := json.Unmarshal([]byte(firstRaw), &first); err != nil {
			t.Fatal(err)
		}
		if first.CodePlan == nil || len(first.CodePlan.Siblings) != 1 {
			t.Fatalf("expected 1 parallel sibling, got %#v", first.CodePlan)
		}
		siblingID := first.CodePlan.Siblings[0].BatchID
		firstApplyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"code_batch_id": first.CodePlan.BatchID,
			"entries":       buildEntries(first),
		})
		var firstApply autoResult
		if err := json.Unmarshal([]byte(firstApplyRaw), &firstApply); err != nil {
			t.Fatal(err)
		}
		// Remaining outside issued siblings is 0, yet governance is not aligned while sibling 2 is outstanding.
		if firstApply.Aligned || firstApply.Remaining != 0 || firstApply.RefreshStatus != machinecontract.RefreshStatusDeferredUntilStable {
			t.Fatalf("parallel intermediate Apply must stay unaligned and defer refresh: aligned=%v remaining=%d refresh=%q",
				firstApply.Aligned, firstApply.Remaining, firstApply.RefreshStatus)
		}
		secondRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{"batch_id": siblingID})
		var second volumeMaintainResult
		if err := json.Unmarshal([]byte(secondRaw), &second); err != nil {
			t.Fatal(err)
		}
		secondApplyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
			"code_batch_id": second.CodePlan.BatchID,
			"entries":       buildEntries(second),
		})
		var secondApply autoResult
		if err := json.Unmarshal([]byte(secondApplyRaw), &secondApply); err != nil {
			t.Fatal(err)
		}
		if !secondApply.Aligned || secondApply.RefreshStatus != machinecontract.RefreshStatusReadyForOverview {
			t.Fatalf("final parallel sibling Apply must align and report %q, got aligned=%v refresh=%q",
				machinecontract.RefreshStatusReadyForOverview, secondApply.Aligned, secondApply.RefreshStatus)
		}
	})
}

func TestPendingRefreshStatusSharedAcrossCheckOnlyAndApply(t *testing.T) {
	session, current, clean := deliveredTestSession()
	session.noteSemanticThreshold(10, 5)

	dirty := clean
	dirty.Count = 5
	dirty.SemanticStale = 5
	dirty.GovernanceAligned = false
	dirty.GovernanceBlockerCount = 5

	// Unaligned intermediate state with pending semantic work: Apply and check_only agree.
	_, applyUnaligned, reasonsUnaligned := session.autoRefreshOutcome(current, false, true)
	checkUnaligned := session.evaluate(overviewIn{CheckOnly: true}, current, dirty, nil, "")
	if applyUnaligned != machinecontract.RefreshStatusDeferredUntilStable ||
		checkUnaligned.RefreshStatus != machinecontract.RefreshStatusDeferredUntilStable ||
		!containsRefreshReason(reasonsUnaligned, machinecontract.RefreshReasonSemanticThreshold) {
		t.Fatalf("unaligned parity mismatch: apply=%q (%v) check_only=%q",
			applyUnaligned, reasonsUnaligned, checkUnaligned.RefreshStatus)
	}

	// Unaligned state with zero semantic work (e.g., orphan only): Apply and check_only agree on refresh_required.
	orphanOnly := clean
	orphanOnly.Orphan = 1
	orphanOnly.GovernanceAligned = false
	orphanOnly.GovernanceBlockerCount = 1
	_, applyOrphanOnly, _ := session.autoRefreshOutcome(current, false, false)
	checkOrphanOnly := session.evaluate(overviewIn{CheckOnly: true}, current, orphanOnly, nil, "")
	if applyOrphanOnly != machinecontract.RefreshStatusRequired ||
		checkOrphanOnly.RefreshStatus != machinecontract.RefreshStatusRequired {
		t.Fatalf("orphan-only parity mismatch: apply=%q check_only=%q",
			applyOrphanOnly, checkOrphanOnly.RefreshStatus)
	}

	// Explicit stable_checkpoint on dirty tree still requires refresh.
	stable := true
	checkStableDirty := session.evaluate(overviewIn{CheckOnly: true, StableCheckpoint: &stable}, current, dirty, nil, "")
	if checkStableDirty.RefreshStatus != machinecontract.RefreshStatusRequired {
		t.Fatalf("stable_checkpoint on dirty tree must remain %q, got %q",
			machinecontract.RefreshStatusRequired, checkStableDirty.RefreshStatus)
	}

	// Aligned state: Apply and check_only agree on refresh_ready_for_overview.
	_, applyAligned, reasonsAligned := session.autoRefreshOutcome(current, true, false)
	checkAligned := session.evaluate(overviewIn{CheckOnly: true}, current, clean, nil, "")
	if applyAligned != machinecontract.RefreshStatusReadyForOverview ||
		checkAligned.RefreshStatus != machinecontract.RefreshStatusReadyForOverview ||
		!containsRefreshReason(reasonsAligned, machinecontract.RefreshReasonSemanticThreshold) {
		t.Fatalf("aligned parity mismatch: apply=%q (%v) check_only=%q",
			applyAligned, reasonsAligned, checkAligned.RefreshStatus)
	}
}

func TestSemanticThresholdPreservedAcrossTransportSplitDatabaseBatches(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope string
	}{
		{name: "volumes_no_arg_maintain", scope: ""},
		{name: "explicit_database_maintain", scope: "database"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const tableCount = 5
			tables := make([]dbevidence.TableEvidence, 0, tableCount)
			for i := 0; i < tableCount; i++ {
				tables = append(tables, largeDatabaseEvidenceTable(fmt.Sprintf("split_%02d", i), 20))
			}
			root := databaseBudgetFixture(t, tables, machinecontract.MaintainTransportBudgetBytesMin, 0)
			cfg, err := config.LoadBase(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.SetCognitionRefreshThreshold(tableCount); err != nil {
				t.Fatal(err)
			}
			if err := config.Save(root, cfg); err != nil {
				t.Fatal(err)
			}

			session := connectMCPClient(t, root)
			args := map[string]any{}
			if tc.scope != "" {
				args["scope"] = tc.scope
			}

			rounds := 0
			var finalApply autoResult
			for {
				raw := callVolumeTool(t, session, "aoci_maintain", args)
				var batchID string
				var refs []string
				var cands []struct{ ref, cid string }
				if tc.scope == "" {
					var m volumeMaintainResult
					if err := json.Unmarshal([]byte(raw), &m); err != nil {
						t.Fatal(err)
					}
					if m.Aligned {
						break
					}
					if m.DatabasePlan == nil || len(m.Candidates) == 0 {
						t.Fatalf("round %d: expected Database candidates, got %#v", rounds+1, m)
					}
					batchID = m.DatabasePlan.BatchID
					for _, c := range m.Candidates {
						refs = append(refs, c.ObjectRef)
						cands = append(cands, struct{ ref, cid string }{c.ObjectRef, c.CandidateID})
					}
				} else {
					var m databaseMaintainResult
					if err := json.Unmarshal([]byte(raw), &m); err != nil {
						t.Fatal(err)
					}
					if m.Aligned {
						break
					}
					if m.Plan == nil || len(m.Plan.Candidates) == 0 {
						t.Fatalf("round %d: expected Database plan, got %#v", rounds+1, m)
					}
					batchID = m.Plan.BatchID
					for _, c := range m.Plan.Candidates {
						refs = append(refs, c.ObjectRef)
						cands = append(cands, struct{ ref, cid string }{c.ObjectRef, c.CandidateID})
					}
				}
				rounds++
				if rounds == 1 && len(refs) >= tableCount {
					t.Fatalf("fixture did not split %d tables under 16 KiB budget: round 1 had %d", tableCount, len(refs))
				}
				entries := make([]map[string]any, 0, len(cands))
				for _, c := range cands {
					entries = append(entries, map[string]any{
						"object_ref":   c.ref,
						"candidate_id": c.cid,
						"new_entry":    authoredEntryForTable(c.ref),
					})
				}
				applyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
					"batch_id": batchID,
					"entries":  entries,
				})
				var applied autoResult
				if err := json.Unmarshal([]byte(applyRaw), &applied); err != nil {
					t.Fatal(err)
				}
				if applied.Status != autoStatusApplied {
					t.Fatalf("round %d apply failed: %#v", rounds, applied)
				}
				if !applied.Aligned {
					if applied.RefreshStatus != machinecontract.RefreshStatusDeferredUntilStable ||
						!containsRefreshReason(applied.RefreshReasons, machinecontract.RefreshReasonSemanticThreshold) {
						t.Fatalf("round %d intermediate Apply lost semantic_threshold: status=%q reasons=%v",
							rounds, applied.RefreshStatus, applied.RefreshReasons)
					}
				} else {
					finalApply = applied
					break
				}
			}
			if rounds < 2 {
				t.Fatalf("expected multi-batch split, completed in %d round(s)", rounds)
			}
			if !finalApply.Aligned || finalApply.RefreshStatus != machinecontract.RefreshStatusReadyForOverview ||
				!containsRefreshReason(finalApply.RefreshReasons, machinecontract.RefreshReasonSemanticThreshold) {
				t.Fatalf("final aligned Apply lost semantic_threshold: aligned=%v status=%q reasons=%v",
					finalApply.Aligned, finalApply.RefreshStatus, finalApply.RefreshReasons)
			}
		})
	}
}

func TestApplyWithOnlyOrphanRemainingMatchesCheckOnlyRefreshRequired(t *testing.T) {
	for _, reason := range []string{
		machinecontract.RefreshReasonPhaseTransition,
		machinecontract.RefreshReasonContextCompaction,
	} {
		t.Run(reason, func(t *testing.T) {
			root := buildVolumeRepo(t, true, false)
			// Add a second aligned file so we can modify main.go and delete extra.go.
			writeVolumeTestFile(t, root, "extra.go", "package main\n\nfunc Extra() {}\n")
			session := connectMCPClient(t, root)
			initMaintainRaw := callVolumeTool(t, session, "aoci_maintain", map[string]any{})
			var initMaintain volumeMaintainResult
			if err := json.Unmarshal([]byte(initMaintainRaw), &initMaintain); err != nil {
				t.Fatal(err)
			}
			if len(initMaintain.Candidates) != 1 || initMaintain.Candidates[0].Path != "extra.go" {
				t.Fatalf("unexpected setup maintain: %#v", initMaintain.Candidates)
			}
			initApplyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
				"entries": []map[string]any{{
					"path":          "extra.go",
					"source_sha256": initMaintain.Candidates[0].SourceSHA256,
					"new_entry":     "extra.go[CD7S]: F:hold secondary test helper | R:- | A:- | S:-",
				}},
			})
			var initApply autoResult
			if err := json.Unmarshal([]byte(initApplyRaw), &initApply); err != nil || !initApply.Aligned {
				t.Fatalf("setup did not align: %s err=%v", initApplyRaw, err)
			}

			// Modify main.go (stale) and delete extra.go (orphan), then declare the host reason.
			writeVolumeTestFile(t, root, "main.go", "package main\n\nfunc main() { println(\"updated\") }\n")
			if err := os.Remove(filepath.Join(root, "extra.go")); err != nil {
				t.Fatal(err)
			}
			_ = callVolumeTool(t, session, "aoci_overview", map[string]any{
				"check_only":       true,
				"refresh_reasons":  []string{reason},
				"refresh_event_id": "evt-" + reason,
			})

			// Apply only main.go's updated Entry, leaving extra.go as an orphan.
			mainSHA := volumeSourceSHA(t, root, "main.go")
			applyRaw := callVolumeTool(t, session, "aoci_update_entry", map[string]any{
				"entries": []map[string]any{{
					"path":          "main.go",
					"source_sha256": mainSHA,
					"new_entry":     "main.go[CD9S]: F:run the updated fixture | R:aoci.meta.txt | A:main | S:Keep execution deterministic",
				}},
			})
			var applied autoResult
			if err := json.Unmarshal([]byte(applyRaw), &applied); err != nil {
				t.Fatal(err)
			}
			if applied.Status != autoStatusApplied || applied.Aligned || applied.Remaining != 1 {
				t.Fatalf("expected unaligned Apply with remaining=1 orphan, got %#v", applied)
			}

			checkRaw := callVolumeTool(t, session, "aoci_overview", map[string]any{"check_only": true})
			var check struct {
				Assessment cognitionRefreshAssessment `json:"assessment"`
			}
			if err := json.Unmarshal([]byte(checkRaw), &check); err != nil {
				t.Fatal(err)
			}
			if check.Assessment.Semantic.Count != 0 || check.Assessment.RefreshStatus != machinecontract.RefreshStatusRequired {
				t.Fatalf("check_only expected semantic_change_count=0 and %q, got count=%d status=%q",
					machinecontract.RefreshStatusRequired, check.Assessment.Semantic.Count, check.Assessment.RefreshStatus)
			}
			if applied.RefreshStatus != check.Assessment.RefreshStatus {
				t.Fatalf("Apply refresh_status=%q diverged from check_only=%q (reasons=%v, semantic_count=%d)",
					applied.RefreshStatus, check.Assessment.RefreshStatus, applied.RefreshReasons, check.Assessment.Semantic.Count)
			}
		})
	}
}

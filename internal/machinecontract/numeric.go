// Package machinecontract owns stable numeric limits shared by deterministic
// validation and model-visible contracts.
package machinecontract

import "fmt"

const (
	SQuotaHighMinC  = 8
	SQuotaHighMaxC  = 9
	SQuotaHighRunes = 600
	SQuotaMidMinC   = 4
	SQuotaMidMaxC   = 7
	SQuotaMidRunes  = 200
	SQuotaLowMinC   = 1
	SQuotaLowMaxC   = 3
	SQuotaLowRunes  = 50

	// Object FRAS v2 density limits apply only to Volumes v1 objects and new
	// candidates. Legacy v1 Entries remain fully compatible. These values are
	// the single machine authority consumed by deterministic validation and
	// rendered documentation; validators never truncate or rewrite semantics.
	ObjectFRASV2FMaxRunes = 160
	ObjectFRASV2RMaxRunes = 360
	ObjectFRASV2RMaxItems = 8
	ObjectFRASV2AMaxRunes = 400
	ObjectFRASV2AMaxItems = 6

	// ObjectFRASV2LoadMax* are the fixed, config-independent structural load
	// ceilings for Volumes v1 object parsing (cognition.Load, BuildProjectedSet,
	// ValidateProjectedObjectVolume). Loading never reads .aoci/config.json or
	// desired cognition_budget settings. Custom v2 policy bands are also bounded
	// by these constants so any legally written v2 Entry remains loadable after
	// any later budget change, while S retains Meta #S quota (LimitForC) as a
	// lower bound so any legally written v0.2.0 Entry with an arbitrary positive
	// Meta #S quota always loads too.
	ObjectFRASV2LoadMaxFRunes = 4096
	ObjectFRASV2LoadMaxRRunes = 4096
	ObjectFRASV2LoadMaxSRunes = 4096

	HeaderRequestMaxBytes   = 4 << 20
	HeaderTextMaxBytes      = 512 << 10
	EntriesRequestMaxBytes  = 16 << 20
	EntriesBatchMaxItems    = 200
	CurationRequestMaxBytes = 8 << 20
	CurationBatchMaxItems   = 200

	// CognitionRefreshThresholdDefault is the team-policy default used when a
	// repository predates the long-running cognition refresh contract. The
	// bounds reject zero (which would refresh forever) and impractically large
	// values while still covering very large repositories.
	CognitionRefreshThresholdDefault = 30
	CognitionRefreshThresholdMin     = 1
	CognitionRefreshThresholdMax     = 100000

	// Overview delivery is transport framing only. These values do not enter
	// Index, Baseline, Managed Scope, cognition-budget, or semantic identity.
	OverviewChunkTokensDefault = 7000
	OverviewChunkTokensMin     = 4000
	OverviewChunkTokensMax     = 24000
	// The Root overview a model authors is two single lines: what the project
	// is, and the invariants that hold across it. The second is as long as
	// the longest S field.
	RootOverviewProjectMaxChars    = 200
	RootOverviewInvariantsMaxChars = 600
	// OverviewDeltaMaxSharePercent bounds an incremental delivery (L5): past
	// this share of the current objects the complete body costs little more
	// and proves more, so the request answers the complete scope.
	OverviewDeltaMaxSharePercent = 50

	// Code Cognition authoring batches: how many candidates one Maintain asks
	// the model to author in a single aoci_update_entry call. The ceiling is
	// the wire maximum a call may carry (EntriesBatchMaxItems); the default is
	// the upper bound of one batch; the transport budget below decides how
	// many candidates actually fit, so a create-only batch carries more than a
	// batch of long existing Entries. A team raises it through configuration
	// when its host and model can carry more.
	CodeCognitionBatchEntriesDefault = 50
	CodeCognitionBatchEntriesMin     = 1
	CodeCognitionBatchEntriesMax     = EntriesBatchMaxItems

	// CodeCognitionParallelBatches is how many current Code batches one
	// logical plan may have outstanding at once (L4), for work one batch
	// cannot hold: work that fits one batch is always the single current
	// batch. Absent is 3, the first-build default of 2026-11-19; 1 is one
	// batch per Maintain; the wire ceiling is 4. Team-owned like the batch
	// size and outside every identity.
	CodeCognitionParallelBatchesDefault = 3
	CodeCognitionParallelBatchesMin     = 1
	CodeCognitionParallelBatchesMax     = 4

	// CodeCognitionBatchSourceLines bounds the source lines one Code batch
	// asks a model to read. The transport budget sizes the response, not the
	// reading: a batch that fits 24 KiB named two ten-thousand-line files. On
	// five real trees (631 to 13,784 files) the median batch reads 4,000 to
	// 8,500 lines and the largest 28,000 to 153,000; this bound removes those
	// and adds 0 to 19 percent of first-build rounds. A machine constant, in
	// no identity: the plan hashes every target, the batch only cuts it.
	CodeCognitionBatchSourceLines = 20000

	// MaintainTransportBudgetBytes bounds the bytes of one Maintain response:
	// the current Code batch is cut where the next candidate would push the
	// response past it, after the fixed part (authoring_meta, instructions,
	// bounded governance, identities) is reserved. Sized under the smallest
	// common host tool-result window (Codex truncates near 10000 tokens; this
	// JSON runs about 3.4 bytes per token) with margin. Team-owned; zero in
	// configuration means this default.
	MaintainTransportBudgetBytesDefault = 24 << 10
	MaintainTransportBudgetBytesMin     = 16 << 10
	MaintainTransportBudgetBytesMax     = 192 << 10

	// Claude Code delivers a tool result inline up to about 50 KB (measured on
	// the real host, v0.1.0-rc10), so a repository initialized for that host
	// starts with a larger Maintain budget and Overview chunk than the
	// defaults sized for Codex. init writes these into the team configuration
	// only when the fields are unset; a mixed-host team lowers them.
	MaintainTransportBudgetBytesClaudeCode = 40 << 10
	OverviewChunkTokensClaudeCode          = 12000

	// Antigravity spills large MCP tool responses to a per-call file whose
	// read_file tool reads up to 46,080 bytes per call. A 12,000-token chunk
	// (~36,000 body bytes plus JSON receipt and section_ordinals) fits in one
	// read_file call with margin while keeping Overview chains compact.
	OverviewChunkTokensAntigravity = 12000

	// MaintainTransportListLimit bounds Maintain's advisory enumerations
	// and the alignment findings of an unaligned ordinary Volumes Apply.
	// The response keeps a leading sample and the complete count. Verify
	// and Check keep reporting every item.
	MaintainTransportListLimit = 20

	// Database Cognition batches are bounded by object count and the exact
	// canonical Evidence bytes delivered to the model. The planner never
	// truncates Evidence or predicts model tokens; a single oversized table is
	// returned alone so the host can make an explicit decision with full facts.
	// The byte default is the operative gate under real table sizes: at a
	// few KB per canonical table it keeps a batch inside a host window while
	// narrow tables still reach the object count.
	DatabaseCognitionBatchObjectsDefault       = 20
	DatabaseCognitionBatchObjectsMin           = 1
	DatabaseCognitionBatchObjectsMax           = 200
	DatabaseCognitionBatchEvidenceBytesDefault = 64 << 10
	DatabaseCognitionBatchEvidenceBytesMin     = 32 << 10
	DatabaseCognitionBatchEvidenceBytesMax     = 16 << 20

	// HighImportanceMinC is the lowest C Importance at which an Entry without
	// S is a review signal rather than an ordinary outcome. The S coverage
	// report, the operator hint, and the optimization selector all read this
	// one value so they can never disagree about what "high importance" means.
	HighImportanceMinC = 7
	// HighImportanceSAbsentHintPercent is the share of high-importance Entries
	// carrying S:- above which Verify and Check tell the operator to run one
	// cognition_optimization pass. It is a hint threshold, never a gate: a
	// repository authored by a model that looked and found nothing stays green.
	HighImportanceSAbsentHintPercent = 25
)

// FRASV2Limits is the immutable density contract for new cognition objects.
type FRASV2Limits struct {
	FMaxRunes int
	RMaxRunes int
	RMaxItems int
	AMaxRunes int
	AMaxItems int
}

func ObjectFRASV2Limits() FRASV2Limits {
	return FRASV2Limits{
		FMaxRunes: ObjectFRASV2FMaxRunes,
		RMaxRunes: ObjectFRASV2RMaxRunes,
		RMaxItems: ObjectFRASV2RMaxItems,
		AMaxRunes: ObjectFRASV2AMaxRunes,
		AMaxItems: ObjectFRASV2AMaxItems,
	}
}

// SQuotaBand is one default importance range and its S-field rune limit.
type SQuotaBand struct {
	MinC     int
	MaxC     int
	MaxRunes int
}

// DefaultSQuotaBands returns the canonical bands in descending importance
// order. The returned slice is new, so callers cannot mutate package state.
func DefaultSQuotaBands() []SQuotaBand {
	return []SQuotaBand{
		{MinC: SQuotaHighMinC, MaxC: SQuotaHighMaxC, MaxRunes: SQuotaHighRunes},
		{MinC: SQuotaMidMinC, MaxC: SQuotaMidMaxC, MaxRunes: SQuotaMidRunes},
		{MinC: SQuotaLowMinC, MaxC: SQuotaLowMaxC, MaxRunes: SQuotaLowRunes},
	}
}

// DefaultSQuotaForC returns the fallback S-field limit for an importance value.
func DefaultSQuotaForC(importance int) int {
	switch {
	case importance >= SQuotaHighMinC:
		return SQuotaHighRunes
	case importance >= SQuotaMidMinC:
		return SQuotaMidRunes
	default:
		return SQuotaLowRunes
	}
}

// NumericTextValues contains derived values accepted by text/template assets.
// Human-readable sizes and quota clauses are formatted from the machine values.
type NumericTextValues struct {
	CurationMaxBodyBytes   int
	CurationMaxBodyHuman   string
	CurationMaxDecisions   int
	EntriesMaxBodyBytes    int
	EntriesMaxBodyHuman    string
	EntriesMaxEntries      int
	HeaderMaxBodyBytes     int
	HeaderMaxBodyHuman     string
	HeaderMaxHeaderBytes   int
	HeaderMaxHeaderHuman   string
	SQuotaDefaultCompact   string
	SQuotaDefaultExample   string
	SQuotaDefaultSpaced    string
	SQuotaDefaultWithUnits string
}

// NumericText returns all model-visible numeric substitutions from the
// canonical machine values.
func NumericText() NumericTextValues {
	return NumericTextValues{
		CurationMaxBodyBytes:   CurationRequestMaxBytes,
		CurationMaxBodyHuman:   IECBytes(CurationRequestMaxBytes),
		CurationMaxDecisions:   CurationBatchMaxItems,
		EntriesMaxBodyBytes:    EntriesRequestMaxBytes,
		EntriesMaxBodyHuman:    IECBytes(EntriesRequestMaxBytes),
		EntriesMaxEntries:      EntriesBatchMaxItems,
		HeaderMaxBodyBytes:     HeaderRequestMaxBytes,
		HeaderMaxBodyHuman:     IECBytes(HeaderRequestMaxBytes),
		HeaderMaxHeaderBytes:   HeaderTextMaxBytes,
		HeaderMaxHeaderHuman:   IECBytes(HeaderTextMaxBytes),
		SQuotaDefaultCompact:   formatSQuota("", " "),
		SQuotaDefaultExample:   formatSQuotaBand(DefaultSQuotaBands()[0], ""),
		SQuotaDefaultSpaced:    formatSQuota(" 字", " / "),
		SQuotaDefaultWithUnits: formatSQuota("字", " / "),
	}
}

// IECBytes formats exact KiB and MiB values used by public contracts.
func IECBytes(value int) string {
	const (
		kib = 1 << 10
		mib = 1 << 20
	)

	switch {
	case value > 0 && value%mib == 0:
		return fmt.Sprintf("%d MiB", value/mib)
	case value > 0 && value%kib == 0:
		return fmt.Sprintf("%d KiB", value/kib)
	default:
		return fmt.Sprintf("%d bytes", value)
	}
}

func formatSQuota(unit, separator string) string {
	bands := DefaultSQuotaBands()
	result := ""
	for position, band := range bands {
		if position > 0 {
			result += separator
		}
		result += formatSQuotaBand(band, unit)
	}
	return result
}

func formatSQuotaBand(band SQuotaBand, unit string) string {
	return fmt.Sprintf(
		"C%d-%d≤%d%s",
		band.MaxC,
		band.MinC,
		band.MaxRunes,
		unit,
	)
}

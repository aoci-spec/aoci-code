package engine

import (
	"testing"

	"github.com/aoci-spec/aoci-code/internal/config"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
	"github.com/aoci-spec/aoci-code/internal/managedscope"
)

// C13 & C14: engine.Governance must project typed CodeDriftStatus and
// CodeDriftStatusReason for both evaluated and blocker-stopped repositories.
func TestGovernanceProjectsTypedCodeDriftStatusAndReason(t *testing.T) {
	root := volumesFixture(t)
	repo, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	gov, err := repo.Governance()
	if err != nil {
		t.Fatal(err)
	}
	if gov.CodeDriftStatus != machinecontract.CodeDriftStatusEvaluated || gov.CodeDriftStatusReason != "" {
		t.Fatalf("C13: aligned repository expected evaluated with empty reason, got status=%q reason=%q",
			gov.CodeDriftStatus, gov.CodeDriftStatusReason)
	}

	cfg, err := config.LoadBase(root)
	if err != nil {
		t.Fatal(err)
	}
	policy := managedscope.DefaultPolicy(machinecontract.ScopeProfileProduction)
	cfg.ManagedScope = &policy
	if err := config.Save(root, cfg); err != nil {
		t.Fatal(err)
	}

	repoBlocked, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := repoBlocked.Governance()
	if err != nil {
		t.Fatal(err)
	}
	if blocked.CodeDriftStatus != machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker {
		t.Fatalf("C13: blocked repository expected status=%q, got %q",
			machinecontract.CodeDriftStatusNotEvaluatedDueToBlocker, blocked.CodeDriftStatus)
	}
	if blocked.CodeDriftStatusReason != machinecontract.CodeDriftReasonScopeChangeRequired {
		t.Fatalf("C14: blocked repository expected reason=%q, got %q",
			machinecontract.CodeDriftReasonScopeChangeRequired, blocked.CodeDriftStatusReason)
	}
}

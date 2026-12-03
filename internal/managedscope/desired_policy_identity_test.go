package managedscope

import (
	"testing"

	"github.com/aoci-spec/aoci-code/internal/fs"
	"github.com/aoci-spec/aoci-code/internal/machinecontract"
)

// Kills N45: DesiredPolicyIdentity must incorporate CurationExclude paths so
// doctor's lightweight policy check matches Build's recorded policy identity.
func TestDesiredPolicyIdentityIncludesCurationExclusions(t *testing.T) {
	policy := DefaultPolicy(machinecontract.ScopeProfileProduction)
	walkOpts := fs.WalkOptions{}

	idWithout, err := DesiredPolicyIdentity(policy, BuildOptions{WalkOptions: walkOpts})
	if err != nil {
		t.Fatal(err)
	}
	idWith, err := DesiredPolicyIdentity(policy, BuildOptions{
		WalkOptions:     walkOpts,
		CurationExclude: []string{"pkg/generated.go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if idWithout == "" || idWith == "" || idWithout == idWith {
		t.Fatalf("N45: DesiredPolicyIdentity must change when CurationExclude is present: without=%q with=%q", idWithout, idWith)
	}
}

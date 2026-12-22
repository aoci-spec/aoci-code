package mcptools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoci-spec/aoci-code/textassets"
)

func TestLocaleLeaseRestoresPreviousLocaleAndSuspendsAcrossBlockingIO(t *testing.T) {
	orig := textassets.ActiveLocale()
	t.Cleanup(func() { _ = textassets.SetActiveLocale(orig) })
	if err := textassets.SetActiveLocale("en-US"); err != nil {
		t.Fatal(err)
	}

	release, err := mcpLocaleLease.acquire(context.Background(), "zh-CN")
	if err != nil {
		t.Fatalf("acquire zh-CN failed: %v", err)
	}
	if textassets.ActiveLocale() != "zh-CN" {
		t.Fatalf("ActiveLocale=%q, want zh-CN", textassets.ActiveLocale())
	}

	handle := &activeLocaleLeaseHandle{locale: "zh-CN", release: release}
	defer handle.releaseIfHeld()
	ctx := context.WithValue(context.Background(), localeLeaseCtxKey{}, handle)

	// While suspended (simulating blocking session.Elicit), a cross-Locale call
	// must run without deadlocking.
	nestedOK := runWithoutLocaleLease(ctx, func() bool {
		ctxTimeout, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		innerRel, innerErr := mcpLocaleLease.acquire(ctxTimeout, "en-US")
		if innerErr != nil {
			t.Errorf("nested en-US acquire deadlocked/failed during suspended lease: %v", innerErr)
			return false
		}
		defer innerRel()
		return textassets.ActiveLocale() == "en-US"
	})
	if !nestedOK {
		t.Fatal("nested cross-Locale call did not observe en-US while outer lease was suspended")
	}
	if textassets.ActiveLocale() != "zh-CN" {
		t.Fatalf("ActiveLocale after resume=%q, want zh-CN", textassets.ActiveLocale())
	}
	handle.releaseIfHeld()
	if textassets.ActiveLocale() != "en-US" {
		t.Fatalf("ActiveLocale after full release=%q, want restored en-US", textassets.ActiveLocale())
	}
}

func TestResolveActiveBatchRecoveryKeyFindsHashedGenerationReceipt(t *testing.T) {
	root := t.TempDir()
	baseKey := strings.Repeat("a", 64)
	digest := sha256.Sum256([]byte("cognition-volume-entries-generation/v1\x00" + baseKey + "\x001"))
	genKey := hex.EncodeToString(digest[:])

	preSHA := strings.Repeat("1", 64)
	postSHA := strings.Repeat("2", 64)
	rec := atomicBatchRecovery{
		Version:         2,
		BatchKey:        genKey,
		PreIndexSHA256:  preSHA,
		PostIndexSHA256: postSHA,
		Assets: []atomicBatchRecoveryAsset{
			{VolumeID: "code", Path: "aoci.code.txt", PreSHA256: preSHA, PostSHA256: postSHA},
		},
	}
	if err := saveAtomicBatchRecovery(root, rec); err != nil {
		t.Fatalf("saveAtomicBatchRecovery failed: %v", err)
	}
	foundKey, foundRec, err := resolveActiveBatchRecoveryKey(root, baseKey)
	if err != nil {
		t.Fatalf("resolveActiveBatchRecoveryKey failed: %v", err)
	}
	if foundKey != genKey || foundRec == nil || foundRec.BatchKey != genKey {
		t.Fatalf("got key=%q rec=%+v, want %q", foundKey, foundRec, genKey)
	}
	// Verify file path actually matches hashed key and not literal -g1.
	if _, err := os.Stat(filepath.Join(root, ".aoci", "transactions", "entries-"+genKey+".json")); err != nil {
		t.Fatalf("expected hashed receipt file: %v", err)
	}
}

func TestRenderOverviewCapacityStopHandlesNilCapacityWithoutPanic(t *testing.T) {
	out := renderOverviewCapacityStop(capacityStopView{
		Root:              "/repo",
		MCPServiceVersion: "0.2.5",
		LayoutMode:        "volumes-v1",
		RequestedScope:    "all",
		EffectiveScope:    "all",
		Capacity:          nil,
	})
	if !strings.Contains(out, "delivery_mode: capacity_stop") {
		t.Fatalf("unexpected capacity stop rendering: %q", out)
	}
}

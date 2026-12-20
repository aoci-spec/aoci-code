package cognition

import "testing"

func TestParseDatabaseVolumeAcceptsEscapedAndDigitLeadingIdentifiers(t *testing.T) {
	raw := []byte("#AOCI-DATABASE-VOLUME: 1\n\n" +
		"===/database://pg/2026_sales/===\n" +
		"order%20items[DS7S]: F:Stores customer order line items | R:- | A:- | S:Composite key on order_id and line_no\n" +
		"123_audit[DS5T]: F:Records numeric-prefix audit rows | R:- | A:- | S:Append-only\n")

	objects, findings := parseDatabaseVolume(raw, frasValidationLimits{forLoad: true})
	if len(findings) != 0 {
		t.Fatalf("expected zero findings for valid escaped/digit-leading DB identifiers, got: %+v", findings)
	}
	if len(objects) != 2 {
		t.Fatalf("expected 2 parsed database objects, got %d", len(objects))
	}
	wantRefs := []string{
		"database://pg/2026_sales/order%20items",
		"database://pg/2026_sales/123_audit",
	}
	for i, want := range wantRefs {
		if objects[i].CanonicalRef != want {
			t.Fatalf("object[%d].CanonicalRef = %q, want %q", i, objects[i].CanonicalRef, want)
		}
		if !IsCanonicalDatabaseRef(objects[i].CanonicalRef) {
			t.Fatalf("IsCanonicalDatabaseRef(%q) = false, want true", objects[i].CanonicalRef)
		}
	}
}

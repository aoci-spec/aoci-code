package dbevidence

import "testing"

func TestSourceErrorDisplayObjectAndError(t *testing.T) {
	plain := &SourceError{Code: "unsupported_catalog_feature", SourceID: "app", Op: "catalog_query"}
	if plain.DisplayObject() != "" {
		t.Fatalf("empty DisplayObject = %q, want empty", plain.DisplayObject())
	}
	if plain.Error() != "database source app: unsupported_catalog_feature (catalog_query)" {
		t.Fatalf("Error() = %q", plain.Error())
	}

	named := &SourceError{Code: "unsupported_catalog_feature", SourceID: "app", Op: "indexes"}
	named.SetObjectName(CatalogObjectName{Namespace: "sales.region", Table: "orders", Member: "ix)\nkey"})
	if got := named.DisplayObject(); got != `"sales.region".orders ("ix)\nkey")` {
		t.Fatalf("named DisplayObject = %q", got)
	}

	raw := &SourceError{Code: "unsupported_catalog_feature", SourceID: "app", Op: "sqlite"}
	raw.SetRawObject("")
	if got := raw.DisplayObject(); got != `""` {
		t.Fatalf("empty known raw DisplayObject = %q, want %q", got, `""`)
	}
}

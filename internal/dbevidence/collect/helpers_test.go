package collect

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

func stringPointer(value string) *string { return &value }

func decodeStrict(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		return fmt.Errorf("trailing JSON value")
	} else if !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing JSON content: %w", err)
	}
	return nil
}

func TestOrderedCatalogColumnsUseOrdinalsNotReturnOrder(t *testing.T) {
	got := orderedColumns(map[int]string{3: "third", 1: "first", 2: "second"})
	if strings.Join(got, ",") != "first,second,third" {
		t.Fatalf("catalog order leaked into evidence: %v", got)
	}
}

package model

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestOptionalParentIDUnmarshal(t *testing.T) {
	type payload struct {
		ParentID OptionalParentID `json:"parent_id"`
	}

	var omitted payload
	if err := json.Unmarshal([]byte(`{}`), &omitted); err != nil {
		t.Fatal(err)
	}
	if omitted.ParentID.Set || omitted.ParentID.Value != nil {
		t.Fatalf("expected Set=false Value=nil, got %+v", omitted.ParentID)
	}

	var explicitNull payload
	if err := json.Unmarshal([]byte(`{"parent_id":null}`), &explicitNull); err != nil {
		t.Fatal(err)
	}
	if !explicitNull.ParentID.Set || explicitNull.ParentID.Value != nil {
		t.Fatalf("expected Set=true Value=nil for null, got %+v", explicitNull.ParentID)
	}

	var explicitEmpty payload
	if err := json.Unmarshal([]byte(`{"parent_id":""}`), &explicitEmpty); err != nil {
		t.Fatal(err)
	}
	if !explicitEmpty.ParentID.Set || explicitEmpty.ParentID.Value != nil {
		t.Fatalf("expected Set=true Value=nil for empty string, got %+v", explicitEmpty.ParentID)
	}

	wantID := uuid.New()
	var withUUID payload
	if err := json.Unmarshal([]byte(`{"parent_id":"`+wantID.String()+`"}`), &withUUID); err != nil {
		t.Fatal(err)
	}
	if !withUUID.ParentID.Set || withUUID.ParentID.Value == nil || *withUUID.ParentID.Value != wantID {
		t.Fatalf("expected Set=true Value=%s, got %+v", wantID, withUUID.ParentID)
	}
}

func TestNormalizeDocPathAndNodeType(t *testing.T) {
	if got, err := NormalizeDocPath(" /Guides/Install/Setup/ "); err != nil || got != "guides/install/setup" {
		t.Fatalf("NormalizeDocPath unexpected: %q, %v", got, err)
	}
	if _, err := NormalizeDocPath("assets/foo"); err == nil {
		t.Fatalf("expected root assets path to be rejected")
	}
	if got, err := NormalizeDocPath("guides/assets"); err != nil || got != "guides/assets" {
		t.Fatalf("non-root assets segment should be valid, got %q %v", got, err)
	}
	if got, err := NormalizeDocNodeType(""); err != nil || got != DocNodeDoc {
		t.Fatalf("empty node type should default to doc, got %q %v", got, err)
	}
	if got, err := NormalizeDocNodeType("FOLDER"); err != nil || got != DocNodeFolder {
		t.Fatalf("FOLDER should normalize to folder, got %q %v", got, err)
	}
	if _, err := NormalizeDocNodeType("link"); err == nil {
		t.Fatalf("unsupported node type should fail")
	}
}

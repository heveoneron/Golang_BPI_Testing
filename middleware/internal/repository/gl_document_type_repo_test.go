package repository

import (
	"context"
	"testing"
)

func TestBPIV2GLDocTypesSeedList(t *testing.T) {
	if len(bpiV2GLDocTypes) != 14 {
		t.Fatalf("expected 14 BPI v2 GL document types, got %d", len(bpiV2GLDocTypes))
	}

	counts := map[string]int{}
	seen := map[string]bool{}
	for _, entry := range bpiV2GLDocTypes {
		copyEntry := entry
		if errs := NormalizeGLDocumentType(&copyEntry); len(errs) > 0 {
			t.Fatalf("invalid seed entry %+v: %v", entry, errs)
		}
		if len(copyEntry.Code) != 2 {
			t.Fatalf("expected 2-char SAP doc type code, got %q", copyEntry.Code)
		}
		if copyEntry.Description == "" {
			t.Fatalf("expected non-empty description for %s/%s", copyEntry.Category, copyEntry.Code)
		}
		key := copyEntry.Category + ":" + copyEntry.Code
		if seen[key] {
			t.Fatalf("duplicate seed entry %s", key)
		}
		seen[key] = true
		counts[copyEntry.Category]++
	}

	if counts["invoice"] != 4 {
		t.Fatalf("expected 4 invoice entries, got %d", counts["invoice"])
	}
	if counts["journal"] != 10 {
		t.Fatalf("expected 10 journal entries, got %d", counts["journal"])
	}
}

func TestEnsureGLDocumentTypes_NilPool(t *testing.T) {
	var nilRepo *PostgresRepository
	if err := nilRepo.EnsureGLDocumentTypes(context.Background()); err != nil {
		t.Fatalf("nil repo should return nil, got %v", err)
	}
	emptyRepo := &PostgresRepository{}
	if err := emptyRepo.EnsureGLDocumentTypes(context.Background()); err != nil {
		t.Fatalf("nil pool should return nil, got %v", err)
	}
}

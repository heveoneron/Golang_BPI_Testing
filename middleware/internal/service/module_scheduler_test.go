package service

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestModuleDefsUniqueAndDocTypesDisjoint(t *testing.T) {
	codes := map[string]bool{}
	owner := map[string]string{}
	for _, d := range ModuleDefs() {
		if codes[d.Code] {
			t.Fatalf("kode modul ganda: %s", d.Code)
		}
		codes[d.Code] = true
		if d.DefaultInterval < 1 || (d.DefaultMode != ModeAuto && d.DefaultMode != ModeManual) {
			t.Fatalf("default modul %s tidak valid: %q/%d", d.Code, d.DefaultMode, d.DefaultInterval)
		}
		if d.Group == "push" && len(d.DocTypes) == 0 {
			t.Fatalf("modul push %s tanpa tipe dokumen", d.Code)
		}
		for _, dt := range d.DocTypes {
			k := strings.ToUpper(dt)
			if o, ok := owner[k]; ok {
				t.Fatalf("tipe dokumen %s dimiliki dua modul (%s, %s)", k, o, d.Code)
			}
			owner[k] = d.Code
		}
	}
}

func TestModuleSchedulerUpdateValidation(t *testing.T) {
	s := NewModuleScheduler(nil, nil, nil)
	var vErr *ValidationError
	if _, err := s.Update(context.Background(), "GL_PULL", "SOMETIMES", 0, "x"); !errors.As(err, &vErr) || len(vErr.Messages) != 2 {
		t.Fatalf("mode & interval salah harus 2 pesan validasi, got %v", err)
	}
	if _, err := s.Update(context.Background(), "NOPE", "AUTO", 5, "x"); err == nil {
		t.Fatal("modul tidak dikenal harus ditolak")
	}
}

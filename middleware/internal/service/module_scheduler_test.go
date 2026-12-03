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
		if d.DefaultInterval < 1 || (d.DefaultMode != ModeAuto && d.DefaultMode != ModeManual) || (d.Batch && d.DefaultBatch < 1) {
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
	if _, err := s.Update(context.Background(), "GL_PULL", "SOMETIMES", 0, 0, "x"); !errors.As(err, &vErr) || len(vErr.Messages) != 2 {
		t.Fatalf("mode & interval salah harus 2 pesan validasi, got %v", err)
	}
	if _, err := s.Update(context.Background(), "NOPE", "AUTO", 5, 0, "x"); err == nil {
		t.Fatal("modul tidak dikenal harus ditolak")
	}
}

func TestModuleSchedulerRealtimeSupport(t *testing.T) {
	s := NewModuleScheduler(nil, nil, nil)
	for _, d := range ModuleDefs() {
		want := d.Group == "push" || d.Group == "source"
		if d.Realtime != want {
			t.Fatalf("modul %s realtime=%v, harusnya %v", d.Code, d.Realtime, want)
		}
	}
	var vErr *ValidationError
	for _, code := range []string{"GL_PULL", "PAYMENT_PULL", "ASSET_PULL", "MAXIMO_EXPORT"} {
		if _, err := s.Update(context.Background(), code, "realtime", 60, 0, "x"); !errors.As(err, &vErr) {
			t.Fatalf("%s mode REALTIME harus ditolak, got %v", code, err)
		}
	}
	// Tanpa SQL Server Maximo, baca staging tidak boleh real time.
	for _, code := range []string{"INVENTORY_JOURNAL", "MAXIMO_PULL"} {
		if _, err := s.Update(context.Background(), code, "REALTIME", 15, 0, "x"); !errors.As(err, &vErr) {
			t.Fatalf("%s REALTIME tanpa SQL Server harus ditolak, got %v", code, err)
		}
	}
	// Batas record di luar 1-1000 ditolak untuk modul ber-batch.
	if _, err := s.Update(context.Background(), "MAXIMO_PULL", "MANUAL", 3, 5000, "x"); !errors.As(err, &vErr) {
		t.Fatalf("batch 5000 harus ditolak, got %v", err)
	}
}

func TestModuleSchedulerNotifyKicksOwnerModule(t *testing.T) {
	s := NewModuleScheduler(nil, nil, nil)
	s.Notify("exchange_rate")
	s.Notify("EXCHANGE_RATE") // sinyal kedua digabung (buffer 1), tidak boleh blok
	s.Notify("TIPE_BARU")     // tipe di luar modul diabaikan
	if len(s.kicks["PUSH_KMK"]) != 1 {
		t.Fatalf("PUSH_KMK harus dapat 1 sinyal, got %d", len(s.kicks["PUSH_KMK"]))
	}
	for code, ch := range s.kicks {
		if code != "PUSH_KMK" && len(ch) != 0 {
			t.Fatalf("modul %s tidak boleh dapat sinyal", code)
		}
	}
	if _, ok := s.kicks["GL_PULL"]; ok {
		t.Fatal("modul tarik tidak punya worker real time")
	}
}

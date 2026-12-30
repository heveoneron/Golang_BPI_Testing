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
	if _, ok := s.byCode["INVENTORY_JOURNAL"]; ok {
		t.Fatal("INVENTORY_JOURNAL harus dihapus karena GI & Stock Adj sekarang ditarik lewat MAXIMO_PULL")
	}
	// Tanpa SQL Server Maximo, baca staging tidak boleh real time.
	if _, err := s.Update(context.Background(), "MAXIMO_PULL", "REALTIME", 15, 0, "x"); !errors.As(err, &vErr) {
		t.Fatalf("MAXIMO_PULL REALTIME tanpa SQL Server harus ditolak, got %v", err)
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

func TestParseTransIDsInputAndRunValidation(t *testing.T) {
	ids, err := ParseTransIDsInput("  ")
	if err != nil || len(ids) != 0 {
		t.Fatalf("expected nil ids for empty input, got ids=%v err=%v", ids, err)
	}

	ids, err = ParseTransIDsInput("1021477, 1021478; 1021477 1185691")
	if err != nil {
		t.Fatalf("unexpected parse error: %v", err)
	}
	if len(ids) != 3 || ids[0] != 1021477 || ids[1] != 1021478 || ids[2] != 1185691 {
		t.Fatalf("unexpected parsed ids: %v", ids)
	}

	var vErr *ValidationError
	for _, bad := range []string{"abc", "0", "-10", "1021477,xyz"} {
		if _, err := ParseTransIDsInput(bad); !errors.As(err, &vErr) {
			t.Fatalf("expected ValidationError for %q, got %v", bad, err)
		}
	}

	s := NewModuleScheduler(nil, nil, nil)
	if _, err := s.RunNowWithOptions(context.Background(), "PUSH_PO", "admin", RunModuleOptions{TransIDs: []int64{1021477}}); !errors.As(err, &vErr) {
		t.Fatalf("expected ValidationError when using transid filter on non-MAXIMO_PULL module, got %v", err)
	}
}

func TestModuleSchedulerNotifyDownstreamOrder(t *testing.T) {
	syncSvc := NewSyncService(nil, nil, nil)
	s := NewModuleScheduler(nil, syncSvc, nil)
	if syncSvc.OnDocFinished == nil {
		t.Fatal("expected NewModuleScheduler to wire SyncService.OnDocFinished")
	}

	drain := func(code string) int {
		n := len(s.kicks[code])
		for len(s.kicks[code]) > 0 {
			<-s.kicks[code]
		}
		return n
	}

	syncSvc.notifyDocFinished("AXVENDOR")
	if got := drain("PUSH_PO"); got != 1 {
		t.Fatalf("AXVENDOR selesai harus kick PUSH_PO, got %d", got)
	}
	if got := drain("PUSH_GRN"); got != 0 {
		t.Fatalf("AXVENDOR selesai tidak boleh langsung kick PUSH_GRN, got %d", got)
	}

	syncSvc.notifyDocFinished("ITEM")
	if got := drain("PUSH_PO"); got != 1 {
		t.Fatalf("ITEM selesai harus kick PUSH_PO, got %d", got)
	}
	if got := drain("PUSH_JOURNAL"); got != 1 {
		t.Fatalf("ITEM selesai harus kick PUSH_JOURNAL, got %d", got)
	}

	syncSvc.notifyDocFinished("PO")
	if got := drain("PUSH_GRN"); got != 1 {
		t.Fatalf("PO selesai harus kick PUSH_GRN, got %d", got)
	}

	syncSvc.notifyDocFinished("GRN")
	if got := drain("PUSH_GRN"); got != 1 {
		t.Fatalf("GRN selesai harus kick PUSH_GRN (untuk cancel/return menunggu receipt), got %d", got)
	}
	if got := drain("PUSH_JOURNAL"); got != 1 {
		t.Fatalf("GRN selesai harus kick PUSH_JOURNAL, got %d", got)
	}
}

func TestModuleDefs_SchedulerDefaultModeManual(t *testing.T) {
	t.Setenv("SCHEDULER_DEFAULT_MODE", "manual")
	t.Setenv("AUTO_PULL_ENABLED", "true")
	t.Setenv("FIN_PULL_ENABLED", "true")
	for _, d := range ModuleDefs() {
		if d.DefaultMode != ModeManual {
			t.Fatalf("expected module %s DefaultMode=MANUAL when SCHEDULER_DEFAULT_MODE=manual, got %q", d.Code, d.DefaultMode)
		}
	}

	t.Setenv("SCHEDULER_DEFAULT_MODE", "AUTO")
	var foundAuto bool
	for _, d := range ModuleDefs() {
		if d.Code == "PUSH_PO" && d.DefaultMode == ModeAuto {
			foundAuto = true
		}
	}
	if !foundAuto {
		t.Fatal("expected PUSH_PO DefaultMode=AUTO when SCHEDULER_DEFAULT_MODE=AUTO")
	}
}

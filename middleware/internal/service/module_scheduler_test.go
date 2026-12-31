package service

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"golang-bpi-testing/internal/repository"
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

func TestNormalizeAndValidateSchedule_DynamicModes(t *testing.T) {
	// Interval seconds
	secCfg, errs := NormalizeAndValidateSchedule(repository.ModuleSchedule{
		ScheduleType: "INTERVAL", IntervalValue: 10, IntervalUnit: "SECONDS",
	})
	if len(errs) != 0 || secCfg.IntervalMinutes != 1 || secCfg.IntervalValue != 10 || secCfg.IntervalUnit != "SECONDS" {
		t.Fatalf("unexpected SECONDS normalization: %+v errs=%v", secCfg, errs)
	}

	// Legacy interval_minutes fallback when ScheduleType is empty
	legCfg, errs := NormalizeAndValidateSchedule(repository.ModuleSchedule{
		IntervalMinutes: 15,
	})
	if len(errs) != 0 || legCfg.ScheduleType != "INTERVAL" || legCfg.IntervalUnit != "MINUTES" || legCfg.IntervalValue != 15 {
		t.Fatalf("unexpected legacy normalization: %+v errs=%v", legCfg, errs)
	}

	// Daily
	dailyCfg, errs := NormalizeAndValidateSchedule(repository.ModuleSchedule{
		ScheduleType: "DAILY", RunTime: "8:5",
	})
	if len(errs) != 0 || dailyCfg.RunTime != "08:05:00" {
		t.Fatalf("unexpected DAILY normalization: %+v errs=%v", dailyCfg, errs)
	}

	// Weekly
	wkCfg, errs := NormalizeAndValidateSchedule(repository.ModuleSchedule{
		ScheduleType: "WEEKLY", WeeklyDays: "fri,1,Mon,7", RunTime: "09:30:15",
	})
	if len(errs) != 0 || wkCfg.WeeklyDays != "0,1,5" || wkCfg.RunTime != "09:30:15" {
		t.Fatalf("unexpected WEEKLY normalization: %+v errs=%v", wkCfg, errs)
	}

	// Monthly
	moCfg, errs := NormalizeAndValidateSchedule(repository.ModuleSchedule{
		ScheduleType: "MONTHLY", MonthlyDays: "15, L, 1, 15", RunTime: "23:59:00",
	})
	if len(errs) != 0 || moCfg.MonthlyDays != "1,15,L" {
		t.Fatalf("unexpected MONTHLY normalization: %+v errs=%v", moCfg, errs)
	}

	// Cron 6-field (every 10 seconds)
	cronCfg, errs := NormalizeAndValidateSchedule(repository.ModuleSchedule{
		ScheduleType: "CRON", CronExpr: "*/10  * * * * *",
	})
	if len(errs) != 0 || cronCfg.CronExpr != "*/10 * * * * *" {
		t.Fatalf("unexpected CRON normalization: %+v errs=%v", cronCfg, errs)
	}

	// Invalid cases
	if _, e := NormalizeAndValidateSchedule(repository.ModuleSchedule{ScheduleType: "INTERVAL", IntervalValue: 0, IntervalUnit: "SECONDS"}); len(e) == 0 {
		t.Fatal("expected error for 0 seconds")
	}
	if _, e := NormalizeAndValidateSchedule(repository.ModuleSchedule{ScheduleType: "WEEKLY", WeeklyDays: "", RunTime: "08:00"}); len(e) == 0 {
		t.Fatal("expected error for empty weekly days")
	}
	if _, e := NormalizeAndValidateSchedule(repository.ModuleSchedule{ScheduleType: "MONTHLY", MonthlyDays: "32", RunTime: "08:00"}); len(e) == 0 {
		t.Fatal("expected error for month day 32")
	}
	if _, e := NormalizeAndValidateSchedule(repository.ModuleSchedule{ScheduleType: "CRON", CronExpr: "bad cron"}); len(e) == 0 {
		t.Fatal("expected error for invalid cron")
	}
}

func TestComputeNextRun_DynamicModes(t *testing.T) {
	loc := time.FixedZone("WIB", 7*3600)
	started := time.Date(2026, 2, 10, 10, 0, 0, 0, loc)
	lastRun := time.Date(2026, 2, 10, 10, 0, 30, 0, loc)

	// 1. INTERVAL SECONDS
	nSec := ComputeNextRun(repository.ModuleSchedule{
		Mode: ModeAuto, ScheduleType: ScheduleTypeInterval, IntervalValue: 15, IntervalUnit: UnitSeconds, LastRunAt: &lastRun,
	}, started, lastRun.Add(time.Second))
	if nSec == nil || !nSec.Equal(time.Date(2026, 2, 10, 10, 0, 45, 0, loc)) {
		t.Fatalf("INTERVAL SECONDS next run mismatch: got %v", nSec)
	}

	// 2. INTERVAL MONTHS with end-of-month clamping (31 Jan + 1 month -> 28 Feb)
	jan31 := time.Date(2026, 1, 31, 8, 0, 0, 0, loc)
	nMon := ComputeNextRun(repository.ModuleSchedule{
		Mode: ModeAuto, ScheduleType: ScheduleTypeInterval, IntervalValue: 1, IntervalUnit: UnitMonths, LastRunAt: &jan31,
	}, jan31, jan31.Add(time.Hour))
	if nMon == nil || !nMon.Equal(time.Date(2026, 2, 28, 8, 0, 0, 0, loc)) {
		t.Fatalf("INTERVAL MONTHS clamped next run mismatch: got %v", nMon)
	}

	// 3. DAILY (before vs after run_time)
	baseMorning := time.Date(2026, 2, 10, 7, 59, 0, 0, loc)
	nDaily := ComputeNextRun(repository.ModuleSchedule{
		Mode: ModeAuto, ScheduleType: ScheduleTypeDaily, RunTime: "08:00:30",
	}, baseMorning, baseMorning)
	if nDaily == nil || !nDaily.Equal(time.Date(2026, 2, 10, 8, 0, 30, 0, loc)) {
		t.Fatalf("DAILY same-day next run mismatch: got %v", nDaily)
	}
	baseAfter := time.Date(2026, 2, 10, 8, 0, 30, 0, loc)
	nDailyNext := ComputeNextRun(repository.ModuleSchedule{
		Mode: ModeAuto, ScheduleType: ScheduleTypeDaily, RunTime: "08:00:30", LastRunAt: &baseAfter,
	}, baseMorning, baseAfter)
	if nDailyNext == nil || !nDailyNext.Equal(time.Date(2026, 2, 11, 8, 0, 30, 0, loc)) {
		t.Fatalf("DAILY next-day next run mismatch: got %v", nDailyNext)
	}

	// 4. WEEKLY (2026-02-10 is Tuesday; target Mon(1) & Fri(5) -> Friday 2026-02-13)
	nWeekly := ComputeNextRun(repository.ModuleSchedule{
		Mode: ModeAuto, ScheduleType: ScheduleTypeWeekly, WeeklyDays: "1,5", RunTime: "09:00:00",
	}, baseMorning, baseMorning)
	if nWeekly == nil || !nWeekly.Equal(time.Date(2026, 2, 13, 9, 0, 0, 0, loc)) {
		t.Fatalf("WEEKLY next run mismatch: got %v", nWeekly)
	}

	// 5. MONTHLY with L (last day of Feb 2024 leap year = 29, Feb 2026 = 28)
	leapBase := time.Date(2024, 2, 20, 10, 0, 0, 0, loc)
	nMoLeap := ComputeNextRun(repository.ModuleSchedule{
		Mode: ModeAuto, ScheduleType: ScheduleTypeMonthly, MonthlyDays: "L", RunTime: "18:00:00",
	}, leapBase, leapBase)
	if nMoLeap == nil || !nMoLeap.Equal(time.Date(2024, 2, 29, 18, 0, 0, 0, loc)) {
		t.Fatalf("MONTHLY L leap year mismatch: got %v", nMoLeap)
	}

	// 6. CRON 6-field every 15 seconds
	cronBase := time.Date(2026, 2, 10, 10, 0, 17, 0, loc)
	nCron := ComputeNextRun(repository.ModuleSchedule{
		Mode: ModeAuto, ScheduleType: ScheduleTypeCron, CronExpr: "*/15 * * * * *",
	}, cronBase, cronBase)
	if nCron == nil || !nCron.Equal(time.Date(2026, 2, 10, 10, 0, 30, 0, loc)) {
		t.Fatalf("CRON 6-field next run mismatch: got %v", nCron)
	}
}

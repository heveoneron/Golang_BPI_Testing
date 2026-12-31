package repository

import (
	"strings"
	"testing"
)

func TestDefaultUOMMappingsV2_SeedList(t *testing.T) {
	if len(defaultUOMMappingsV2) != 43 {
		t.Fatalf("expected 43 UOM mappings from sheet UoM, got %d", len(defaultUOMMappingsV2))
	}

	seen := make(map[string]string, len(defaultUOMMappingsV2))
	for _, u := range defaultUOMMappingsV2 {
		key := strings.ToUpper(strings.TrimSpace(u.maximo))
		if key == "" || strings.TrimSpace(u.sap) == "" {
			t.Fatalf("invalid empty UOM seed entry: %+v", u)
		}
		if _, exists := seen[key]; exists {
			t.Fatalf("duplicate UOM seed key (case-insensitive): %q", u.maximo)
		}
		seen[key] = u.sap
	}

	requiredNew := map[string]string{
		"MONTH": "MON",
		"VISIT": "VST",
		"PRS":   "PRS",
		"DAY":   "DAY",
		"SAM":   "SAM",
		"TIM":   "TIM",
		"BAR":   "BAR",
		"HOURS": "HR",
	}
	for k, wantSAP := range requiredNew {
		if got, ok := seen[k]; !ok || got != wantSAP {
			t.Errorf("missing or mismatched UOM %s: got %q (ok=%v), want %q", k, got, ok, wantSAP)
		}
	}
}

func TestDefaultMaterialConfigValuationClassNew_SeedList(t *testing.T) {
	if len(defaultMaterialConfigValuationClassNew) != 6 {
		t.Fatalf("expected 6 valuation class entries, got %d", len(defaultMaterialConfigValuationClassNew))
	}

	want := map[string]string{
		"FA-001": "A001",
		"IN-01":  "N001",
		"IN-02":  "N002",
		"IN-13":  "N013",
		"PP-01":  "P-01",
		"PP-02":  "P-02",
	}
	seen := make(map[string]string, len(defaultMaterialConfigValuationClassNew))
	for _, it := range defaultMaterialConfigValuationClassNew {
		seen[it.maximo] = it.sap
	}
	for k, v := range want {
		if seen[k] != v {
			t.Errorf("valuation class %s mismatch: got %q, want %q", k, seen[k], v)
		}
	}
}

func TestDefaultReimbursementMappings_V1_1(t *testing.T) {
	if len(DefaultReimbursementMappings) != 22 {
		t.Fatalf("expected 22 reimbursement mappings, got %d", len(DefaultReimbursementMappings))
	}

	got := make(map[string][2]string, len(DefaultReimbursementMappings))
	for _, m := range DefaultReimbursementMappings {
		key := m.PolicyName + "|" + m.CIPFlag
		got[key] = [2]string{m.GLAccount, m.BudgetCode}
	}

	wantV11 := map[string][2]string{
		"Medical Claim - Outpatient|CIP":     {"515018", "10081"},
		"Medical Claim - Outpatient|NON_CIP": {"615018", "10081"},
		"Medical Claim - Inpatient|CIP":      {"515018", "10081"},
		"Medical Claim - Inpatient|NON_CIP":  {"615018", "10081"},
		"Maternity|CIP":                      {"515018", "10081"},
		"Maternity|NON_CIP":                  {"615018", "10081"},
		"Glasses – Frame & Lense|CIP":        {"515018", "10081"},
		"Glasses – Frame & Lense|NON_CIP":    {"615018", "10081"},
		"Club Membership|CIP":                {"515019", "10131"},
		"Club Membership|NON_CIP":            {"615019", "10131"},
		"Club Membership - Register|CIP":     {"515019", "10131"},
		"Club Membership - Register|NON_CIP": {"615019", "10131"},
		"Domestic|CIP":                       {"515027", "19102"},
		"Domestic|NON_CIP":                   {"615027", "19202"},
		"International|CIP":                  {"515027", "19102"},
		"International|NON_CIP":              {"615027", "19202"},
	}
	for k, w := range wantV11 {
		v, ok := got[k]
		if !ok {
			t.Errorf("missing V1.1 reimbursement mapping %s", k)
			continue
		}
		if v != w {
			t.Errorf("reimbursement mapping %s: got %v, want %v", k, v, w)
		}
	}
}

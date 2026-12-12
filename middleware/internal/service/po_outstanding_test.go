package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"golang-bpi-testing/internal/model"
)

// Header persis seperti Template PO Outstanding dengan DP Due Date & Actual Date PO.
const poTemplateCSV = "currencycode;orderdate;DP Percentage;DP Due Date;Actual Date PO;ponum;siteid;vendor;bpibudgetcode;" +
	"pol_desc_ld (ditaruh di short text dan item text) short text bakal kepotong;itemnum;orderqty;orderunit;" +
	"\"polinenum (tidak perlu berurutan\n1;3;7)\";taxcode1;unitcost (harga satuan)\r\n"

func TestParsePOOutstandingFile(t *testing.T) {
	csv := poTemplateCSV +
		"IDR;2026-01-08;20;2026-02-08;2025-12-15;4500010135;BTNG;VND-2721;16011;Data Communication Subscription;92-00016;3.00;MONTH;1;11PPN;3410000\r\n" +
		"IDR;2026-01-08;20;2026-02-08;2025-12-15;4500010135;BTNG;VND-2721;16011;Data Communication Subscription;92-00016;3.00;MONTH;3;11PPN;7272727.00\r\n"
	lines, errs, err := ParsePOOutstandingFile("po.csv", []byte(csv), "maximo")
	if err != nil || len(errs) != 0 {
		t.Fatalf("err=%v errs=%+v", err, errs)
	}
	if len(lines) != 2 || lines[0].OrderDate != "2026-01-08" || lines[0].DPDueDate != "2026-02-08" || lines[0].ActualDatePO != "2025-12-15" ||
		lines[1].POLineNum != 3 || lines[0].DPPercentage != 20 || lines[1].UnitCost != 7272727 || lines[0].SourceSystem != "MAXIMO" || lines[0].POLDescLD != "Data Communication Subscription" {
		t.Fatalf("parsed wrong: %+v", lines)
	}
	raw, err := poOutstandingRaw(lines)
	if err != nil {
		t.Fatal(err)
	}
	var po model.MaximoPOHeader
	_ = json.Unmarshal(raw, &po)
	if po.PONum != "4500010135" || len(po.Lines) != 2 || po.DownPaymentType != "V" || po.DownPaymentDueDate != "2026-02-08" || po.ActualDatePO != "2025-12-15" || po.Lines[1].TaxCodePPN != "11PPN" {
		t.Fatalf("raw PO wrong: %s", raw)
	}
}

func TestParsePOOutstandingFile_Validation(t *testing.T) {
	csv := poTemplateCSV +
		"IDR;2025-12-31;0;;;4500010999;BTNG;VND-1;16011;X;92-1;1;EA;1;;100\r\n" + // sebelum 2026-01-01 ditolak
		"IDR;2026-05-01;0;;;4500010998;BTNG;VND-1;16011;X;92-1;0;EA;1;;100\r\n" + // qty 0
		"IDR;2026-05-01;0;;;4500010998;BTNG;VND-2;16011;X;92-1;1;EA;1;;100\r\n" // duplikat line + vendor beda
	_, errs, err := ParsePOOutstandingFile("po.csv", []byte(csv), "AX")
	if err != nil {
		t.Fatal(err)
	}
	joined := ""
	for _, e := range errs {
		joined += e.Field + ":" + e.Message + "|"
	}
	for _, want := range []string{"orderdate:2025-12-31 must be 2026-01-01 or later", "orderqty:", "polinenum:duplicate", "vendor:differs"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing error %q in %s", want, joined)
		}
	}
	if _, _, err := ParsePOOutstandingFile("po.csv", []byte(csv), "SAP"); err == nil {
		t.Error("source_system selain MAXIMO/AX harus ditolak")
	}
}

func TestPOOutstanding_ActualDateToCorrespncExternalReference(t *testing.T) {
	csv := "currencycode;orderdate;DP Percentage;DP Due Date;ActualDate (CorrespncExternalReference);ponum;siteid;vendor;bpibudgetcode;pol_desc_ld;itemnum;orderqty;orderunit;polinenum;taxcode1;unitcost\r\n" +
		"IDR;1/8/2026;20;2/8/2026;12/15/2025;4500010135;BTNG;VND-2721;16011;Test Item;92-00016;3;MONTH;1;11PPN;3410000\r\n"
	lines, errs, err := ParsePOOutstandingFile("po.csv", []byte(csv), "MAXIMO")
	if err != nil || len(errs) != 0 {
		t.Fatalf("ParsePOOutstandingFile failed: err=%v errs=%+v", err, errs)
	}
	if lines[0].ActualDatePO != "2025-12-15" {
		t.Fatalf("expected ActualDatePO 2025-12-15, got %q", lines[0].ActualDatePO)
	}
	raw, err := poOutstandingRaw(lines)
	if err != nil {
		t.Fatal(err)
	}
	svc := &SyncService{}
	payloadBytes, err := svc.TransformPO(withoutBudgetLock(context.Background()), raw)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}
	var po model.SAPGrowPOPayload
	if err := json.Unmarshal(payloadBytes, &po); err != nil {
		t.Fatal(err)
	}
	if po.CorrespncExternalReference != "2025-12-15" {
		t.Fatalf("expected header CorrespncExternalReference '2025-12-15', got %q (payload=%s)", po.CorrespncExternalReference, string(payloadBytes))
	}
}

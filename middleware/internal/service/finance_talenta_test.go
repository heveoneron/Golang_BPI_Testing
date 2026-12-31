package service

import (
	"os"
	"strings"
	"testing"
	"time"

	"golang-bpi-testing/internal/repository"
)

func TestNormalizeTalentaFiles_BothFiles(t *testing.T) {
	file1 := `C:/Users/muham/.gemini/antigravity/brain/ae390c5d-9da1-458c-aabe-35e88570f562/.user_uploaded/media_1794896965065_0e09e10e.xlsx`
	data1, err := os.ReadFile(file1)
	if err != nil {
		t.Fatal(err)
	}
	table1, err := readXLSX(data1)
	if err != nil {
		t.Fatal(err)
	}
	out1, ok1 := NormalizeTalentaTable(table1, time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC))
	t.Logf("File 1 Normalize ok=%v, rows=%d", ok1, len(out1))
	for i := 0; i < len(out1) && i < 10; i++ {
		t.Logf("Out1 R%d: %v", i, out1[i])
	}

	file2 := `C:/Users/muham/.gemini/antigravity/brain/ae390c5d-9da1-458c-aabe-35e88570f562/.user_uploaded/media_1794896965065_836339b1.xlsx`
	data2, err := os.ReadFile(file2)
	if err != nil {
		t.Fatal(err)
	}
	table2, err := readXLSX(data2)
	if err != nil {
		t.Fatal(err)
	}
	out2, ok2 := NormalizeTalentaTable(table2, time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC))
	t.Logf("File 2 Normalize ok=%v, rows=%d", ok2, len(out2))
	for i := 0; i < len(out2) && i < 10; i++ {
		t.Logf("Out2 R%d: %v", i, out2[i])
	}

	rows1, rowErrs1, err1 := ParseSupplierInvoiceFile("Reimb.xlsx", data1)
	if err1 != nil || len(rowErrs1) > 0 {
		t.Fatalf("File 1 ParseSupplierInvoiceFile: len=%d, errs=%v, err=%v", len(rows1), rowErrs1, err1)
	}

	rows2, rowErrs2, err2 := ParseSupplierInvoiceFile("BT.xlsx", data2)
	if err2 != nil || len(rowErrs2) > 0 {
		t.Fatalf("File 2 ParseSupplierInvoiceFile: len=%d, errs=%v, err=%v", len(rows2), rowErrs2, err2)
	}

	mockGL := func(policy, cip string) (string, string, bool, error) {
		for _, m := range repository.DefaultReimbursementMappings {
			if strings.EqualFold(m.PolicyName, policy) && strings.EqualFold(m.CIPFlag, cip) {
				return m.GLAccount, m.BudgetCode, true, nil
			}
		}
		return "", "", false, nil
	}
	mockCIP := func(vendor string) (string, bool, error) {
		return "NON_CIP", true, nil
	}

	glErrs1, err := ResolveReimbursementGL(rows1, mockGL, mockCIP)
	if err != nil || len(glErrs1) > 0 {
		t.Fatalf("File 1 ResolveReimbursementGL failed: %v, errs: %+v", err, glErrs1)
	}
	drafts1, groupErrs1 := BuildSupplierInvoices(rows1)
	if len(groupErrs1) > 0 {
		t.Fatalf("File 1 BuildSupplierInvoices errors: %+v", groupErrs1)
	}
	t.Logf("File 1 total drafts: %d", len(drafts1))
	for _, d := range drafts1 {
		t.Logf("Draft Reimb: Ref=%s InvoicingParty=%s Gross=%s GL=%s CC=%s Text=%s Assign=%s",
			d.InvoiceRef, d.Payload.InvoicingParty, d.Payload.InvoiceGrossAmount,
			d.Payload.ToSupplierInvoiceItemGLAcct[0].GLAccount,
			d.Payload.ToSupplierInvoiceItemGLAcct[0].CostCenter,
			d.Payload.ToSupplierInvoiceItemGLAcct[0].SupplierInvoiceItemText,
			d.Payload.ToSupplierInvoiceItemGLAcct[0].AssignmentReference)
	}

	glErrs2, err := ResolveReimbursementGL(rows2, mockGL, mockCIP)
	if err != nil || len(glErrs2) > 0 {
		t.Fatalf("File 2 ResolveReimbursementGL failed: %v, errs: %+v", err, glErrs2)
	}
	drafts2, groupErrs2 := BuildSupplierInvoices(rows2)
	if len(groupErrs2) > 0 {
		t.Fatalf("File 2 BuildSupplierInvoices errors: %+v", groupErrs2)
	}
	t.Logf("File 2 total drafts: %d", len(drafts2))
	for _, d := range drafts2 {
		t.Logf("Draft BT: Ref=%s InvoicingParty=%s Gross=%s GL=%s CC=%s Text=%s Assign=%s",
			d.InvoiceRef, d.Payload.InvoicingParty, d.Payload.InvoiceGrossAmount,
			d.Payload.ToSupplierInvoiceItemGLAcct[0].GLAccount,
			d.Payload.ToSupplierInvoiceItemGLAcct[0].CostCenter,
			d.Payload.ToSupplierInvoiceItemGLAcct[0].SupplierInvoiceItemText,
			d.Payload.ToSupplierInvoiceItemGLAcct[0].AssignmentReference)
	}
}

func TestNormalizeTalentaReimbursement_HTMLXLS(t *testing.T) {
	t.Setenv("FIN_TALENTA_INVOICING_PARTY", "VND-0061")
	t.Setenv("FIN_COMPANY_CODE", "")
	xls := `<html><body><table>
<tr><th>Transaction ID</th><th>Employee ID</th><th>Reimbursement Policy Name</th><th>Reimbursement Effective Date</th><th>Total Reimbursement Paid Amount</th><th>Reimbursement Notes</th>
<th>Benefit Name 1</th><th>Paid Amount 1</th><th>Description 1</th><th>Benefit Name 2</th><th>Paid Amount 2</th><th>Description 2</th><th>Final Status</th></tr>
<tr><td>20260900079</td><td>5072</td><td>Medical Claim - Outpatient</td><td>2026-10-08</td><td>Rp 350.000</td><td>Rawat jalan</td>
<td>Rawat Jalan Pratama</td><td>Rp 350.000</td><td>Klinik</td><td></td><td>0</td><td></td><td>Approved</td></tr>
<tr><td>20260900080</td><td>5073</td><td>Medical Claim - Outpatient</td><td>2026-10-08</td><td>Rp 100.000</td><td>x</td>
<td>A</td><td>Rp 100.000</td><td>B</td><td></td><td>0</td><td></td><td>Rejected</td></tr>
</table></body></html>`
	table, err := readTable("Reimburhsment 1008.xls", []byte(xls))
	if err != nil {
		t.Fatal(err)
	}
	out, ok := NormalizeTalentaTable(table, time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	if !ok || len(out) != 2 {
		t.Fatalf("harus 1 baris approved, dapat ok=%v rows=%v", ok, out)
	}
	got := strings.Join(out[1], ",")
	want := "20260900079,1000,2026-10-08,2026-11-10,5072,IDR,350000,20260900079,Z014,Medical Claim - Outpatient,,,350000,V0,Klinik,Rawat Jalan Pratama,ZB,REIMBURSEMENT,5072,"
	if got != want {
		t.Fatalf("\n got: %s\nwant: %s", got, want)
	}
}

func TestNormalizeTalentaBusinessTrip_ParsesEndToEnd(t *testing.T) {
	t.Setenv("FIN_TALENTA_INVOICING_PARTY", "VND-0061")
	csv := "Trip ID,Employee ID (Requested By),Trip Type,Trip Purpose,Destination,Request Date,Departure Date,Approved Expense Amount,Approval Report Date,Trip Status\n" +
		"BT20260955986,5072,Domestic,Koordinasi Stakeholder,Semarang,2026-09-15,2026-09-20,Rp 1.500.000,2026-10-08,Approved\n"
	rows, rowErrs, err := ParseSupplierInvoiceFile("Bussiness Trip BT1008.csv", []byte(csv))
	if err != nil || len(rowErrs) > 0 {
		t.Fatalf("err=%v rowErrs=%+v", err, rowErrs)
	}
	if len(rows) != 1 {
		t.Fatalf("rows=%d", len(rows))
	}
	r := rows[0]
	if r.InvoiceRef != "BT20260955986" || r.InvoicingParty != "VND-0061" || r.GrossAmount != 1500000 || r.PolicyName != "Domestic" || r.DocumentDate != "2026-10-08" {
		t.Fatalf("hasil salah: %+v", r)
	}
}

func TestNormalizeTalenta_TemplateUntouched(t *testing.T) {
	if _, ok := NormalizeTalentaTable([][]string{templateReimbursementHeader}, time.Now()); ok {
		t.Fatal("template tidak boleh dinormalisasi ulang")
	}
}

func TestReadLegacyXLS_BinaryRejected(t *testing.T) {
	if _, err := readTable("x.xls", []byte{0xD0, 0xCF, 0x11, 0xE0}); err == nil {
		t.Fatal("BIFF harus ditolak dengan pesan jelas")
	}
}

func TestNormalizeTalenta_SameEmployeeNotSummed_And_V1Mappings(t *testing.T) {
	// Gambar 2: 2 transaksi Reimbursement dengan Employee ID sama TIDAK boleh di-SUM; masing-masing pakai Total Reimbursement Paid Amount sendiri.
	reimbCSV := "Transaction ID,Employee ID,Full Name,Reimbursement Policy Name,Reimbursement Effective Date,Total Reimbursement Paid Amount,Reimbursement Notes,Paid Amount 1,Final Status\n" +
		"TX-001,EMP100,Budi,Medical Claim - Outpatient,2026-11-01,250000,Klinik A,250000,Approved\n" +
		"TX-002,EMP100,Budi,Maternity,2026-11-02,750000,RS B,750000,Approved\n"
	rows, errs, err := ParseSupplierInvoiceFile("reimb.csv", []byte(reimbCSV))
	if err != nil || len(errs) > 0 || len(rows) != 2 {
		t.Fatalf("parse reimb failed: len=%d errs=%+v err=%v", len(rows), errs, err)
	}
	drafts, grpErrs := BuildSupplierInvoices(rows)
	if len(grpErrs) > 0 || len(drafts) != 2 {
		t.Fatalf("build reimb drafts failed: len=%d errs=%+v", len(drafts), grpErrs)
	}
	if drafts[0].Payload.InvoiceGrossAmount != "250000.00" || drafts[0].Payload.ToSupplierInvoiceItemGLAcct[0].SupplierInvoiceItemAmount != "250000.00" {
		t.Fatalf("TX-001 amount must not be summed: %+v", drafts[0].Payload)
	}
	if drafts[1].Payload.InvoiceGrossAmount != "750000.00" || drafts[1].Payload.ToSupplierInvoiceItemGLAcct[0].SupplierInvoiceItemAmount != "750000.00" {
		t.Fatalf("TX-002 amount must not be summed: %+v", drafts[1].Payload)
	}

	// Gambar 3: 2 transaksi Business Trip dengan Requested By sama TIDAK boleh di-SUM; masing-masing pakai Approved Expense Amount sendiri.
	btCSV := "Trip ID,Requested By,Trip Type,Destination,Approval Request Date,Approved Expense Amount,Trip Status\n" +
		"BT-001,EMP100,Domestic,Semarang,2026-11-01,300000,Approved\n" +
		"BT-002,EMP100,International,Singapore,2026-11-02,1200000,Approved\n"
	btRows, btErrs, err := ParseSupplierInvoiceFile("bt.csv", []byte(btCSV))
	if err != nil || len(btErrs) > 0 || len(btRows) != 2 {
		t.Fatalf("parse bt failed: len=%d errs=%+v err=%v", len(btRows), btErrs, err)
	}
	btDrafts, btGrpErrs := BuildSupplierInvoices(btRows)
	if len(btGrpErrs) > 0 || len(btDrafts) != 2 {
		t.Fatalf("build bt drafts failed: len=%d errs=%+v", len(btDrafts), btGrpErrs)
	}
	if btDrafts[0].Payload.InvoiceGrossAmount != "300000.00" || btDrafts[0].Payload.ToSupplierInvoiceItemGLAcct[0].SupplierInvoiceItemAmount != "300000.00" {
		t.Fatalf("BT-001 amount must not be summed: %+v", btDrafts[0].Payload)
	}
	if btDrafts[1].Payload.InvoiceGrossAmount != "1200000.00" || btDrafts[1].Payload.ToSupplierInvoiceItemGLAcct[0].SupplierInvoiceItemAmount != "1200000.00" {
		t.Fatalf("BT-002 amount must not be summed: %+v", btDrafts[1].Payload)
	}

	// Verifikasi struktur to_SuplrInvcItemPurOrdRef + header AssignmentReference & SupplierPostingLineItemText untuk Reimb & BT
	btWithNameCSV := "Trip ID,Requested By,Trip Type,Destination,Approval Request Date,Approved Expense Amount,Trip Status\n" +
		"BT-003,ADI YUSUF - 22020,Domestic,Yogyakarta,2026-11-18,600000,Approved\n"
	btNameRows, btNameErrs, err := ParseSupplierInvoiceFile("bt_name.csv", []byte(btWithNameCSV))
	if err != nil || len(btNameErrs) > 0 || len(btNameRows) != 1 {
		t.Fatalf("parse bt_name failed: %+v %v", btNameErrs, err)
	}
	btNameDrafts, btNameGrpErrs := BuildSupplierInvoices(btNameRows)
	if len(btNameGrpErrs) > 0 || len(btNameDrafts) != 1 {
		t.Fatalf("build bt_name failed: %+v", btNameGrpErrs)
	}

	for _, tc := range []struct {
		name       string
		d          SupplierInvoiceDraft
		party      string
		assignHdr  string
		lineText   string
	}{
		{"REIMB", drafts[0], "EMP100", "Budi", "Klinik A"},
		{"BT", btNameDrafts[0], "22020", "ADI YUSUF", "Reimbursement Yogyakarta"},
	} {
		p := tc.d.Payload
		if p.SupplierInvoiceIDByInvcgParty != tc.party || p.InvoicingParty != tc.party {
			t.Errorf("%s: SupplierInvoiceIDByInvcgParty=%q InvoicingParty=%q, want %q", tc.name, p.SupplierInvoiceIDByInvcgParty, p.InvoicingParty, tc.party)
		}
		if p.TaxDeterminationDate != p.PostingDate {
			t.Errorf("%s: TaxDeterminationDate=%q != PostingDate=%q", tc.name, p.TaxDeterminationDate, p.PostingDate)
		}
		if p.AssignmentReference != tc.assignHdr || p.SupplierPostingLineItemText != tc.lineText {
			t.Errorf("%s: header AssignmentReference=%q SupplierPostingLineItemText=%q, want (%q, %q)", tc.name, p.AssignmentReference, p.SupplierPostingLineItemText, tc.assignHdr, tc.lineText)
		}
		if len(p.ToSuplrInvcItemPurOrdRef) != 1 {
			t.Fatalf("%s: expected 1 to_SuplrInvcItemPurOrdRef item, got %d", tc.name, len(p.ToSuplrInvcItemPurOrdRef))
		}
		po := p.ToSuplrInvcItemPurOrdRef[0]
		if po.SupplierInvoiceItem != "1" || po.PurchaseOrder != "0" || po.PurchaseOrderItem != "10" ||
			po.DocumentCurrency != "IDR" || po.SupplierInvoiceItemAmount != "0" ||
			po.QuantityInPurchaseOrderUnit != "0" || po.PurchaseOrderQuantityUnit != "" ||
			po.TaxCode != "V0" || po.SupplierInvoiceItemText != "" {
			t.Errorf("%s: unexpected to_SuplrInvcItemPurOrdRef %+v", tc.name, po)
		}
		if len(p.ToSupplierInvoiceItemGLAcct) != 1 || p.ToSupplierInvoiceItemGLAcct[0].SupplierInvoiceItemText != tc.lineText {
			t.Errorf("%s: expected GL item text %q, got %+v", tc.name, tc.lineText, p.ToSupplierInvoiceItemGLAcct)
		}
	}
	if drafts[0].Payload.ToSupplierInvoiceItemGLAcct[0].AssignmentReference != "" {
		t.Errorf("REIMB: expected blank AssignmentReference when Benefit Name 1 empty, got %q", drafts[0].Payload.ToSupplierInvoiceItemGLAcct[0].AssignmentReference)
	}

	// Verifikasi MainAccount Mapping Rmb & BT new V1.1 (sheet New GL)
	wantV1 := map[string][2]string{
		"Medical Claim - Outpatient|CIP":     {"515018", "10081"},
		"Medical Claim - Outpatient|NON_CIP": {"615018", "10081"},
		"Club Membership|CIP":                {"515019", "10131"},
		"Club Membership|NON_CIP":            {"615019", "10131"},
		"Club Membership - Register|CIP":     {"515019", "10131"},
		"Bantuan Dukacita|NON_CIP":           {"615019", "10131"},
		"Domestic|CIP":                       {"515027", "19102"},
		"Domestic|NON_CIP":                   {"615027", "19202"},
		"International|CIP":                  {"515027", "19102"},
		"International|NON_CIP":              {"615027", "19202"},
	}
	for k, want := range wantV1 {
		parts := strings.SplitN(k, "|", 2)
		found := false
		for _, m := range repository.DefaultReimbursementMappings {
			if m.PolicyName == parts[0] && m.CIPFlag == parts[1] {
				found = true
				if m.GLAccount != want[0] || m.BudgetCode != want[1] {
					t.Errorf("mapping %s = (%s,%s), want (%s,%s)", k, m.GLAccount, m.BudgetCode, want[0], want[1])
				}
			}
		}
		if !found {
			t.Errorf("missing V1 mapping %s", k)
		}
	}
}

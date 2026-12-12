package service

import (
	"context"
	"os"
	"strings"
	"testing"

	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

func glItem(doc, line, docType, gl, cc, pc, supplier, dc string, amount float64, raw string, text string) model.GLLineItem {
	d := "2026-11-05"
	dd := "2026-11-03"
	return model.GLLineItem{Key: doc + line, CompanyCode: "1000", FiscalYear: "2026", AccountingDocument: doc, LedgerGLLineItem: line,
		AccountingDocumentType: docType, PostingDate: &d, DocumentDate: &dd, GLAccount: gl, CostCenter: cc, ProfitCenter: pc,
		Supplier: supplier, DebitCreditCode: dc, AmountInCompanyCodeCurrency: amount, CompanyCodeCurrency: "IDR",
		DocumentItemText: text, Raw: []byte(raw)}
}

func TestBuildMxInvoiceFromGL_InvoiceSheet(t *testing.T) {
	items := []model.GLLineItem{
		// Baris AP (supplier terisi) = sumber vendor, nilai, teks, assignment & GL.
		glItem("5100000123", "000002", "RE", "211001", "", "2000", "VND-3035", "H", -16037400,
			`{"AccountingDocumentItem":"002","AmountInGlobalCurrency":"-1000.50","GlobalCurrency":"USD","AssignmentReference":"038/RI/VI/24","WithholdingTaxCode":"23"}`, "Impact Roller"),
		// Baris beban/GR-IR (supplier kosong) = sumber ITEMNUM (Product), quantity & PO.
		glItem("5100000123", "000001", "RE", "114001", "43071", "2000", "", "S", 16037400,
			`{"AccountingDocumentItem":"001","AmountInGlobalCurrency":"1000.50","GlobalCurrency":"USD","Quantity":"5","Product":"91-00004","PurchasingDocument":"4500011147","PurchasingDocumentItem":"00010"}`, "Idler"),
	}
	msg, err := BuildMxInvoiceFromGL(repository.MaximoSourceInvoice, items)
	if err != nil {
		t.Fatal(err)
	}
	if msg.SourceKey != "1000/2026/5100000123" || len(msg.Rows) != 1 {
		t.Fatalf("unexpected %+v", msg)
	}
	r := msg.Rows[0]
	if r.InvoiceType != "INVOICE" || r.Vendor != "VND-3035" || r.InvoiceLineNum != 2 || r.ItemNum != "91-00004" ||
		r.LineType != "ITEM" || r.LineCost != 1000.5 || r.InvoiceQty != 5 || r.UnitCost != 200.1 || r.CurrencyCode != "USD" {
		t.Errorf("amount/line mapping wrong: %+v", r)
	}
	if r.PONum != "4500011147" || r.POLineNum == nil || *r.POLineNum != 10 || r.TaxCode2 != "23" || r.TaxCode1 != "" {
		t.Errorf("PO/tax mapping wrong: %+v", r)
	}
	if r.SiteID != "BTNG" || r.POSiteID != "BTNG" || r.BudgetCode != "43071" || r.BudgetNum != "BC2026" || r.CostLineNum != "5100000123" || r.TransSeq != 0 {
		t.Errorf("site/budget/costline mapping wrong: %+v", r)
	}
	if r.BPIGRNNumber != "038/RI/VI/24" || r.GLDebitAcct != "211001" || r.InvoiceDesc != "Impact Roller" || r.Status != "POSTED" ||
		r.Paid != 0 || r.DueDate != nil || r.PaidDate.Format("2006-01-02") != "2026-11-05" || r.InvoiceDate.Format("2006-01-02") != "2026-11-03" {
		t.Errorf("header mapping wrong: %+v", r)
	}
	if len(msg.Warnings) != 1 || !strings.Contains(msg.Warnings[0], "INVOICENUM") {
		t.Errorf("expected INVOICENUM length warning only: %v", msg.Warnings)
	}

	// Uji Product 92- ke atas -> SERVICE & ProfitCenter 1000 -> JKT
	itemsSvc := []model.GLLineItem{
		glItem("51000028", "000001", "RE", "211001", "", "1000", "VND-10", "H", -500, `{"AccountingDocumentItem":"1","AmountInGlobalCurrency":"-500","GlobalCurrency":"USD"}`, "Pest Control"),
		glItem("51000028", "000002", "RE", "516044", "60001", "1000", "", "S", 500, `{"AccountingDocumentItem":"2","AmountInGlobalCurrency":"500","Product":"92-00307"}`, "Pest Control"),
	}
	msgSvc, err := BuildMxInvoiceFromGL(repository.MaximoSourceInvoice, itemsSvc)
	if err != nil {
		t.Fatal(err)
	}
	rs := msgSvc.Rows[0]
	if rs.ItemNum != "92-00307" || rs.LineType != "SERVICE" || rs.SiteID != "JKT" || rs.POSiteID != "JKT" || rs.BudgetNum != "BC2026" {
		t.Errorf("service/JKT mapping wrong: %+v", rs)
	}
}

func TestBuildMxInvoiceFromGL_JournalSheet(t *testing.T) {
	items := []model.GLLineItem{
		glItem("10000012", "000001", "SA", "513043", "10081", "1000", "", "S", 1000, `{"AccountingDocumentItem":"1","AmountInGlobalCurrency":"100","GlobalCurrency":"USD"}`, "Bearing"),
		glItem("10000012", "000002", "SA", "141000", "", "", "", "H", -1500, `{"AccountingDocumentItem":"2","AmountInGlobalCurrency":"-150"}`, ""), // Cost center kosong -> dilewati
		glItem("10000012", "000003", "SA", "513044", "10081", "2000", "", "S", 500, `{"AccountingDocumentItem":"3","AmountInGlobalCurrency":"50"}`, ""),
	}
	msg, err := BuildMxInvoiceFromGL(repository.MaximoSourceJournal, items)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Rows) != 2 {
		t.Fatalf("expected 2 journal rows (only lines with non-blank Cost Center), got %d", len(msg.Rows))
	}
	r1 := msg.Rows[0]
	if r1.InvoiceType != "JOURNAL" || r1.LineCost != 100 || r1.UnitCost != 100 || r1.InvoiceQty != 1 || r1.InvoiceLineNum != 1 ||
		r1.ItemNum != "" || r1.LineType != "SERVICE" || r1.GLDebitAcct != "513043" || r1.BudgetCode != "10081" || r1.BudgetNum != "BC2026" ||
		r1.SiteID != "JKT" || r1.POSiteID != "JKT" || r1.Vendor != "VND-JOURNAL" || r1.InvoiceDesc != "Bearing" || r1.CostLineNum != "10000012" || r1.TransSeq != 0 || r1.CurrencyCode != "USD" {
		t.Errorf("unexpected journal row 1: %+v", r1)
	}
	r2 := msg.Rows[1]
	if r2.InvoiceType != "JOURNAL" || r2.LineCost != 50 || r2.InvoiceLineNum != 3 || r2.ItemNum != "" || r2.SiteID != "BTNG" || r2.Vendor != "VND-JOURNAL" || r2.GLDebitAcct != "513044" {
		t.Errorf("unexpected journal row 2: %+v", r2)
	}
}

func TestBuildMxInvoiceFromGL_Errors(t *testing.T) {
	noAP := []model.GLLineItem{glItem("1", "1", "KR", "516044", "60001", "P1", "", "S", 1, `{}`, "")}
	if _, err := BuildMxInvoiceFromGL(repository.MaximoSourceInvoice, noAP); err == nil {
		t.Error("invoice without supplier line must fail")
	}
	msg, err := BuildMxInvoiceFromGL(repository.MaximoSourceInvoice, []model.GLLineItem{glItem("3", "1", "KR", "211001", "", "", "V1", "H", -10, `{}`, "")})
	if err != nil || msg.Rows[0].SiteID != "BTNG" || msg.Rows[0].LineCost != 10 || len(msg.Warnings) != 2 {
		t.Errorf("fallbacks wrong: %+v %v", msg, err)
	}
}

func TestMxInvoiceInsertSQL_MatchesMaximoColumns(t *testing.T) {
	sql := repository.MxInvoiceInsertSQL()
	// Kolom dbo.mxinvoice sesuai SELECT yang diberikan user (33 kolom, urutan sama).
	want := "currencycode, invoicedesc, invoicetype, duedate, glpostdate, invoicedate, invoicenum, paid, paiddate, siteid, status, vendor, budgetcode, budgetnum, bpichargecode, bpichargevalue, itemdesc, bpigrnnumber, invoicelinenum, invoiceqty, itemnum, linecost, linetype, polinenum, ponum, positeid, taxcode1, taxcode2, unitcost, costlinenum, gldebitacct, transid, transseq"
	if !strings.Contains(sql, "("+want+")") {
		t.Errorf("column list differs:\n%s", sql)
	}
	if !strings.Contains(sql, "@p33)") || strings.Contains(sql, "@p34") {
		t.Errorf("expected exactly 33 parameters: %s", sql)
	}
}

func TestInspectDoc100000001(t *testing.T) {
	ctx := context.Background()
	connStr := os.Getenv("PG_CONN_STRING")
	if connStr == "" {
		connStr = "postgres://postgres:postgres123@localhost:5432/bpi_middleware_db?sslmode=disable"
	}
	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Skipf("cannot connect to db: %v", err)
	}
	repo := repository.NewPostgresRepository(pool)
	order, docs, err := repo.ListGLDocumentsForExport(ctx, repository.MaximoSourceJournal, []string{"SA"}, 10, true, "100000001")
	if err != nil {
		t.Fatalf("query error: %v", err)
	}
	if len(order) == 0 {
		t.Skip("doc 100000001 not found")
	}
	msg, err := BuildMxInvoiceFromGL(repository.MaximoSourceJournal, docs[order[0]])
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	t.Logf("Doc %s generated %d rows (only lines with non-blank Cost Center):", order[0], len(msg.Rows))
	for i, r := range msg.Rows {
		t.Logf("Row [%d]: InvNum: %s, LineNum: %d, ItemNum: %s, GLDebit: %s, Cost: %.2f, Desc: %q, Site: %s, BudgetCode: %s, BudgetNum: %s",
			i+1, r.InvoiceNum, r.InvoiceLineNum, r.ItemNum, r.GLDebitAcct, r.LineCost, r.InvoiceDesc, r.SiteID, r.BudgetCode, r.BudgetNum)
	}
	if len(msg.Rows) != 1 {
		t.Errorf("expected 1 row with non-blank Cost Center for 100000001, got %d", len(msg.Rows))
	}
}

func TestInspectDoc100000003(t *testing.T) {
	ctx := context.Background()
	connStr := os.Getenv("PG_CONN_STRING")
	if connStr == "" {
		connStr = "postgres://postgres:postgres123@localhost:5432/bpi_middleware_db?sslmode=disable"
	}
	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		t.Skipf("cannot connect to db: %v", err)
	}
	repo := repository.NewPostgresRepository(pool)
	order, docs, err := repo.ListGLDocumentsForExport(ctx, repository.MaximoSourceJournal, []string{"SA"}, 10, true, "100000003")
	if err != nil {
		t.Fatalf("query error: %v", err)
	}
	if len(order) == 0 {
		t.Skip("doc 100000003 not found")
	}
	msg, err := BuildMxInvoiceFromGL(repository.MaximoSourceJournal, docs[order[0]])
	if err != nil {
		t.Fatalf("build error: %v", err)
	}
	t.Logf("Doc %s generated %d rows:", order[0], len(msg.Rows))
	for i, r := range msg.Rows {
		t.Logf("Row [%d]: InvNum: %s, LineNum: %d, ItemNum: %s, GLDebit: %s, Cost: %.2f, Desc: %q, Site: %s, BudgetCode: %s, BudgetNum: %s",
			i+1, r.InvoiceNum, r.InvoiceLineNum, r.ItemNum, r.GLDebitAcct, r.LineCost, r.InvoiceDesc, r.SiteID, r.BudgetCode, r.BudgetNum)
	}
	if len(msg.Rows) != 2 {
		t.Errorf("expected 2 rows for 100000003 (both have Cost Center 10201), got %d", len(msg.Rows))
	}
}



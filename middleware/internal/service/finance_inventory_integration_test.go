//go:build integration

package service

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

func TestIntegration_AssetEditRequiresReprint(t *testing.T) {
	ctx, repo, fin, _ := setupIntegration(t)
	if _, err := repo.UpsertFixedAssets(ctx, []model.FixedAsset{{CompanyCode: "1000", MasterFixedAsset: "50000001", FixedAsset: "0", Description: "Pompa", Raw: []byte(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	base := model.AssetAcquisitionRequest{Reference: "AQ-EDIT-1", CompanyCode: "1000", MasterFixedAsset: "50000001", FixedAsset: "0",
		DocumentDate: "2026-11-05", PostingDate: "2026-11-05", Amount: 1000, OffsettingAccount: "199999", ParkedBy: "maker"}
	a, err := fin.ParkAssetAcquisition(ctx, base)
	if err != nil || a.DocumentNumber == "" {
		t.Fatalf("expected parked asset with auto document_number, got %+v %v", a, err)
	}
	origDocNo := a.DocumentNumber
	if _, err := fin.PrintAssetAcquisition(ctx, a.ID, "maker"); err != nil {
		t.Fatal(err)
	}
	edit := base
	edit.DocumentNumber, edit.Reference, edit.Amount = "IGNORED-DOC", "AQ-EDIT-2", 2500
	a, err = fin.EditAssetAcquisition(ctx, a.ID, edit, "editor")
	if err != nil || a.DocumentNumber != origDocNo || a.Reference != "AQ-EDIT-2" || a.Amount != 2500 || a.ParkedBy != "editor" || a.Status != "PARKED" || a.PrintedAt != nil {
		t.Fatalf("edit result wrong: %+v %v", a, err)
	}
	if _, err := fin.ApproveAssetAcquisition(ctx, a.ID, "checker"); err == nil {
		t.Fatal("approve after edit must require reprint")
	}
	if _, err := fin.PrintAssetAcquisition(ctx, a.ID, "checker"); err != nil {
		t.Fatal(err)
	}
	if _, err := fin.ApproveAssetAcquisition(ctx, a.ID, "editor"); err == nil {
		t.Fatal("editor is the new maker and must not approve")
	}
	if a, err = fin.ApproveAssetAcquisition(ctx, a.ID, "checker"); err != nil || a.Status != "APPROVED" {
		t.Fatalf("approve failed: %+v %v", a, err)
	}
	if _, err := fin.EditAssetAcquisition(ctx, a.ID, edit, "editor"); err == nil {
		t.Fatal("APPROVED parking must not be editable")
	}
}

func TestIntegration_SAPEnvironmentSwitch(t *testing.T) {
	ctx, repo, fin, _ := setupIntegration(t)
	if _, err := fin.SetSAPBaseURL(ctx, "https://evil.example.com", true); err == nil {
		t.Fatal("host outside allowlist must be rejected")
	}
	if _, err := fin.SetSAPBaseURL(ctx, "https://my446174-api.s4hana.cloud.sap", false); err != nil {
		t.Fatal(err)
	}
	env, _ := fin.GetSAPEnvironment(ctx)
	if len(env.BaseURLs) != 1 || env.BaseURLs[0].BaseURL != "MOCK" {
		t.Fatalf("MOCK endpoints must stay MOCK unless include_mock: %+v", env.BaseURLs)
	}
	n, err := fin.SetSAPBaseURL(ctx, "https://my446174-api.s4hana.cloud.sap/", true)
	if err != nil || n == 0 {
		t.Fatalf("switch failed: %d %v", n, err)
	}
	ep, _ := repo.GetSAPEndpointByCode(ctx, "PRODUCT")
	if ep == nil || ep.BaseURL != "https://my446174-api.s4hana.cloud.sap" {
		t.Fatalf("endpoint not switched (or reset by seed): %+v", ep)
	}
	if _, err := fin.SetSAPBaseURL(ctx, "MOCK", true); err != nil {
		t.Fatal(err)
	}
}

func TestIntegration_LegacyEndpointSeedUsesSAPBaseURL(t *testing.T) {
	ctx, repo, _, _ := setupIntegration(t)
	if _, err := repo.Pool.Exec(ctx, `DELETE FROM sap_endpoints WHERE service_code = 'MATERIAL_DOC_DETAIL'`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SAP_BASE_URL", "https://my446174-api.s4hana.cloud.sap")
	if err := repo.EnsureSAPEndpointsTable(ctx); err != nil {
		t.Fatal(err)
	}
	ep, _ := repo.GetSAPEndpointByCode(ctx, "MATERIAL_DOC_DETAIL")
	if ep == nil || ep.BaseURL != "https://my446174-api.s4hana.cloud.sap" {
		t.Fatalf("seed must use SAP_BASE_URL: %+v", ep)
	}
	if other, _ := repo.GetSAPEndpointByCode(ctx, "PRODUCT"); other == nil || other.BaseURL != "MOCK" {
		t.Fatalf("existing rows must not be overwritten by seed: %+v", other)
	}
	_, _ = repo.Pool.Exec(ctx, `UPDATE sap_endpoints SET base_url = 'MOCK' WHERE service_code = 'MATERIAL_DOC_DETAIL'`)
}

// A4: kiriman ulang Maximo untuk GRN yang sudah sukses tidak boleh kembali ke pending (GR ganda).
func TestIntegration_SuccessfulDocumentNotRequeued(t *testing.T) {
	ctx, repo, _, _ := setupIntegration(t)
	raw := []byte(`{"BPIGRNUMBER":"GR-DUP-1","TRANSID":"1","LINES":[]}`)
	doc := model.Document{DocType: "GRN", DocumentNo: "GR-DUP-1", FlowType: "forward", GroupID: "GRP-GRN-GR-DUP-1",
		RawPayload: raw, SAPPayload: []byte(`{}`), Status: "pending", SyncBackStatus: "pending"}
	if err := repo.UpsertCoreDocument(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Pool.Exec(ctx, `UPDATE documents SET status='success', sap_document_no='5000000099' WHERE document_no='GR-DUP-1'`); err != nil {
		t.Fatal(err)
	}
	resend := []byte(`{"BPIGRNUMBER":"GR-DUP-1","TRANSID":"2","LINES":[]}`) // TRANSID baru, data sama
	if posted, err := repo.IsAlreadyPosted(ctx, "GRN", "GR-DUP-1", "forward", resend); err != nil || !posted {
		t.Fatalf("resend must be detected as already posted: %v %v", posted, err)
	}
	doc.RawPayload = resend
	if err := repo.UpsertCoreDocument(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if s := docStatus(t, ctx, repo, "GRN", "GR-DUP-1"); s != "success" {
		t.Fatalf("successful document reset to %q", s)
	}
	doc.RawPayload = []byte(`{"BPIGRNUMBER":"GR-DUP-1","TRANSID":"3","LINES":[{"QTY":5}]}`) // data berubah = revisi
	if err := repo.UpsertCoreDocument(ctx, doc); err != nil {
		t.Fatal(err)
	}
	if s := docStatus(t, ctx, repo, "GRN", "GR-DUP-1"); s != "pending" {
		t.Fatalf("changed data must be requeued, got %q", s)
	}
}

// Menu Default Value: nilai yang diubah Panel (UPDATE langsung ke tabel) dipakai transform PO dan
// tidak ditimpa seed berikutnya.
func TestIntegration_DefaultValuesFromPanel(t *testing.T) {
	ctx, repo, _, sync := setupIntegration(t)
	if got := repo.Default(ctx, "PO_COMPANY_CODE"); got != "5110" {
		t.Fatalf("seeded default: %q", got)
	}
	if _, err := repo.Pool.Exec(ctx, `UPDATE sap_default_values SET value = '1000', updated_by = 'panel' WHERE key IN ('PO_COMPANY_CODE','PO_PURCHASING_ORG')`); err != nil {
		t.Fatal(err)
	}
	defer repo.Pool.Exec(ctx, `UPDATE sap_default_values SET value = default_value`)
	if err := repo.MigrateFinance(ctx); err != nil { // seed ulang tidak boleh menimpa
		t.Fatal(err)
	}
	repo.InvalidateDefaultValues()
	raw := []byte(`{"PONUM":"4500000777","VENDOR":"V1","LINES":[{"ITEMNUM":"SP001","QTY":1,"UNITCOST":10,"DEPARTMENT":"CC1"}]}`)
	out, err := sync.TransformPO(ctx, raw)
	if err != nil {
		t.Fatal(err)
	}
	var po model.SAPGrowPOPayload
	_ = json.Unmarshal(out, &po)
	if po.CompanyCode != "1000" || po.PurchasingOrganization != "1000" || po.PurchasingGroup != "001" {
		t.Fatalf("PO must use Panel values: %+v", po)
	}
	if _, err := repo.Pool.Exec(ctx, `UPDATE sap_default_values SET value = '5110' WHERE key = 'FIN_COMPANY_CODE'`); err != nil {
		t.Fatal(err)
	}
	repo.InvalidateDefaultValues()
	if got := DefaultCompanyCode(); got != "5110" {
		t.Fatalf("finance company code must come from Default Value menu, got %q", got)
	}
	if _, err := repo.Pool.Exec(ctx, `UPDATE sap_default_values SET value = '' WHERE key = 'PO_DEFAULT_MATERIAL'`); err != nil {
		t.Fatal(err)
	}
	repo.InvalidateDefaultValues()
	if _, err := sync.TransformPO(ctx, []byte(`{"PONUM":"4500000778","LINES":[{"QTY":1,"UNITCOST":10,"DEPARTMENT":"CC1"}]}`)); err == nil {
		t.Fatal("empty PO_DEFAULT_MATERIAL must reject a line without ITEMNUM")
	}
}

// PRD Fitur 2: Close Period Service hanya berlaku untuk AXServiceReceipt (bukan AXReceipt):
// PostingDate bergeser ke tanggal 1 bulan terbuka berikutnya bila bulan transdate/actualdate ditutup.
func TestIntegration_ClosePeriodGRNPostingDate(t *testing.T) {
	ctx, repo, _, sync := setupIntegration(t)
	if err := repo.SetClosePeriods(ctx, []repository.ClosePeriod{{Year: 2026, Month: 4, IsClosed: true}, {Year: 2026, Month: 5, IsClosed: true}}); err != nil {
		t.Fatal(err)
	}
	rawSvc := []byte(`{"BPIGRNUMBER":"GR-CP-1","IFACETBNAME":"axservicereceipt","ISSUETYPE":"RECEIPT","ACTUALDATE":"2026-04-20","PONUM":"4500000001","LINES":[{"ITEMNUM":"SP001","QTY":1,"POLINENUM":1}]}`)
	docDate, postingDate := sync.grnDates(ctx, "2026-04-20")
	if docDate != "/Date(1776643200000)/" || postingDate != "/Date(1780272000000)/" { // 2026-04-20, 2026-06-01
		t.Fatalf("dates: %s %s", docDate, postingDate)
	}
	out, err := sync.PreviewTransform(ctx, "GRN", rawSvc)
	if err != nil || !strings.Contains(string(out), `"PostingDate":"/Date(1780272000000)/"`) {
		t.Fatalf("AXServiceReceipt payload must use 1 Juni: %s %v", out, err)
	}
	if _, p := sync.grnDates(ctx, "2026-06-15"); p != "/Date(1781481600000)/" {
		t.Fatalf("open month must keep actualdate: %s", p)
	}
	// DocumentDate dari ActualDate, PostingDate dari TransDate (aturan Close Period diterapkan ke TransDate pada AXServiceReceipt).
	rawDiff := []byte(`{"BPIGRNUMBER":"GR-CP-2","IFACETBNAME":"axservicereceipt","ISSUETYPE":"RECEIPT","ACTUALDATE":"2026-06-10","TRANSDATE":"2026-04-20 10:15:00","PONUM":"4500000001","LINES":[{"ITEMNUM":"SP001","QTY":1,"POLINENUM":1}]}`)
	outDiff, err := sync.PreviewTransform(ctx, "GRN", rawDiff)
	if err != nil {
		t.Fatalf("AXServiceReceipt PreviewTransform err: %v", err)
	}
	if !strings.Contains(string(outDiff), `"DocumentDate":"/Date(1781049600000)/"`) || !strings.Contains(string(outDiff), `"PostingDate":"/Date(1780272000000)/"`) {
		t.Fatalf("AXServiceReceipt must use ActualDate for DocumentDate (2026-06-10) and TransDate+ClosePeriod for PostingDate (2026-06-01): %s", outDiff)
	}
	// AXReceipt TIDAK terpengaruh Close Period: PostingDate tetap memakai TransDate apa adanya (2026-04-20).
	rawAXReceipt := []byte(`{"BPIGRNUMBER":"GR-CP-3","IFACETBNAME":"axreceipt","ISSUETYPE":"RECEIPT","ACTUALDATE":"2026-06-10","TRANSDATE":"2026-04-20 10:15:00","PONUM":"4500000001","LINES":[{"ITEMNUM":"SP001","QTY":1,"POLINENUM":1}]}`)
	outAXReceipt, err := sync.PreviewTransform(ctx, "GRN", rawAXReceipt)
	if err != nil {
		t.Fatalf("AXReceipt PreviewTransform err: %v", err)
	}
	if !strings.Contains(string(outAXReceipt), `"PostingDate":"/Date(1776643200000)/"`) {
		t.Fatalf("AXReceipt must NOT apply Close Period (expected TransDate 2026-04-20 /Date(1776643200000)/): %s", outAXReceipt)
	}
}

// PRD Fitur 3: upload template -> staging -> Sync (SAP MOCK); PO yang sudah SYNCED tidak terkirim dua kali.
func TestIntegration_POOutstandingUploadAndSync(t *testing.T) {
	ctx, repo, _, sync := setupIntegration(t)
	csv := "currencycode;orderdate;DP Percentage;DP Due Date;Actual Date PO;ponum;siteid;vendor;bpibudgetcode;pol_desc_ld;itemnum;orderqty;orderunit;polinenum;taxcode1;unitcost\r\n" +
		"IDR;2026-01-08;0;;2025-12-15;4500010135;BTNG;VND-2721;16011;Subscription;92-00016;3;MONTH;1;11PPN;3410000\r\n" +
		"IDR;2026-01-08;0;;2025-12-15;4500010135;BTNG;VND-2721;16011;Subscription;92-00016;3;MONTH;3;;100\r\n"
	res, err := sync.UploadPOOutstanding(ctx, "po.csv", []byte(csv), "MAXIMO", "tester")
	if err != nil || len(res.Errors) != 0 || res.Saved != 2 || res.POCount != 1 {
		t.Fatalf("upload: %+v %v", res, err)
	}
	items, _ := repo.ListPOOutstanding(ctx, "PENDING", "", 100)
	if len(items) != 2 {
		t.Fatalf("pending rows: %d", len(items))
	}
	sr, err := sync.SyncPOOutstanding(ctx, []int64{items[0].ID}, false) // satu baris dipilih -> seluruh PO terkirim
	if err != nil || sr.Synced != 1 || sr.Details[0].SAPPONumber == "" {
		t.Fatalf("sync: %+v %v", sr, err)
	}
	synced, _ := repo.ListPOOutstanding(ctx, "SYNCED", "", 100)
	if len(synced) != 2 || !synced[0].IsSent || synced[0].IsProcessing {
		t.Fatalf("both lines must be SYNCED: %+v", synced)
	}
	again, _ := sync.SyncPOOutstanding(ctx, []int64{items[0].ID}, false)
	if again.Synced != 0 || again.Skipped != 1 {
		t.Fatalf("already synced PO must be skipped: %+v", again)
	}
	reup, _ := sync.UploadPOOutstanding(ctx, "po.csv", []byte(csv), "MAXIMO", "tester")
	if len(reup.Errors) == 0 {
		t.Fatal("re-upload of a synced PO must be rejected")
	}
}

type fakeInventoryReader struct {
	rows []repository.InventoryStagingRow
}

func (f fakeInventoryReader) ExtractInventoryStaging(context.Context, time.Time, int) ([]repository.InventoryStagingRow, error) {
	return f.rows, nil
}

func TestIntegration_InventoryJournalSync(t *testing.T) {
	ctx, repo, fin, _ := setupIntegration(t)
	if tag, err := repo.Pool.Exec(ctx, `UPDATE sap_endpoints SET base_url = 'MOCK', is_active = true WHERE service_code = 'PRODUCT'`); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("PRODUCT endpoint harus ada di schema.sql: %v", err)
	}
	td := time.Date(2026, 10, 28, 8, 0, 0, 0, time.UTC)
	reader := fakeInventoryReader{rows: []repository.InventoryStagingRow{
		{Source: "axinvissue", SourceID: 1001, ItemNum: "SP001", Quantity: 2, TransDate: td, TransType: "ISSUE", SiteID: "BTNG"},
		{Source: "axinvtrans", SourceID: 2001, ItemNum: "SP002", Quantity: -1, TransDate: td, TransType: "ADJUST"},
		{Source: "axinvissue", SourceID: 1002, ItemNum: "SP003", Quantity: 1, TransDate: td, TransType: "RETURN"},
	}}
	res := fin.SyncInventoryJournals(ctx, reader, td.AddDate(0, 0, -1), 500)
	if res.Queued != 3 || res.Skipped != 0 || res.Failed != 0 {
		t.Fatalf("first sync (RETURN ikut diposting): %+v", res)
	}
	if s := docStatus(t, ctx, repo, model.DocTypeJournalGI, "GI-1001"); s != "pending" {
		t.Fatalf("GI-1001 status %q", s)
	}
	res = fin.SyncInventoryJournals(ctx, reader, td.AddDate(0, 0, -1), 500)
	if res.Queued != 0 || res.Skipped != 3 {
		t.Fatalf("second sync must skip existing: %+v", res)
	}
}

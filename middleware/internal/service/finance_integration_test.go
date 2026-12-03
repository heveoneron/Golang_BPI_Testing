//go:build integration

// Uji integrasi RICEF 1-9 terhadap PostgreSQL sungguhan (SAP dalam mode MOCK).
// Jalankan dengan:
//   FIN_TEST_PG="postgres://postgres:pw@localhost:5432/db?sslmode=disable" go test -tags integration ./internal/service/ -run Integration -v
// Database harus sudah berisi database/schema.sql dan boleh dikosongkan oleh test ini.

package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

func setupIntegration(t *testing.T) (context.Context, *repository.PostgresRepository, *FinanceService, *SyncService) {
	t.Helper()
	dsn := os.Getenv("FIN_TEST_PG")
	if dsn == "" {
		t.Skip("FIN_TEST_PG tidak diatur")
	}
	t.Setenv("SAP_BASE_URL", "MOCK")
	t.Setenv("AUTO_PULL_ENABLED", "false")
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	repo := repository.NewPostgresRepository(pool)
	for i := 0; i < 2; i++ { // migrasi harus idempotent
		if err := repo.MigrateFinance(ctx); err != nil {
			t.Fatalf("migrate #%d: %v", i+1, err)
		}
	}
	_, err = pool.Exec(ctx, `
		TRUNCATE documents, budget_masters, budget_transaction_locks, budget_adjustments, sap_gl_line_items,
		         sap_payment_proposals, sap_fixed_assets, asset_acquisition_prints, asset_acquisitions, excel_upload_batches, exchange_rate_transactions, exchange_rate_logs, exchange_rate_log_headers, integration_logs,
		         employee_vendor_mappings, close_periods, stg_po_outstanding_legacy CASCADE;
		UPDATE sap_endpoints SET base_url = 'MOCK';
		UPDATE sap_endpoints SET is_active = true WHERE service_code = 'BUDGET';`)
	if err != nil {
		t.Fatal(err)
	}
	sap := client.NewSAPClient("MOCK", "", "")
	fin := NewFinanceService(repo, sap)
	// Lepas sumber Default Value global agar unit test berikutnya (pool sudah ditutup) memakai env/nilai awal.
	t.Cleanup(func() {
		defaultsMu.Lock()
		defaultsSource = nil
		defaultsMu.Unlock()
	})
	return ctx, repo, fin, NewSyncService(nil, repo, sap)
}

func docStatus(t *testing.T, ctx context.Context, repo *repository.PostgresRepository, docType, docNo string) string {
	t.Helper()
	s, found, err := repo.GetDocumentStatus(ctx, docType, docNo)
	if err != nil || !found {
		t.Fatalf("document %s %s not found: %v", docType, docNo, err)
	}
	return s
}

func lockStatuses(t *testing.T, ctx context.Context, repo *repository.PostgresRepository, refType string) map[string]string {
	t.Helper()
	locks, err := repo.ListBudgetLocks(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, l := range locks {
		if l.ReferenceDocType == refType {
			out[l.ReferenceDocNo] = l.LockStatus
		}
	}
	return out
}

func TestIntegration_BudgetSupplementTransfer(t *testing.T) {
	ctx, repo, fin, sync := setupIntegration(t)
	if err := repo.UpsertBudgetMaster(ctx, model.BudgetMaster{BudgetCombination: "CC1-B1", BudgetYear: 2026, BudgetCode: "B1", Type: "OPX", ApprovedBudget: 1000}); err != nil {
		t.Fatal(err)
	}

	// Transfer melebihi sisa pagu ditolak.
	_, err := fin.TransferBudget(ctx, model.BudgetTransferRequest{FromMainAccount: "CC1", FromBudgetCode: "B1", ToMainAccount: "CC2", ToBudgetCode: "B2", Year: 2026, Amount: 5000})
	var vErr *ValidationError
	if !errors.As(err, &vErr) {
		t.Fatalf("expected validation error for insufficient budget, got %v", err)
	}

	sup, err := fin.SupplementBudget(ctx, model.BudgetSupplementRequest{MainAccount: "CC1", BudgetCode: "B1", Year: 2026, Amount: 500})
	if err != nil {
		t.Fatal(err)
	}
	trf, err := fin.TransferBudget(ctx, model.BudgetTransferRequest{FromMainAccount: "CC1", FromBudgetCode: "B1", ToMainAccount: "CC2", ToBudgetCode: "B2", Year: 2026, Amount: 300})
	if err != nil {
		t.Fatal(err)
	}
	// Sebelum SAP sukses: pagu asal ditahan 300.
	masters, _ := repo.ListBudgetMasters(ctx, 2026)
	if len(masters) != 1 || masters[0].ApprovedBudget != 1000 || masters[0].RemainingBudget != 700 {
		t.Fatalf("unexpected masters before push: %+v", masters)
	}

	if n := sync.PushDocumentsToSAP(ctx); n != 2 {
		t.Fatalf("expected 2 budget docs pushed, got %d", n)
	}
	if docStatus(t, ctx, repo, model.DocTypeBudget, sup.DocumentNo) != "success" {
		t.Fatal("supplement not success")
	}
	masters, _ = repo.ListBudgetMasters(ctx, 2026)
	got := map[string][2]float64{}
	for _, m := range masters {
		got[m.BudgetCombination] = [2]float64{m.ApprovedBudget, m.RemainingBudget}
		if m.BudgetCombination == "CC2-B2" && m.BudgetCode != "B2" {
			t.Errorf("new combination must derive budget_code, got %q", m.BudgetCode)
		}
		if m.BudgetCombination == "CC1-B1" && (m.Type != "OPX" || m.Status != "APPR") {
			t.Errorf("type/status not kept: %+v", m)
		}
	}
	// CC1: 1000 + 500 - 300 = 1200 (lock transfer dilepas), CC2: 300.
	if got["CC1-B1"] != [2]float64{1200, 1200} || got["CC2-B2"] != [2]float64{300, 300} {
		t.Fatalf("unexpected masters after push: %v", got)
	}
	if lockStatuses(t, ctx, repo, "BUDGET_TRANSFER")[trf.DocumentNo] != "RELEASED" {
		t.Error("transfer lock must be released after apply")
	}
	adjs, _ := repo.ListBudgetAdjustments(ctx, 10)
	for _, a := range adjs {
		if a.Status != "APPLIED" {
			t.Errorf("adjustment %s status %s", a.DocumentNo, a.Status)
		}
	}
}

func TestIntegration_JournalEntryLocksAndCommits(t *testing.T) {
	ctx, repo, fin, sync := setupIntegration(t)
	_ = repo.UpsertBudgetMaster(ctx, model.BudgetMaster{BudgetCombination: "513043-10081", BudgetYear: 2026, ApprovedBudget: 2000000})

	req := validJournal()
	ref, err := fin.CreateJournalEntry(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	locks := lockStatuses(t, ctx, repo, model.DocTypeJournalGI)
	if locks[ref+"|513043-10081"] != "RESERVED" {
		t.Fatalf("expected RESERVED lock, got %v", locks)
	}

	// Jurnal kedua melebihi sisa pagu (2.000.000 - 1.500.000) ditolak dan tidak meninggalkan lock.
	req2 := validJournal()
	req2.Reference = "JE-TEST-002"
	if _, err := fin.CreateJournalEntry(ctx, req2); err == nil {
		t.Fatal("expected budget deficit")
	}
	if _, ok := lockStatuses(t, ctx, repo, model.DocTypeJournalGI)["JE-TEST-002|513043-10081"]; ok {
		t.Error("rejected journal must not keep a lock row")
	}

	if n := sync.PushDocumentsToSAP(ctx); n != 1 {
		t.Fatalf("expected 1 journal pushed, got %d", n)
	}
	if docStatus(t, ctx, repo, model.DocTypeJournalGI, ref) != "success" {
		t.Fatal("journal not success")
	}
	if lockStatuses(t, ctx, repo, model.DocTypeJournalGI)[ref+"|513043-10081"] != "COMMITTED" {
		t.Error("lock must be COMMITTED after SAP success")
	}
	if _, err := fin.CreateJournalEntry(ctx, validJournal()); !errors.Is(err, repository.ErrAlreadyPosted) {
		t.Errorf("re-submitting posted journal must return ErrAlreadyPosted, got %v", err)
	}
}

func TestIntegration_JournalRejectedBySAPReleasesLock(t *testing.T) {
	ctx, repo, fin, sync := setupIntegration(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<Envelope><Body><Conf><AccountingDocument>0000000000</AccountingDocument><Log><MaximumLogItemSeverityCode>3</MaximumLogItemSeverityCode><Item><Note>GL 513043 is blocked</Note></Item></Log></Conf></Body></Envelope>`))
	}))
	defer srv.Close()
	_, _ = repo.Pool.Exec(ctx, `UPDATE sap_endpoints SET base_url = $1 WHERE service_code = 'JOURNAL_GI'`, srv.URL)
	_ = repo.UpsertBudgetMaster(ctx, model.BudgetMaster{BudgetCombination: "513043-10081", BudgetYear: 2026, ApprovedBudget: 2000000})

	ref, err := fin.CreateJournalEntry(ctx, validJournal())
	if err != nil {
		t.Fatal(err)
	}
	if n := sync.PushDocumentsToSAP(ctx); n != 0 {
		t.Fatalf("rejected journal must not count as pushed, got %d", n)
	}
	if s := docStatus(t, ctx, repo, model.DocTypeJournalGI, ref); s != "error_data" {
		t.Fatalf("expected error_data, got %s", s)
	}
	if lockStatuses(t, ctx, repo, model.DocTypeJournalGI)[ref+"|513043-10081"] != "RELEASED" {
		t.Error("lock must be RELEASED after SAP rejection")
	}
	docs, _ := repo.ListDocumentsByType(ctx, model.DocTypeJournalGI, 1)
	if len(docs) != 1 || docs[0].ErrorMessage == nil || !strings.Contains(*docs[0].ErrorMessage, "GL 513043 is blocked") {
		t.Errorf("SAP log note must be stored as error message: %+v", docs)
	}
}

func TestIntegration_ExchangeRateQueue(t *testing.T) {
	ctx, repo, fin, sync := setupIntegration(t)
	payload := &model.MaximoExchangeRatePayload{
		Event: "KURS", Source: "BPI",
		Period: model.ExchangeRatePeriod{KMKNumber: "KMK-TEST", ValidFrom: "2026-11-05", ValidTo: "2026-11-11"},
		Rates:  []model.ExchangeRateItem{{CurrencyCode: "USD", Rate: 16500, Unit: 1}, {CurrencyCode: "JPY", Rate: 11000, Unit: 100}},
	}
	// Whitelist bawaan berisi USD/JPY/IDR → USD menghasilkan baris balik IDR->USD.
	rcpt, err := repo.InsertExchangeRateReceipt(ctx, payload, []byte(`{}`), repository.ExchangeRateReceiptMeta{ReceivedVia: "WEBHOOK"})
	if err != nil || rcpt.Duplicate || len(rcpt.LogIDs) != 2 {
		t.Fatalf("unexpected receipt %+v %v", rcpt, err)
	}
	res, err := fin.QueueExchangeRateReceipt(ctx, rcpt.HeaderID)
	if err != nil || len(res.Queued) != 1 || res.KMKNumber != "KMK-TEST" || res.TotalItems != 3 {
		t.Fatalf("unexpected receipt queue result %+v %v", res, err)
	}
	logs, _, _ := repo.ListExchangeRateLogs(ctx, repository.ExchangeRateLogFilter{HeaderID: rcpt.HeaderID})
	for _, l := range logs {
		if l.Status != model.ExRateLogQueued || l.DocumentNo != res.Queued[0] {
			t.Fatalf("log must be QUEUED on %s: %+v", res.Queued[0], l)
		}
	}

	// Kiriman identik → DUPLICATE, tidak diantre.
	dup, err := repo.InsertExchangeRateReceipt(ctx, payload, []byte(`{}`), repository.ExchangeRateReceiptMeta{})
	if err != nil || !dup.Duplicate || dup.DuplicateOf != rcpt.ReceiptNo {
		t.Fatalf("identical receipt must be DUPLICATE: %+v %v", dup, err)
	}

	if n := sync.PushDocumentsToSAP(ctx); n != 1 {
		t.Fatalf("expected 1 bulk KMK document pushed, got %d", n)
	}
	trans, total, err := repo.ListExchangeRateTransactions(ctx, repository.ExchangeRateLogFilter{KMK: "KMK-TEST"})
	if err != nil || total != 3 {
		t.Fatalf("expected 3 transactions (USD, IDR->USD, JPY), got %d %v", total, err)
	}
	logIDs := map[int64]bool{rcpt.LogIDs[0]: true, rcpt.LogIDs[1]: true}
	reverse := 0
	for _, tr := range trans {
		if !logIDs[tr.LogID] || tr.ReceiptNo != rcpt.ReceiptNo {
			t.Errorf("transaction must point to its source log row: %+v", tr)
		}
		if tr.IsReverse {
			reverse++
			if tr.SourceCurrency != "IDR" || tr.TargetCurrency != "USD" || tr.CurrencyCode != "USD" {
				t.Errorf("unexpected reverse row %+v", tr)
			}
		}
	}
	if reverse != 1 {
		t.Errorf("expected exactly 1 reverse row, got %d", reverse)
	}
	logs, _, _ = repo.ListExchangeRateLogs(ctx, repository.ExchangeRateLogFilter{HeaderID: rcpt.HeaderID})
	for _, l := range logs {
		if l.Status != model.ExRateLogSent || len(l.TransactionIDs) == 0 {
			t.Errorf("log must be SENT with transaction ids: %+v", l)
		}
	}

	// Semua kurs KMK sudah terkirim → antre manual dilewati.
	res, _ = fin.QueueExchangeRates(ctx, "KMK-TEST")
	if len(res.Queued) != 0 || len(res.Skipped) != 1 {
		t.Errorf("already sent KMK must be skipped: %+v", res)
	}

	// Koreksi kurs USD (kiriman baru, isi berbeda) → log baru, transaksi baru dengan log_id baru.
	payload.Rates = []model.ExchangeRateItem{{CurrencyCode: "USD", Rate: 16600, Unit: 1}}
	corr, err := repo.InsertExchangeRateReceipt(ctx, payload, []byte(`{}`), repository.ExchangeRateReceiptMeta{ReceivedVia: "PANEL", ReceivedBy: "finance01"})
	if err != nil || corr.Duplicate {
		t.Fatalf("correction must not be duplicate: %+v %v", corr, err)
	}
	if res, err = fin.QueueExchangeRateReceipt(ctx, corr.HeaderID); err != nil || len(res.Queued) != 1 {
		t.Fatalf("correction queue %+v %v", res, err)
	}
	sync.PushDocumentsToSAP(ctx)
	trans, _, _ = repo.ListExchangeRateTransactions(ctx, repository.ExchangeRateLogFilter{LogID: corr.LogIDs[0]})
	if len(trans) != 2 || trans[0].KMKRate != 16600 {
		t.Errorf("correction transactions must reference the new log row: %+v", trans)
	}
}

func TestIntegration_ExchangeRateSupersedeAndFailure(t *testing.T) {
	ctx, repo, fin, sync := setupIntegration(t)
	payload := &model.MaximoExchangeRatePayload{
		Event: "KURS", Source: "BPI",
		Period: model.ExchangeRatePeriod{KMKNumber: "KMK-SUP", ValidFrom: "2026-12-01", ValidTo: "2026-12-07"},
		Rates:  []model.ExchangeRateItem{{CurrencyCode: "USD", Rate: 16500, Unit: 1}},
	}
	first, _ := repo.InsertExchangeRateReceipt(ctx, payload, nil, repository.ExchangeRateReceiptMeta{})
	res1, err := fin.QueueExchangeRateReceipt(ctx, first.HeaderID)
	if err != nil || len(res1.Queued) != 1 {
		t.Fatalf("queue first %+v %v", res1, err)
	}
	// Kiriman baru sebelum dokumen pertama terkirim → rate lama SUPERSEDED dan dokumennya dihapus.
	payload.Rates[0].Rate = 16550
	second, _ := repo.InsertExchangeRateReceipt(ctx, payload, nil, repository.ExchangeRateReceiptMeta{})
	if second.SupersededLog != 1 {
		t.Fatalf("old log must be superseded: %+v", second)
	}
	if docs, _ := repo.ListDocumentsByType(ctx, model.DocTypeExchangeRate, 10); len(docs) != 0 {
		t.Fatalf("orphan document of superseded log must be removed, got %d", len(docs))
	}
	res2, _ := fin.QueueExchangeRateReceipt(ctx, second.HeaderID)

	// SAP menolak dokumen → log FAILED, tidak ada transaksi.
	sync.afterPushRejected(ctx, model.Document{DocType: model.DocTypeExchangeRate, DocumentNo: res2.Queued[0]}, "403 blocked by UCON")
	logs, _, _ := repo.ListExchangeRateLogs(ctx, repository.ExchangeRateLogFilter{LogID: second.LogIDs[0]})
	if len(logs) != 1 || logs[0].Status != model.ExRateLogFailed || !strings.Contains(logs[0].ErrorMessage, "UCON") {
		t.Fatalf("log must be FAILED with reason: %+v", logs)
	}
	if _, total, _ := repo.ListExchangeRateTransactions(ctx, repository.ExchangeRateLogFilter{KMK: "KMK-SUP"}); total != 0 {
		t.Fatalf("failed rate must not create transactions, got %d", total)
	}
	// Antre manual mengambil rate FAILED ke dokumen baru.
	res3, err := fin.QueueExchangeRates(ctx, "KMK-SUP")
	if err != nil || len(res3.Queued) != 1 || res3.LogIDs[0] != second.LogIDs[0] {
		t.Fatalf("manual requeue of failed rate %+v %v", res3, err)
	}
}

func TestIntegration_SupplierInvoiceUpload(t *testing.T) {
	ctx, repo, fin, sync := setupIntegration(t)
	res, err := fin.UploadSupplierInvoices(ctx, "bt.csv", "finance01", []byte(invoiceCSV))
	if err != nil || res.Batch.Status != "QUEUED" || len(res.Invoices) != 2 {
		t.Fatalf("unexpected upload %+v %v", res, err)
	}
	if n := sync.PushDocumentsToSAP(ctx); n != 2 {
		t.Fatalf("expected 2 invoices pushed, got %d", n)
	}
	res, err = fin.UploadSupplierInvoices(ctx, "bt.csv", "finance01", []byte(invoiceCSV))
	if err != nil || res.Batch.Status != "REJECTED" || len(res.Batch.Errors) != 2 {
		t.Fatalf("re-upload of posted invoices must be rejected: %+v %v", res, err)
	}
	list, _ := fin.ListSupplierInvoices(ctx, 0, 10)
	if len(list) != 2 || list[0].Status != "success" || list[0].InvoicingParty == "" {
		t.Errorf("unexpected monitoring list %+v", list)
	}
	batches, _ := repo.ListUploadBatches(ctx, 10)
	if len(batches) != 2 || batches[0].Status != "REJECTED" || len(batches[0].Errors) != 2 {
		t.Errorf("unexpected batches %+v", batches)
	}
}

func TestIntegration_AssetParkApprovePost(t *testing.T) {
	ctx, repo, fin, sync := setupIntegration(t)
	req := model.AssetAcquisitionRequest{Reference: "AQ-1", MasterFixedAsset: "50000000", DocumentDate: "2026-11-05", PostingDate: "2026-11-05",
		Amount: 250000000, OffsettingAccount: "199999", ParkedBy: "maker"}

	if _, err := fin.ParkAssetAcquisition(ctx, req); err == nil {
		t.Fatal("parking must fail when asset is not synced yet")
	}
	if _, err := repo.UpsertFixedAssets(ctx, []model.FixedAsset{{CompanyCode: "1000", MasterFixedAsset: "50000000", FixedAsset: "0", Description: "Pompa", Raw: []byte(`{}`)}}); err != nil {
		t.Fatal(err)
	}
	a, err := fin.ParkAssetAcquisition(ctx, req)
	if err != nil || a.Status != "PARKED" {
		t.Fatalf("park failed: %+v %v", a, err)
	}
	if _, err := fin.ParkAssetAcquisition(ctx, req); err == nil {
		t.Error("duplicate reference must be rejected")
	}
	if _, err := fin.ApproveAssetAcquisition(ctx, a.ID, "checker"); err == nil {
		t.Fatal("approve must require Print Form first")
	}
	if p, err := fin.PrintAssetAcquisition(ctx, a.ID, "checker"); err != nil || p.PrintedAt == nil {
		t.Fatalf("print failed: %+v %v", p, err)
	}
	if _, err := fin.ApproveAssetAcquisition(ctx, a.ID, "MAKER"); err == nil {
		t.Fatal("maker must not approve own parking")
	}
	a, err = fin.ApproveAssetAcquisition(ctx, a.ID, "checker")
	if err != nil || a.Status != "APPROVED" || a.ApprovedBy != "checker" {
		t.Fatalf("approve failed: %+v %v", a, err)
	}
	if _, err := fin.RejectAssetAcquisition(ctx, a.ID, "checker", "x"); err == nil {
		t.Error("approved parking must not be rejectable")
	}
	if n := sync.PushDocumentsToSAP(ctx); n != 1 {
		t.Fatalf("expected 1 asset doc pushed, got %d", n)
	}
	a, _ = repo.GetAssetAcquisition(ctx, a.ID)
	if a.Status != "POSTED" || a.SAPDocumentNo == "" {
		t.Errorf("asset must be POSTED with SAP doc no: %+v", a)
	}
}

func TestIntegration_GLUpsertAndFilter(t *testing.T) {
	ctx, repo, _, _ := setupIntegration(t)
	d1, d2 := "2026-11-01", "2026-11-05"
	items := []model.GLLineItem{
		{Key: "K1", CompanyCode: "5110", FiscalYear: "2026", AccountingDocument: "100", LedgerGLLineItem: "1", AccountingDocumentType: "SA", PostingDate: &d1, GLAccount: "513043", AmountInCompanyCodeCurrency: 10, Raw: []byte(`{}`)},
		{Key: "K2", CompanyCode: "5110", FiscalYear: "2026", AccountingDocument: "200", LedgerGLLineItem: "1", AccountingDocumentType: "KR", PostingDate: &d2, GLAccount: "211001", AmountInCompanyCodeCurrency: 20, Raw: []byte(`{}`)},
	}
	if n, err := repo.UpsertGLLineItems(ctx, items); err != nil || n != 2 {
		t.Fatalf("upsert: %d %v", n, err)
	}
	items[0].AmountInCompanyCodeCurrency = 15
	_, _ = repo.UpsertGLLineItems(ctx, items[:1])

	all, err := repo.ListGLLineItems(ctx, repository.GLLineItemFilter{DocTypes: []string{}})
	if err != nil || len(all) != 2 {
		t.Fatalf("expected 2 rows with empty doc types, got %d %v", len(all), err)
	}
	inv, _ := repo.ListGLLineItems(ctx, repository.GLLineItemFilter{DocTypes: []string{"KR"}})
	if len(inv) != 1 || inv[0].Key != "K2" {
		t.Errorf("doc type filter failed: %+v", inv)
	}
	ranged, _ := repo.ListGLLineItems(ctx, repository.GLLineItemFilter{FromDate: "2026-11-02", ToDate: "2026-11-30", Search: "200"})
	if len(ranged) != 1 {
		t.Errorf("date/search filter failed: %+v", ranged)
	}
	k1, _ := repo.ListGLLineItems(ctx, repository.GLLineItemFilter{Search: "513043"})
	if len(k1) != 1 || k1[0].AmountInCompanyCodeCurrency != 15 {
		t.Errorf("upsert must update amount: %+v", k1)
	}
}

func TestIntegration_SkippedAndStaleRecovery(t *testing.T) {
	ctx, repo, fin, sync := setupIntegration(t)
	_, _ = repo.Pool.Exec(ctx, `UPDATE sap_endpoints SET is_active = false WHERE service_code = 'BUDGET'`)
	sup, err := fin.SupplementBudget(ctx, model.BudgetSupplementRequest{MainAccount: "CC9", BudgetCode: "B9", Amount: 10})
	if err != nil {
		t.Fatal(err)
	}
	sync.PushDocumentsToSAP(ctx)
	if s := docStatus(t, ctx, repo, model.DocTypeBudget, sup.DocumentNo); s != "skipped" {
		t.Fatalf("inactive endpoint must mark skipped, got %s", s)
	}
	// Belum 10 menit: tidak diambil ulang.
	docs, _ := repo.FetchAndLockPendingDocuments(ctx, 10)
	if len(docs) != 0 {
		t.Fatalf("skipped doc must wait before retry, got %d", len(docs))
	}
	_, _ = repo.Pool.Exec(ctx, `UPDATE documents SET last_attempt_at = NOW() - INTERVAL '11 minutes'`)
	_, _ = repo.Pool.Exec(ctx, `UPDATE sap_endpoints SET is_active = true WHERE service_code = 'BUDGET'`)
	if n := sync.PushDocumentsToSAP(ctx); n != 1 {
		t.Fatalf("skipped doc must be retried after endpoint re-activated, got %d", n)
	}

	// Dokumen macet di 'processing' (worker crash) TIDAK dikirim ulang otomatis (bisa jadi sudah terbentuk
	// di SAP); ditandai error_data agar dicek manual (PRD Idempotency).
	sup2, _ := fin.SupplementBudget(ctx, model.BudgetSupplementRequest{MainAccount: "CC8", BudgetCode: "B8", Amount: 10})
	_, _ = repo.Pool.Exec(ctx, `UPDATE documents SET status = 'processing', is_processing = TRUE, last_attempt_at = $2 WHERE document_no = $1`, sup2.DocumentNo, time.Now().Add(-15*time.Minute))
	if n := sync.PushDocumentsToSAP(ctx); n != 0 {
		t.Fatalf("stale processing doc must not be re-sent automatically, got %d", n)
	}
	if s := docStatus(t, ctx, repo, model.DocTypeBudget, sup2.DocumentNo); s != "error_data" {
		t.Fatalf("stale processing doc must become error_data, got %s", s)
	}
}

// PRD Idempotency: dokumen yang sudah is_sent tidak pernah diklaim lagi oleh dispatcher, dan klaim atomik
// tidak bisa diambil dua worker sekaligus.
func TestIntegration_IdempotencyFlags(t *testing.T) {
	ctx, repo, _, _ := setupIntegration(t)
	doc := model.Document{DocType: "GRN", DocumentNo: "GR-IDEM-1", FlowType: "forward", GroupID: "GRP-GRN-GR-IDEM-1",
		RawPayload: []byte(`{"BPIGRNUMBER":"GR-IDEM-1"}`), SAPPayload: []byte(`{}`), Status: "pending", SyncBackStatus: "pending"}
	if err := repo.UpsertCoreDocument(ctx, doc); err != nil {
		t.Fatal(err)
	}
	first, err := repo.FetchAndLockPendingDocuments(ctx, 10)
	if err != nil || len(first) != 1 {
		t.Fatalf("first claim: %d %v", len(first), err)
	}
	if again, _ := repo.FetchAndLockPendingDocuments(ctx, 10); len(again) != 0 {
		t.Fatalf("document being processed must not be claimed twice, got %d", len(again))
	}
	if err := repo.UpdateSAPSuccess(ctx, first[0].ID, "5000000123", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	var isSent, isProcessing bool
	var key string
	if err := repo.Pool.QueryRow(ctx, `SELECT is_sent, is_processing, idempotency_key FROM documents WHERE id = $1`, first[0].ID).Scan(&isSent, &isProcessing, &key); err != nil {
		t.Fatal(err)
	}
	if !isSent || isProcessing || key != "GRN:GR-IDEM-1:forward" {
		t.Fatalf("flags after success: sent=%v processing=%v key=%q", isSent, isProcessing, key)
	}
	// Status dipaksa pending (mis. edit manual) tetap tidak terkirim ulang karena is_sent.
	_, _ = repo.Pool.Exec(ctx, `UPDATE documents SET status = 'pending' WHERE id = $1`, first[0].ID)
	if again, _ := repo.FetchAndLockPendingDocuments(ctx, 10); len(again) != 0 {
		t.Fatal("is_sent document must never be claimed again")
	}
}

func TestIntegration_POBudgetLockPerMainAccount(t *testing.T) {
	ctx, repo, _, sync := setupIntegration(t)
	_ = repo.UpsertBudgetMaster(ctx, model.BudgetMaster{BudgetCombination: "513043-28011", BudgetYear: 2027, ApprovedBudget: 1000})
	_ = repo.UpsertBudgetMaster(ctx, model.BudgetMaster{BudgetCombination: "513044-28011", BudgetYear: 2027, ApprovedBudget: 100})

	po := func(qty2 float64) []byte {
		return []byte(fmt.Sprintf(`{"PONUM":"4500099001","VENDOR":"V1","ORDERDATE":"2026-11-05","LINES":[
			{"POLINENUM":1,"ITEMNUM":"A","QTY":2,"UNITCOST":200,"BUDGETCODE":"28011","MAINACCOUNT":"513043","DEPARTMENT":"51101101","BUDGETYEAR":"2027"},
			{"POLINENUM":2,"ITEMNUM":"B","QTY":1,"UNITCOST":100,"BUDGETCODE":"28011","MAINACCOUNT":"513043","DEPARTMENT":"51101102","BUDGETYEAR":"2027"},
			{"POLINENUM":3,"ITEMNUM":"C","QTY":%g,"UNITCOST":50,"BUDGETCODE":"28011","MAINACCOUNT":"513044","BUDGETYEAR":"2027"}]}`, qty2))
	}
	if _, err := sync.TransformPO(ctx, po(1)); err != nil {
		t.Fatal(err)
	}
	locks, _ := repo.ListBudgetLocks(ctx, "RESERVED", 10)
	amounts := map[string]float64{}
	for _, l := range locks {
		if l.BudgetYear != 2027 {
			t.Errorf("BUDGETYEAR must be used, got %d", l.BudgetYear)
		}
		amounts[l.ReferenceDocNo] = l.LockAmount
	}
	// Dua baris 513043 (cost center berbeda) digabung menjadi satu kombinasi MainAccount-BudgetCode.
	if amounts["4500099001|513043-28011"] != 500 || amounts["4500099001|513044-28011"] != 50 || len(amounts) != 2 {
		t.Fatalf("unexpected PO locks %v", amounts)
	}
	// Revisi PO melebihi pagu 513044 (3 x 50 = 150 > 100): ditolak dan seluruh lock PO ini dilepas.
	if _, err := sync.TransformPO(ctx, po(3)); err == nil {
		t.Fatal("expected budget deficit on revised PO")
	}
	if active, _ := repo.ListBudgetLocks(ctx, "RESERVED", 10); len(active) != 0 {
		t.Errorf("all PO locks must be released after rejected revision, got %+v", active)
	}
}

type fakeMaximoWriter struct {
	failKey string
	calls   [][]model.MxInvoiceRow
	next    int64
}

func (w *fakeMaximoWriter) WriteMxInvoiceMessage(_ context.Context, rows []model.MxInvoiceRow, _ bool) ([]int64, error) {
	if w.failKey != "" && rows[0].InvoiceNum == w.failKey {
		return nil, fmt.Errorf("simulasi: koneksi SQL Server putus")
	}
	w.calls = append(w.calls, rows)
	ids := make([]int64, len(rows))
	for i := range rows {
		w.next++
		ids[i] = w.next
	}
	return ids, nil
}

func TestIntegration_ExportToMaximo(t *testing.T) {
	ctx, repo, fin, _ := setupIntegration(t)
	_, _ = repo.Pool.Exec(ctx, `TRUNCATE maximo_invoice_exports`)
	d := "2026-11-05"
	_, _ = repo.UpsertGLLineItems(ctx, []model.GLLineItem{
		// Jurnal SA dengan cost center -> JOURNAL.
		{Key: "J1", CompanyCode: "1000", FiscalYear: "2026", AccountingDocument: "10000123", LedgerGLLineItem: "000001", AccountingDocumentType: "SA", DebitCreditCode: "S", GLAccount: "513043", CostCenter: "10081", ProfitCenter: "P2000", PostingDate: &d, Raw: []byte(`{"AmountInGlobalCurrency":"100","GlobalCurrency":"USD"}`)},
		{Key: "J2", CompanyCode: "1000", FiscalYear: "2026", AccountingDocument: "10000123", LedgerGLLineItem: "000002", AccountingDocumentType: "SA", DebitCreditCode: "H", GLAccount: "141000", PostingDate: &d, Raw: []byte(`{"AmountInGlobalCurrency":"-100"}`)},
		// Jurnal SA tanpa cost center -> tidak dikirim.
		{Key: "J3", CompanyCode: "1000", FiscalYear: "2026", AccountingDocument: "10000124", LedgerGLLineItem: "000001", AccountingDocumentType: "SA", DebitCreditCode: "S", GLAccount: "513043", PostingDate: &d, Raw: []byte(`{}`)},
		// Invoice KR dengan baris supplier -> INVOICE.
		{Key: "K1", CompanyCode: "1000", FiscalYear: "2026", AccountingDocument: "19000001", LedgerGLLineItem: "000001", AccountingDocumentType: "KR", DebitCreditCode: "H", GLAccount: "211001", Supplier: "V100", ProfitCenter: "P1000", PostingDate: &d, Raw: []byte(`{"AmountInGlobalCurrency":"-25","GlobalCurrency":"USD"}`)},
		{Key: "K2", CompanyCode: "1000", FiscalYear: "2026", AccountingDocument: "19000001", LedgerGLLineItem: "000002", AccountingDocumentType: "KR", DebitCreditCode: "S", GLAccount: "516044", CostCenter: "60001", PostingDate: &d, Raw: []byte(`{"AmountInGlobalCurrency":"25"}`)},
	})

	// Tanpa writer hanya dry run yang boleh.
	if _, err := fin.ExportToMaximo(ctx, MaximoExportOptions{}); err == nil {
		t.Fatal("export without writer must fail")
	}
	dry, err := fin.ExportToMaximo(ctx, MaximoExportOptions{DryRun: true})
	if err != nil || len(dry.Messages) != 2 {
		t.Fatalf("dry run: %+v %v", dry, err)
	}
	inv := dry.Messages[0]
	if inv.SourceType != "INVOICE" || inv.SourceKey != "1000/2026/19000001" || inv.Rows[0].Vendor != "V100" || inv.Rows[0].LineCost != 25 ||
		inv.Rows[0].SiteID != "P1000" || inv.Rows[0].BudgetNum != "600012026" || inv.Rows[0].CostLineNum != "19000001" {
		t.Errorf("invoice row wrong: %+v", inv.Rows[0])
	}
	if dry.Messages[1].SourceType != "JOURNAL" || dry.Messages[1].SourceKey != "1000/2026/10000123" || dry.Messages[1].Rows[0].LineCost != 100 {
		t.Errorf("only SA journals with cost center must be exported as JOURNAL: %+v", dry.Messages[1])
	}

	w := &fakeMaximoWriter{failKey: "10000123", next: 4768700}
	fin.MaximoWriter = w
	res, err := fin.ExportToMaximo(ctx, MaximoExportOptions{})
	if err != nil || res.Exported != 1 || res.Failed != 1 {
		t.Fatalf("first export: %+v %v", res, err)
	}
	// Jurnal yang gagal dicoba lagi; invoice yang sudah EXPORTED tidak ditulis dua kali.
	w.failKey = ""
	res, err = fin.ExportToMaximo(ctx, MaximoExportOptions{})
	if err != nil || res.Exported != 1 || res.Failed != 0 || res.Messages[0].SourceType != "JOURNAL" {
		t.Fatalf("retry export: %+v %v", res, err)
	}
	res, _ = fin.ExportToMaximo(ctx, MaximoExportOptions{})
	if res.Exported != 0 {
		t.Errorf("nothing left to export, got %d", res.Exported)
	}
	exports, _ := repo.ListMaximoExports(ctx, 10)
	got := map[string]model.MaximoExport{}
	for _, e := range exports {
		got[e.SourceType] = e
	}
	if got["INVOICE"].Status != "EXPORTED" || got["INVOICE"].TransIDs != "4768701" || got["JOURNAL"].Status != "EXPORTED" {
		t.Errorf("unexpected export history %+v", exports)
	}
}

func TestIntegration_ReimbursementPolicyMapping(t *testing.T) {
	ctx, repo, fin, _ := setupIntegration(t)
	_, _ = repo.Pool.Exec(ctx, `TRUNCATE employee_vendor_mappings`)
	maps, err := repo.ListReimbursementMappings(ctx)
	if err != nil || len(maps) != 22 {
		t.Fatalf("expected 22 seeded mappings, got %d %v", len(maps), err)
	}

	n, rowErrs, err := fin.ImportEmployeeVendors(ctx, "vendor.csv", []byte("Vendor Code,Comment (CIP/Non CIP)\nEMP-CIP,CIP\nEMP-X,Non CIP\n"))
	if err != nil || len(rowErrs) > 0 || n != 2 {
		t.Fatalf("vendor import failed: %d %v %v", n, rowErrs, err)
	}

	// Baris 3 & 4 policyCSV tidak bisa dipetakan -> seluruh file ditolak.
	res, err := fin.UploadSupplierInvoices(ctx, "p.csv", "finance01", []byte(policyCSV))
	if err != nil || res.Batch.Status != "REJECTED" || len(res.Batch.Errors) != 2 {
		t.Fatalf("expected rejection with 2 errors, got %+v %v", res, err)
	}

	lines := strings.Split(strings.TrimSpace(policyCSV), "\n")
	okCSV := strings.Join(lines[:3], "\n") + "\n"
	res, err = fin.UploadSupplierInvoices(ctx, "p.csv", "finance01", []byte(okCSV))
	if err != nil || res.Batch.Status != "QUEUED" || len(res.Invoices) != 2 {
		t.Fatalf("expected 2 invoices queued, got %+v %v", res, err)
	}
	docs, _ := repo.ListDocumentsByType(ctx, model.DocTypeSupplierInvoice, 10)
	gl := map[string]string{}
	for _, d := range docs {
		var p model.SAPSupplierInvoicePayload
		_ = json.Unmarshal(d.SAPPayload, &p)
		gl[d.DocumentNo] = p.ToSupplierInvoiceItemGLAcct[0].GLAccount
		if !strings.Contains(string(d.RawPayload), `"BudgetCode"`) {
			t.Errorf("raw payload must keep resolved budget code: %s", d.RawPayload)
		}
	}
	// MED-001: vendor CIP + Medical Claim – Outpatient -> 515018; BT-002: kolom Non CIP + Domestic -> 615027.
	if gl["MED-001"] != "515018" || gl["BT-002"] != "615027" {
		t.Errorf("unexpected GL resolution %v", gl)
	}
}

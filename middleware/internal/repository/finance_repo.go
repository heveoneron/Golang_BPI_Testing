package repository

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

//go:embed migrations/finance.sql
var financeMigrationSQL string

//go:embed migrations/enhancement.sql
var enhancementMigrationSQL string

// ErrAlreadyPosted dikembalikan saat dokumen dengan kunci yang sama sudah sukses diposting ke SAP.
var ErrAlreadyPosted = errors.New("a document with the same number is already posted to SAP")

// ErrNotFound dikembalikan saat data yang dicari tidak ada.
var ErrNotFound = errors.New("not found")

// nullIfEmpty mengubah string kosong menjadi NULL untuk kolom DATE / opsional.
func nullIfEmpty(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

// MigrateFinance membuat tabel RICEF 1-9 dan mendaftarkan endpoint SAP baru.
// Endpoint di-seed dengan ON CONFLICT DO NOTHING agar perubahan dari Panel tidak tertimpa,
// dan tanpa password (Engine memakai SAP_PASS dari .env bila password kosong).
func (r *PostgresRepository) MigrateFinance(ctx context.Context) error {
	if r.Pool == nil {
		return nil
	}
	var errs []string
	if err := r.EnsureSAPEndpointsTable(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("ensure sap_endpoints: %v", err))
	}
	if err := r.EnsureDefaultValues(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("ensure default values: %v", err))
	}
	// Pastikan kolom idempotency pada documents selalu tersedia lebih dulu walau migrasi lain bermasalah.
	for _, ddl := range []string{
		`ALTER TABLE documents ADD COLUMN IF NOT EXISTS is_sent BOOLEAN NOT NULL DEFAULT FALSE`,
		`ALTER TABLE documents ADD COLUMN IF NOT EXISTS is_processing BOOLEAN NOT NULL DEFAULT FALSE`,
		`ALTER TABLE documents ADD COLUMN IF NOT EXISTS sent_at TIMESTAMP WITH TIME ZONE`,
		`ALTER TABLE documents ADD COLUMN IF NOT EXISTS idempotency_key VARCHAR(255) GENERATED ALWAYS AS (doc_type || ':' || document_no || ':' || COALESCE(flow_type, 'forward')) STORED`,
	} {
		if _, err := r.Pool.Exec(ctx, ddl); err != nil {
			errs = append(errs, fmt.Sprintf("ensure documents column (%s): %v", ddl, err))
		}
	}
	if _, err := r.Pool.Exec(ctx, financeMigrationSQL); err != nil {
		errs = append(errs, fmt.Sprintf("finance migration: %v", err))
	}
	if _, err := r.Pool.Exec(ctx, enhancementMigrationSQL); err != nil {
		errs = append(errs, fmt.Sprintf("enhancement migration: %v", err))
	}
	if err := r.EnsureGLDocumentTypes(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("ensure gl document types: %v", err))
	}
	if err := r.EnsureExchangeRateLogTables(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("ensure exchange rate log tables: %v", err))
	}
	if err := r.EnsureAllowedExchangeRateCurrencies(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("ensure allowed exchange rate currencies: %v", err))
	}
	if err := r.EnsureAssetDocumentNumberColumn(ctx); err != nil {
		errs = append(errs, fmt.Sprintf("ensure asset document_number: %v", err))
	}
	if len(errs) > 0 {
		log.Printf("[ERROR] Peringatan migrasi finance/enhancement: %s", strings.Join(errs, " | "))
	}

	baseURL := strings.TrimSpace(os.Getenv("SAP_BASE_URL"))
	if baseURL == "" {
		baseURL = "MOCK"
	}

	type seed struct {
		code, name, scenario, version, path, csrf, user string
		active                                          bool
	}
	seeds := []seed{
		{model.DocTypeBudget, "Cost Center Budget Supplement & Transfer (endpoint TBD)", "TBD", "v4", "/TBD/CostCenterBudget", "", "", false},
		{model.DocTypeJournalGI, "Journal Entry GI (SOAP XML)", "SAP_COM_0002", "soap", "/sap/bc/srt/scs_ext/sap/journalentrycreaterequestconfi", "", "Y_BPI_CU_SAP_COM_0002", true},
		{model.ServiceGLLineItems, "G/L Account Line Items Query (OData v2)", "SAP_COM_0303", "v2", "/sap/opu/odata/sap/API_GLACCOUNTLINEITEM/GLAccountLineItem", "", "Y_BPI_CU_SAP_COM_0303", true},
		{model.ServicePaymentProposal, "Payment Proposal CDS (OData v2)", "YY1_PAYMENTPROPOSAL", "v2", "/sap/opu/odata/sap/YY1_PAYMENTPROPOSAL_CDS/YY1_PaymentProposal", "", "Y_BPI_CU_PAYMENTPROPOSAL", true},
		{model.DocTypeExchangeRate, "Currency Exchange Rate KMK (OData v4)", "Z_ZFI_COM_0001", "v4", "/sap/opu/odata4/sap/z_fi_sb_currencyexchangerate/srvd_a2x/sap/z_fi_sd_currencyexchangerate/0001/CurrencyExchangeRate", "/sap/opu/odata4/sap/z_fi_sb_currencyexchangerate/srvd_a2x/sap/z_fi_sd_currencyexchangerate/0001/", "Z_BPI_CU_ZFI_COM_0001", true},
		{model.DocTypeSupplierInvoice, "Supplier Invoice Reimbursement & Business Trip (OData v2)", "SAP_COM_0057", "v2", "/sap/opu/odata/sap/API_SUPPLIERINVOICE_PROCESS_SRV/A_SupplierInvoice", "/sap/opu/odata/sap/API_SUPPLIERINVOICE_PROCESS_SRV/", "Y_BPI_CU_SAP_COM_0057", true},
		{model.ServiceFixedAsset, "Fixed Asset Master Data (OData v4)", "SAP_COM_0A93", "v4", "/sap/opu/odata4/sap/api_fixedasset/srvd_a2x/sap/fixedasset/0001/FixedAsset", "", "Y_BPI_CU_SAP_COM_0A93", true},
		{model.ServiceFixedAssetCreate, "Fixed Asset Master Create (OData v4)", "SAP_COM_0A93", "v4", "/sap/opu/odata4/sap/api_fixedasset/srvd_a2x/sap/fixedasset/0001/FixedAsset/SAP__self.CreateMasterFixedAsset", "/sap/opu/odata4/sap/api_fixedasset/srvd_a2x/sap/fixedasset/0001/FixedAsset", "Y_BPI_CU_SAP_COM_0A93", true},
		{model.DocTypeAssetAcq, "Fixed Asset Acquisition Post (OData v4)", "SAP_COM_0A95", "v4", "/sap/opu/odata4/sap/api_fixedassetacquisition/srvd_a2x/sap/fixedassetacquisition/0001/FixedAssetAcquisition/SAP__self.Post", "/sap/opu/odata4/sap/api_fixedassetacquisition/srvd_a2x/sap/fixedassetacquisition/0001/FixedAssetAcquisition", "Y_BPI_CU_SAP_COM_0A95", true},
	}
	for _, s := range seeds {
		_, err := r.Pool.Exec(ctx, `
			INSERT INTO sap_endpoints (service_code, service_name, scenario_id, odata_version, base_url, endpoint_path, csrf_path, username, password, is_active)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, '', $9)
			ON CONFLICT (service_code) DO NOTHING
		`, s.code, s.name, s.scenario, s.version, baseURL, s.path, nullIfEmpty(s.csrf), s.user, s.active)
		if err != nil {
			return fmt.Errorf("seed endpoint %s: %w", s.code, err)
		}
	}
	if err := r.seedValuationClassGLMappings(ctx); err != nil {
		return fmt.Errorf("seed valuation class gl mapping: %w", err)
	}
	if err := r.seedReimbursementMappings(ctx); err != nil {
		return fmt.Errorf("seed reimbursement mapping: %w", err)
	}
	if err := r.seedOffsettingAccounts(ctx); err != nil {
		return fmt.Errorf("seed offsetting accounts: %w", err)
	}
	if err := r.seedMaterialConfigSTDSERVICE(ctx); err != nil {
		return fmt.Errorf("seed material config STDSERVICE: %w", err)
	}
	if err := r.seedMaterialConfigMaximoValues(ctx); err != nil {
		return fmt.Errorf("seed material config Maximo values: %w", err)
	}
	if err := r.seedUOMMappingsMasterV2(ctx); err != nil {
		return fmt.Errorf("seed uom mappings master v2: %w", err)
	}
	if err := r.seedMaterialConfigValuationClassNew(ctx); err != nil {
		return fmt.Errorf("seed material config valuation class new: %w", err)
	}
	if err := r.EnsureDefaultValues(ctx); err != nil {
		return fmt.Errorf("seed default values: %w", err)
	}
	return nil
}

// ===================== Dokumen generik =====================

// QueueDocument menyimpan dokumen baru berstatus pending. Dokumen dengan kunci sama yang sudah
// sukses tidak ditimpa (ErrAlreadyPosted).
func (r *PostgresRepository) QueueDocument(ctx context.Context, doc model.Document) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	if doc.ID == uuid.Nil {
		doc.ID = uuid.New()
	}
	if doc.FlowType == "" {
		doc.FlowType = "forward"
	}
	if doc.GroupID == "" {
		doc.GroupID = fmt.Sprintf("GRP-%s-%s", doc.DocType, doc.DocumentNo)
	}
	tag, err := r.Pool.Exec(ctx, `
		INSERT INTO documents (
			id, doc_type, document_no, flow_type, group_id, raw_payload, sap_payload,
			status, retry_count, sync_back_status, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', 0, 'pending', NOW(), NOW())
		ON CONFLICT (doc_type, document_no, flow_type) DO UPDATE SET
			raw_payload = EXCLUDED.raw_payload,
			sap_payload = EXCLUDED.sap_payload,
			status = 'pending',
			retry_count = 0,
			error_message = NULL,
			sap_response = NULL,
			is_sent = FALSE,
			is_processing = FALSE,
			sent_at = NULL,
			updated_at = NOW()
		WHERE documents.status <> 'success'
	`, doc.ID, doc.DocType, doc.DocumentNo, doc.FlowType, doc.GroupID, doc.RawPayload, doc.SAPPayload)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadyPosted
	}
	return nil
}

// SAPBaseURLUsage adalah jumlah endpoint SAP per base URL.
type SAPBaseURLUsage struct {
	BaseURL string `json:"base_url"`
	Count   int    `json:"endpoints"`
}

// ListSAPBaseURLs merangkum base URL yang dipakai seluruh endpoint di sap_endpoints.
func (r *PostgresRepository) ListSAPBaseURLs(ctx context.Context) ([]SAPBaseURLUsage, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, `SELECT base_url, COUNT(*) FROM sap_endpoints GROUP BY base_url ORDER BY COUNT(*) DESC, base_url`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SAPBaseURLUsage
	for rows.Next() {
		var u SAPBaseURLUsage
		if err := rows.Scan(&u.BaseURL, &u.Count); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// SetSAPBaseURL memindahkan semua endpoint ke base URL baru; endpoint MOCK ikut dipindah hanya bila includeMock.
func (r *PostgresRepository) SetSAPBaseURL(ctx context.Context, baseURL string, includeMock bool) (int64, error) {
	if r.Pool == nil {
		return 0, fmt.Errorf("postgres pool not available")
	}
	tag, err := r.Pool.Exec(ctx, `
		UPDATE sap_endpoints SET base_url = $1, updated_at = NOW()
		WHERE base_url <> $1 AND ($2 OR UPPER(base_url) <> 'MOCK')`, baseURL, includeMock)
	if err != nil {
		return 0, err
	}
	syncConfig := tag.RowsAffected() > 0 || includeMock
	if !syncConfig {
		var hasNonMock bool
		if err := r.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM sap_endpoints WHERE UPPER(base_url) <> 'MOCK')`).Scan(&hasNonMock); err == nil && hasNonMock {
			syncConfig = true
		}
	}
	if syncConfig {
		if err := r.SetConfigValue(ctx, "sap_base_url", baseURL); err != nil {
			return tag.RowsAffected(), err
		}
	}
	return tag.RowsAffected(), nil
}

// ExistingDocumentNos mengembalikan nomor dokumen (forward) yang sudah ada di antrean untuk doc_type tertentu.
func (r *PostgresRepository) ExistingDocumentNos(ctx context.Context, docType string, docNos []string) (map[string]bool, error) {
	out := map[string]bool{}
	if r.Pool == nil || len(docNos) == 0 {
		return out, nil
	}
	rows, err := r.Pool.Query(ctx, `SELECT document_no FROM documents WHERE doc_type = $1 AND flow_type = 'forward' AND document_no = ANY($2)`, docType, docNos)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var no string
		if err := rows.Scan(&no); err != nil {
			return nil, err
		}
		out[no] = true
	}
	return out, rows.Err()
}

// GetDocumentStatus mengembalikan status dokumen (found=false bila belum ada).
func (r *PostgresRepository) GetDocumentStatus(ctx context.Context, docType, docNo string) (string, bool, error) {
	if r.Pool == nil {
		return "", false, nil
	}
	var status string
	err := r.Pool.QueryRow(ctx, `SELECT status FROM documents WHERE doc_type = $1 AND document_no = $2 AND flow_type = 'forward'`, docType, docNo).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return status, true, nil
}

// MarkDocumentSkipped menandai dokumen yang tidak dikirim karena mapping / endpoint nonaktif.
// Dokumen skipped diambil ulang otomatis oleh FetchAndLockPendingDocuments setelah jeda.
func (r *PostgresRepository) MarkDocumentSkipped(ctx context.Context, id uuid.UUID, reason string) error {
	if r.Pool == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `UPDATE documents SET status = 'skipped', is_processing = FALSE, error_message = $1, updated_at = NOW() WHERE id = $2`, reason, id)
	return err
}

// ListDocumentsByType menampilkan dokumen satu doc_type, terbaru dulu.
func (r *PostgresRepository) ListDocumentsByType(ctx context.Context, docType string, limit int) ([]model.Document, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT id, doc_type, document_no, flow_type, group_id, raw_payload, sap_payload, status, retry_count,
		       last_attempt_at, sap_document_no, sap_response, error_message, created_at, updated_at
		FROM documents WHERE doc_type = $1
		ORDER BY created_at DESC LIMIT $2
	`, docType, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Document
	for rows.Next() {
		var d model.Document
		if err := rows.Scan(&d.ID, &d.DocType, &d.DocumentNo, &d.FlowType, &d.GroupID, &d.RawPayload, &d.SAPPayload,
			&d.Status, &d.RetryCount, &d.LastAttemptAt, &d.SAPDocumentNo, &d.SAPResponse, &d.ErrorMessage, &d.CreatedAt, &d.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// ===================== RICEF 1: Budget =====================

func (r *PostgresRepository) ListBudgetMasters(ctx context.Context, year int) ([]model.BudgetMaster, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT m.id, m.budget_combination, m.budget_year, COALESCE(m.budget_code, ''), COALESCE(m.budget_type, ''),
		       m.approved_budget::float8,
		       (m.approved_budget - COALESCE((SELECT SUM(l.lock_amount) FROM budget_transaction_locks l
		            WHERE l.budget_combination = m.budget_combination AND l.budget_year = m.budget_year
		              AND l.lock_status IN ('RESERVED', 'COMMITTED')), 0))::float8 AS available,
		       m.remaining_budget_payment_based::float8, COALESCE(m.status, ''), m.updated_at
		FROM budget_masters m
		WHERE ($1 = 0 OR m.budget_year = $1)
		ORDER BY m.budget_year DESC, m.budget_combination ASC
	`, year)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.BudgetMaster
	for rows.Next() {
		var m model.BudgetMaster
		if err := rows.Scan(&m.ID, &m.BudgetCombination, &m.BudgetYear, &m.BudgetCode, &m.Type, &m.ApprovedBudget,
			&m.RemainingBudget, &m.RemainingBudgetPaymentBased, &m.Status, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// UpsertBudgetMaster menyimpan pagu. Field Type, RemainingBudgetPaymentBased, Status opsional
// (dokumen mapping Budget SAP Grow -> Maximo). Status kosong = APPR.
func (r *PostgresRepository) UpsertBudgetMaster(ctx context.Context, m model.BudgetMaster) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	if m.Status == "" {
		m.Status = "APPR"
	}
	_, err := r.Pool.Exec(ctx, `
		INSERT INTO budget_masters (budget_combination, budget_year, budget_code, budget_type, approved_budget, remaining_budget,
			remaining_budget_payment_based, status, updated_at)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), $5, $5, $6, $7, NOW())
		ON CONFLICT (budget_combination, budget_year) DO UPDATE
		SET approved_budget = EXCLUDED.approved_budget, remaining_budget = EXCLUDED.remaining_budget,
		    budget_code = EXCLUDED.budget_code, budget_type = EXCLUDED.budget_type,
		    remaining_budget_payment_based = EXCLUDED.remaining_budget_payment_based,
		    status = EXCLUDED.status, updated_at = NOW()
	`, m.BudgetCombination, m.BudgetYear, m.BudgetCode, m.Type, m.ApprovedBudget, m.RemainingBudgetPaymentBased, m.Status)
	return err
}

// availableBudgetTx mengunci baris budget_masters (FOR UPDATE) lalu menghitung sisa pagu.
// found=false bila kombinasi belum terdaftar.
func availableBudgetTx(ctx context.Context, tx pgx.Tx, combo string, year int, excludeType, excludeNo string) (float64, bool, error) {
	var approved float64
	err := tx.QueryRow(ctx, `
		SELECT approved_budget::float8 FROM budget_masters
		WHERE budget_combination = $1 AND budget_year = $2
		FOR UPDATE
	`, combo, year).Scan(&approved)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	var locked float64
	err = tx.QueryRow(ctx, `
		SELECT COALESCE(SUM(lock_amount), 0)::float8 FROM budget_transaction_locks
		WHERE budget_combination = $1 AND budget_year = $2 AND lock_status IN ('RESERVED', 'COMMITTED')
		  AND NOT (reference_doc_type = $3 AND reference_doc_no = $4)
	`, combo, year, excludeType, excludeNo).Scan(&locked)
	if err != nil {
		return 0, true, err
	}
	return approved - locked, true, nil
}

// CreateBudgetAdjustment menyimpan supplement / transfer. Untuk transfer, pagu asal dicek dan
// ditahan (lock BUDGET_TRANSFER) dalam satu transaksi agar tidak terpakai dua kali.
func (r *PostgresRepository) CreateBudgetAdjustment(ctx context.Context, adj *model.BudgetAdjustment) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if adj.AdjustmentType == "TRANSFER" {
		avail, found, err := availableBudgetTx(ctx, tx, adj.FromCombination, adj.BudgetYear, "BUDGET_TRANSFER", adj.DocumentNo)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("source budget %s for %d is not in the budget master", adj.FromCombination, adj.BudgetYear)
		}
		if avail < adj.Amount {
			return fmt.Errorf("source budget %s is insufficient: available %.2f, requested %.2f", adj.FromCombination, avail, adj.Amount)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO budget_transaction_locks (budget_combination, budget_year, reference_doc_type, reference_doc_no, lock_amount, lock_status, created_at, updated_at)
			VALUES ($1, $2, 'BUDGET_TRANSFER', $3, $4, 'RESERVED', NOW(), NOW())
			ON CONFLICT (reference_doc_type, reference_doc_no) DO UPDATE
			SET lock_amount = EXCLUDED.lock_amount, lock_status = 'RESERVED', updated_at = NOW()
		`, adj.FromCombination, adj.BudgetYear, adj.DocumentNo, adj.Amount); err != nil {
			return err
		}
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO budget_adjustments (document_no, adjustment_type, budget_year, from_combination, to_combination, amount, reason, requested_by, status, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, 'PENDING', NOW(), NOW())
		RETURNING id, created_at, updated_at
	`, adj.DocumentNo, adj.AdjustmentType, adj.BudgetYear, nullIfEmpty(adj.FromCombination), adj.ToCombination,
		adj.Amount, adj.Reason, adj.RequestedBy).Scan(&adj.ID, &adj.CreatedAt, &adj.UpdatedAt)
	if err != nil {
		return err
	}
	adj.Status = "PENDING"
	return tx.Commit(ctx)
}

// ApplyBudgetAdjustment menerapkan supplement / transfer ke budget_masters setelah SAP sukses.
func (r *PostgresRepository) ApplyBudgetAdjustment(ctx context.Context, docNo string) error {
	if r.Pool == nil {
		return nil
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	var adjType, fromCombo, toCombo, status string
	var year int
	var amount float64
	err = tx.QueryRow(ctx, `
		SELECT adjustment_type, COALESCE(from_combination, ''), to_combination, budget_year, amount::float8, status
		FROM budget_adjustments WHERE document_no = $1 FOR UPDATE
	`, docNo).Scan(&adjType, &fromCombo, &toCombo, &year, &amount, &status)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if status == "APPLIED" {
		return nil
	}

	addTo := func(combo string, delta float64) error {
		_, err := tx.Exec(ctx, `
			INSERT INTO budget_masters (budget_combination, budget_year, budget_code, approved_budget, remaining_budget, status, updated_at)
			VALUES ($1::text, $2, NULLIF(substring($1::text from position('-' in $1::text) + 1), ''), $3, $3, 'APPR', NOW())
			ON CONFLICT (budget_combination, budget_year) DO UPDATE
			SET approved_budget = budget_masters.approved_budget + $3,
			    remaining_budget = budget_masters.remaining_budget + $3,
			    updated_at = NOW()
		`, combo, year, delta)
		return err
	}

	if adjType == "TRANSFER" {
		if err := addTo(fromCombo, -amount); err != nil {
			return err
		}
		// Pagu asal sudah dikurangi langsung, sehingga lock penahan transfer dilepas.
		if _, err := tx.Exec(ctx, `
			UPDATE budget_transaction_locks SET lock_status = 'RELEASED', updated_at = NOW()
			WHERE reference_doc_type = 'BUDGET_TRANSFER' AND reference_doc_no = $1
		`, docNo); err != nil {
			return err
		}
	}
	if err := addTo(toCombo, amount); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE budget_adjustments SET status = 'APPLIED', error_message = NULL, updated_at = NOW() WHERE document_no = $1`, docNo); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// FailBudgetAdjustment menandai penyesuaian gagal dan melepas lock transfernya.
func (r *PostgresRepository) FailBudgetAdjustment(ctx context.Context, docNo, msg string) error {
	if r.Pool == nil {
		return nil
	}
	if _, err := r.Pool.Exec(ctx, `UPDATE budget_adjustments SET status = 'FAILED', error_message = $2, updated_at = NOW() WHERE document_no = $1 AND status <> 'APPLIED'`, docNo, msg); err != nil {
		return err
	}
	return r.ReleaseBudgetLocks(ctx, "BUDGET_TRANSFER", docNo)
}

func (r *PostgresRepository) ListBudgetAdjustments(ctx context.Context, limit int) ([]model.BudgetAdjustment, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT id, document_no, adjustment_type, budget_year, COALESCE(from_combination, ''), to_combination,
		       amount::float8, COALESCE(reason, ''), COALESCE(requested_by, ''), status, COALESCE(error_message, ''),
		       created_at, updated_at
		FROM budget_adjustments ORDER BY id DESC LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.BudgetAdjustment
	for rows.Next() {
		var a model.BudgetAdjustment
		if err := rows.Scan(&a.ID, &a.DocumentNo, &a.AdjustmentType, &a.BudgetYear, &a.FromCombination, &a.ToCombination,
			&a.Amount, &a.Reason, &a.RequestedBy, &a.Status, &a.ErrorMessage, &a.CreatedAt, &a.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) ListBudgetLocks(ctx context.Context, status string, limit int) ([]model.BudgetTransactionLock, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT id, budget_combination, budget_year, reference_doc_type, reference_doc_no, lock_amount::float8, lock_status, created_at, updated_at
		FROM budget_transaction_locks
		WHERE ($1 = '' OR lock_status = $1)
		ORDER BY id DESC LIMIT $2
	`, strings.ToUpper(status), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.BudgetTransactionLock
	for rows.Next() {
		var l model.BudgetTransactionLock
		if err := rows.Scan(&l.ID, &l.BudgetCombination, &l.BudgetYear, &l.ReferenceDocType, &l.ReferenceDocNo, &l.LockAmount, &l.LockStatus, &l.CreatedAt, &l.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// setBudgetLockStatus mengubah status lock milik satu dokumen. Lock per kombinasi (misal jurnal
// dengan beberapa cost center) memakai reference_doc_no "<docNo>|<kombinasi>" dan ikut berubah.
func (r *PostgresRepository) setBudgetLockStatus(ctx context.Context, refType, refNo, newStatus string, fromStatuses []string) (int64, error) {
	if r.Pool == nil {
		return 0, nil
	}
	tag, err := r.Pool.Exec(ctx, `
		UPDATE budget_transaction_locks SET lock_status = $3, updated_at = NOW()
		WHERE reference_doc_type = $1
		  AND (reference_doc_no = $2 OR left(reference_doc_no, length($2) + 1) = $2 || '|')
		  AND lock_status = ANY($4)
	`, refType, refNo, newStatus, fromStatuses)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// CommitBudgetLocks: SAP sukses -> RESERVED menjadi COMMITTED.
func (r *PostgresRepository) CommitBudgetLocks(ctx context.Context, refType, refNo string) error {
	_, err := r.setBudgetLockStatus(ctx, refType, refNo, "COMMITTED", []string{"RESERVED"})
	return err
}

// ReleaseBudgetLocks: SAP menolak / dibatalkan -> RESERVED menjadi RELEASED.
func (r *PostgresRepository) ReleaseBudgetLocks(ctx context.Context, refType, refNo string) error {
	_, err := r.setBudgetLockStatus(ctx, refType, refNo, "RELEASED", []string{"RESERVED"})
	return err
}

// ReleaseBudgetLocksManual melepas lock RESERVED maupun COMMITTED (dipakai dari Panel).
func (r *PostgresRepository) ReleaseBudgetLocksManual(ctx context.Context, refType, refNo string) (int64, error) {
	return r.setBudgetLockStatus(ctx, refType, refNo, "RELEASED", []string{"RESERVED", "COMMITTED"})
}

// ===================== RICEF 3/4: GL Line Items =====================

func (r *PostgresRepository) UpsertGLLineItems(ctx context.Context, items []model.GLLineItem) (int, error) {
	if r.Pool == nil || len(items) == 0 {
		return 0, nil
	}
	batch := &pgx.Batch{}
	for _, it := range items {
		var postingDate, documentDate interface{}
		if it.PostingDate != nil {
			postingDate = nullIfEmpty(*it.PostingDate)
		}
		if it.DocumentDate != nil {
			documentDate = nullIfEmpty(*it.DocumentDate)
		}
		batch.Queue(`
			INSERT INTO sap_gl_line_items (
				gl_line_item_key, company_code, fiscal_year, accounting_document, ledger_gl_line_item,
				accounting_document_type, posting_date, document_date, gl_account, cost_center, profit_center,
				supplier, debit_credit_code, amount_in_company_code_currency, company_code_currency,
				amount_in_transaction_currency, transaction_currency, document_item_text, raw, synced_at
			) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,NOW())
			ON CONFLICT (gl_line_item_key) DO UPDATE SET
				company_code = EXCLUDED.company_code, fiscal_year = EXCLUDED.fiscal_year,
				accounting_document = EXCLUDED.accounting_document, ledger_gl_line_item = EXCLUDED.ledger_gl_line_item,
				accounting_document_type = EXCLUDED.accounting_document_type, posting_date = EXCLUDED.posting_date,
				document_date = EXCLUDED.document_date, gl_account = EXCLUDED.gl_account, cost_center = EXCLUDED.cost_center,
				profit_center = EXCLUDED.profit_center, supplier = EXCLUDED.supplier, debit_credit_code = EXCLUDED.debit_credit_code,
				amount_in_company_code_currency = EXCLUDED.amount_in_company_code_currency,
				company_code_currency = EXCLUDED.company_code_currency,
				amount_in_transaction_currency = EXCLUDED.amount_in_transaction_currency,
				transaction_currency = EXCLUDED.transaction_currency, document_item_text = EXCLUDED.document_item_text,
				raw = EXCLUDED.raw, synced_at = NOW()
		`, it.Key, it.CompanyCode, it.FiscalYear, it.AccountingDocument, it.LedgerGLLineItem, it.AccountingDocumentType,
			postingDate, documentDate, it.GLAccount, it.CostCenter, it.ProfitCenter, it.Supplier, it.DebitCreditCode,
			it.AmountInCompanyCodeCurrency, it.CompanyCodeCurrency, it.AmountInTransactionCurrency, it.TransactionCurrency,
			it.DocumentItemText, it.Raw)
	}
	return execBatch(ctx, r, batch, len(items))
}

func execBatch(ctx context.Context, r *PostgresRepository, batch *pgx.Batch, n int) (int, error) {
	br := r.Pool.SendBatch(ctx, batch)
	defer br.Close()
	done := 0
	for i := 0; i < n; i++ {
		if _, err := br.Exec(); err != nil {
			return done, err
		}
		done++
	}
	return done, nil
}

// GLLineItemFilter adalah filter daftar GL line item tersimpan.
type GLLineItemFilter struct {
	CompanyCode string
	Category    string
	FromDate    string
	ToDate      string
	DocTypes    []string
	Search      string
	Limit       int
}

func (r *PostgresRepository) ListGLLineItems(ctx context.Context, f GLLineItemFilter) ([]model.GLLineItem, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if f.Limit <= 0 || f.Limit > 2000 {
		f.Limit = 500
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT gl_line_item_key, COALESCE(company_code, ''), COALESCE(fiscal_year, ''), COALESCE(accounting_document, ''),
		       COALESCE(ledger_gl_line_item, ''), COALESCE(accounting_document_type, ''),
		       TO_CHAR(posting_date, 'YYYY-MM-DD'), TO_CHAR(document_date, 'YYYY-MM-DD'),
		       COALESCE(gl_account, ''), COALESCE(cost_center, ''), COALESCE(profit_center, ''), COALESCE(supplier, ''),
		       COALESCE(debit_credit_code, ''), COALESCE(amount_in_company_code_currency, 0)::float8, COALESCE(company_code_currency, ''),
		       COALESCE(amount_in_transaction_currency, 0)::float8, COALESCE(transaction_currency, ''),
		       COALESCE(document_item_text, ''), synced_at
		FROM sap_gl_line_items
		WHERE ($1 = '' OR company_code = $1)
		  AND ($2 = '' OR posting_date >= NULLIF($2, '')::date)
		  AND ($3 = '' OR posting_date <= NULLIF($3, '')::date)
		  AND (COALESCE(cardinality($4::text[]), 0) = 0 OR accounting_document_type = ANY($4))
		  AND ($5 = '' OR accounting_document ILIKE '%' || $5 || '%' OR gl_account ILIKE '%' || $5 || '%' OR document_item_text ILIKE '%' || $5 || '%'
		       OR COALESCE(supplier, '') ILIKE '%' || $5 || '%'
		       OR COALESCE(raw->>'AccountingDocumentHeaderText', '') ILIKE '%' || $5 || '%'
		       OR COALESCE(raw->>'Reference', raw->>'DocumentReferenceID', '') ILIKE '%' || $5 || '%')
		ORDER BY posting_date DESC NULLS LAST, accounting_document DESC, ledger_gl_line_item ASC
		LIMIT $6
	`, strings.TrimSpace(f.CompanyCode), strings.TrimSpace(f.FromDate), strings.TrimSpace(f.ToDate), f.DocTypes, strings.TrimSpace(f.Search), f.Limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.GLLineItem
	for rows.Next() {
		var it model.GLLineItem
		if err := rows.Scan(&it.Key, &it.CompanyCode, &it.FiscalYear, &it.AccountingDocument, &it.LedgerGLLineItem,
			&it.AccountingDocumentType, &it.PostingDate, &it.DocumentDate, &it.GLAccount, &it.CostCenter, &it.ProfitCenter,
			&it.Supplier, &it.DebitCreditCode, &it.AmountInCompanyCodeCurrency, &it.CompanyCodeCurrency,
			&it.AmountInTransactionCurrency, &it.TransactionCurrency, &it.DocumentItemText, &it.SyncedAt); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ListGLDocumentHeaders mengambil ringkasan Header Dokumen Akuntansi (Gambar 3 - 15 Kolom)
func (r *PostgresRepository) ListGLDocumentHeaders(ctx context.Context, f GLLineItemFilter) ([]model.GLDocumentHeader, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if f.Limit <= 0 || f.Limit > 2000 {
		f.Limit = 500
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT 
			COALESCE(g.company_code, ''),
			COALESCE(g.fiscal_year, ''),
			COALESCE(g.accounting_document, ''),
			COALESCE(MAX(g.transaction_currency), 'IDR'),
			COALESCE(MAX(g.raw->>'FiscalPeriod'), ''),
			COALESCE(TO_CHAR(MAX(g.posting_date), 'DD/MM/YYYY'), ''),
			COALESCE(TO_CHAR(MAX(g.document_date), 'DD/MM/YYYY'), ''),
			COALESCE(MAX(g.accounting_document_type), ''),
			COALESCE(MAX(COALESCE(g.raw->>'AccountingDocumentHeaderText', '')), ''),
			COALESCE(MAX(COALESCE(g.raw->>'Reference', g.raw->>'DocumentReferenceID', '')), ''),
			COALESCE(MAX(COALESCE(g.raw->>'AccountingDocCreatedByUser', g.raw->>'CreatedByUser', '')), ''),
			COALESCE(MAX(COALESCE(g.raw->>'CreationDateTime', '')), ''),
			MAX(g.synced_at) AS synced_at,
			COALESCE(MAX(CASE WHEN mex.status = 'EXPORTED' THEN 'Y' ELSE COALESCE(g.raw->>'FlaggingSendToMaximo', 'X') END), 'X') AS flagging_send_to_maximo,
			COALESCE(MAX(CASE WHEN mex.status = 'EXPORTED' THEN TO_CHAR(mex.updated_at, 'YYYY-MM-DD HH24:MI:SS') ELSE COALESCE(g.raw->>'TimeStampSendToMaximo', '') END), '') AS time_stamp_send_to_maximo,
			COUNT(*)::int AS item_count,
			COALESCE(SUM(g.amount_in_company_code_currency), 0)::float8 AS total_amount
		FROM sap_gl_line_items g
		LEFT JOIN maximo_invoice_exports mex ON mex.source_key = (g.company_code || '/' || g.fiscal_year || '/' || g.accounting_document) AND mex.status = 'EXPORTED'
		WHERE ($1 = '' OR g.company_code = $1)
		  AND ($2 = '' OR g.posting_date >= NULLIF($2, '')::date)
		  AND ($3 = '' OR g.posting_date <= NULLIF($3, '')::date)
		  AND (COALESCE(cardinality($4::text[]), 0) = 0 OR g.accounting_document_type = ANY($4))
		  AND ($5 = '' OR g.accounting_document ILIKE '%' || $5 || '%' OR g.gl_account ILIKE '%' || $5 || '%' OR g.document_item_text ILIKE '%' || $5 || '%'
		       OR COALESCE(g.supplier, '') ILIKE '%' || $5 || '%'
		       OR COALESCE(g.raw->>'AccountingDocumentHeaderText', '') ILIKE '%' || $5 || '%'
		       OR COALESCE(g.raw->>'Reference', g.raw->>'DocumentReferenceID', '') ILIKE '%' || $5 || '%'
		       OR COALESCE(g.raw->>'AccountingDocCreatedByUser', g.raw->>'CreatedByUser', '') ILIKE '%' || $5 || '%')
		GROUP BY g.company_code, g.fiscal_year, g.accounting_document
		HAVING ($7 = ''
		        OR ($7 = 'invoice' AND bool_or(COALESCE(g.supplier, '') <> ''))
		        OR ($7 = 'journal' AND NOT bool_or(COALESCE(g.supplier, '') <> '')))
		ORDER BY MAX(g.posting_date) DESC NULLS LAST, g.accounting_document DESC
		LIMIT $6
	`, strings.TrimSpace(f.CompanyCode), strings.TrimSpace(f.FromDate), strings.TrimSpace(f.ToDate), f.DocTypes, strings.TrimSpace(f.Search), f.Limit, strings.ToLower(strings.TrimSpace(f.Category)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.GLDocumentHeader
	for rows.Next() {
		var h model.GLDocumentHeader
		if err := rows.Scan(
			&h.CompanyCode, &h.FiscalYear, &h.AccountingDocument, &h.TransactionCurrency,
			&h.FiscalPeriod, &h.PostingDate, &h.DocumentDate, &h.AccountingDocumentType,
			&h.AccountingDocumentHeaderText, &h.Reference, &h.AccountingDocCreatedByUser,
			&h.CreationDateTime, &h.SyncedAt, &h.FlaggingSendToMaximo, &h.TimeStampSendToMaximo,
			&h.ItemCount, &h.TotalAmount,
		); err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// GetGLDocumentLineItems mengambil seluruh 30 kolom Line Item Akuntansi (Gambar 4) untuk satu dokumen
func (r *PostgresRepository) GetGLDocumentLineItems(ctx context.Context, companyCode, fiscalYear, docNo string) ([]model.GLDocumentLineItemDetail, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT 
			COALESCE(company_code, ''),
			COALESCE(fiscal_year, ''),
			COALESCE(accounting_document, ''),
			COALESCE(ledger_gl_line_item, raw->>'AccountingDocumentItem', ''),
			COALESCE(company_code_currency, ''),
			COALESCE(raw->>'GlobalCurrency', company_code_currency, ''),
			COALESCE(raw->>'BaseUnit', ''),
			COALESCE((raw->>'Quantity')::float8, 0),
			COALESCE(raw->>'Product', ''),
			COALESCE(gl_account, ''),
			COALESCE(cost_center, ''),
			COALESCE(profit_center, ''),
			COALESCE(raw->>'FunctionalArea', ''),
			COALESCE(amount_in_transaction_currency, 0)::float8,
			COALESCE(amount_in_company_code_currency, 0)::float8,
			COALESCE((raw->>'AmountInGlobalCurrency')::float8, amount_in_company_code_currency, 0)::float8,
			COALESCE(debit_credit_code, ''),
			COALESCE(raw->>'AssignmentReference', ''),
			COALESCE(raw->>'ReversalReferenceDocument', ''),
			COALESCE(raw->>'ReversalReferenceDocumentItem', ''),
			COALESCE(document_item_text, ''),
			COALESCE(supplier, ''),
			COALESCE(raw->>'Customer', ''),
			COALESCE(raw->>'FinancialAccountType', ''),
			COALESCE(raw->>'SpecialGLCode', ''),
			COALESCE(raw->>'HouseBank', ''),
			COALESCE(raw->>'HouseBankAccount', ''),
			COALESCE(raw->>'MasterFixedAsset', ''),
			COALESCE(raw->>'FixedAsset', ''),
			COALESCE(raw->>'WithholdingTaxCode', '')
		FROM sap_gl_line_items
		WHERE ($1 = '' OR company_code = $1)
		  AND ($2 = '' OR fiscal_year = $2)
		  AND (accounting_document = $3 OR gl_line_item_key ILIKE '%' || $3 || '%')
		ORDER BY ledger_gl_line_item ASC
	`, companyCode, fiscalYear, docNo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.GLDocumentLineItemDetail
	for rows.Next() {
		var it model.GLDocumentLineItemDetail
		if err := rows.Scan(
			&it.CompanyCode, &it.FiscalYear, &it.AccountingDocument, &it.AccountingDocumentItem,
			&it.CompanyCodeCurrency, &it.GlobalCurrency, &it.BaseUnit, &it.Quantity, &it.Product,
			&it.GLAccount, &it.CostCenter, &it.ProfitCenter, &it.FunctionalArea,
			&it.AmountInTransactionCurrency, &it.AmountInCompanyCodeCurrency, &it.AmountInGlobalCurrency,
			&it.DebitCreditCode, &it.AssignmentReference, &it.ReversalReferenceDocument, &it.ReversalReferenceDocumentItem,
			&it.DocumentItemText, &it.Supplier, &it.Customer, &it.FinancialAccountType,
			&it.SpecialGLCode, &it.HouseBank, &it.HouseBankAccount, &it.MasterFixedAsset,
			&it.FixedAsset, &it.WithholdingTaxCode,
		); err != nil {
			return nil, err
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ===================== RICEF 5: Payment Proposal =====================

func (r *PostgresRepository) UpsertPaymentProposals(ctx context.Context, items []model.PaymentProposal) (int, error) {
	if r.Pool == nil || len(items) == 0 {
		return 0, nil
	}
	batch := &pgx.Batch{}
	for _, p := range items {
		var runDate interface{}
		if p.PaymentRunDate != nil {
			runDate = nullIfEmpty(*p.PaymentRunDate)
		}
		batch.Queue(`
			INSERT INTO sap_payment_proposals (record_key, payment_run_id, payment_run_date, company_code, supplier, payment_document, accounting_document, amount, currency, raw, synced_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,NOW())
			ON CONFLICT (record_key) DO UPDATE SET
				payment_run_id = EXCLUDED.payment_run_id, payment_run_date = EXCLUDED.payment_run_date,
				company_code = EXCLUDED.company_code, supplier = EXCLUDED.supplier,
				payment_document = EXCLUDED.payment_document, accounting_document = EXCLUDED.accounting_document,
				amount = EXCLUDED.amount, currency = EXCLUDED.currency, raw = EXCLUDED.raw, synced_at = NOW()
		`, p.RecordKey, p.PaymentRunID, runDate, p.CompanyCode, p.Supplier, p.PaymentDocument, p.AccountingDocument, p.Amount, p.Currency, p.Raw)
	}
	return execBatch(ctx, r, batch, len(items))
}

func (r *PostgresRepository) TruncatePaymentProposals(ctx context.Context) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	_, err := r.Pool.Exec(ctx, `TRUNCATE sap_payment_proposals`)
	return err
}

func (r *PostgresRepository) ListPaymentProposals(ctx context.Context, search string, limit int) ([]model.PaymentProposal, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT record_key, COALESCE(payment_run_id, ''), TO_CHAR(payment_run_date, 'YYYY-MM-DD'), COALESCE(company_code, ''),
		       COALESCE(supplier, ''), COALESCE(payment_document, ''), COALESCE(NULLIF(accounting_document, ''), raw->>'AccountingDocument', raw->>'DocumentReferenceID', raw->>'BELNR', ''), COALESCE(amount, 0)::float8, COALESCE(currency, ''),
		       COALESCE(is_generated_btmu, FALSE), generated_btmu_at, COALESCE(is_generated_btmu_v2, FALSE), generated_btmu_v2_at, COALESCE(is_generated_bri, FALSE), generated_bri_at,
		       raw, synced_at
		FROM sap_payment_proposals
		WHERE ($1 = '' OR payment_run_id ILIKE '%' || $1 || '%' OR supplier ILIKE '%' || $1 || '%' OR payment_document ILIKE '%' || $1 || '%' OR accounting_document ILIKE '%' || $1 || '%' OR company_code ILIKE '%' || $1 || '%'
		       OR COALESCE(raw->>'AccountingDocument', '') ILIKE '%' || $1 || '%'
		       OR COALESCE(raw->>'DocumentReferenceID', '') ILIKE '%' || $1 || '%'
		       OR COALESCE(raw->>'BELNR', '') ILIKE '%' || $1 || '%'
		       OR COALESCE(raw->>'OrganizationBPName1', '') ILIKE '%' || $1 || '%'
		       OR COALESCE(raw->>'PayeeName', '') ILIKE '%' || $1 || '%')
		ORDER BY payment_run_date DESC NULLS LAST, payment_run_id DESC
		LIMIT $2
	`, strings.TrimSpace(search), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.PaymentProposal
	for rows.Next() {
		var p model.PaymentProposal
		if err := rows.Scan(&p.RecordKey, &p.PaymentRunID, &p.PaymentRunDate, &p.CompanyCode, &p.Supplier, &p.PaymentDocument, &p.AccountingDocument,
			&p.Amount, &p.Currency, &p.IsGeneratedBTMU, &p.GeneratedBTMUAt, &p.IsGeneratedBTMUV2, &p.GeneratedBTMUV2At, &p.IsGeneratedBRI, &p.GeneratedBRIAt, &p.Raw, &p.SyncedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) ListPaymentProposalsByKeys(ctx context.Context, keys []string) ([]model.PaymentProposal, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT record_key, COALESCE(payment_run_id, ''), TO_CHAR(payment_run_date, 'YYYY-MM-DD'), COALESCE(company_code, ''),
		       COALESCE(supplier, ''), COALESCE(payment_document, ''), COALESCE(NULLIF(accounting_document, ''), raw->>'AccountingDocument', raw->>'DocumentReferenceID', raw->>'BELNR', ''), COALESCE(amount, 0)::float8, COALESCE(currency, ''),
		       COALESCE(is_generated_btmu, FALSE), generated_btmu_at, COALESCE(is_generated_btmu_v2, FALSE), generated_btmu_v2_at, COALESCE(is_generated_bri, FALSE), generated_bri_at,
		       raw, synced_at
		FROM sap_payment_proposals
		WHERE record_key = ANY($1)
		ORDER BY payment_run_date DESC NULLS LAST, payment_run_id DESC
	`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.PaymentProposal
	for rows.Next() {
		var p model.PaymentProposal
		if err := rows.Scan(&p.RecordKey, &p.PaymentRunID, &p.PaymentRunDate, &p.CompanyCode, &p.Supplier, &p.PaymentDocument, &p.AccountingDocument,
			&p.Amount, &p.Currency, &p.IsGeneratedBTMU, &p.GeneratedBTMUAt, &p.IsGeneratedBTMUV2, &p.GeneratedBTMUV2At, &p.IsGeneratedBRI, &p.GeneratedBRIAt, &p.Raw, &p.SyncedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) MarkPaymentProposalsGenerated(ctx context.Context, keys []string, bank string) error {
	if r.Pool == nil || len(keys) == 0 {
		return nil
	}
	bank = strings.ToUpper(strings.TrimSpace(bank))
	var query string
	if bank == "MUFG" || bank == "BTMU" {
		query = `UPDATE sap_payment_proposals SET is_generated_btmu = TRUE, generated_btmu_at = NOW() WHERE record_key = ANY($1)`
	} else if bank == "MUFG_V2" || bank == "MUFGV2" || bank == "BTMU_V2" || bank == "BTMUV2" {
		query = `UPDATE sap_payment_proposals SET is_generated_btmu_v2 = TRUE, generated_btmu_v2_at = NOW() WHERE record_key = ANY($1)`
	} else if bank == "BRI" {
		query = `UPDATE sap_payment_proposals SET is_generated_bri = TRUE, generated_bri_at = NOW() WHERE record_key = ANY($1)`
	} else {
		return fmt.Errorf("unknown bank %q", bank)
	}
	_, err := r.Pool.Exec(ctx, query, keys)
	return err
}

// ===================== RICEF 9: Fixed Asset =====================

func (r *PostgresRepository) UpsertFixedAssets(ctx context.Context, items []model.FixedAsset) (int, error) {
	if r.Pool == nil || len(items) == 0 {
		return 0, nil
	}
	batch := &pgx.Batch{}
	for _, a := range items {
		var capDate interface{}
		if a.CapitalizationDate != nil {
			capDate = nullIfEmpty(*a.CapitalizationDate)
		}
		batch.Queue(`
			INSERT INTO sap_fixed_assets (company_code, master_fixed_asset, fixed_asset, description, additional_description, asset_class, cost_center, profit_center, plant, capitalization_date, raw, synced_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,NOW())
			ON CONFLICT (company_code, master_fixed_asset, fixed_asset) DO UPDATE SET
				description = CASE WHEN EXCLUDED.description <> '' THEN EXCLUDED.description ELSE sap_fixed_assets.description END,
				additional_description = CASE WHEN EXCLUDED.additional_description <> '' THEN EXCLUDED.additional_description ELSE sap_fixed_assets.additional_description END,
				asset_class = CASE WHEN EXCLUDED.asset_class <> '' THEN EXCLUDED.asset_class ELSE sap_fixed_assets.asset_class END,
				cost_center = CASE WHEN EXCLUDED.cost_center <> '' THEN EXCLUDED.cost_center ELSE sap_fixed_assets.cost_center END,
				profit_center = CASE WHEN EXCLUDED.profit_center <> '' THEN EXCLUDED.profit_center ELSE sap_fixed_assets.profit_center END,
				plant = CASE WHEN EXCLUDED.plant <> '' THEN EXCLUDED.plant ELSE sap_fixed_assets.plant END,
				capitalization_date = COALESCE(EXCLUDED.capitalization_date, sap_fixed_assets.capitalization_date),
				raw = EXCLUDED.raw, synced_at = NOW()
		`, a.CompanyCode, a.MasterFixedAsset, a.FixedAsset, a.Description, a.AdditionalDesc, a.AssetClass, a.CostCenter, a.ProfitCenter, a.Plant, capDate, a.Raw)
	}
	return execBatch(ctx, r, batch, len(items))
}

func (r *PostgresRepository) ListFixedAssets(ctx context.Context, companyCode, search string, limit int) ([]model.FixedAsset, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT company_code, master_fixed_asset, fixed_asset, COALESCE(description, ''), COALESCE(additional_description, ''), COALESCE(asset_class, ''),
		       COALESCE(cost_center, ''), COALESCE(profit_center, ''), COALESCE(plant, ''),
		       TO_CHAR(capitalization_date, 'YYYY-MM-DD'), synced_at
		FROM sap_fixed_assets
		WHERE ($1 = '' OR company_code = $1)
		  AND ($2 = '' OR master_fixed_asset ILIKE '%' || $2 || '%' OR description ILIKE '%' || $2 || '%' OR additional_description ILIKE '%' || $2 || '%' OR cost_center ILIKE '%' || $2 || '%' OR profit_center ILIKE '%' || $2 || '%')
		ORDER BY company_code, master_fixed_asset, fixed_asset
		LIMIT $3
	`, companyCode, search, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.FixedAsset
	for rows.Next() {
		var a model.FixedAsset
		if err := rows.Scan(&a.CompanyCode, &a.MasterFixedAsset, &a.FixedAsset, &a.Description, &a.AdditionalDesc, &a.AssetClass,
			&a.CostCenter, &a.ProfitCenter, &a.Plant, &a.CapitalizationDate, &a.SyncedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) GetFixedAsset(ctx context.Context, companyCode, masterFixedAsset, fixedAsset string) (*model.FixedAsset, bool, error) {
	if r.Pool == nil {
		return nil, false, fmt.Errorf("postgres pool not available")
	}
	var a model.FixedAsset
	err := r.Pool.QueryRow(ctx, `
		SELECT company_code, master_fixed_asset, fixed_asset, COALESCE(description, ''), COALESCE(additional_description, ''), COALESCE(asset_class, ''),
		       COALESCE(cost_center, ''), COALESCE(profit_center, ''), COALESCE(plant, ''),
		       TO_CHAR(capitalization_date, 'YYYY-MM-DD'), synced_at
		FROM sap_fixed_assets
		WHERE company_code = $1 AND master_fixed_asset = $2 AND fixed_asset = $3
	`, companyCode, masterFixedAsset, fixedAsset).Scan(
		&a.CompanyCode, &a.MasterFixedAsset, &a.FixedAsset, &a.Description, &a.AdditionalDesc, &a.AssetClass,
		&a.CostCenter, &a.ProfitCenter, &a.Plant, &a.CapitalizationDate, &a.SyncedAt,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return &a, true, nil
}

func (r *PostgresRepository) FixedAssetExists(ctx context.Context, companyCode, masterFixedAsset, fixedAsset string) (bool, error) {
	_, found, err := r.GetFixedAsset(ctx, companyCode, masterFixedAsset, fixedAsset)
	return found, err
}

// BackfillAssetAcquisitionsMasterFields mengisi asset_description, profit_center, dan cost_center di asset_acquisitions dari sap_fixed_assets.
func (r *PostgresRepository) BackfillAssetAcquisitionsMasterFields(ctx context.Context) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE asset_acquisitions a
		SET asset_description = COALESCE(NULLIF(a.asset_description, ''), s.description),
		    profit_center     = COALESCE(NULLIF(a.profit_center, ''), s.profit_center),
		    cost_center       = COALESCE(NULLIF(a.cost_center, ''), s.cost_center)
		FROM sap_fixed_assets s
		WHERE a.company_code = s.company_code
		  AND a.master_fixed_asset = s.master_fixed_asset
		  AND a.fixed_asset = s.fixed_asset
		  AND (COALESCE(a.asset_description, '') = '' OR COALESCE(a.profit_center, '') = '' OR COALESCE(a.cost_center, '') = '')
	`)
	return err
}

// ===================== RICEF 8: Asset Acquisition =====================

const assetAcqColumns = `
	id, COALESCE(document_number, reference_no, ''), reference_no, company_code, master_fixed_asset, fixed_asset,
	COALESCE(asset_description, ''), COALESCE(profit_center, ''), COALESCE(cost_center, ''),
	TO_CHAR(document_date, 'YYYY-MM-DD'), TO_CHAR(posting_date, 'YYYY-MM-DD'), TO_CHAR(asset_value_date, 'YYYY-MM-DD'),
	COALESCE(TO_CHAR(exchange_rate_date, 'YYYY-MM-DD'), TO_CHAR(posting_date, 'YYYY-MM-DD')),
	amount::float8, currency, offsetting_account, COALESCE(item_text, ''), COALESCE(document_header_text, ''), status, parked_by,
	COALESCE(approved_by, ''), approved_at, COALESCE(rejected_by, ''), COALESCE(reject_reason, ''),
	COALESCE(sap_document_no, ''), COALESCE(error_message, ''), created_at, updated_at,
	(SELECT MAX(p.printed_at) FROM asset_acquisition_prints p WHERE p.acquisition_id = asset_acquisitions.id)`

func scanAssetAcq(row pgx.Row) (*model.AssetAcquisition, error) {
	var a model.AssetAcquisition
	err := row.Scan(&a.ID, &a.DocumentNumber, &a.Reference, &a.CompanyCode, &a.MasterFixedAsset, &a.FixedAsset,
		&a.AssetDescription, &a.ProfitCenter, &a.CostCenter,
		&a.DocumentDate, &a.PostingDate, &a.AssetValueDate, &a.ExchangeRateDate, &a.Amount, &a.Currency, &a.OffsettingAccount, &a.ItemText,
		&a.DocumentHeaderText, &a.Status, &a.ParkedBy, &a.ApprovedBy, &a.ApprovedAt, &a.RejectedBy, &a.RejectReason, &a.SAPDocumentNo,
		&a.ErrorMessage, &a.CreatedAt, &a.UpdatedAt, &a.PrintedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// MarkAssetAcquisitionPrinted mencatat bahwa Print Form (RICEF 11) sudah dicetak.
func (r *PostgresRepository) MarkAssetAcquisitionPrinted(ctx context.Context, id uuid.UUID, by string) (*model.AssetAcquisition, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	tag, err := r.Pool.Exec(ctx, `
		INSERT INTO asset_acquisition_prints (acquisition_id, printed_by)
		SELECT id, $2 FROM asset_acquisitions WHERE id = $1`, id, by)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, ErrNotFound
	}
	return r.GetAssetAcquisition(ctx, id)
}

// EnsureAssetDocumentNumberColumn memastikan kolom document_number + sequence ada di asset_acquisitions dan ter-backfill.
func (r *PostgresRepository) EnsureAssetDocumentNumberColumn(ctx context.Context) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	for _, stmt := range []string{
		`CREATE SEQUENCE IF NOT EXISTS asset_acq_doc_seq START WITH 1`,
		`ALTER TABLE asset_acquisitions ADD COLUMN IF NOT EXISTS document_number VARCHAR(50)`,
		`ALTER TABLE asset_acquisitions ADD COLUMN IF NOT EXISTS exchange_rate_date DATE`,
		`UPDATE asset_acquisitions SET document_number = 'PA-' || TO_CHAR(COALESCE(created_at, NOW()), 'YYYYMM') || '-' || LPAD(nextval('asset_acq_doc_seq')::text, 6, '0') WHERE COALESCE(document_number, '') = ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS uq_asset_acq_doc_number ON asset_acquisitions(document_number)`,
	} {
		if _, err := r.Pool.Exec(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func (r *PostgresRepository) CreateAssetAcquisition(ctx context.Context, req model.AssetAcquisitionRequest) (*model.AssetAcquisition, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	docNo := strings.TrimSpace(req.DocumentNumber)
	if docNo == "" {
		var seq int64
		if err := r.Pool.QueryRow(ctx, `SELECT nextval('asset_acq_doc_seq')`).Scan(&seq); err != nil {
			docNo = fmt.Sprintf("PA-%s-%s", time.Now().Format("200601"), uuid.New().String()[:6])
		} else {
			docNo = fmt.Sprintf("PA-%s-%06d", time.Now().Format("200601"), seq)
		}
	}
	row := r.Pool.QueryRow(ctx, `
		INSERT INTO asset_acquisitions (document_number, reference_no, company_code, master_fixed_asset, fixed_asset, asset_description, profit_center, cost_center, document_date, posting_date,
			asset_value_date, exchange_rate_date, amount, currency, offsetting_account, item_text, document_header_text, status, parked_by, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,'PARKED',$18,NOW(),NOW())
		RETURNING `+assetAcqColumns,
		docNo, req.Reference, req.CompanyCode, req.MasterFixedAsset, req.FixedAsset, req.AssetDescription, req.ProfitCenter, req.CostCenter,
		req.DocumentDate, req.PostingDate, req.AssetValueDate, req.ExchangeRateDate, req.Amount, req.Currency, req.OffsettingAccount, req.ItemText, req.DocumentHeaderText, req.ParkedBy)
	return scanAssetAcq(row)
}

func (r *PostgresRepository) ExistingAssetReferences(ctx context.Context, refs []string) (map[string]bool, error) {
	out := map[string]bool{}
	if r == nil || r.Pool == nil || len(refs) == 0 {
		return out, nil
	}
	rows, err := r.Pool.Query(ctx, `SELECT reference_no FROM asset_acquisitions WHERE reference_no = ANY($1)`, refs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, err
		}
		out[ref] = true
	}
	return out, rows.Err()
}

func (r *PostgresRepository) CreateAssetAcquisitionsBatch(ctx context.Context, reqs []model.AssetAcquisitionRequest) ([]*model.AssetAcquisition, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var out []*model.AssetAcquisition
	for _, req := range reqs {
		var seq int64
		docNo := strings.TrimSpace(req.DocumentNumber)
		if docNo == "" {
			if err := tx.QueryRow(ctx, `SELECT nextval('asset_acq_doc_seq')`).Scan(&seq); err != nil {
				docNo = fmt.Sprintf("PA-%s-%s", time.Now().Format("200601"), uuid.New().String()[:6])
			} else {
				docNo = fmt.Sprintf("PA-%s-%06d", time.Now().Format("200601"), seq)
			}
		}
		a, err := scanAssetAcq(tx.QueryRow(ctx, `
			INSERT INTO asset_acquisitions (document_number, reference_no, company_code, master_fixed_asset, fixed_asset, asset_description, profit_center, cost_center, document_date, posting_date,
				asset_value_date, exchange_rate_date, amount, currency, offsetting_account, item_text, document_header_text, status, parked_by, created_at, updated_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,'PARKED',$18,NOW(),NOW())
			RETURNING `+assetAcqColumns,
			docNo, req.Reference, req.CompanyCode, req.MasterFixedAsset, req.FixedAsset, req.AssetDescription, req.ProfitCenter, req.CostCenter,
			req.DocumentDate, req.PostingDate, req.AssetValueDate, req.ExchangeRateDate, req.Amount, req.Currency, req.OffsettingAccount, req.ItemText, req.DocumentHeaderText, req.ParkedBy))
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// ListMasterOffsettingAccounts mengambil daftar akun offsetting untuk dropdown / lookup UI.
func (r *PostgresRepository) ListMasterOffsettingAccounts(ctx context.Context) ([]model.MasterOffsettingAccount, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT account_no, description, is_active, created_at
		FROM master_offsetting_accounts
		WHERE is_active = TRUE
		ORDER BY account_no ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.MasterOffsettingAccount
	for rows.Next() {
		var a model.MasterOffsettingAccount
		if err := rows.Scan(&a.AccountNo, &a.Description, &a.IsActive, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// seedOffsettingAccounts mengisi akun default 121112 hanya sekali bila tabel masih kosong & belum pernah di-seed,
// sehingga akun yang dihapus pengguna dari Web Panel tidak muncul kembali saat server di-restart.
func (r *PostgresRepository) seedOffsettingAccounts(ctx context.Context) error {
	const seedKey = "offsetting_accounts_v1"
	var applied bool
	if err := r.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM seed_history WHERE seed_key = $1)`, seedKey).Scan(&applied); err == nil && applied {
		return nil
	}
	var count int
	if err := r.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM master_offsetting_accounts`).Scan(&count); err == nil && count == 0 {
		if _, err := r.Pool.Exec(ctx, `
			INSERT INTO master_offsetting_accounts (account_no, description, is_active)
			VALUES ('121112', 'Construction in Progress (CIP)', TRUE)
			ON CONFLICT (account_no) DO NOTHING
		`); err != nil {
			return err
		}
	}
	_, err := r.Pool.Exec(ctx, `INSERT INTO seed_history (seed_key) VALUES ($1) ON CONFLICT (seed_key) DO NOTHING`, seedKey)
	return err
}

// seedMaterialConfigSTDSERVICE memigrasikan ITEM_TYPE 'Service' -> 'STDSERVICE' sekali saja (seed_history)
// agar environment lokal & server sinkron dengan Maximo tanpa menimpa editan manual setelah migrasi.
func (r *PostgresRepository) seedMaterialConfigSTDSERVICE(ctx context.Context) error {
	const seedKey = "material_config_stdservice_v1"
	var applied bool
	if err := r.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM seed_history WHERE seed_key = $1)`, seedKey).Scan(&applied); err == nil && applied {
		return nil
	}

	var tableExists bool
	if err := r.Pool.QueryRow(ctx, `SELECT to_regclass('public.material_config_mappings') IS NOT NULL`).Scan(&tableExists); err != nil || !tableExists {
		return nil
	}

	var hasStd bool
	if err := r.Pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM material_config_mappings
			WHERE config_type = 'ITEM_TYPE' AND UPPER(TRIM(maximo_value)) = 'STDSERVICE'
		)`).Scan(&hasStd); err != nil {
		return err
	}

	if !hasStd {
		res, err := r.Pool.Exec(ctx, `
			UPDATE material_config_mappings
			SET maximo_value = 'STDSERVICE',
			    sap_value    = CASE WHEN COALESCE(TRIM(sap_value), '') = '' THEN 'ZSVC' ELSE sap_value END,
			    description  = 'ITEM_TYPE Mapping: STDSERVICE -> ZSVC',
			    updated_at   = NOW()
			WHERE config_type = 'ITEM_TYPE' AND UPPER(TRIM(maximo_value)) = 'SERVICE'
		`)
		if err != nil {
			return err
		}
		if res.RowsAffected() == 0 {
			if _, err := r.Pool.Exec(ctx, `
				INSERT INTO material_config_mappings (config_type, maximo_value, sap_value, description, is_active, created_at, updated_at)
				VALUES ('ITEM_TYPE', 'STDSERVICE', 'ZSVC', 'ITEM_TYPE Mapping: STDSERVICE -> ZSVC', TRUE, NOW(), NOW())
				ON CONFLICT (config_type, maximo_value) DO NOTHING
			`); err != nil {
				return err
			}
		}
	}

	_, err := r.Pool.Exec(ctx, `INSERT INTO seed_history (seed_key) VALUES ($1) ON CONFLICT (seed_key) DO NOTHING`, seedKey)
	return err
}

// seedMaterialConfigMaximoValues menyinkronkan nilai real Maximo pada ITEM_TYPE (TOOL -> ZITM)
// dan STOCK_TYPE ('Non-stock' -> 'Non Stock' -> ZNST) satu kali (seed_history).
func (r *PostgresRepository) seedMaterialConfigMaximoValues(ctx context.Context) error {
	const seedKey = "material_config_maximo_values_v1"
	var applied bool
	if err := r.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM seed_history WHERE seed_key = $1)`, seedKey).Scan(&applied); err == nil && applied {
		return nil
	}

	var tableExists bool
	if err := r.Pool.QueryRow(ctx, `SELECT to_regclass('public.material_config_mappings') IS NOT NULL`).Scan(&tableExists); err != nil || !tableExists {
		return nil
	}

	var hasNonStockSpace bool
	if err := r.Pool.QueryRow(ctx, `
		SELECT EXISTS(
			SELECT 1 FROM material_config_mappings
			WHERE config_type = 'STOCK_TYPE' AND UPPER(TRIM(maximo_value)) = 'NON STOCK'
		)`).Scan(&hasNonStockSpace); err != nil {
		return err
	}
	if !hasNonStockSpace {
		res, err := r.Pool.Exec(ctx, `
			UPDATE material_config_mappings
			SET maximo_value = 'Non Stock',
			    sap_value    = CASE WHEN COALESCE(TRIM(sap_value), '') = '' THEN 'ZNST' ELSE sap_value END,
			    description  = 'STOCK_TYPE Mapping: Non Stock -> ZNST',
			    updated_at   = NOW()
			WHERE config_type = 'STOCK_TYPE' AND UPPER(TRIM(maximo_value)) = 'NON-STOCK'
		`)
		if err != nil {
			return err
		}
		if res.RowsAffected() == 0 {
			if _, err := r.Pool.Exec(ctx, `
				INSERT INTO material_config_mappings (config_type, maximo_value, sap_value, description, is_active, created_at, updated_at)
				VALUES ('STOCK_TYPE', 'Non Stock', 'ZNST', 'STOCK_TYPE Mapping: Non Stock -> ZNST', TRUE, NOW(), NOW())
				ON CONFLICT (config_type, maximo_value) DO NOTHING
			`); err != nil {
				return err
			}
		}
	}

	if _, err := r.Pool.Exec(ctx, `
		INSERT INTO material_config_mappings (config_type, maximo_value, sap_value, description, is_active, created_at, updated_at)
		VALUES ('ITEM_TYPE', 'TOOL', 'ZITM', 'ITEM_TYPE Mapping: TOOL -> ZITM', TRUE, NOW(), NOW())
		ON CONFLICT (config_type, maximo_value) DO NOTHING
	`); err != nil {
		return err
	}

	_, err := r.Pool.Exec(ctx, `INSERT INTO seed_history (seed_key) VALUES ($1) ON CONFLICT (seed_key) DO NOTHING`, seedKey)
	return err
}

// defaultUOMMappingsV2 berisi seluruh 43 mapping UOM dari sheet "UoM" (termasuk 8 tambahan baru).
var defaultUOMMappingsV2 = []struct {
	maximo, sap, desc string
}{
	{"BAG", "BAG", "UOM Mapping BAG -> BAG"},
	{"BOT", "BOT", "UOM Mapping BOT -> BOT"},
	{"BOX", "BOX", "UOM Mapping BOX -> BOX"},
	{"CAN", "CAN", "UOM Mapping CAN -> CAN"},
	{"CYL", "CYL", "UOM Mapping CYL -> CYL"},
	{"DR", "DR", "UOM Mapping DR -> DR"},
	{"EA", "EA", "UOM Mapping EA -> EA"},
	{"LOT", "LOT", "UOM Mapping LOT -> LOT"},
	{"PAC", "PAC", "UOM Mapping PAC -> PAC"},
	{"PCS", "PC", "UOM Mapping PCS -> PC"},
	{"PC", "PC", "UOM Mapping PC -> PC"},
	{"PL", "PL", "UOM Mapping PL -> PL"},
	{"PR", "PR", "UOM Mapping PR -> PR"},
	{"ROL", "ROL", "UOM Mapping ROL -> ROL"},
	{"SET", "SET", "UOM Mapping SET -> SET"},
	{"SHT", "SHT", "UOM Mapping SHT -> SHT"},
	{"TIN", "TIN", "UOM Mapping TIN -> TIN"},
	{"TUB", "TUB", "UOM Mapping TUB -> TUB"},
	{"UNIT", "UNT", "UOM Mapping UNIT -> UNT"},
	{"CM", "CM", "UOM Mapping CM -> CM"},
	{"L", "L", "UOM Mapping L -> L"},
	{"LT", "L", "UOM Mapping LT -> L"},
	{"LG", "LG", "UOM Mapping LG -> LG"},
	{"M", "M", "UOM Mapping M -> M"},
	{"M2", "M2", "UOM Mapping M2 -> M2"},
	{"M3", "M3", "UOM Mapping M3 -> M3"},
	{"KG", "KG", "UOM Mapping KG -> KG"},
	{"TON", "TON", "UOM Mapping TON -> TON"},
	{"GAL", "GAL", "UOM Mapping GAL -> GAL"},
	{"Sack", "SAK", "UOM Mapping Sack -> SAK"},
	{"Pail", "PL", "UOM Mapping Pail -> PL"},
	{"Ls", "LS", "UOM Mapping Ls -> LS"},
	{"Liter", "L", "UOM Mapping Liter -> L"},
	{"LIC", "LIC", "UOM Mapping LIC -> LIC"},
	{"Pack", "PAC", "UOM Mapping Pack -> PAC"},
	{"MONTH", "MON", "UOM Mapping MONTH -> MON"},
	{"VISIT", "VST", "UOM Mapping VISIT -> VST"},
	{"PRS", "PRS", "UOM Mapping PRS -> PRS"},
	{"DAY", "DAY", "UOM Mapping DAY -> DAY"},
	{"SAM", "SAM", "UOM Mapping SAM -> SAM"},
	{"TIM", "TIM", "UOM Mapping TIM -> TIM"},
	{"BAR", "BAR", "UOM Mapping BAR -> BAR"},
	{"HOURS", "HR", "UOM Mapping HOURS -> HR"},
}

// seedUOMMappingsMasterV2 menambahkan UOM master dari sheet UoM ke uom_mappings sekali saja (seed_history)
// tanpa menimpa edit manual atau row yang sudah ada.
func (r *PostgresRepository) seedUOMMappingsMasterV2(ctx context.Context) error {
	const seedKey = "uom_mappings_bpi_v2"
	var applied bool
	if err := r.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM seed_history WHERE seed_key = $1)`, seedKey).Scan(&applied); err == nil && applied {
		return nil
	}
	var tableExists bool
	if err := r.Pool.QueryRow(ctx, `SELECT to_regclass('public.uom_mappings') IS NOT NULL`).Scan(&tableExists); err != nil || !tableExists {
		return nil
	}
	batch := &pgx.Batch{}
	for _, u := range defaultUOMMappingsV2 {
		batch.Queue(`
			INSERT INTO uom_mappings (maximo_uom, sap_uom, description, is_active, created_at, updated_at)
			SELECT $1::varchar, $2::varchar, $3::varchar, TRUE, NOW(), NOW()
			WHERE NOT EXISTS (
				SELECT 1 FROM uom_mappings WHERE UPPER(TRIM(maximo_uom)) = UPPER(TRIM($1))
			)
			ON CONFLICT (maximo_uom) DO NOTHING
		`, u.maximo, u.sap, u.desc)
	}
	if _, err := execBatch(ctx, r, batch, len(defaultUOMMappingsV2)); err != nil {
		return err
	}
	_, err := r.Pool.Exec(ctx, `INSERT INTO seed_history (seed_key) VALUES ($1) ON CONFLICT (seed_key) DO NOTHING`, seedKey)
	return err
}

// defaultMaterialConfigValuationClassNew berisi item group non-merah tambahan dari sheet "Valuation Class NEW"
// beserta perbaikan IN-01 -> N001.
var defaultMaterialConfigValuationClassNew = []struct {
	maximo, sap, invGL, desc string
}{
	{"FA-001", "A001", "121110", "ITEM_GROUP Mapping: FA-001 -> A001 (Fixed Asset temporary)"},
	{"IN-01", "N001", "", "ITEM_GROUP Mapping: IN-01 -> N001 (Maint Spare Part NS)"},
	{"IN-02", "N002", "", "ITEM_GROUP Mapping: IN-02 -> N002 (Maint Lubricant NS)"},
	{"IN-13", "N013", "", "ITEM_GROUP Mapping: IN-13 -> N013 (Operation Tool Equip)"},
	{"PP-01", "P-01", "", "ITEM_GROUP Mapping: PP-01 -> P-01 (License Renewal/Subscription)"},
	{"PP-02", "P-02", "116002", "ITEM_GROUP Mapping: PP-02 -> P-02 (Prepaid Rent)"},
}

// seedMaterialConfigValuationClassNew menambahkan Valuation Class non-merah yang belum ada dari sheet
// "Valuation Class NEW" (FA-001, IN-02, IN-13, PP-01, PP-02) dan memperbaiki IN-01 ('3000' -> 'N001').
func (r *PostgresRepository) seedMaterialConfigValuationClassNew(ctx context.Context) error {
	const seedKey = "material_config_valclass_new_v1"
	var applied bool
	if err := r.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM seed_history WHERE seed_key = $1)`, seedKey).Scan(&applied); err == nil && applied {
		return nil
	}
	var tableExists bool
	if err := r.Pool.QueryRow(ctx, `SELECT to_regclass('public.material_config_mappings') IS NOT NULL`).Scan(&tableExists); err != nil || !tableExists {
		return nil
	}

	if _, err := r.Pool.Exec(ctx, `
		UPDATE material_config_mappings
		SET sap_value   = 'N001',
		    description = 'ITEM_GROUP Mapping: IN-01 -> N001',
		    updated_at  = NOW()
		WHERE config_type = 'ITEM_GROUP'
		  AND UPPER(TRIM(maximo_value)) = 'IN-01'
		  AND TRIM(sap_value) = '3000'
	`); err != nil {
		return err
	}

	batch := &pgx.Batch{}
	for _, it := range defaultMaterialConfigValuationClassNew {
		batch.Queue(`
			INSERT INTO material_config_mappings (config_type, maximo_value, sap_value, inventory_posting_gl, description, is_active, created_at, updated_at)
			VALUES ('ITEM_GROUP', $1, $2, NULLIF($3, ''), $4, TRUE, NOW(), NOW())
			ON CONFLICT (config_type, maximo_value) DO NOTHING
		`, it.maximo, it.sap, it.invGL, it.desc)
	}
	if _, err := execBatch(ctx, r, batch, len(defaultMaterialConfigValuationClassNew)); err != nil {
		return err
	}

	_, err := r.Pool.Exec(ctx, `INSERT INTO seed_history (seed_key) VALUES ($1) ON CONFLICT (seed_key) DO NOTHING`, seedKey)
	return err
}
func (r *PostgresRepository) CreateMasterOffsettingAccount(ctx context.Context, acct model.MasterOffsettingAccount) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	acct.AccountNo = strings.TrimSpace(acct.AccountNo)
	acct.Description = strings.TrimSpace(acct.Description)
	if acct.AccountNo == "" || acct.Description == "" {
		return fmt.Errorf("account number and description are required")
	}
	_, err := r.Pool.Exec(ctx, `
		INSERT INTO master_offsetting_accounts (account_no, description, is_active, created_at)
		VALUES ($1, $2, TRUE, NOW())
		ON CONFLICT (account_no) DO UPDATE SET description = EXCLUDED.description, is_active = TRUE
	`, acct.AccountNo, acct.Description)
	return err
}

// UpdateMasterOffsettingAccount memperbarui nomor akun dan/atau deskripsi master data offsetting account di database.
func (r *PostgresRepository) UpdateMasterOffsettingAccount(ctx context.Context, oldAccountNo string, acct model.MasterOffsettingAccount) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	oldAccountNo = strings.TrimSpace(oldAccountNo)
	acct.AccountNo = strings.TrimSpace(acct.AccountNo)
	acct.Description = strings.TrimSpace(acct.Description)
	if oldAccountNo == "" || acct.AccountNo == "" || acct.Description == "" {
		return fmt.Errorf("account number and description are required")
	}
	tag, err := r.Pool.Exec(ctx, `
		UPDATE master_offsetting_accounts
		SET account_no = $1, description = $2, is_active = TRUE
		WHERE account_no = $3
	`, acct.AccountNo, acct.Description, oldAccountNo)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// DeleteMasterOffsettingAccount menghapus akun offsetting.
func (r *PostgresRepository) DeleteMasterOffsettingAccount(ctx context.Context, accountNo string) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	accountNo = strings.TrimSpace(accountNo)
	if accountNo == "" {
		return fmt.Errorf("account number is required")
	}
	if err := r.offsettingAccountUsage(ctx, accountNo); err != nil {
		return err
	}
	tag, err := r.Pool.Exec(ctx, `DELETE FROM master_offsetting_accounts WHERE account_no = $1`, accountNo)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (r *PostgresRepository) GetAssetAcquisition(ctx context.Context, id uuid.UUID) (*model.AssetAcquisition, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	return scanAssetAcq(r.Pool.QueryRow(ctx, `SELECT `+assetAcqColumns+` FROM asset_acquisitions WHERE id = $1`, id))
}

func (r *PostgresRepository) ListAssetAcquisitions(ctx context.Context, status string, limit int) ([]model.AssetAcquisition, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.Pool.Query(ctx, `SELECT `+assetAcqColumns+` FROM asset_acquisitions
		WHERE ($1 = '' OR status = $1) ORDER BY created_at DESC LIMIT $2`, strings.ToUpper(status), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AssetAcquisition
	for rows.Next() {
		a, err := scanAssetAcq(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *a)
	}
	return out, rows.Err()
}

// TransitionAssetAcquisition mengunci baris (FOR UPDATE), memanggil check untuk validasi aturan
// bisnis, lalu menyimpan status baru. Seluruhnya dalam satu transaksi.
func (r *PostgresRepository) TransitionAssetAcquisition(ctx context.Context, id uuid.UUID,
	check func(a *model.AssetAcquisition) error, apply func(ctx context.Context, tx pgx.Tx, a *model.AssetAcquisition) error) (*model.AssetAcquisition, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	a, err := scanAssetAcq(tx.QueryRow(ctx, `SELECT `+assetAcqColumns+` FROM asset_acquisitions WHERE id = $1 FOR UPDATE`, id))
	if err != nil {
		return nil, err
	}
	if err := check(a); err != nil {
		return nil, err
	}
	if err := apply(ctx, tx, a); err != nil {
		return nil, err
	}
	updated, err := scanAssetAcq(tx.QueryRow(ctx, `SELECT `+assetAcqColumns+` FROM asset_acquisitions WHERE id = $1`, id))
	if err != nil {
		return nil, err
	}
	return updated, tx.Commit(ctx)
}

// QueueDocumentTx sama dengan QueueDocument tetapi di dalam transaksi yang sedang berjalan.
func QueueDocumentTx(ctx context.Context, tx pgx.Tx, doc model.Document) error {
	if doc.ID == uuid.Nil {
		doc.ID = uuid.New()
	}
	if doc.FlowType == "" {
		doc.FlowType = "forward"
	}
	if doc.GroupID == "" {
		doc.GroupID = fmt.Sprintf("GRP-%s-%s", doc.DocType, doc.DocumentNo)
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO documents (id, doc_type, document_no, flow_type, group_id, raw_payload, sap_payload,
			status, retry_count, sync_back_status, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', 0, 'pending', NOW(), NOW())
		ON CONFLICT (doc_type, document_no, flow_type) DO UPDATE SET
			raw_payload = EXCLUDED.raw_payload, sap_payload = EXCLUDED.sap_payload, status = 'pending',
			retry_count = 0, error_message = NULL, updated_at = NOW()
		WHERE documents.status <> 'success'
	`, doc.ID, doc.DocType, doc.DocumentNo, doc.FlowType, doc.GroupID, doc.RawPayload, doc.SAPPayload)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadyPosted
	}
	return nil
}

// UpdateAssetAcquisitionResult dipanggil hook pasca-kirim: POSTED (sukses) atau FAILED (ditolak SAP).
func (r *PostgresRepository) UpdateAssetAcquisitionResult(ctx context.Context, docKey, status, sapDocNo, errMsg string) error {
	if r.Pool == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE asset_acquisitions
		SET status = $2, sap_document_no = NULLIF($3, ''), error_message = NULLIF($4, ''), updated_at = NOW()
		WHERE (document_number = $1 OR reference_no = $1) AND status IN ('APPROVED', 'FAILED')
	`, docKey, status, sapDocNo, errMsg)
	return err
}

// ===================== RICEF 7: Upload batch =====================

func (r *PostgresRepository) InsertUploadBatch(ctx context.Context, b *model.ExcelUploadBatch) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	var errJSON []byte
	if len(b.Errors) > 0 {
		errJSON, _ = json.Marshal(b.Errors)
	}
	return r.Pool.QueryRow(ctx, `
		INSERT INTO excel_upload_batches (file_name, uploaded_by, total_rows, total_invoices, status, errors, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW()) RETURNING id, created_at
	`, b.FileName, b.UploadedBy, b.TotalRows, b.TotalInvoices, b.Status, errJSON).Scan(&b.ID, &b.CreatedAt)
}

func (r *PostgresRepository) ListUploadBatches(ctx context.Context, limit int) ([]model.ExcelUploadBatch, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT id, COALESCE(file_name, ''), COALESCE(uploaded_by, ''), total_rows, total_invoices, status, errors, created_at
		FROM excel_upload_batches ORDER BY id DESC LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.ExcelUploadBatch
	for rows.Next() {
		var b model.ExcelUploadBatch
		var errJSON []byte
		if err := rows.Scan(&b.ID, &b.FileName, &b.UploadedBy, &b.TotalRows, &b.TotalInvoices, &b.Status, &errJSON, &b.CreatedAt); err != nil {
			return nil, err
		}
		if len(errJSON) > 0 {
			_ = json.Unmarshal(errJSON, &b.Errors)
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ===================== RICEF 6: Exchange Rate =====================

// RetryExchangeRateDocument mereset status dokumen EXCHANGE_RATE gagal agar dikirim ulang worker.
func (r *PostgresRepository) RetryExchangeRateDocument(ctx context.Context, id uuid.UUID) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	var docNo string
	err := r.Pool.QueryRow(ctx, `
		UPDATE documents
		SET status = 'pending', is_sent = FALSE, is_processing = FALSE,
		    retry_count = 0, error_message = NULL, updated_at = NOW()
		WHERE id = $1 AND doc_type = 'EXCHANGE_RATE' AND status NOT IN ('success','processing')
		RETURNING document_no
	`, id).Scan(&docNo)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	// Rate log yang gagal di dokumen ini kembali berstatus QUEUED.
	_, err = r.Pool.Exec(ctx, `
		UPDATE exchange_rate_logs SET status = 'QUEUED', error_message = NULL, updated_at = NOW()
		WHERE document_no = $1 AND status = 'FAILED'`, docNo)
	return err
}

// EnsureAllowedExchangeRateCurrencies membuat tabel whitelist kurs KMK & melakukan one-time seed 7 mata uang awal.
func (r *PostgresRepository) EnsureAllowedExchangeRateCurrencies(ctx context.Context) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	ddl := `
		CREATE TABLE IF NOT EXISTS exchange_rate_allowed_currencies (
			id            BIGSERIAL PRIMARY KEY,
			currency_code VARCHAR(10) NOT NULL UNIQUE,
			currency_name VARCHAR(100) NOT NULL DEFAULT '',
			quotation     VARCHAR(1) NOT NULL DEFAULT 'D',
			scale_divisor NUMERIC(18, 6) NOT NULL DEFAULT 1,
			is_active     BOOLEAN NOT NULL DEFAULT TRUE,
			created_at    TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
			updated_at    TIMESTAMP WITH TIME ZONE DEFAULT NOW()
		);
		CREATE TABLE IF NOT EXISTS seed_history (
			seed_key   VARCHAR(100) PRIMARY KEY,
			applied_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
		);`
	if _, err := r.Pool.Exec(ctx, ddl); err != nil {
		return err
	}

	const seedKey = "exchange_rate_allowed_currencies_v1"
	var already bool
	if err := r.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM seed_history WHERE seed_key = $1)`, seedKey).Scan(&already); err == nil && already {
		return nil
	}

	seeds := []model.AllowedExchangeRateCurrency{
		{CurrencyCode: "IDR", CurrencyName: "Rupiah Indonesia", Quotation: "D", ScaleDivisor: 1, IsActive: true},
		{CurrencyCode: "USD", CurrencyName: "Dolar Amerika Serikat", Quotation: "D", ScaleDivisor: 1000, IsActive: true},
		{CurrencyCode: "JPY", CurrencyName: "Yen Jepang", Quotation: "D", ScaleDivisor: 1, IsActive: true},
		{CurrencyCode: "SGD", CurrencyName: "Dolar Singapura", Quotation: "D", ScaleDivisor: 1000, IsActive: true},
		{CurrencyCode: "GBP", CurrencyName: "Pound Sterling Inggris", Quotation: "D", ScaleDivisor: 1000, IsActive: true},
		{CurrencyCode: "AUD", CurrencyName: "Dolar Australia", Quotation: "D", ScaleDivisor: 1000, IsActive: true},
		{CurrencyCode: "EUR", CurrencyName: "Euro Eropa (EURO)", Quotation: "D", ScaleDivisor: 1000, IsActive: true},
	}
	for _, s := range seeds {
		if _, err := r.Pool.Exec(ctx, `
			INSERT INTO exchange_rate_allowed_currencies (currency_code, currency_name, quotation, scale_divisor, is_active)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (currency_code) DO NOTHING
		`, s.CurrencyCode, s.CurrencyName, s.Quotation, s.ScaleDivisor, s.IsActive); err != nil {
			return err
		}
	}
	_, _ = r.Pool.Exec(ctx, `INSERT INTO seed_history (seed_key) VALUES ($1) ON CONFLICT DO NOTHING`, seedKey)
	return nil
}

// ListAllowedCurrencies mengambil seluruh aturan whitelist mata uang KMK ke SAP.
func (r *PostgresRepository) ListAllowedCurrencies(ctx context.Context) ([]model.AllowedExchangeRateCurrency, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT id, currency_code, COALESCE(currency_name, ''), COALESCE(quotation, 'D'),
		       COALESCE(scale_divisor, 1)::float8, is_active, created_at, updated_at
		FROM exchange_rate_allowed_currencies
		ORDER BY id ASC, currency_code ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AllowedExchangeRateCurrency
	for rows.Next() {
		var c model.AllowedExchangeRateCurrency
		if err := rows.Scan(&c.ID, &c.CurrencyCode, &c.CurrencyName, &c.Quotation, &c.ScaleDivisor, &c.IsActive, &c.CreatedAt, &c.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// UpsertAllowedCurrency menambah atau memperbarui aturan mata uang KMK yang boleh masuk ke SAP.
func (r *PostgresRepository) UpsertAllowedCurrency(ctx context.Context, item model.AllowedExchangeRateCurrency) (*model.AllowedExchangeRateCurrency, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	code := model.NormalizeExchangeRateCurrencyCode(item.CurrencyCode)
	if code == "" {
		return nil, fmt.Errorf("currency_code is required")
	}
	quot := strings.ToUpper(strings.TrimSpace(item.Quotation))
	if quot != "I" {
		quot = "D"
	}
	div := item.ScaleDivisor
	if div <= 0 {
		div = 1
	}
	var out model.AllowedExchangeRateCurrency
	err := r.Pool.QueryRow(ctx, `
		INSERT INTO exchange_rate_allowed_currencies (currency_code, currency_name, quotation, scale_divisor, is_active, created_at, updated_at)
		VALUES ($1, $2, $3, $4, $5, NOW(), NOW())
		ON CONFLICT (currency_code) DO UPDATE SET
			currency_name = EXCLUDED.currency_name,
			quotation     = EXCLUDED.quotation,
			scale_divisor = EXCLUDED.scale_divisor,
			is_active     = EXCLUDED.is_active,
			updated_at    = NOW()
		RETURNING id, currency_code, COALESCE(currency_name, ''), quotation, scale_divisor::float8, is_active, created_at, updated_at
	`, code, strings.TrimSpace(item.CurrencyName), quot, div, item.IsActive).Scan(
		&out.ID, &out.CurrencyCode, &out.CurrencyName, &out.Quotation, &out.ScaleDivisor, &out.IsActive, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteAllowedCurrency menghapus mata uang dari tabel whitelist KMK ke SAP.
func (r *PostgresRepository) DeleteAllowedCurrency(ctx context.Context, code string) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	norm := model.NormalizeExchangeRateCurrencyCode(code)
	if err := r.allowedCurrencyUsage(ctx, norm); err != nil {
		return err
	}
	tag, err := r.Pool.Exec(ctx, `DELETE FROM exchange_rate_allowed_currencies WHERE UPPER(currency_code) = $1 OR UPPER(currency_code) = UPPER($2)`, norm, strings.TrimSpace(code))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteExchangeRateDocument menghapus satu dokumen antrean EXCHANGE_RATE dari tabel documents.
func (r *PostgresRepository) DeleteExchangeRateDocument(ctx context.Context, id uuid.UUID) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	var docNo string
	err := r.Pool.QueryRow(ctx, `DELETE FROM documents WHERE id = $1 AND doc_type = 'EXCHANGE_RATE' RETURNING document_no`, id).Scan(&docNo)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	// Rate log yang belum terkirim dilepas dari dokumen ini agar bisa diantre ulang.
	_, err = r.Pool.Exec(ctx, `
		UPDATE exchange_rate_logs SET status = 'RECEIVED', document_no = NULL, updated_at = NOW()
		WHERE document_no = $1 AND status IN ('QUEUED','FAILED')`, docNo)
	return err
}

// LogFinanceWarning mencatat peringatan ke integration_logs (dan log aplikasi).
func (r *PostgresRepository) LogFinanceWarning(ctx context.Context, docType, docNo, msg string) {
	log.Printf("[WARN] %s %s: %s", docType, docNo, msg)
	_ = r.InsertIntegrationLog(ctx, fmt.Sprintf("GRP-%s-%s", docType, docNo), "MIDDLEWARE", "MIDDLEWARE", docType, docNo, "WARNING", msg, msg)
}

// SyncWindowStart mengembalikan tanggal awal tarikan inkremental: sinkron terakhir dikurangi overlap.
func (r *PostgresRepository) SyncWindowStart(ctx context.Context, interfaceID string, overlap time.Duration, fallback time.Duration) time.Time {
	if r.Pool == nil {
		return time.Now().Add(-fallback)
	}
	var last time.Time
	err := r.Pool.QueryRow(ctx, `SELECT last_sync_timestamp FROM sap_sync_tracker WHERE interface_id = $1`, interfaceID).Scan(&last)
	if err != nil {
		return time.Now().Add(-fallback)
	}
	return last.Add(-overlap)
}

// SaveReimbursementRequests menyimpan baris pengajuan reimbursement & business trip ke tabel reimbursement_requests.
func (r *PostgresRepository) SaveReimbursementRequests(ctx context.Context, reqs []model.ReimbursementRequest) error {
	if r.Pool == nil || len(reqs) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, req := range reqs {
		batch.Queue(`
			INSERT INTO reimbursement_requests (
				batch_id, doc_type, transaction_id, employee_id, employee_name,
				policy_or_trip_type, benefit_or_destination, description_or_notes,
				effective_date, posting_date, currency, gross_amount, paid_amount,
				cip_flag, gl_account, cost_center, status, sap_document_no, error_message, raw_data,
				created_at, updated_at
			) VALUES (
				$1, $2, $3, $4, $5,
				$6, $7, $8,
				$9, $10, $11, $12, $13,
				$14, $15, $16, $17, $18, $19, $20,
				NOW(), NOW()
			)
		`, req.BatchID, req.DocType, req.TransactionID, req.EmployeeID, req.EmployeeName,
			req.PolicyOrTripType, req.BenefitOrDestination, req.DescriptionOrNotes,
			nullIfEmpty(req.EffectiveDate), nullIfEmpty(req.PostingDate), req.Currency, req.GrossAmount, req.PaidAmount,
			req.CIPFlag, req.GLAccount, req.CostCenter, req.Status, req.SAPDocumentNo, req.ErrorMessage, nullIfEmpty(req.RawData))
	}
	br := r.Pool.SendBatch(ctx, batch)
	defer br.Close()
	for i := 0; i < len(reqs); i++ {
		if _, err := br.Exec(); err != nil {
			return err
		}
	}
	return nil
}

// ListReimbursementRequests mengambil daftar baris reimbursement & business trip dari tabel reimbursement_requests.
func (r *PostgresRepository) ListReimbursementRequests(ctx context.Context, limit int) ([]model.ReimbursementRequest, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT id, batch_id, doc_type, transaction_id, employee_id, employee_name,
		       policy_or_trip_type, benefit_or_destination, description_or_notes,
		       COALESCE(to_char(effective_date, 'YYYY-MM-DD'), ''),
		       COALESCE(to_char(posting_date, 'YYYY-MM-DD'), ''),
		       currency, gross_amount::float8, paid_amount::float8,
		       COALESCE(cip_flag, ''), COALESCE(gl_account, ''), COALESCE(cost_center, ''),
		       status, sap_document_no, error_message,
		       created_at, updated_at
		FROM reimbursement_requests
		ORDER BY id DESC
		LIMIT $1
	`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.ReimbursementRequest
	for rows.Next() {
		var req model.ReimbursementRequest
		if err := rows.Scan(
			&req.ID, &req.BatchID, &req.DocType, &req.TransactionID, &req.EmployeeID, &req.EmployeeName,
			&req.PolicyOrTripType, &req.BenefitOrDestination, &req.DescriptionOrNotes,
			&req.EffectiveDate, &req.PostingDate, &req.Currency, &req.GrossAmount, &req.PaidAmount,
			&req.CIPFlag, &req.GLAccount, &req.CostCenter, &req.Status, &req.SAPDocumentNo, &req.ErrorMessage,
			&req.CreatedAt, &req.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	return out, rows.Err()
}

const reimbursementRequestSelect = `
	SELECT r.id, r.batch_id, r.doc_type, r.transaction_id, r.employee_id, r.employee_name,
	       r.policy_or_trip_type, r.benefit_or_destination, r.description_or_notes,
	       COALESCE(to_char(r.effective_date, 'YYYY-MM-DD'), ''),
	       COALESCE(to_char(r.posting_date, 'YYYY-MM-DD'), ''),
	       r.currency, r.gross_amount::float8, r.paid_amount::float8,
	       COALESCE(r.cip_flag, ''), COALESCE(r.gl_account, ''), COALESCE(r.cost_center, ''),
	       CASE
	           WHEN d.status = 'success' THEN 'SUCCESS'
	           WHEN d.status IN ('error_data', 'error_conn', 'blocked') THEN 'FAILED'
	           WHEN d.status = 'processing' THEN 'PROCESSING'
	           WHEN d.status = 'pending' THEN 'QUEUED'
	           ELSE r.status
	       END AS effective_status,
	       COALESCE(NULLIF(r.sap_document_no, ''), d.sap_document_no, ''),
	       COALESCE(NULLIF(d.error_message, ''), r.error_message, ''),
	       COALESCE(r.raw_data::text, ''),
	       COALESCE(b.file_name, ''),
	       (d.document_no IS NOT NULL) AS is_in_tracking,
	       COALESCE(d.status, '') AS tracking_status,
	       r.created_at, r.updated_at
	FROM reimbursement_requests r
	LEFT JOIN excel_upload_batches b ON b.id = r.batch_id
	LEFT JOIN documents d ON d.doc_type = 'SUPPLIER_INVOICE' AND d.document_no = r.transaction_id AND d.flow_type = 'forward'
`

func scanReimbursementRequest(scan func(dest ...any) error) (model.ReimbursementRequest, error) {
	var req model.ReimbursementRequest
	err := scan(
		&req.ID, &req.BatchID, &req.DocType, &req.TransactionID, &req.EmployeeID, &req.EmployeeName,
		&req.PolicyOrTripType, &req.BenefitOrDestination, &req.DescriptionOrNotes,
		&req.EffectiveDate, &req.PostingDate, &req.Currency, &req.GrossAmount, &req.PaidAmount,
		&req.CIPFlag, &req.GLAccount, &req.CostCenter, &req.Status, &req.SAPDocumentNo, &req.ErrorMessage,
		&req.RawData, &req.FileName, &req.IsInTracking, &req.TrackingStatus,
		&req.CreatedAt, &req.UpdatedAt,
	)
	return req, err
}

// ListReimbursementRequestsByBatch mengambil daftar invoice dari batch tertentu (batch_id = 0 untuk semua).
func (r *PostgresRepository) ListReimbursementRequestsByBatch(ctx context.Context, batchID int64, limit int) ([]model.ReimbursementRequest, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 1000 {
		limit = 200
	}
	query := reimbursementRequestSelect + `
		WHERE ($1 = 0 OR r.batch_id = $1)
		ORDER BY r.id DESC
		LIMIT $2
	`
	rows, err := r.Pool.Query(ctx, query, batchID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.ReimbursementRequest
	for rows.Next() {
		req, err := scanReimbursementRequest(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	return out, rows.Err()
}

// GetReimbursementRequestByID mengambil satu baris pengajuan reimbursement berdasarkan ID.
func (r *PostgresRepository) GetReimbursementRequestByID(ctx context.Context, id int64) (*model.ReimbursementRequest, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	row := r.Pool.QueryRow(ctx, reimbursementRequestSelect+` WHERE r.id = $1`, id)
	req, err := scanReimbursementRequest(row.Scan)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &req, nil
}

// ListReimbursementRequestsByTransactionID mengambil seluruh baris pengajuan untuk satu TransactionID/InvoiceRef.
func (r *PostgresRepository) ListReimbursementRequestsByTransactionID(ctx context.Context, txID string) ([]model.ReimbursementRequest, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, reimbursementRequestSelect+` WHERE r.transaction_id = $1 ORDER BY r.id ASC`, txID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.ReimbursementRequest
	for rows.Next() {
		req, err := scanReimbursementRequest(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, req)
	}
	return out, rows.Err()
}

// DeleteReimbursementRequestsByTxIDs menghapus baris pengajuan lama untuk TransactionID yang diantrekan ulang.
func (r *PostgresRepository) DeleteReimbursementRequestsByTxIDs(ctx context.Context, txIDs []string) error {
	if r.Pool == nil || len(txIDs) == 0 {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `DELETE FROM reimbursement_requests WHERE transaction_id = ANY($1)`, txIDs)
	return err
}

// UpdateReimbursementRequest memperbarui kolom dan raw_data satu baris pengajuan reimbursement.
func (r *PostgresRepository) UpdateReimbursementRequest(ctx context.Context, req *model.ReimbursementRequest) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	tag, err := r.Pool.Exec(ctx, `
		UPDATE reimbursement_requests
		SET employee_id = $2,
		    employee_name = $3,
		    policy_or_trip_type = $4,
		    benefit_or_destination = $5,
		    description_or_notes = $6,
		    effective_date = $7,
		    posting_date = $8,
		    currency = $9,
		    gross_amount = $10,
		    paid_amount = $11,
		    cip_flag = $12,
		    gl_account = $13,
		    cost_center = $14,
		    raw_data = $15,
		    status = 'QUEUED',
		    error_message = NULL,
		    updated_at = NOW()
		WHERE id = $1
	`, req.ID, req.EmployeeID, req.EmployeeName,
		req.PolicyOrTripType, req.BenefitOrDestination, req.DescriptionOrNotes,
		nullIfEmpty(req.EffectiveDate), nullIfEmpty(req.PostingDate), req.Currency,
		req.GrossAmount, req.PaidAmount, req.CIPFlag, req.GLAccount, req.CostCenter,
		nullIfEmpty(req.RawData))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteSingleReimbursementRequest menghapus satu pengajuan invoice dan antrean dokumennya jika belum sukses/sedang diproses SAP.
func (r *PostgresRepository) DeleteSingleReimbursementRequest(ctx context.Context, id int64) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	var txID string
	err := r.Pool.QueryRow(ctx, `SELECT transaction_id FROM reimbursement_requests WHERE id = $1`, id).Scan(&txID)
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("invoice not found: %w", ErrNotFound)
	}
	if err != nil {
		return err
	}
	if txID != "" {
		status, found, stErr := r.GetDocumentStatus(ctx, model.DocTypeSupplierInvoice, txID)
		if stErr != nil {
			return stErr
		}
		if found && (status == "success" || status == "processing") {
			return fmt.Errorf("invoice %s is already %s in SAP, so it cannot be deleted: %w", txID, status, ErrAlreadyPosted)
		}
	}
	if _, err := r.Pool.Exec(ctx, `DELETE FROM reimbursement_requests WHERE id = $1`, id); err != nil {
		return err
	}
	if txID != "" {
		_, _ = r.Pool.Exec(ctx, `
			DELETE FROM documents
			WHERE doc_type = $1 AND document_no = $2
			  AND status NOT IN ('success', 'processing')
			  AND NOT EXISTS (SELECT 1 FROM reimbursement_requests WHERE transaction_id = $2)
		`, model.DocTypeSupplierInvoice, txID)
	}
	return nil
}

// DeleteUploadBatch menghapus riwayat upload batch, seluruh baris reimbursement_requests, dan antrean documents terkait
// bila tidak ada invoice di batch tersebut yang sudah sukses/sedang diproses SAP.
func (r *PostgresRepository) DeleteUploadBatch(ctx context.Context, batchID int64) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	// 1. Dapatkan daftar nomor transaksi di batch ini
	rows, err := r.Pool.Query(ctx, `SELECT DISTINCT transaction_id FROM reimbursement_requests WHERE batch_id = $1`, batchID)
	if err != nil {
		return err
	}
	var docNos []string
	for rows.Next() {
		var docNo string
		if err := rows.Scan(&docNo); err == nil && docNo != "" {
			docNos = append(docNos, docNo)
		}
	}
	rows.Close()

	// 2. Tolak hapus jika ada invoice di batch yang sudah success / processing di SAP
	if len(docNos) > 0 {
		var lockedNo, lockedStatus string
		err := r.Pool.QueryRow(ctx, `
			SELECT document_no, status
			FROM documents
			WHERE doc_type = $1 AND flow_type = 'forward'
			  AND document_no = ANY($2) AND status IN ('success', 'processing')
			LIMIT 1
		`, model.DocTypeSupplierInvoice, docNos).Scan(&lockedNo, &lockedStatus)
		if err == nil {
			return fmt.Errorf("upload cannot be deleted because invoice %s is already %s in SAP: %w", lockedNo, lockedStatus, ErrAlreadyPosted)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		_, _ = r.Pool.Exec(ctx, `
			DELETE FROM documents
			WHERE doc_type = $1 AND document_no = ANY($2)
			  AND status NOT IN ('success', 'processing')
		`, model.DocTypeSupplierInvoice, docNos)
	}

	// 3. Hapus data baris transaksi
	_, err = r.Pool.Exec(ctx, `DELETE FROM reimbursement_requests WHERE batch_id = $1`, batchID)
	if err != nil {
		return err
	}

	// 4. Hapus batch record
	_, err = r.Pool.Exec(ctx, `DELETE FROM excel_upload_batches WHERE id = $1`, batchID)
	return err
}


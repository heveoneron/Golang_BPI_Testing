package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PostgresRepository struct {
	Pool *pgxpool.Pool
	// defaults adalah cache sap_default_values (lihat default_values.go).
	defaults defaultValueCache
}

func NewPostgresRepository(pool *pgxpool.Pool) *PostgresRepository {
	return &PostgresRepository{Pool: pool}
}

// 1. Watermark Tracker
func (r *PostgresRepository) GetLastSync(ctx context.Context, interfaceID string) (time.Time, error) {
	var lastSync time.Time
	err := r.Pool.QueryRow(ctx, `SELECT last_sync_timestamp FROM sap_sync_tracker WHERE interface_id=$1`, interfaceID).Scan(&lastSync)
	if err != nil {
		return time.Now().Add(-24 * time.Hour), err
	}
	return lastSync, nil
}

func (r *PostgresRepository) UpdateLastSync(ctx context.Context, interfaceID string, syncTime time.Time) error {
	_, err := r.Pool.Exec(ctx, `
		INSERT INTO sap_sync_tracker (interface_id, last_sync_timestamp, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (interface_id) DO UPDATE SET last_sync_timestamp = EXCLUDED.last_sync_timestamp, updated_at = NOW()
	`, interfaceID, syncTime)
	return err
}

// 2. Ingestion Staging (Tier 1)
func (r *PostgresRepository) UpsertStagingDocument(ctx context.Context, doc model.StagingDocument) error {
	query := `
		INSERT INTO staging_documents (
			id, doc_type, document_no, flow_type, raw_payload, status, error_msg, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, NOW(), NOW()
		)
		ON CONFLICT (doc_type, document_no, flow_type)
		DO UPDATE SET 
			raw_payload = EXCLUDED.raw_payload,
			status = 'PENDING',
			error_msg = '-',
			updated_at = NOW();
	`
	if doc.ID == uuid.Nil {
		doc.ID = uuid.New()
	}
	_, err := r.Pool.Exec(ctx, query,
		doc.ID, doc.DocType, doc.DocumentNo, doc.FlowType, doc.RawPayload, doc.Status, doc.ErrorMsg,
	)
	return err
}

// Ambil antrean dokumen dari staging_documents untuk ditransformasi ke documents
func (r *PostgresRepository) GetPendingStagingDocuments(ctx context.Context, limit int) ([]model.StagingDocument, error) {
	query := `SELECT id, doc_type, document_no, flow_type, raw_payload, status, error_msg, created_at, updated_at
	          FROM staging_documents 
	          WHERE status = 'PENDING' 
	          ORDER BY created_at ASC 
	          LIMIT $1`
	rows, err := r.Pool.Query(ctx, query, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var docs []model.StagingDocument
	for rows.Next() {
		var d model.StagingDocument
		if err := rows.Scan(&d.ID, &d.DocType, &d.DocumentNo, &d.FlowType, &d.RawPayload, &d.Status, &d.ErrorMsg, &d.CreatedAt, &d.UpdatedAt); err != nil {
			continue
		}
		docs = append(docs, d)
	}
	return docs, nil
}

func (r *PostgresRepository) MarkStagingProcessed(ctx context.Context, id uuid.UUID, status, errMsg string) error {
	_, err := r.Pool.Exec(ctx, `UPDATE staging_documents SET status=$1, error_msg=$2, updated_at=NOW() WHERE id=$3`, status, errMsg, id)
	return err
}

// 3. Core Documents (Tier 2, Ala ShoeTown)
func (r *PostgresRepository) UpsertCoreDocument(ctx context.Context, doc model.Document) error {
	status := strings.TrimSpace(doc.Status)
	if status == "" {
		status = "pending"
	}
	query := `
		INSERT INTO documents (
			id, doc_type, document_no, flow_type, group_id, parent_doc_type, parent_document_no,
			raw_payload, sap_payload, status, retry_count, sync_back_status, error_message, sap_response, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, NOW(), NOW()
		)
		ON CONFLICT (doc_type, document_no, flow_type)
		DO UPDATE SET 
			raw_payload = EXCLUDED.raw_payload,
			sap_payload = EXCLUDED.sap_payload,
			status = EXCLUDED.status,
			retry_count = 0,
			error_message = EXCLUDED.error_message,
			sap_response = EXCLUDED.sap_response,
			-- Revisi data (payload berubah) = transaksi baru yang memang harus dikirim.
			is_sent = FALSE,
			is_processing = FALSE,
			sent_at = NULL,
			updated_at = NOW()
		-- Dokumen non-jurnal yang sudah sukses di SAP dengan data Maximo sama tidak dikirim ulang (cegah GR ganda),
		-- sedangkan JOURNAL_GI / JOURNAL_ADJ tetap di-reset agar selalu bisa dikirim ulang ke SAP.
		WHERE $15::boolean OR NOT (documents.status = 'success' AND ` + sameRawSQL("documents.raw_payload", "EXCLUDED.raw_payload") + `);
	`
	if doc.ID == uuid.Nil {
		doc.ID = uuid.New()
	}
	allowResend := strings.EqualFold(doc.DocType, model.DocTypeJournalGI) || strings.EqualFold(doc.DocType, model.DocTypeJournalStockAdj)
	var sapPayloadArg interface{}
	if len(doc.SAPPayload) > 0 && string(doc.SAPPayload) != "null" {
		sapPayloadArg = doc.SAPPayload
	}
	var sapRespArg interface{}
	if len(doc.SAPResponse) > 0 && string(doc.SAPResponse) != "null" {
		sapRespArg = doc.SAPResponse
	}
	_, err := r.Pool.Exec(ctx, query,
		doc.ID, doc.DocType, doc.DocumentNo, doc.FlowType, doc.GroupID,
		doc.ParentDocType, doc.ParentDocumentNo, doc.RawPayload, sapPayloadArg,
		status, doc.RetryCount, doc.SyncBackStatus, doc.ErrorMessage, sapRespArg, allowResend,
	)
	return err
}

func (r *PostgresRepository) UpdateDocumentSAPPayload(ctx context.Context, id uuid.UUID, sapPayload json.RawMessage) error {
	if r.Pool == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `UPDATE documents SET sap_payload = $1, updated_at = NOW() WHERE id = $2`, sapPayload, id)
	return err
}

// sameRawSQL membandingkan raw_payload Maximo tanpa field antrean yang berubah tiap kirim ulang.
func sameRawSQL(a, b string) string {
	return fmt.Sprintf("(%s - 'TRANSID' - 'TRANSSEQ') = (%s - 'TRANSID' - 'TRANSSEQ')", a, b)
}

// IsAlreadyPosted bernilai true bila dokumen dengan kunci sama sudah sukses di SAP dan data Maximo-nya
// identik (kiriman ulang dari Maximo). Dokumen seperti ini tidak ditransformasi/dikirim ulang.
func (r *PostgresRepository) IsAlreadyPosted(ctx context.Context, docType, docNo, flowType string, raw json.RawMessage) (bool, error) {
	if r.Pool == nil || len(raw) == 0 {
		return false, nil
	}
	if flowType == "" {
		flowType = "forward"
	}
	var exists bool
	err := r.Pool.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM documents
			WHERE doc_type = $1 AND document_no = $2 AND flow_type = $3 AND status = 'success'
			  AND `+sameRawSQL("raw_payload", "$4::jsonb")+`
		)`, docType, docNo, flowType, string(raw)).Scan(&exists)
	return exists, err
}

// staleProcessingMessage dipasang pada dokumen yang tertahan di 'processing' (worker mati di tengah request).
const staleProcessingMessage = "Send status unknown: the worker stopped while the SAP request was running. " +
	"Check the document in SAP first; retry only if it was not created (avoids double posting)."

// FetchAndLockPendingDocuments mengklaim dokumen secara atomik (status 'processing' + is_processing) untuk
// dispatcher. Dokumen is_sent tidak pernah diambil lagi. Dokumen yang tertahan di 'processing' > 10 menit
// TIDAK dikirim ulang otomatis (SAP mungkin sudah membuat dokumennya); statusnya diubah ke error_data agar
// dicek manual dari Panel.
func (r *PostgresRepository) FetchAndLockPendingDocuments(ctx context.Context, limit int) ([]model.Document, error) {
	return r.FetchAndLockPendingDocumentsFiltered(ctx, limit, nil, nil)
}

// FetchAndLockPendingDocumentsFiltered sama dengan FetchAndLockPendingDocuments tetapi dibatasi tipe dokumen:
// onlyTypes (nil = semua) dan excludeTypes (nil = tidak ada) — dipakai scheduler per modul.
func (r *PostgresRepository) FetchAndLockPendingDocumentsFiltered(ctx context.Context, limit int, onlyTypes, excludeTypes []string) ([]model.Document, error) {
	if _, err := r.Pool.Exec(ctx, `
		UPDATE documents SET status = 'error_data', is_processing = FALSE, error_message = $1, updated_at = NOW()
		WHERE status = 'processing' AND is_sent = FALSE AND last_attempt_at < NOW() - INTERVAL '10 minutes'`,
		staleProcessingMessage); err != nil {
		return nil, err
	}
	query := `
		UPDATE documents
		SET status = 'processing', is_processing = TRUE, last_attempt_at = NOW()
		WHERE id IN (
			SELECT id FROM documents
			WHERE is_sent = FALSE AND is_processing = FALSE
			  AND (status = 'pending'
			       OR (status = 'error_conn' AND retry_count < 5)
			       -- 'skipped' (mapping/endpoint nonaktif) dicoba lagi setelah 10 menit.
			       OR (status = 'skipped' AND last_attempt_at < NOW() - INTERVAL '10 minutes'))
			  AND ($2::text[] IS NULL OR UPPER(doc_type) = ANY($2::text[]))
			  AND ($3::text[] IS NULL OR NOT (UPPER(doc_type) = ANY($3::text[])))
			ORDER BY created_at ASC
			FOR UPDATE SKIP LOCKED
			LIMIT $1
		)
		RETURNING id, doc_type, document_no, flow_type, group_id, raw_payload, sap_payload, status, retry_count
	`
	rows, err := r.Pool.Query(ctx, query, limit, onlyTypes, excludeTypes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var docs []model.Document
	for rows.Next() {
		var d model.Document
		if err := rows.Scan(&d.ID, &d.DocType, &d.DocumentNo, &d.FlowType, &d.GroupID, &d.RawPayload, &d.SAPPayload, &d.Status, &d.RetryCount); err != nil {
			continue
		}
		docs = append(docs, d)
	}
	return docs, nil
}

func (r *PostgresRepository) UpdateSAPSuccess(ctx context.Context, id uuid.UUID, sapDocNo string, sapResponse json.RawMessage) error {
	_, err := r.Pool.Exec(ctx, `
		UPDATE documents 
		SET status = 'success', sap_document_no = $1, sap_response = $2, error_message = NULL,
		    is_sent = TRUE, is_processing = FALSE, sent_at = NOW(), updated_at = NOW()
		WHERE id = $3
	`, sapDocNo, sapResponse, id)
	return err
}

func (r *PostgresRepository) UpdateSAPError(ctx context.Context, id uuid.UUID, status, errMsg string, sapResponse json.RawMessage) error {
	_, err := r.Pool.Exec(ctx, `
		UPDATE documents 
		SET status = $1, error_message = $2, sap_response = $3, retry_count = retry_count + 1, is_processing = FALSE, updated_at = NOW()
		WHERE id = $4
	`, status, errMsg, sapResponse, id)
	return err
}

// DeferPendingDocument mengembalikan dokumen yang sedang diklaim ke antrean pending tanpa menambah retry_count
// saat dependensi upstream (mis. Vendor/Item sebelum PO, PO sebelum GRN, GRN sebelum GI/Stock Adj) belum selesai.
func (r *PostgresRepository) DeferPendingDocument(ctx context.Context, id uuid.UUID, reason string) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE documents
		SET status = 'pending', is_processing = FALSE, error_message = $1, last_attempt_at = NOW(), updated_at = NOW()
		WHERE id = $2
	`, reason, id)
	return err
}

// FindActivePendingDependency mencari dokumen upstream yang masih aktif (pending/processing/error_conn < 5 retry) di tabel documents.
func (r *PostgresRepository) FindActivePendingDependency(ctx context.Context, docTypes, docNos []string) (docType, docNo, status string, err error) {
	if r == nil || r.Pool == nil || len(docTypes) == 0 {
		return "", "", "", nil
	}
	upperTypes := make([]string, 0, len(docTypes))
	for _, dt := range docTypes {
		if c := strings.ToUpper(strings.TrimSpace(dt)); c != "" {
			upperTypes = append(upperTypes, c)
		}
	}
	if len(upperTypes) == 0 {
		return "", "", "", nil
	}
	var nosArg interface{}
	if len(docNos) > 0 {
		cleanNos := make([]string, 0, len(docNos))
		for _, dn := range docNos {
			if c := strings.TrimSpace(dn); c != "" {
				cleanNos = append(cleanNos, c)
			}
		}
		if len(cleanNos) == 0 {
			return "", "", "", nil
		}
		nosArg = cleanNos
	}
	err = r.Pool.QueryRow(ctx, `
		SELECT doc_type, document_no, status
		FROM documents
		WHERE is_sent = FALSE
		  AND (status IN ('pending', 'processing') OR (status = 'error_conn' AND retry_count < 5))
		  AND UPPER(doc_type) = ANY($1::text[])
		  AND ($2::text[] IS NULL OR document_no = ANY($2::text[]))
		ORDER BY created_at ASC
		LIMIT 1
	`, upperTypes, nosArg).Scan(&docType, &docNo, &status)
	if err != nil {
		return "", "", "", nil
	}
	return docType, docNo, status, nil
}

// FindBlockingGRNForItem memeriksa apakah ada GRN aktif (pending/processing/error_conn < 5 retry) yang memuat item tertentu
// sehingga GI / Stock Adjustment menunggu GRN selesai terlebih dahulu.
func (r *PostgresRepository) FindBlockingGRNForItem(ctx context.Context, itemNum string) (docNo, status string, err error) {
	item := strings.TrimSpace(itemNum)
	if r == nil || r.Pool == nil || item == "" {
		return "", "", nil
	}
	err = r.Pool.QueryRow(ctx, `
		SELECT document_no, status
		FROM documents
		WHERE is_sent = FALSE
		  AND (status IN ('pending', 'processing') OR (status = 'error_conn' AND retry_count < 5))
		  AND UPPER(doc_type) IN ('GRN', 'AXRECEIPT', 'MATRECTRANS', 'RECEIPT', 'AXSERVICERECEIPT', 'SERVICERECEIPT')
		  AND EXISTS (
			SELECT 1
			FROM jsonb_array_elements(COALESCE(raw_payload->'LINES', '[]'::jsonb)) elem
			WHERE UPPER(TRIM(COALESCE(elem->>'ITEMNUM', ''))) = UPPER($1)
		  )
		ORDER BY created_at ASC
		LIMIT 1
	`, item).Scan(&docNo, &status)
	if err != nil {
		return "", "", nil
	}
	return docNo, status, nil
}

func (r *PostgresRepository) GetDocumentByTypeAndNo(ctx context.Context, docType, docNo string) (*model.Document, error) {
	if r.Pool == nil {
		return nil, nil
	}
	var d model.Document
	err := r.Pool.QueryRow(ctx, `
		SELECT id, doc_type, document_no, flow_type, group_id, 
		       parent_doc_type, parent_document_no, raw_payload, sap_payload, 
		       status, retry_count, last_attempt_at, sap_document_no, sap_response, 
		       error_message, sync_back_status, created_at, updated_at
		FROM documents
		WHERE UPPER(doc_type) = UPPER($1) AND document_no = $2
		ORDER BY created_at DESC
		LIMIT 1
	`, docType, docNo).Scan(
		&d.ID, &d.DocType, &d.DocumentNo, &d.FlowType, &d.GroupID,
		&d.ParentDocType, &d.ParentDocumentNo, &d.RawPayload, &d.SAPPayload,
		&d.Status, &d.RetryCount, &d.LastAttemptAt, &d.SAPDocumentNo, &d.SAPResponse,
		&d.ErrorMessage, &d.SyncBackStatus, &d.CreatedAt, &d.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

// 4. Budget Transaction Lock (BPI Specific)
func (r *PostgresRepository) CheckAndLockBudget(ctx context.Context, budgetCombo string, year int, docType, docNo string, amount float64) (bool, error) {
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)

	// Kunci baris pagu (FOR UPDATE) lalu hitung sisa, agar dua transaksi paralel tidak lolos bersamaan.
	currentRemaining, found, err := availableBudgetTx(ctx, tx, budgetCombo, year, docType, docNo)
	if err != nil {
		return false, err
	}
	if !found {
		// Budget master belum terdaftar: diizinkan dengan peringatan (menunggu keputusan bisnis).
		r.LogFinanceWarning(ctx, docType, docNo, fmt.Sprintf("Budget master %s for %d is not registered; budget not reserved", budgetCombo, year))
		return true, nil
	}

	if currentRemaining < amount {
		return false, fmt.Errorf("budget deficit: required %.2f but available %.2f", amount, currentRemaining)
	}

	// Simpan lock entry
	_, err = tx.Exec(ctx, `
		INSERT INTO budget_transaction_locks (
			budget_combination, budget_year, reference_doc_type, reference_doc_no, lock_amount, lock_status, created_at, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, 'RESERVED', NOW(), NOW()
		)
		ON CONFLICT (reference_doc_type, reference_doc_no)
		DO UPDATE SET lock_amount = EXCLUDED.lock_amount, lock_status = 'RESERVED', updated_at = NOW()
	`, budgetCombo, year, docType, docNo, amount)
	if err != nil {
		return false, err
	}

	return true, tx.Commit(ctx)
}

// 6. Audit Trail Logging (integration_logs)
func (r *PostgresRepository) InsertIntegrationLog(ctx context.Context, traceID, src, tgt, docType, docNo, status, errMsg, metadata string) error {
	if r.Pool == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `
		INSERT INTO integration_logs (
			trace_id, source_system, target_system, document_type, document_no, status, error_message, metadata, created_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, NOW()
		)
	`, traceID, src, tgt, docType, docNo, status, errMsg, metadata)
	return err
}

// 7. SAP Endpoints & Credential Registry Operations
func (r *PostgresRepository) EnsureSAPEndpointsTable(ctx context.Context) error {
	if r.Pool == nil {
		return nil
	}
	createTableSQL := `
		CREATE TABLE IF NOT EXISTS sap_endpoints (
			id SERIAL PRIMARY KEY,
			service_code VARCHAR(50) NOT NULL UNIQUE,
			service_name VARCHAR(100) NOT NULL,
			scenario_id VARCHAR(50) NOT NULL,
			odata_version VARCHAR(10) NOT NULL DEFAULT 'v4',
			base_url TEXT NOT NULL DEFAULT 'MOCK',
			endpoint_path TEXT NOT NULL,
			csrf_path TEXT,
			username VARCHAR(100) NOT NULL,
			password TEXT NOT NULL,
			is_active BOOLEAN DEFAULT TRUE,
			last_status VARCHAR(30) DEFAULT 'UNTESTED',
			last_response TEXT,
			last_tested_at TIMESTAMP WITH TIME ZONE,
			created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
			updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
		);`
	if _, err := r.Pool.Exec(ctx, createTableSQL); err != nil {
		return err
	}
	// Seed hanya mengisi baris yang belum ada (ON CONFLICT DO NOTHING); host berikutnya diganti lewat
	// /api/v1/finance/sap-environment atau Panel.
	seedSQL := `
		INSERT INTO sap_endpoints (service_code, service_name, scenario_id, odata_version, base_url, endpoint_path, username, password)
		VALUES 
		(
			'PO', 
			'Purchase Order Integration (OData v4)', 
			'SAP_COM_0053', 
			'v4', 
			$1,
			'/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder',
			'CU_SAP_COM_0053',
			'PowerofOne@123456789'
		),
		(
			'BP', 
			'Business Partner Integration (OData v2)', 
			'SAP_COM_0008', 
			'v2', 
			$1,
			'/sap/opu/odata/sap/API_BUSINESS_PARTNER/A_BusinessPartner',
			'CU_SAP_COM_0008',
			'PowerofOne@123456789'
		),
		(
			'PRODUCT', 
			'Product / Material Master Integration (OData v2)', 
			'SAP_COM_0009', 
			'v2', 
			$1, 
			'/sap/opu/odata/sap/API_PRODUCT_SRV/A_Product', 
			'CU_SAP_COM_0009', 
			'PowerofOne@123456789'
		),
		(
			'GRN', 
			'Material Document / Goods Movement (OData v2)', 
			'SAP_COM_0108', 
			'v2', 
			$1, 
			'/sap/opu/odata/sap/API_MATERIAL_DOCUMENT_SRV/A_MaterialDocumentHeader', 
			'Y_BPI_CU_SAP_COM_0108', 
			'PowerofOne@123456789'
		),
		(
			'CANCEL_GR',
			'Cancel Goods Movement / Material Document (OData v2)',
			'SAP_COM_0108',
			'v2',
			$1,
			'/sap/opu/odata/sap/API_MATERIAL_DOCUMENT_SRV/Cancel',
			'Y_BPI_CU_SAP_COM_0108',
			'PowerofOne@123456789'
		),
		(
			'PO_CHANGE_HEADER',
			'Purchase Order Change Header (PATCH OData v4)',
			'SAP_COM_0053',
			'v4',
			$1,
			'/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder',
			'CU_SAP_COM_0053',
			'PowerofOne@123456789'
		),
		(
			'PO_CHANGE_ITEM',
			'Purchase Order Change Item (PATCH OData v4)',
			'SAP_COM_0053',
			'v4',
			$1,
			'/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrderItem',
			'CU_SAP_COM_0053',
			'PowerofOne@123456789'
		),
		(
			'GR_WITH_PO',
			'Goods Receipt / Material Document with PO (OData v2)',
			'SAP_COM_0108',
			'v2',
			$1,
			'/sap/opu/odata/sap/API_MATERIAL_DOCUMENT_SRV/A_MaterialDocumentHeader',
			'Y_BPI_CU_SAP_COM_0108',
			'PowerofOne@123456789'
		),
		(
			'GR_NON_PO',
			'Goods Receipt Non PO (OData v2)',
			'SAP_COM_0108',
			'v2',
			$1,
			'/sap/opu/odata/sap/API_MATERIAL_DOCUMENT_SRV/A_MaterialDocumentHeader',
			'Y_BPI_CU_SAP_COM_0108',
			'PowerofOne@123456789'
		),
		(
			'MATERIAL_DOC_DETAIL',
			'Material Document Header & Item Query (OData v2)',
			'SAP_COM_0108',
			'v2',
			$1,
			'/sap/opu/odata/sap/API_MATERIAL_DOCUMENT_SRV/A_MaterialDocumentHeader',
			'Y_BPI_CU_SAP_COM_0108',
			'PowerofOne@123456789'
		),
		(
			'GL_ACCOUNT_LINE_ITEMS',
			'G/L Account Line Items Query (OData v2)',
			'SAP_COM_0303',
			'v2',
			$1,
			'/sap/opu/odata/sap/API_GLACCOUNTLINEITEM/GLAccountLineItem',
			'Y_BPI_CU_SAP_COM_0303',
			'PowerofOne@123456789'
		)
		ON CONFLICT (service_code) DO NOTHING;
	`
	_, err := r.Pool.Exec(ctx, seedSQL, LegacySeedBaseURL())
	return err
}

// LegacySeedBaseURL adalah base URL untuk seed endpoint Maximo->SAP (PO, BP, PRODUCT, GRN, ...):
// SAP_BASE_URL bila diisi, selain itu tenant default my446666.
func LegacySeedBaseURL() string {
	if v := strings.TrimSpace(os.Getenv("SAP_BASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "https://my446666-api.s4hana.cloud.sap"
}

// GetEffectiveGlobalBaseURL mengembalikan Global Base URL sentral:
// 1. Dari tabel configs (key 'sap_base_url') yang dikonfigurasi melalui Web Panel.
// 2. Dari ENV SAP_BASE_URL (.env)
// 3. Fallback default
func (r *PostgresRepository) GetEffectiveGlobalBaseURL(ctx context.Context) string {
	if r != nil && r.Pool != nil {
		var val string
		err := r.Pool.QueryRow(ctx, "SELECT value FROM configs WHERE key = 'sap_base_url'").Scan(&val)
		if err == nil && strings.TrimSpace(val) != "" {
			return strings.TrimRight(strings.TrimSpace(val), "/")
		}
	}
	if v := strings.TrimSpace(os.Getenv("SAP_BASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return "https://my446666-api.s4hana.cloud.sap"
}

// SetConfigValue menyimpan atau memperbarui key konfigurasi pada tabel configs bila tabel tersedia.
func (r *PostgresRepository) SetConfigValue(ctx context.Context, key, value string) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	var tableName *string
	if err := r.Pool.QueryRow(ctx, `SELECT to_regclass('configs')::text`).Scan(&tableName); err != nil || tableName == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `
		INSERT INTO configs (key, value, updated_at)
		VALUES ($1, $2, NOW())
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()
	`, key, value)
	return err
}

func (r *PostgresRepository) GetSAPEndpoints(ctx context.Context) ([]model.SAPEndpoint, error) {
	if r.Pool == nil {
		return nil, nil
	}
	_ = r.EnsureSAPEndpointsTable(ctx)
	globalBase := r.GetEffectiveGlobalBaseURL(ctx)

	rows, err := r.Pool.Query(ctx, `
		SELECT id, service_code, service_name, scenario_id, odata_version, base_url, endpoint_path, COALESCE(csrf_path, ''),
		       username, password, is_active, COALESCE(last_status, 'UNTESTED'), COALESCE(last_response, ''), last_tested_at,
		       COALESCE(created_at, NOW()), COALESCE(updated_at, NOW())
		FROM sap_endpoints
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var endpoints []model.SAPEndpoint
	for rows.Next() {
		var ep model.SAPEndpoint
		if err := rows.Scan(
			&ep.ID, &ep.ServiceCode, &ep.ServiceName, &ep.ScenarioID, &ep.ODataVersion,
			&ep.BaseURL, &ep.EndpointPath, &ep.CSRFPath, &ep.Username, &ep.Password,
			&ep.IsActive, &ep.LastStatus, &ep.LastResponse, &ep.LastTestedAt, &ep.CreatedAt, &ep.UpdatedAt,
		); err == nil {
			if globalBase != "" && (strings.TrimSpace(ep.BaseURL) == "" || strings.Contains(ep.BaseURL, "my445160") || os.Getenv("SAP_BASE_URL") != "") {
				ep.BaseURL = globalBase
			}
			endpoints = append(endpoints, ep)
		}
	}
	return endpoints, nil
}

func (r *PostgresRepository) GetSAPEndpointByCode(ctx context.Context, code string) (*model.SAPEndpoint, error) {
	if r.Pool == nil {
		return nil, nil
	}
	_ = r.EnsureSAPEndpointsTable(ctx)

	var ep model.SAPEndpoint
	err := r.Pool.QueryRow(ctx, `
		SELECT id, service_code, service_name, scenario_id, odata_version, base_url, endpoint_path, COALESCE(csrf_path, ''),
		       username, password, is_active, COALESCE(last_status, 'UNTESTED'), COALESCE(last_response, ''), last_tested_at,
		       COALESCE(created_at, NOW()), COALESCE(updated_at, NOW())
		FROM sap_endpoints
		WHERE UPPER(service_code) = UPPER($1)
	`, code).Scan(
		&ep.ID, &ep.ServiceCode, &ep.ServiceName, &ep.ScenarioID, &ep.ODataVersion,
		&ep.BaseURL, &ep.EndpointPath, &ep.CSRFPath, &ep.Username, &ep.Password,
		&ep.IsActive, &ep.LastStatus, &ep.LastResponse, &ep.LastTestedAt, &ep.CreatedAt, &ep.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}

	globalBase := r.GetEffectiveGlobalBaseURL(ctx)
	if globalBase != "" && (strings.TrimSpace(ep.BaseURL) == "" || strings.Contains(ep.BaseURL, "my445160") || os.Getenv("SAP_BASE_URL") != "") {
		ep.BaseURL = globalBase
	}

	return &ep, nil
}

func (r *PostgresRepository) SaveSAPEndpoint(ctx context.Context, ep *model.SAPEndpoint) error {
	if r.Pool == nil {
		return nil
	}
	_ = r.EnsureSAPEndpointsTable(ctx)

	query := `
		INSERT INTO sap_endpoints (
			service_code, service_name, scenario_id, odata_version, base_url, endpoint_path, csrf_path, username, password, is_active, updated_at
		) VALUES (
			$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, NOW()
		)
		ON CONFLICT (service_code) DO UPDATE SET
			service_name = EXCLUDED.service_name,
			scenario_id = EXCLUDED.scenario_id,
			odata_version = EXCLUDED.odata_version,
			base_url = EXCLUDED.base_url,
			endpoint_path = EXCLUDED.endpoint_path,
			csrf_path = EXCLUDED.csrf_path,
			username = EXCLUDED.username,
			password = CASE WHEN EXCLUDED.password != '' THEN EXCLUDED.password ELSE sap_endpoints.password END,
			is_active = EXCLUDED.is_active,
			updated_at = NOW();
	`
	_, err := r.Pool.Exec(ctx, query,
		ep.ServiceCode, ep.ServiceName, ep.ScenarioID, ep.ODataVersion,
		ep.BaseURL, ep.EndpointPath, ep.CSRFPath, ep.Username, ep.Password, ep.IsActive,
	)
	return err
}

func (r *PostgresRepository) UpdateSAPEndpointStatus(ctx context.Context, code, status, response string) error {
	if r.Pool == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE sap_endpoints
		SET last_status = $2, last_response = $3, last_tested_at = NOW(), updated_at = NOW()
		WHERE UPPER(service_code) = UPPER($1)
	`, code, status, response)
	return err
}

// 8. Scheduler Configuration & Auto-Pull Control
func (r *PostgresRepository) EnsureSchedulerConfigsTable(ctx context.Context) error {
	if r.Pool == nil {
		return nil
	}
	createTableSQL := `
		CREATE TABLE IF NOT EXISTS scheduler_configs (
			id INT PRIMARY KEY DEFAULT 1,
			pull_is_active BOOLEAN DEFAULT TRUE,
			pull_interval INT DEFAULT 3,
			push_is_active BOOLEAN DEFAULT TRUE,
			push_interval INT DEFAULT 1,
			is_active BOOLEAN DEFAULT TRUE,
			batch_limit INT DEFAULT 1,
			last_check_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
		);

		DO $$ 
		BEGIN 
			IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='scheduler_configs' AND column_name='is_active') THEN
				ALTER TABLE scheduler_configs ADD COLUMN is_active BOOLEAN DEFAULT TRUE;
			END IF;
			IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='scheduler_configs' AND column_name='pull_is_active') THEN
				ALTER TABLE scheduler_configs ADD COLUMN pull_is_active BOOLEAN DEFAULT TRUE;
			END IF;
			IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='scheduler_configs' AND column_name='batch_limit') THEN
				ALTER TABLE scheduler_configs ADD COLUMN batch_limit INT DEFAULT 1;
			END IF;
			IF NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_name='scheduler_configs' AND column_name='last_check_at') THEN
				ALTER TABLE scheduler_configs ADD COLUMN last_check_at TIMESTAMP WITH TIME ZONE DEFAULT NOW();
			END IF;
		END $$;

		INSERT INTO scheduler_configs (id, pull_is_active, pull_interval, push_is_active, push_interval, is_active, batch_limit)
		VALUES (1, TRUE, 3, TRUE, 1, TRUE, 1)
		ON CONFLICT (id) DO NOTHING;
	`
	_, err := r.Pool.Exec(ctx, createTableSQL)
	return err
}

func (r *PostgresRepository) IsAutoPullActive(ctx context.Context) (bool, int) {
	// 1. Prioritas Utama: Environment Variable (.env)
	envPull := os.Getenv("AUTO_PULL_ENABLED")
	if envPull == "" {
		envPull = os.Getenv("ENABLE_AUTO_PULL")
	}
	if envPull != "" {
		if strings.EqualFold(envPull, "false") || envPull == "0" || strings.EqualFold(envPull, "off") || strings.EqualFold(envPull, "no") {
			return false, 0
		}
	}

	if r.Pool == nil {
		return true, 1
	}

	_ = r.EnsureSchedulerConfigsTable(ctx)

	// 2. Runtime Setting di Database PostgreSQL (Web Panel)
	var isActive bool = true
	var batchLimit int = 1
	err := r.Pool.QueryRow(ctx, `
		SELECT COALESCE(is_active, pull_is_active, true), COALESCE(batch_limit, 1)
		FROM scheduler_configs
		ORDER BY id ASC
		LIMIT 1
	`).Scan(&isActive, &batchLimit)
	if err != nil {
		return true, 1
	}

	return isActive, batchLimit
}

func (r *PostgresRepository) SetAutoPullActive(ctx context.Context, active bool) error {
	if r.Pool == nil {
		return nil
	}
	_ = r.EnsureSchedulerConfigsTable(ctx)

	tag, err := r.Pool.Exec(ctx, `
		UPDATE scheduler_configs
		SET is_active = $1, pull_is_active = $1, last_check_at = NOW()
		WHERE id = (SELECT id FROM scheduler_configs ORDER BY id ASC LIMIT 1)
	`, active)
	if err == nil && tag.RowsAffected() == 0 {
		_, err = r.Pool.Exec(ctx, `
			INSERT INTO scheduler_configs (id, pull_is_active, is_active, batch_limit, last_check_at)
			VALUES (1, $1, $1, 1, NOW())
			ON CONFLICT (id) DO UPDATE 
			SET is_active = EXCLUDED.is_active, pull_is_active = EXCLUDED.pull_is_active, last_check_at = NOW()
		`, active)
	}
	return err
}

// 9. Dynamic Table to SAP API Mappings
func (r *PostgresRepository) EnsureTableAPIMappingsTable(ctx context.Context) error {
	if r.Pool == nil {
		return nil
	}
	createTableSQL := `
		CREATE TABLE IF NOT EXISTS table_api_mappings (
			id SERIAL PRIMARY KEY,
			source_table VARCHAR(100) NOT NULL UNIQUE,
			source_desc VARCHAR(255),
			target_service_code VARCHAR(50) NOT NULL,
			direction VARCHAR(30) DEFAULT 'OUTBOUND',
			sync_mode VARCHAR(30) DEFAULT 'BATCH_SCHEDULE',
			is_active BOOLEAN DEFAULT TRUE,
			notes TEXT,
			created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
			updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
		);

		INSERT INTO table_api_mappings (source_table, source_desc, target_service_code, direction, sync_mode, is_active, notes)
		VALUES
			('ITEM', 'Master Item, Material & Spare Parts', 'PRODUCT', 'OUTBOUND', 'BATCH_SCHEDULE', true, 'Sinkronisasi master data item/material ke SAP Grow API_PRODUCT_SRV'),
			('PO', 'Purchase Order Header & Lines', 'PO', 'OUTBOUND', 'BATCH_SCHEDULE', true, 'Dokumen pemesanan barang ke SAP Grow api_purchaseorder_2'),
			('COMPANIES', 'Vendor, Supplier & Business Partner', 'BP', 'OUTBOUND', 'REALTIME', true, 'Sinkronisasi mitra bisnis & supplier ke SAP Grow API_BUSINESS_PARTNER'),
			('MATRECTRANS', 'Goods Receipt (GRN) & Material Movements', 'GRN', 'OUTBOUND', 'MANUAL', true, 'Penerimaan barang fisik dari gudang Maximo terhadap PO SAP Grow'),
			('PR', 'Purchase Requisition (Permintaan Pembelian)', 'PO', 'OUTBOUND', 'MANUAL', true, 'Pengajuan PR sebelum dikonversi menjadi PO di SAP'),
			('AXUOM', 'Unit of Measure (UOM) Standar', 'PRODUCT', 'OUTBOUND', 'MANUAL', true, 'Katalog satuan ukuran Maximo ke SAP Product Master UOM'),
			('AXINVISSUE', 'Goods Issue & Return (RICEF 2)', 'JOURNAL_GI', 'OUTBOUND', 'BATCH_SCHEDULE', true, 'Pengeluaran & pengembalian barang dari Maximo ke SAP Journal Entry SOAP (WL)'),
			('AXINVTRANS', 'Stock Adjustment (RICEF 2)', 'JOURNAL_GI', 'OUTBOUND', 'BATCH_SCHEDULE', true, 'Penyesuaian stok gudang Maximo ke SAP Journal Entry SOAP (WA)')
		ON CONFLICT (source_table) DO UPDATE SET target_service_code = EXCLUDED.target_service_code WHERE table_api_mappings.source_table = 'MATRECTRANS';
	`
	_, err := r.Pool.Exec(ctx, createTableSQL)
	return err
}

func (r *PostgresRepository) GetTableAPIMapping(ctx context.Context, sourceTableOrDocType string) (*model.TableAPIMapping, error) {
	if r.Pool == nil || strings.TrimSpace(sourceTableOrDocType) == "" {
		return nil, nil
	}
	_ = r.EnsureTableAPIMappingsTable(ctx)

	cleanCode := strings.ToUpper(strings.TrimSpace(sourceTableOrDocType))
	strippedCode := cleanCode
	if strings.HasPrefix(cleanCode, "AX") && len(cleanCode) > 2 {
		strippedCode = cleanCode[2:]
	}
	if strings.HasPrefix(strippedCode, "MX") && len(strippedCode) > 2 {
		strippedCode = strippedCode[2:]
	}

	var m model.TableAPIMapping
	err := r.Pool.QueryRow(ctx, `
		SELECT id, source_table, COALESCE(source_desc, ''), target_service_code,
		       COALESCE(direction, 'OUTBOUND'), COALESCE(sync_mode, 'BATCH_SCHEDULE'),
		       is_active, COALESCE(notes, ''), created_at, updated_at
		FROM table_api_mappings
		WHERE UPPER(source_table) = $1 
		   OR UPPER(source_table) = $2 
		   OR (UPPER(source_table) = 'PO' AND $1 IN ('PO', 'AXMXPO', 'MXPO', 'PO_CHANGE'))
		   OR (UPPER(source_table) = 'ITEM' AND $1 IN ('ITEM', 'AXITEM'))
		   OR (UPPER(source_table) = 'COMPANIES' AND $1 IN ('COMPANIES', 'VENDOR', 'AXVENDOR', 'BP'))
		   OR (UPPER(source_table) = 'MATRECTRANS' AND $1 IN ('MATRECTRANS', 'RECEIPT', 'AXRECEIPT', 'AXSERVICERECEIPT', 'SERVICERECEIPT', 'GRN'))
		   OR (UPPER(source_table) = 'PR' AND $1 IN ('PR', 'AXPR'))
		   OR (UPPER(source_table) = 'AXUOM' AND $1 IN ('AXUOM', 'UOM'))
		   OR (UPPER(source_table) = 'AXINVISSUE' AND $1 IN ('AXINVISSUE', 'INVISSUE', 'JOURNAL_GI'))
		   OR (UPPER(source_table) = 'AXINVTRANS' AND $1 IN ('AXINVTRANS', 'INVTRANS', 'JOURNAL_ADJ'))
		LIMIT 1
	`, cleanCode, strippedCode).Scan(
		&m.ID, &m.SourceTable, &m.SourceDesc, &m.TargetServiceCode,
		&m.Direction, &m.SyncMode, &m.IsActive, &m.Notes, &m.CreatedAt, &m.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// 10. Exchange Rate Operations
// 11. UOM Mapping Operations
func (r *PostgresRepository) GetUOMMappings(ctx context.Context) ([]model.UOMMapping, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}

	rows, err := r.Pool.Query(ctx, `
		SELECT id, maximo_uom, sap_uom, COALESCE(description, ''), is_active, created_at, updated_at
		FROM uom_mappings
		ORDER BY maximo_uom ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var list []model.UOMMapping
	for rows.Next() {
		var u model.UOMMapping
		if err := rows.Scan(&u.ID, &u.MaximoUOM, &u.SAPUOM, &u.Description, &u.IsActive, &u.CreatedAt, &u.UpdatedAt); err == nil {
			list = append(list, u)
		}
	}
	return list, nil
}

func (r *PostgresRepository) GetSAPUOM(ctx context.Context, maximoUOM string) (string, error) {
	if r.Pool == nil {
		return maximoUOM, nil
	}

	var sapUOM string
	err := r.Pool.QueryRow(ctx, `
		SELECT sap_uom FROM uom_mappings
		WHERE UPPER(maximo_uom) = UPPER($1) AND is_active = true
		LIMIT 1
	`, maximoUOM).Scan(&sapUOM)
	if err != nil {
		return maximoUOM, nil // Fallback to original Maximo UOM if no mapping found
	}
	return sapUOM, nil
}

// 11b. Material Config Mapping Operations (Item Group, Item Type, Stock Type)
// Returns empty string when no active mapping exists so callers can apply their own safe defaults.
func (r *PostgresRepository) GetMaterialConfigSAPValue(ctx context.Context, configType, maximoValue string) (string, error) {
	if r == nil || r.Pool == nil || strings.TrimSpace(maximoValue) == "" {
		return "", nil
	}

	var sapVal string
	err := r.Pool.QueryRow(ctx, `
		SELECT sap_value FROM material_config_mappings
		WHERE config_type = $1 AND UPPER(TRIM(maximo_value)) = UPPER(TRIM($2)) AND is_active = true
		LIMIT 1
	`, configType, maximoValue).Scan(&sapVal)
	if err != nil && strings.EqualFold(strings.TrimSpace(configType), "STOCK_TYPE") {
		// Maximo dapat mengirim "Non Stock" maupun "Non-stock"; cocokkan dengan mengabaikan spasi & strip.
		err = r.Pool.QueryRow(ctx, `
			SELECT sap_value FROM material_config_mappings
			WHERE config_type = $1
			  AND REPLACE(REPLACE(UPPER(TRIM(maximo_value)), '-', ''), ' ', '') = REPLACE(REPLACE(UPPER(TRIM($2)), '-', ''), ' ', '')
			  AND is_active = true
			LIMIT 1
		`, configType, maximoValue).Scan(&sapVal)
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(sapVal), nil
}

// 12. BP Group Mapping Operations
func (r *PostgresRepository) GetBPGrouping(ctx context.Context, vendorGroup string) (string, error) {
	defaultGrouping := "Z001"
	if r == nil || r.Pool == nil {
		switch strings.ToUpper(strings.TrimSpace(vendorGroup)) {
		case "01":
			return "Z001", nil
		case "02":
			return "Z002", nil
		case "03":
			return "Z003", nil
		case "04":
			return "Z004", nil
		default:
			return defaultGrouping, nil
		}
	}

	var grouping string
	// Ambil dari recon_account_mappings terlebih dahulu (menu terpadu Image 2)
	err := r.Pool.QueryRow(ctx, `
		SELECT bp_grouping FROM recon_account_mappings
		WHERE UPPER(TRIM(vendor_group)) = UPPER(TRIM($1)) AND is_active = true
		LIMIT 1
	`, vendorGroup).Scan(&grouping)
	if err == nil && grouping != "" {
		return grouping, nil
	}

	// Fallback ke bp_group_mappings jika ada
	_ = r.Pool.QueryRow(ctx, `
		SELECT bp_grouping FROM bp_group_mappings
		WHERE UPPER(TRIM(vendor_group)) = UPPER(TRIM($1)) AND is_active = true
		LIMIT 1
	`, vendorGroup).Scan(&grouping)
	if grouping == "" {
		switch strings.ToUpper(strings.TrimSpace(vendorGroup)) {
		case "01":
			return "Z001", nil
		case "02":
			return "Z002", nil
		case "03":
			return "Z003", nil
		case "04":
			return "Z004", nil
		default:
			return defaultGrouping, nil
		}
	}
	return grouping, nil
}

// 13. Recon Account Mapping Operations
func (r *PostgresRepository) GetReconAccount(ctx context.Context, vendorGroup, companyCode string) (string, error) {
	defaultRecon := "211001"
	if r == nil || r.Pool == nil {
		return defaultRecon, nil
	}

	if companyCode == "" {
		companyCode = "5110"
	}

	var recon string
	err := r.Pool.QueryRow(ctx, `
		SELECT recon_account FROM recon_account_mappings
		WHERE UPPER(TRIM(vendor_group)) = UPPER(TRIM($1)) 
		  AND UPPER(TRIM(company_code)) = UPPER(TRIM($2))
		  AND is_active = true
		LIMIT 1
	`, vendorGroup, companyCode).Scan(&recon)
	if err != nil || recon == "" {
		// Fallback check by vendor_group only
		err = r.Pool.QueryRow(ctx, `
			SELECT recon_account FROM recon_account_mappings
			WHERE UPPER(TRIM(vendor_group)) = UPPER(TRIM($1)) AND is_active = true
			LIMIT 1
		`, vendorGroup).Scan(&recon)
		if err != nil || recon == "" {
			switch strings.ToUpper(strings.TrimSpace(vendorGroup)) {
			case "01":
				return "211001", nil
			case "02":
				return "211003", nil
			case "03":
				return "211005", nil
			case "04":
				return "211006", nil
			default:
				return defaultRecon, nil
			}
		}
	}
	return recon, nil
}

// GetVendorReconMapping mengambil sekaligus SAP BP Grouping dan Recon Account berdasarkan Vendor Type Maximo
func (r *PostgresRepository) GetVendorReconMapping(ctx context.Context, vendorGroup, companyCode string) (string, string, error) {
	bpGroup, _ := r.GetBPGrouping(ctx, vendorGroup)
	recon, _ := r.GetReconAccount(ctx, vendorGroup, companyCode)
	return bpGroup, recon, nil
}

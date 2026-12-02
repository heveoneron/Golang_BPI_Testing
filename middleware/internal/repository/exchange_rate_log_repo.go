package repository

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// ===================== RICEF 6: Kurs KMK (log → SAP → transaksi) =====================
//
// Alur: webhook / upload panel → exchange_rate_log_headers (1 baris per kiriman) + exchange_rate_logs
// (1 baris per rate) → dokumen EXCHANGE_RATE di documents → push worker → SAP. Setelah SAP sukses,
// rate disalin ke exchange_rate_transactions dengan log_id menunjuk baris rate asalnya.

const exchangeRateLogDDL = `
DROP TABLE IF EXISTS exchange_rates;

CREATE TABLE IF NOT EXISTS exchange_rate_log_headers (
    id            BIGSERIAL PRIMARY KEY,
    receipt_no    VARCHAR(40) NOT NULL UNIQUE,
    event         VARCHAR(50),
    source        VARCHAR(50),
    sent_at       VARCHAR(50),
    kmk_number    VARCHAR(100) NOT NULL,
    valid_from    DATE,
    valid_to      DATE,
    document_url  TEXT,
    payload_hash  VARCHAR(64) NOT NULL,
    is_duplicate  BOOLEAN NOT NULL DEFAULT FALSE,
    duplicate_of  BIGINT REFERENCES exchange_rate_log_headers(id),
    received_via  VARCHAR(20) NOT NULL DEFAULT 'WEBHOOK',
    received_by   VARCHAR(100),
    raw_payload   JSONB,
    received_at   TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_exr_headers_kmk ON exchange_rate_log_headers(kmk_number);
CREATE INDEX IF NOT EXISTS idx_exr_headers_hash ON exchange_rate_log_headers(payload_hash);

CREATE TABLE IF NOT EXISTS exchange_rate_logs (
    id             BIGSERIAL PRIMARY KEY,
    header_id      BIGINT NOT NULL REFERENCES exchange_rate_log_headers(id) ON DELETE CASCADE,
    currency_code  VARCHAR(10) NOT NULL,
    currency_name  VARCHAR(100),
    rate           NUMERIC(18, 4) NOT NULL,
    unit           INT NOT NULL DEFAULT 1,
    rate_per_unit  NUMERIC(18, 6),
    change         NUMERIC(18, 4),
    status         VARCHAR(20) NOT NULL DEFAULT 'RECEIVED',
    document_no    VARCHAR(50),
    attempts       INT NOT NULL DEFAULT 0,
    error_message  TEXT,
    created_at     TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    UNIQUE (header_id, currency_code)
);
CREATE INDEX IF NOT EXISTS idx_exr_logs_status ON exchange_rate_logs(status);
CREATE INDEX IF NOT EXISTS idx_exr_logs_document ON exchange_rate_logs(document_no);

CREATE TABLE IF NOT EXISTS exchange_rate_transactions (
    id                  BIGSERIAL PRIMARY KEY,
    log_id              BIGINT NOT NULL REFERENCES exchange_rate_logs(id) ON DELETE CASCADE,
    header_id           BIGINT NOT NULL REFERENCES exchange_rate_log_headers(id) ON DELETE CASCADE,
    kmk_number          VARCHAR(100) NOT NULL,
    valid_from          DATE,
    valid_to            DATE,
    currency_code       VARCHAR(10) NOT NULL,
    source_currency     VARCHAR(10) NOT NULL,
    target_currency     VARCHAR(10) NOT NULL,
    exchange_rate_type  VARCHAR(5),
    quotation           VARCHAR(2),
    effective_date      DATE,
    kmk_rate            NUMERIC(18, 4) NOT NULL,
    kmk_unit            INT NOT NULL DEFAULT 1,
    kmk_rate_per_unit   NUMERIC(18, 6),
    sap_rate            NUMERIC(18, 5) NOT NULL,
    is_reverse          BOOLEAN NOT NULL DEFAULT FALSE,
    document_no         VARCHAR(50) NOT NULL,
    sap_document_no     TEXT,
    posted_at           TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    UNIQUE (log_id, is_reverse)
);
CREATE INDEX IF NOT EXISTS idx_exr_trans_kmk ON exchange_rate_transactions(kmk_number);
CREATE INDEX IF NOT EXISTS idx_exr_trans_ccy ON exchange_rate_transactions(currency_code, effective_date);
`

// EnsureExchangeRateLogTables membuat tabel log/transaksi kurs KMK dan menghapus tabel lama exchange_rates.
func (r *PostgresRepository) EnsureExchangeRateLogTables(ctx context.Context) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	_, err := r.Pool.Exec(ctx, exchangeRateLogDDL)
	return err
}

// ExchangeRateReceiptMeta adalah info asal kiriman kurs.
type ExchangeRateReceiptMeta struct {
	ReceivedVia string // WEBHOOK / PANEL
	ReceivedBy  string
}

// exchangeRatePayloadHash membentuk hash isi kurs (tanpa sent_at) untuk mendeteksi kiriman identik.
func exchangeRatePayloadHash(p *model.MaximoExchangeRatePayload) string {
	parts := make([]string, 0, len(p.Rates))
	for _, rt := range p.Rates {
		parts = append(parts, fmt.Sprintf("%s|%.6f|%d|%s",
			strings.ToUpper(strings.TrimSpace(rt.CurrencyCode)), rt.Rate, rt.Unit, strings.TrimSpace(rt.RatePerUnit)))
	}
	sort.Strings(parts)
	h := sha256.Sum256([]byte(strings.Join([]string{
		strings.TrimSpace(p.Period.KMKNumber), strings.TrimSpace(p.Period.ValidFrom), strings.TrimSpace(p.Period.ValidTo),
		strings.Join(parts, ";"),
	}, "#")))
	return hex.EncodeToString(h[:])
}

func nullableDate(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return strings.TrimSpace(s)
}

// InsertExchangeRateReceipt mencatat satu kiriman kurs: 1 header + 1 baris log per rate (tidak pernah di-upsert).
// Kiriman identik dengan kiriman aktif sebelumnya dicatat sebagai DUPLICATE (tidak diantre).
// Rate lama untuk KMK + mata uang + valid_from yang sama yang belum terkirim ditandai SUPERSEDED.
func (r *PostgresRepository) InsertExchangeRateReceipt(ctx context.Context, p *model.MaximoExchangeRatePayload, raw []byte, meta ExchangeRateReceiptMeta) (*model.ExchangeRateReceipt, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	via := strings.ToUpper(strings.TrimSpace(meta.ReceivedVia))
	if via == "" {
		via = "WEBHOOK"
	}
	hash := exchangeRatePayloadHash(p)
	if !json.Valid(raw) {
		raw = nil
	}

	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)

	// Kiriman identik yang masih aktif (punya rate yang belum gagal/digantikan)?
	var dupID int64
	var dupReceipt string
	err = tx.QueryRow(ctx, `
		SELECT h.id, h.receipt_no FROM exchange_rate_log_headers h
		WHERE h.payload_hash = $1 AND NOT h.is_duplicate
		  AND EXISTS (SELECT 1 FROM exchange_rate_logs l WHERE l.header_id = h.id AND l.status IN ('RECEIVED','QUEUED','SENT'))
		ORDER BY h.id DESC LIMIT 1`, hash).Scan(&dupID, &dupReceipt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	isDup := dupID > 0

	var headerID int64
	if err := tx.QueryRow(ctx, `SELECT nextval(pg_get_serial_sequence('exchange_rate_log_headers', 'id'))`).Scan(&headerID); err != nil {
		return nil, err
	}
	receiptNo := fmt.Sprintf("RCV-%s-%d", time.Now().Format("20060102150405"), headerID)
	var dupRef interface{}
	if isDup {
		dupRef = dupID
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO exchange_rate_log_headers (id, receipt_no, event, source, sent_at, kmk_number, valid_from, valid_to,
			document_url, payload_hash, is_duplicate, duplicate_of, received_via, received_by, raw_payload)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,NULLIF($14::text,''),$15)`,
		headerID, receiptNo, p.Event, p.Source, p.SentAt, strings.TrimSpace(p.Period.KMKNumber),
		nullableDate(p.Period.ValidFrom), nullableDate(p.Period.ValidTo), p.Period.DocumentURL,
		hash, isDup, dupRef, via, strings.TrimSpace(meta.ReceivedBy), raw); err != nil {
		return nil, fmt.Errorf("gagal mencatat header kurs: %w", err)
	}

	res := &model.ExchangeRateReceipt{HeaderID: headerID, ReceiptNo: receiptNo, KMKNumber: strings.TrimSpace(p.Period.KMKNumber), Duplicate: isDup, DuplicateOf: dupReceipt}
	status, errMsg := model.ExRateLogReceived, ""
	if isDup {
		status, errMsg = model.ExRateLogDuplicate, "kiriman identik dengan "+dupReceipt
	}
	for _, rt := range p.Rates {
		ccy := model.NormalizeExchangeRateCurrencyCode(rt.CurrencyCode)
		rpu, _ := strconv.ParseFloat(strings.TrimSpace(rt.RatePerUnit), 64)
		unit := rt.Unit
		if unit <= 0 {
			unit = 1
		}
		if rpu == 0 {
			rpu = rt.Rate / float64(unit)
		}
		var id int64
		if err := tx.QueryRow(ctx, `
			INSERT INTO exchange_rate_logs (header_id, currency_code, currency_name, rate, unit, rate_per_unit, change, status, error_message)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,NULLIF($9::text,''))
			RETURNING id`, headerID, ccy, rt.CurrencyName, rt.Rate, unit, rpu, rt.Change, status, errMsg).Scan(&id); err != nil {
			return nil, fmt.Errorf("gagal mencatat rate %s: %w", ccy, err)
		}
		res.LogIDs = append(res.LogIDs, id)
	}

	if !isDup {
		// Rate lama (KMK + mata uang + valid_from sama) yang belum terkirim dan dokumennya tidak sedang diproses → SUPERSEDED.
		rows, err := tx.Query(ctx, `
			UPDATE exchange_rate_logs o
			SET status = 'SUPERSEDED', error_message = 'digantikan oleh ' || $2::text, updated_at = NOW()
			FROM exchange_rate_log_headers oh, exchange_rate_log_headers nh, exchange_rate_logs n
			WHERE nh.id = $1 AND n.header_id = nh.id
			  AND o.header_id = oh.id AND oh.id <> nh.id
			  AND oh.kmk_number = nh.kmk_number AND oh.valid_from IS NOT DISTINCT FROM nh.valid_from
			  AND o.currency_code = n.currency_code
			  AND o.status IN ('RECEIVED','QUEUED','FAILED','SKIPPED')
			  AND NOT EXISTS (SELECT 1 FROM documents d WHERE d.doc_type = 'EXCHANGE_RATE' AND d.document_no = o.document_no
			                  AND d.status IN ('processing','success'))
			RETURNING o.document_no`, headerID, receiptNo)
		if err != nil {
			return nil, err
		}
		var oldDocs []string
		for rows.Next() {
			var d *string
			if err := rows.Scan(&d); err == nil {
				res.SupersededLog++
				if d != nil && *d != "" {
					oldDocs = append(oldDocs, *d)
				}
			}
		}
		rows.Close()
		if err := deleteOrphanExchangeRateDocs(ctx, tx, oldDocs); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return res, nil
}

// deleteOrphanExchangeRateDocs menghapus dokumen antrean kurs yang semua rate-nya sudah tidak aktif
// (SUPERSEDED / dipindah ke dokumen lain), kecuali dokumen yang sedang diproses atau sudah sukses.
func deleteOrphanExchangeRateDocs(ctx context.Context, tx pgx.Tx, docNos []string) error {
	if len(docNos) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		DELETE FROM documents d
		WHERE d.doc_type = 'EXCHANGE_RATE' AND d.document_no = ANY($1)
		  AND d.status NOT IN ('processing','success')
		  AND NOT EXISTS (SELECT 1 FROM exchange_rate_logs l WHERE l.document_no = d.document_no
		                  AND l.status IN ('QUEUED','RECEIVED','FAILED'))`, docNos)
	return err
}

const exchangeRateRecordSelect = `
	SELECT l.id, l.header_id, l.status, COALESCE(l.document_no, ''),
	       COALESCE(h.event, ''), COALESCE(h.source, ''), h.kmk_number,
	       COALESCE(TO_CHAR(h.valid_from, 'YYYY-MM-DD'), ''), COALESCE(TO_CHAR(h.valid_to, 'YYYY-MM-DD'), ''),
	       COALESCE(h.document_url, ''), l.currency_code, COALESCE(l.currency_name, ''),
	       l.rate::float8, l.unit, COALESCE(l.rate_per_unit, 0)::float8, l.change::float8, h.received_at
	FROM exchange_rate_logs l JOIN exchange_rate_log_headers h ON h.id = l.header_id`

func scanExchangeRateRecords(rows pgx.Rows) ([]model.ExchangeRateRecord, error) {
	defer rows.Close()
	var out []model.ExchangeRateRecord
	for rows.Next() {
		var rec model.ExchangeRateRecord
		if err := rows.Scan(&rec.ID, &rec.HeaderID, &rec.Status, &rec.DocumentNo, &rec.Event, &rec.Source, &rec.KMKNumber,
			&rec.ValidFrom, &rec.ValidTo, &rec.DocumentURL, &rec.CurrencyCode, &rec.CurrencyName,
			&rec.Rate, &rec.Unit, &rec.RatePerUnit, &rec.Change, &rec.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// GetReceiptExchangeRateLogs mengambil rate satu kiriman yang masih berstatus RECEIVED (untuk auto-queue).
func (r *PostgresRepository) GetReceiptExchangeRateLogs(ctx context.Context, headerID int64) ([]model.ExchangeRateRecord, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, exchangeRateRecordSelect+`
		WHERE l.header_id = $1 AND l.status = 'RECEIVED' ORDER BY l.id`, headerID)
	if err != nil {
		return nil, err
	}
	out, err := scanExchangeRateRecords(rows)
	if err == nil && len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, err
}

// resolveKMK mengembalikan nomor KMK; kosong = KMK dari kiriman terbaru yang bukan duplikat.
func (r *PostgresRepository) resolveKMK(ctx context.Context, kmk string) (string, error) {
	if strings.TrimSpace(kmk) != "" {
		return strings.TrimSpace(kmk), nil
	}
	err := r.Pool.QueryRow(ctx, `SELECT kmk_number FROM exchange_rate_log_headers WHERE NOT is_duplicate ORDER BY id DESC LIMIT 1`).Scan(&kmk)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return kmk, err
}

// GetExchangeRatesForKMK mengambil rate efektif (terbaru per mata uang & valid_from, tanpa SUPERSEDED/DUPLICATE)
// satu nomor KMK (kosong = KMK terbaru). onlyPending=true hanya mengembalikan rate yang belum terkirim
// (RECEIVED / FAILED / SKIPPED) sehingga bisa diantre ulang.
func (r *PostgresRepository) GetExchangeRatesForKMK(ctx context.Context, kmk string, onlyPending bool) ([]model.ExchangeRateRecord, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	kmk, err := r.resolveKMK(ctx, kmk)
	if err != nil {
		return nil, err
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT * FROM (
			SELECT DISTINCT ON (l.currency_code, h.valid_from)
			       l.id, l.header_id, l.status, COALESCE(l.document_no, ''),
			       COALESCE(h.event, ''), COALESCE(h.source, ''), h.kmk_number,
			       COALESCE(TO_CHAR(h.valid_from, 'YYYY-MM-DD'), ''), COALESCE(TO_CHAR(h.valid_to, 'YYYY-MM-DD'), ''),
			       COALESCE(h.document_url, ''), l.currency_code, COALESCE(l.currency_name, ''),
			       l.rate::float8, l.unit, COALESCE(l.rate_per_unit, 0)::float8, l.change::float8, h.received_at
			FROM exchange_rate_logs l JOIN exchange_rate_log_headers h ON h.id = l.header_id
			WHERE h.kmk_number = $1 AND l.status NOT IN ('SUPERSEDED','DUPLICATE')
			ORDER BY l.currency_code, h.valid_from, l.id DESC
		) eff
		WHERE NOT $2 OR eff.status IN ('RECEIVED','FAILED','SKIPPED')
		ORDER BY eff.id`, kmk, onlyPending)
	if err != nil {
		return nil, err
	}
	out, err := scanExchangeRateRecords(rows)
	if err == nil && len(out) == 0 {
		return nil, ErrNotFound
	}
	return out, err
}

// MarkExchangeRateLogsSkipped menandai rate yang tidak dikirim ke SAP beserta alasannya.
func (r *PostgresRepository) MarkExchangeRateLogsSkipped(ctx context.Context, logIDs []int64, reason string) error {
	if r.Pool == nil || len(logIDs) == 0 {
		return nil
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE exchange_rate_logs SET status = 'SKIPPED', error_message = $2, updated_at = NOW()
		WHERE id = ANY($1) AND status IN ('RECEIVED','FAILED','SKIPPED')`, logIDs, reason)
	return err
}

// QueueExchangeRateLogsDocument memasukkan dokumen batch EXCHANGE_RATE ke antrean dan menautkan rate log ke dokumen itu
// (status QUEUED) dalam satu transaksi. Dokumen lama yang ditinggalkan rate-nya (mis. dokumen gagal) dihapus.
func (r *PostgresRepository) QueueExchangeRateLogsDocument(ctx context.Context, doc model.Document, logIDs []int64) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	if doc.ID == uuid.Nil {
		doc.ID = uuid.New()
	}
	if doc.FlowType == "" {
		doc.FlowType = "forward"
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		INSERT INTO documents (
			id, doc_type, document_no, flow_type, group_id, raw_payload, sap_payload,
			status, retry_count, sync_back_status, created_at, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, 'pending', 0, 'pending', NOW(), NOW())
		ON CONFLICT (doc_type, document_no, flow_type) DO UPDATE SET
			raw_payload = EXCLUDED.raw_payload, sap_payload = EXCLUDED.sap_payload,
			status = 'pending', retry_count = 0, error_message = NULL, sap_response = NULL,
			is_sent = FALSE, is_processing = FALSE, sent_at = NULL, updated_at = NOW()
		WHERE documents.status NOT IN ('success','processing')`,
		doc.ID, doc.DocType, doc.DocumentNo, doc.FlowType, doc.GroupID, doc.RawPayload, doc.SAPPayload)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrAlreadyPosted
	}

	rows, err := tx.Query(ctx, `
		WITH prev AS (SELECT id, document_no FROM exchange_rate_logs WHERE id = ANY($1))
		UPDATE exchange_rate_logs l
		SET status = 'QUEUED', document_no = $2, error_message = NULL, updated_at = NOW()
		FROM prev WHERE l.id = prev.id
		RETURNING prev.document_no`, logIDs, doc.DocumentNo)
	if err != nil {
		return err
	}
	var oldDocs []string
	for rows.Next() {
		var d *string
		if err := rows.Scan(&d); err == nil && d != nil && *d != "" && *d != doc.DocumentNo {
			oldDocs = append(oldDocs, *d)
		}
	}
	rows.Close()
	if err := deleteOrphanExchangeRateDocs(ctx, tx, oldDocs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// MarkExchangeRateDocumentSent dijalankan setelah SAP sukses: rate QUEUED dokumen itu menjadi SENT dan
// disalin ke exchange_rate_transactions (log_id = baris rate asal). Idempotent.
func (r *PostgresRepository) MarkExchangeRateDocumentSent(ctx context.Context, docNo, sapDocNo string, items []model.ExchangeRateBatchItem) (int, error) {
	if r.Pool == nil {
		return 0, fmt.Errorf("postgres pool not available")
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)

	rows, err := tx.Query(ctx, `
		UPDATE exchange_rate_logs SET status = 'SENT', attempts = attempts + 1, error_message = NULL, updated_at = NOW()
		WHERE document_no = $1 AND status IN ('QUEUED','FAILED')
		RETURNING id`, docNo)
	if err != nil {
		return 0, err
	}
	sent := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			sent[id] = true
		}
	}
	rows.Close()

	inserted := 0
	for _, it := range items {
		if !sent[it.LogID] {
			continue
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO exchange_rate_transactions (log_id, header_id, kmk_number, valid_from, valid_to, currency_code,
				source_currency, target_currency, exchange_rate_type, quotation, effective_date,
				kmk_rate, kmk_unit, kmk_rate_per_unit, sap_rate, is_reverse, document_no, sap_document_no, posted_at)
			SELECT l.id, l.header_id, h.kmk_number, h.valid_from, h.valid_to, l.currency_code,
			       $2::text, $3::text, $4::text, $5::text, $6::date, l.rate, l.unit, l.rate_per_unit, $7::numeric, $8::boolean, $9::text, NULLIF($10::text, ''), NOW()
			FROM exchange_rate_logs l JOIN exchange_rate_log_headers h ON h.id = l.header_id
			WHERE l.id = $1
			ON CONFLICT (log_id, is_reverse) DO UPDATE SET
				sap_rate = EXCLUDED.sap_rate, document_no = EXCLUDED.document_no,
				sap_document_no = EXCLUDED.sap_document_no, posted_at = NOW()`,
			it.LogID, it.SourceCurrency, it.TargetCurrency, it.ExchangeRateType, it.Quotation,
			nullableDate(it.EffectiveDate), it.SAPRate, it.IsReverse, docNo, sapDocNo)
		if err != nil {
			return 0, fmt.Errorf("gagal menyimpan transaksi kurs log %d: %w", it.LogID, err)
		}
		inserted += int(tag.RowsAffected())
	}
	return inserted, tx.Commit(ctx)
}

// MarkExchangeRateDocumentFailed dijalankan saat SAP menolak dokumen (error_data): rate QUEUED menjadi FAILED.
func (r *PostgresRepository) MarkExchangeRateDocumentFailed(ctx context.Context, docNo, reason string) error {
	if r.Pool == nil {
		return nil
	}
	if len(reason) > 2000 {
		reason = reason[:2000]
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE exchange_rate_logs SET status = 'FAILED', attempts = attempts + 1, error_message = $2, updated_at = NOW()
		WHERE document_no = $1 AND status = 'QUEUED'`, docNo, reason)
	return err
}

// ExchangeRateLogFilter adalah filter daftar log / transaksi kurs.
type ExchangeRateLogFilter struct {
	KMK      string
	Status   string
	Search   string
	HeaderID int64
	LogID    int64
	Page     int
	PageSize int
}

func (f *ExchangeRateLogFilter) normalize() {
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PageSize <= 0 || f.PageSize > 500 {
		f.PageSize = 25
	}
}

// ListExchangeRateLogs menampilkan rate log beserta status dokumen antrean dan id transaksi hasilnya.
func (r *PostgresRepository) ListExchangeRateLogs(ctx context.Context, f ExchangeRateLogFilter) ([]model.ExchangeRateLog, int64, error) {
	if r.Pool == nil {
		return nil, 0, fmt.Errorf("postgres pool not available")
	}
	f.normalize()
	where := []string{"TRUE"}
	args := []interface{}{}
	add := func(cond string, v interface{}) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if s := strings.TrimSpace(f.KMK); s != "" {
		add("h.kmk_number = $%d", s)
	}
	if s := strings.ToUpper(strings.TrimSpace(f.Status)); s != "" {
		add("l.status = $%d", s)
	}
	if f.HeaderID > 0 {
		add("l.header_id = $%d", f.HeaderID)
	}
	if f.LogID > 0 {
		add("l.id = $%d", f.LogID)
	}
	if s := strings.TrimSpace(f.Search); s != "" {
		add("(l.currency_code ILIKE $%[1]d OR l.currency_name ILIKE $%[1]d OR h.kmk_number ILIKE $%[1]d OR h.receipt_no ILIKE $%[1]d)", "%"+s+"%")
	}
	cond := strings.Join(where, " AND ")

	var total int64
	if err := r.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM exchange_rate_logs l JOIN exchange_rate_log_headers h ON h.id = l.header_id WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.PageSize, (f.Page-1)*f.PageSize)
	rows, err := r.Pool.Query(ctx, `
		SELECT l.id, l.header_id, h.receipt_no, COALESCE(h.event, ''), COALESCE(h.source, ''), h.received_via,
		       COALESCE(h.received_by, ''), h.received_at, h.kmk_number,
		       COALESCE(TO_CHAR(h.valid_from, 'YYYY-MM-DD'), ''), COALESCE(TO_CHAR(h.valid_to, 'YYYY-MM-DD'), ''),
		       COALESCE(h.document_url, ''), l.currency_code, COALESCE(l.currency_name, ''),
		       l.rate::float8, l.unit, COALESCE(l.rate_per_unit, 0)::float8, l.change::float8,
		       l.status, COALESCE(l.document_no, ''), COALESCE(d.status, ''), l.attempts, COALESCE(l.error_message, ''),
		       COALESCE((SELECT array_agg(t.id ORDER BY t.id) FROM exchange_rate_transactions t WHERE t.log_id = l.id), '{}'),
		       COALESCE((SELECT MAX(t.sap_document_no) FROM exchange_rate_transactions t WHERE t.log_id = l.id), ''),
		       (SELECT MAX(t.posted_at) FROM exchange_rate_transactions t WHERE t.log_id = l.id),
		       l.updated_at
		FROM exchange_rate_logs l
		JOIN exchange_rate_log_headers h ON h.id = l.header_id
		LEFT JOIN documents d ON d.doc_type = 'EXCHANGE_RATE' AND d.document_no = l.document_no AND d.flow_type = 'forward'
		WHERE `+cond+fmt.Sprintf(`
		ORDER BY l.id DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []model.ExchangeRateLog{}
	for rows.Next() {
		var x model.ExchangeRateLog
		if err := rows.Scan(&x.ID, &x.HeaderID, &x.ReceiptNo, &x.Event, &x.Source, &x.ReceivedVia, &x.ReceivedBy, &x.ReceivedAt,
			&x.KMKNumber, &x.ValidFrom, &x.ValidTo, &x.DocumentURL, &x.CurrencyCode, &x.CurrencyName,
			&x.Rate, &x.Unit, &x.RatePerUnit, &x.Change, &x.Status, &x.DocumentNo, &x.DocumentStatus, &x.Attempts,
			&x.ErrorMessage, &x.TransactionIDs, &x.SAPDocumentNo, &x.LastPostedAt, &x.UpdatedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, x)
	}
	return out, total, rows.Err()
}

// ListExchangeRateTransactions menampilkan kurs yang sudah dikonfirmasi SAP beserta identitas log asalnya.
func (r *PostgresRepository) ListExchangeRateTransactions(ctx context.Context, f ExchangeRateLogFilter) ([]model.ExchangeRateTransaction, int64, error) {
	if r.Pool == nil {
		return nil, 0, fmt.Errorf("postgres pool not available")
	}
	f.normalize()
	where := []string{"TRUE"}
	args := []interface{}{}
	add := func(cond string, v interface{}) {
		args = append(args, v)
		where = append(where, fmt.Sprintf(cond, len(args)))
	}
	if s := strings.TrimSpace(f.KMK); s != "" {
		add("t.kmk_number = $%d", s)
	}
	if f.HeaderID > 0 {
		add("t.header_id = $%d", f.HeaderID)
	}
	if f.LogID > 0 {
		add("t.log_id = $%d", f.LogID)
	}
	if s := strings.TrimSpace(f.Search); s != "" {
		add("(t.currency_code ILIKE $%[1]d OR t.kmk_number ILIKE $%[1]d OR h.receipt_no ILIKE $%[1]d OR t.sap_document_no ILIKE $%[1]d)", "%"+s+"%")
	}
	cond := strings.Join(where, " AND ")
	var total int64
	if err := r.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM exchange_rate_transactions t JOIN exchange_rate_log_headers h ON h.id = t.header_id WHERE `+cond, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	args = append(args, f.PageSize, (f.Page-1)*f.PageSize)
	rows, err := r.Pool.Query(ctx, `
		SELECT t.id, t.log_id, t.header_id, h.receipt_no, h.received_at, t.kmk_number,
		       COALESCE(TO_CHAR(t.valid_from, 'YYYY-MM-DD'), ''), COALESCE(TO_CHAR(t.valid_to, 'YYYY-MM-DD'), ''),
		       t.currency_code, t.source_currency, t.target_currency, COALESCE(t.exchange_rate_type, ''), COALESCE(t.quotation, ''),
		       COALESCE(TO_CHAR(t.effective_date, 'YYYY-MM-DD'), ''), t.kmk_rate::float8, t.kmk_unit,
		       COALESCE(t.kmk_rate_per_unit, 0)::float8, t.sap_rate::float8, t.is_reverse, t.document_no,
		       COALESCE(t.sap_document_no, ''), t.posted_at
		FROM exchange_rate_transactions t
		JOIN exchange_rate_log_headers h ON h.id = t.header_id
		WHERE `+cond+fmt.Sprintf(`
		ORDER BY t.id DESC LIMIT $%d OFFSET $%d`, len(args)-1, len(args)), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []model.ExchangeRateTransaction{}
	for rows.Next() {
		var x model.ExchangeRateTransaction
		if err := rows.Scan(&x.ID, &x.LogID, &x.HeaderID, &x.ReceiptNo, &x.ReceivedAt, &x.KMKNumber, &x.ValidFrom, &x.ValidTo,
			&x.CurrencyCode, &x.SourceCurrency, &x.TargetCurrency, &x.ExchangeRateType, &x.Quotation, &x.EffectiveDate,
			&x.KMKRate, &x.KMKUnit, &x.KMKRatePerUnit, &x.SAPRate, &x.IsReverse, &x.DocumentNo, &x.SAPDocumentNo, &x.PostedAt); err != nil {
			return nil, 0, err
		}
		out = append(out, x)
	}
	return out, total, rows.Err()
}

// KMKSummary merangkum daftar nomor KMK yang pernah diterima (terbaru dulu).
type KMKSummary struct {
	KMKNumber     string    `json:"kmk_number"`
	ValidFrom     string    `json:"valid_from"`
	ValidTo       string    `json:"valid_to"`
	CurrencyCount int       `json:"currency_count"`
	SentCount     int       `json:"sent_count"`
	PendingCount  int       `json:"pending_count"`
	FailedCount   int       `json:"failed_count"`
	LastCreatedAt time.Time `json:"last_created_at"`
}

// ListKMKSummaries mengambil daftar nomor KMK unik dari log kurs.
func (r *PostgresRepository) ListKMKSummaries(ctx context.Context, limit int) ([]KMKSummary, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT h.kmk_number,
		       COALESCE(TO_CHAR(MAX(h.valid_from), 'YYYY-MM-DD'), ''),
		       COALESCE(TO_CHAR(MAX(h.valid_to), 'YYYY-MM-DD'), ''),
		       COUNT(DISTINCT l.currency_code) FILTER (WHERE l.status NOT IN ('SUPERSEDED','DUPLICATE')),
		       COUNT(*) FILTER (WHERE l.status = 'SENT'),
		       COUNT(*) FILTER (WHERE l.status IN ('RECEIVED','QUEUED')),
		       COUNT(*) FILTER (WHERE l.status = 'FAILED'),
		       MAX(h.received_at)
		FROM exchange_rate_log_headers h JOIN exchange_rate_logs l ON l.header_id = h.id
		WHERE h.kmk_number <> ''
		GROUP BY h.kmk_number
		ORDER BY MAX(h.id) DESC
		LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KMKSummary
	for rows.Next() {
		var s KMKSummary
		if err := rows.Scan(&s.KMKNumber, &s.ValidFrom, &s.ValidTo, &s.CurrencyCount, &s.SentCount, &s.PendingCount, &s.FailedCount, &s.LastCreatedAt); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

package repository

import (
	"middleware-panel/models"
	"strings"

	"gorm.io/gorm"
)

// ExchangeRateFilter adalah filter halaman Kurs (log masuk / transaksi SAP).
type ExchangeRateFilter struct {
	Page     int
	PageSize int
	Search   string
	KMK      string
	Status   string
	LogID    int64
	HeaderID int64
}

func (f *ExchangeRateFilter) normalize() {
	if f.Page <= 0 {
		f.Page = 1
	}
	if f.PageSize <= 0 || f.PageSize > 200 {
		f.PageSize = 25
	}
}

// ExchangeRateRepository membaca tabel kurs KMK milik Engine (read-only dari Panel).
type ExchangeRateRepository interface {
	GetLogsPaged(f ExchangeRateFilter) ([]models.ExchangeRateLog, int64, error)
	GetTransactionsPaged(f ExchangeRateFilter) ([]models.ExchangeRateTransaction, int64, error)
	GetKMKNumbers() ([]string, error)
	GetSummary() (models.ExchangeRateSummary, error)
}

type exchangeRateRepo struct {
	db *gorm.DB
}

func NewExchangeRateRepository(db *gorm.DB) ExchangeRateRepository {
	return &exchangeRateRepo{db: db}
}

func (r *exchangeRateRepo) GetLogsPaged(f ExchangeRateFilter) ([]models.ExchangeRateLog, int64, error) {
	f.normalize()
	where := []string{"TRUE"}
	var args []interface{}
	if s := strings.TrimSpace(f.Search); s != "" {
		like := "%" + s + "%"
		where = append(where, "(l.currency_code ILIKE ? OR l.currency_name ILIKE ? OR h.kmk_number ILIKE ? OR h.receipt_no ILIKE ? OR COALESCE(l.document_no, '') ILIKE ? OR COALESCE(l.error_message, '') ILIKE ?)")
		args = append(args, like, like, like, like, like, like)
	}
	if k := strings.TrimSpace(f.KMK); k != "" {
		where = append(where, "h.kmk_number = ?")
		args = append(args, k)
	}
	if s := strings.ToUpper(strings.TrimSpace(f.Status)); s != "" {
		where = append(where, "l.status = ?")
		args = append(args, s)
	}
	if f.LogID > 0 {
		where = append(where, "l.id = ?")
		args = append(args, f.LogID)
	}
	if f.HeaderID > 0 {
		where = append(where, "l.header_id = ?")
		args = append(args, f.HeaderID)
	}
	cond := strings.Join(where, " AND ")

	var total int64
	if err := r.db.Raw(`SELECT COUNT(*) FROM exchange_rate_logs l JOIN exchange_rate_log_headers h ON h.id = l.header_id WHERE `+cond, args...).
		Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []models.ExchangeRateLog
	err := r.db.Raw(`
		SELECT l.id, l.header_id, h.receipt_no, COALESCE(h.source, '') AS source, h.received_via,
		       COALESCE(h.received_by, '') AS received_by, h.received_at, h.kmk_number, h.valid_from, h.valid_to,
		       COALESCE(h.document_url, '') AS document_url, l.currency_code, COALESCE(l.currency_name, '') AS currency_name,
		       l.rate, l.unit, l.rate_per_unit, l.change, l.status, COALESCE(l.document_no, '') AS document_no,
		       COALESCE(d.status, '') AS document_status, l.attempts, COALESCE(l.error_message, '') AS error_message,
		       COALESCE((SELECT string_agg(t.id::text, ',' ORDER BY t.id) FROM exchange_rate_transactions t WHERE t.log_id = l.id), '') AS transaction_ids,
		       l.updated_at
		FROM exchange_rate_logs l
		JOIN exchange_rate_log_headers h ON h.id = l.header_id
		LEFT JOIN documents d ON d.doc_type = 'EXCHANGE_RATE' AND d.document_no = l.document_no AND d.flow_type = 'forward'
		WHERE `+cond+`
		ORDER BY l.id DESC LIMIT ? OFFSET ?`, append(args, f.PageSize, (f.Page-1)*f.PageSize)...).
		Scan(&list).Error
	return list, total, err
}

func (r *exchangeRateRepo) GetTransactionsPaged(f ExchangeRateFilter) ([]models.ExchangeRateTransaction, int64, error) {
	f.normalize()
	where := []string{"TRUE"}
	var args []interface{}
	if s := strings.TrimSpace(f.Search); s != "" {
		like := "%" + s + "%"
		where = append(where, "(t.currency_code ILIKE ? OR t.kmk_number ILIKE ? OR h.receipt_no ILIKE ? OR t.sap_document_no ILIKE ? OR COALESCE(t.document_no, '') ILIKE ?)")
		args = append(args, like, like, like, like, like)
	}
	if k := strings.TrimSpace(f.KMK); k != "" {
		where = append(where, "t.kmk_number = ?")
		args = append(args, k)
	}
	if f.LogID > 0 {
		where = append(where, "t.log_id = ?")
		args = append(args, f.LogID)
	}
	if f.HeaderID > 0 {
		where = append(where, "t.header_id = ?")
		args = append(args, f.HeaderID)
	}
	cond := strings.Join(where, " AND ")

	var total int64
	if err := r.db.Raw(`SELECT COUNT(*) FROM exchange_rate_transactions t JOIN exchange_rate_log_headers h ON h.id = t.header_id WHERE `+cond, args...).
		Scan(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []models.ExchangeRateTransaction
	err := r.db.Raw(`
		SELECT t.id, t.log_id, t.header_id, h.receipt_no, h.received_via, t.kmk_number, t.valid_from, t.valid_to,
		       t.currency_code, t.source_currency, t.target_currency, COALESCE(t.exchange_rate_type, '') AS exchange_rate_type,
		       COALESCE(t.quotation, '') AS quotation, t.effective_date, t.kmk_rate, t.kmk_unit, t.sap_rate, t.is_reverse,
		       t.document_no, COALESCE(t.sap_document_no, '') AS sap_document_no, t.posted_at
		FROM exchange_rate_transactions t
		JOIN exchange_rate_log_headers h ON h.id = t.header_id
		WHERE `+cond+`
		ORDER BY t.id DESC LIMIT ? OFFSET ?`, append(args, f.PageSize, (f.Page-1)*f.PageSize)...).
		Scan(&list).Error
	return list, total, err
}

func (r *exchangeRateRepo) GetKMKNumbers() ([]string, error) {
	var list []string
	err := r.db.Raw(`
		SELECT kmk_number FROM exchange_rate_log_headers
		WHERE kmk_number <> ''
		GROUP BY kmk_number ORDER BY MAX(id) DESC LIMIT 50`).Scan(&list).Error
	return list, err
}

func (r *exchangeRateRepo) GetSummary() (models.ExchangeRateSummary, error) {
	var s models.ExchangeRateSummary
	err := r.db.Raw(`
		SELECT
		  (SELECT COUNT(*) FROM exchange_rate_logs) AS total_logs,
		  (SELECT COUNT(*) FROM exchange_rate_transactions) AS total_transactions,
		  (SELECT COUNT(DISTINCT currency_code) FROM exchange_rate_transactions) AS total_currencies,
		  (SELECT COUNT(*) FROM exchange_rate_logs WHERE status IN ('RECEIVED','QUEUED')) AS pending_count,
		  (SELECT COUNT(*) FROM exchange_rate_logs WHERE status = 'FAILED') AS failed_count`).
		Scan(&s).Error
	if err != nil {
		return s, err
	}
	row := r.db.Raw(`SELECT kmk_number, received_at FROM exchange_rate_log_headers ORDER BY id DESC LIMIT 1`).Row()
	if row != nil && row.Scan(&s.LatestKMK, &s.LastReceived) == nil {
		s.HasData = true
	} else {
		s.LatestKMK = "-"
	}
	return s, nil
}

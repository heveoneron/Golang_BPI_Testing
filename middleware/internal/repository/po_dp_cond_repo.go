package repository

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// PODPConditionLine merepresentasikan satu baris "Template PO DP and TAX.xlsx" di stg_po_dp_condition_uploads.
type PODPConditionLine struct {
	ID           int64      `json:"id"`
	BatchID      string     `json:"batch_id"`
	RowNumber    int        `json:"row_number"`
	PONum        string     `json:"ponum"`
	POLineNum    int        `json:"polinenum"`
	TaxCode1     string     `json:"taxcode1"`
	DPPercentage float64    `json:"dppercent"`
	DPDate       string     `json:"dpdate"` // YYYY-MM-DD atau kosong
	Currency     string     `json:"currency"`
	SyncStatus   string     `json:"sync_status"`
	SAPPONumber  string     `json:"sap_po_number"`
	SAPPayload   string     `json:"sap_payload,omitempty"`
	ErrorMessage string     `json:"error_message"`
	IsSent       bool       `json:"is_sent"`
	IsProcessing bool       `json:"is_processing"`
	SentAt       *time.Time `json:"sent_at"`
	RetryCount   int        `json:"retry_count"`
	UploadedBy   string     `json:"uploaded_by"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

const poDPCondCols = `id, batch_id, COALESCE(row_number, 0), ponum, polinenum, COALESCE(taxcode1, ''),
	COALESCE(dp_percentage, 0)::float8, COALESCE(to_char(dp_date, 'YYYY-MM-DD'), ''), COALESCE(currency, ''), sync_status,
	COALESCE(sap_po_number, ''), COALESCE(sap_payload, ''), COALESCE(error_message, ''), is_sent, is_processing, sent_at, retry_count,
	COALESCE(uploaded_by, ''), created_at, updated_at`

func scanPODPCondition(s rowScanner) (PODPConditionLine, error) {
	var l PODPConditionLine
	err := s.Scan(&l.ID, &l.BatchID, &l.RowNumber, &l.PONum, &l.POLineNum, &l.TaxCode1, &l.DPPercentage, &l.DPDate, &l.Currency,
		&l.SyncStatus, &l.SAPPONumber, &l.SAPPayload, &l.ErrorMessage, &l.IsSent, &l.IsProcessing, &l.SentAt, &l.RetryCount,
		&l.UploadedBy, &l.CreatedAt, &l.UpdatedAt)
	return l, err
}

// SyncedPODPConditionPONums mengembalikan PO yang sudah punya baris terkirim / sedang diproses.
func (r *PostgresRepository) SyncedPODPConditionPONums(ctx context.Context, ponums []string) (map[string]string, error) {
	out := map[string]string{}
	if r == nil || r.Pool == nil || len(ponums) == 0 {
		return out, nil
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT DISTINCT ponum, COALESCE(sap_po_number, '')
		FROM stg_po_dp_condition_uploads
		WHERE ponum = ANY($1) AND (is_sent OR is_processing)`, ponums)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var po, sapPO string
		if err := rows.Scan(&po, &sapPO); err != nil {
			return nil, err
		}
		out[po] = sapPO
	}
	return out, rows.Err()
}

// UpsertPODPCondition menyimpan baris upload DP & DRG1; baris yang sudah terkirim / sedang diproses tidak ditimpa.
func (r *PostgresRepository) UpsertPODPCondition(ctx context.Context, batchID, uploadedBy string, lines []PODPConditionLine) (int, error) {
	if r == nil || r.Pool == nil {
		return 0, fmt.Errorf("postgres pool not available")
	}
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx)
	saved := 0
	for _, l := range lines {
		tag, err := tx.Exec(ctx, `
			INSERT INTO stg_po_dp_condition_uploads (batch_id, row_number, ponum, polinenum, taxcode1, dp_percentage, dp_date, currency, sync_status, uploaded_by, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7::date, $8, 'PENDING', $9, NOW())
			ON CONFLICT (ponum, polinenum) DO UPDATE SET
				batch_id = EXCLUDED.batch_id, row_number = EXCLUDED.row_number, taxcode1 = EXCLUDED.taxcode1,
				dp_percentage = EXCLUDED.dp_percentage, dp_date = EXCLUDED.dp_date, currency = EXCLUDED.currency, sync_status = 'PENDING',
				error_message = NULL, uploaded_by = EXCLUDED.uploaded_by, updated_at = NOW()
			WHERE NOT stg_po_dp_condition_uploads.is_sent AND NOT stg_po_dp_condition_uploads.is_processing`,
			batchID, l.RowNumber, l.PONum, l.POLineNum, l.TaxCode1, l.DPPercentage, nullIfEmpty(l.DPDate), l.Currency, uploadedBy)
		if err != nil {
			return 0, fmt.Errorf("PO %s line %d: %w", l.PONum, l.POLineNum, err)
		}
		saved += int(tag.RowsAffected())
	}
	return saved, tx.Commit(ctx)
}

func (r *PostgresRepository) ListPODPCondition(ctx context.Context, status, search string, limit int) ([]PODPConditionLine, error) {
	if r == nil || r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	rows, err := r.Pool.Query(ctx, `SELECT `+poDPCondCols+` FROM stg_po_dp_condition_uploads
		WHERE ($1 = '' OR sync_status = $1)
		  AND ($2 = '' OR ponum ILIKE '%' || $2 || '%' OR COALESCE(sap_po_number, '') ILIKE '%' || $2 || '%' OR COALESCE(batch_id, '') ILIKE '%' || $2 || '%' OR COALESCE(taxcode1, '') ILIKE '%' || $2 || '%' OR COALESCE(currency, '') ILIKE '%' || $2 || '%')
		ORDER BY ponum, polinenum LIMIT $3`, strings.ToUpper(strings.TrimSpace(status)), strings.TrimSpace(search), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PODPConditionLine
	for rows.Next() {
		l, err := scanPODPCondition(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) PODPConditionStats(ctx context.Context) (map[string]int, error) {
	rows, err := r.Pool.Query(ctx, `SELECT sync_status, COUNT(*) FROM stg_po_dp_condition_uploads GROUP BY sync_status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var s string
		var n int
		if err := rows.Scan(&s, &n); err != nil {
			return nil, err
		}
		out[s] = n
	}
	return out, rows.Err()
}

func (r *PostgresRepository) PODPConditionPONums(ctx context.Context, ids []int64, allPending bool) ([]string, error) {
	q := `SELECT DISTINCT ponum FROM stg_po_dp_condition_uploads WHERE id = ANY($1) ORDER BY ponum`
	args := []any{ids}
	if allPending {
		q = `SELECT DISTINCT ponum FROM stg_po_dp_condition_uploads
			WHERE sync_status = 'PENDING' AND NOT is_sent AND NOT is_processing ORDER BY ponum`
		args = nil
	}
	rows, err := r.Pool.Query(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var po string
		if err := rows.Scan(&po); err != nil {
			return nil, err
		}
		out = append(out, po)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) ClaimPODPCondition(ctx context.Context, poNum string) ([]PODPConditionLine, error) {
	rows, err := r.Pool.Query(ctx, `
		UPDATE stg_po_dp_condition_uploads SET is_processing = TRUE, sync_status = 'PROCESSING', updated_at = NOW()
		WHERE ponum = $1 AND NOT is_sent AND NOT is_processing
		  AND NOT EXISTS (SELECT 1 FROM stg_po_dp_condition_uploads o
		                  WHERE o.ponum = $1 AND (o.is_sent OR o.is_processing))
		RETURNING `+poDPCondCols, poNum)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PODPConditionLine
	for rows.Next() {
		l, err := scanPODPCondition(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) FinishPODPCondition(ctx context.Context, ids []int64, sapPONumber, errMsg string, sapPayload ...string) error {
	payload := ""
	if len(sapPayload) > 0 {
		payload = sapPayload[0]
	}
	if errMsg == "" {
		_, err := r.Pool.Exec(ctx, `
			UPDATE stg_po_dp_condition_uploads SET is_sent = TRUE, is_processing = FALSE, sync_status = 'SYNCED',
				sap_po_number = $2, sap_payload = COALESCE(NULLIF($3, ''), sap_payload), sent_at = NOW(), error_message = NULL, updated_at = NOW()
			WHERE id = ANY($1)`, ids, sapPONumber, payload)
		return err
	}
	_, err := r.Pool.Exec(ctx, `
		UPDATE stg_po_dp_condition_uploads SET is_processing = FALSE, sync_status = 'FAILED', error_message = $2,
			sap_payload = COALESCE(NULLIF($3, ''), sap_payload), retry_count = retry_count + 1, updated_at = NOW()
		WHERE id = ANY($1)`, ids, errMsg, payload)
	return err
}

// DeletePODPCondition menghapus baris Upload DP & DRG1 yang belum terkirim & tidak sedang diproses.
func (r *PostgresRepository) DeletePODPCondition(ctx context.Context, ids []int64) (int64, int64, error) {
	if r == nil || r.Pool == nil {
		return 0, 0, fmt.Errorf("postgres pool not available")
	}
	if len(ids) == 0 {
		return 0, 0, nil
	}
	tag, err := r.Pool.Exec(ctx, `
		DELETE FROM stg_po_dp_condition_uploads
		WHERE id = ANY($1) AND NOT is_sent AND NOT is_processing`, ids)
	if err != nil {
		return 0, 0, err
	}
	deleted := tag.RowsAffected()
	skipped := int64(len(ids)) - deleted
	if skipped < 0 {
		skipped = 0
	}
	return deleted, skipped, nil
}

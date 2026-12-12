package repository

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// ErrInUse dipakai dengan errors.Is untuk mengenali master yang tidak boleh dihapus.
var ErrInUse = errors.New("master data in use")

// InUseError: master data sudah dipakai transaksi/dokumen sehingga tidak boleh dihapus (cukup dinonaktifkan).
type InUseError struct {
	Master  string // mis. "G/L document type"
	Key     string // mis. "KR"
	Where   string // mis. "line item G/L dari SAP"
	Count   int
	Example string
}

func (e *InUseError) Error() string {
	ex := ""
	if e.Example != "" {
		ex = " (contoh: " + e.Example + ")"
	}
	return fmt.Sprintf("%s %s cannot be deleted because it is used in %d %s%s. Deactivate it instead.",
		e.Master, e.Key, e.Count, e.Where, ex)
}

func (e *InUseError) Is(target error) bool { return target == ErrInUse }

// checkUsage menjalankan query yang mengembalikan (jumlah pemakaian, contoh) dan mengubahnya menjadi InUseError.
func (r *PostgresRepository) checkUsage(ctx context.Context, master, key, where, query string, args ...interface{}) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	var n int
	var example string
	if err := r.Pool.QueryRow(ctx, query, args...).Scan(&n, &example); err != nil {
		return fmt.Errorf("cek pemakaian %s %s: %w", master, key, err)
	}
	if n > 0 {
		return &InUseError{Master: master, Key: key, Where: where, Count: n, Example: example}
	}
	return nil
}

// jsonValueRe membentuk regex (POSIX, case-insensitive di Postgres via ~*) yang cocok dengan pasangan
// "<key>": "<value>" di teks JSON; keyPattern berupa regex nama field.
func jsonValueRe(keyPattern, value string) string {
	return `"` + keyPattern + `"\s*:\s*"` + regexp.QuoteMeta(strings.TrimSpace(value)) + `"`
}

func (r *PostgresRepository) glDocumentTypeUsage(ctx context.Context, code, category string) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	category = strings.ToLower(strings.TrimSpace(category))
	return r.checkUsage(ctx, "G/L document type", code, "line item G/L hasil tarikan SAP", `
		WITH doc_groups AS (
			SELECT g.accounting_document, bool_or(COALESCE(g.supplier, '') <> '') AS has_supplier
			FROM sap_gl_line_items g
			WHERE UPPER(g.accounting_document_type) = $1
			GROUP BY g.company_code, g.fiscal_year, g.accounting_document
			HAVING ($2 = ''
				OR ($2 = 'invoice' AND bool_or(COALESCE(g.supplier, '') <> ''))
				OR ($2 = 'journal' AND NOT bool_or(COALESCE(g.supplier, '') <> '')))
		)
		SELECT COUNT(*), COALESCE(MIN(accounting_document), '') FROM doc_groups`, code, category)
}

func (r *PostgresRepository) allowedCurrencyUsage(ctx context.Context, code string) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	return r.checkUsage(ctx, "Currency", code, "KMK rate logs", `
		SELECT COUNT(*), COALESCE(MIN(h.kmk_number), '') FROM exchange_rate_logs l
		LEFT JOIN exchange_rate_log_headers h ON h.id = l.header_id
		WHERE UPPER(l.currency_code) = $1`, code)
}

func (r *PostgresRepository) reimbursementMappingUsage(ctx context.Context, id int) error {
	return r.checkUsage(ctx, "Mapping reimbursement", fmt.Sprintf("#%d", id), "data reimbursement", `
		SELECT COUNT(*), COALESCE(MIN(rr.transaction_id), '') FROM reimbursement_requests rr
		JOIN reimbursement_gl_mappings m ON m.id = $1
		WHERE rr.gl_account = m.gl_account AND rr.cip_flag = m.cip_flag`, id)
}

// employeeVendorUsage: vendor karyawan dipakai bila kodenya muncul di payload dokumen (mis. SupplierInvoice.InvoicingParty).
func (r *PostgresRepository) employeeVendorUsage(ctx context.Context, code string) error {
	code = strings.TrimSpace(code)
	clean := strings.TrimPrefix(code, "VND-") // sama seperti LookupEmployeeVendorCIP
	re := jsonValueRe(`[A-Za-z_]+`, code)
	return r.checkUsage(ctx, "Vendor", code, "reimbursement data / integration documents", `
		SELECT (SELECT COUNT(*) FROM reimbursement_requests WHERE employee_id IN ($2, $3))
		     + (SELECT COUNT(*) FROM documents WHERE sap_payload::text ~* $1 OR raw_payload::text ~* $1),
		       COALESCE((SELECT MIN('reimbursement ' || transaction_id) FROM reimbursement_requests WHERE employee_id IN ($2, $3)),
		                (SELECT MIN(doc_type || ' ' || document_no) FROM documents WHERE sap_payload::text ~* $1 OR raw_payload::text ~* $1), '')`,
		re, code, clean)
}

func (r *PostgresRepository) offsettingAccountUsage(ctx context.Context, accountNo string) error {
	accountNo = strings.TrimSpace(accountNo)
	return r.checkUsage(ctx, "Offsetting account", accountNo, "perolehan aset", `
		SELECT COUNT(*), COALESCE(MIN(reference_no), '') FROM asset_acquisitions
		WHERE offsetting_account = $1`, accountNo)
}

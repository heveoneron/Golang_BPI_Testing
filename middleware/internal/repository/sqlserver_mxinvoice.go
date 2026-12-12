package repository

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"
)

// mxInvoiceColumns adalah urutan kolom dbo.mxinvoice (tanpa transid & transseq yang diisi terpisah).
var mxInvoiceColumns = []string{
	"currencycode", "invoicedesc", "invoicetype", "duedate", "glpostdate", "invoicedate", "invoicenum", "paid", "paiddate",
	"siteid", "status", "vendor", "budgetcode", "budgetnum", "bpichargecode", "bpichargevalue", "itemdesc", "bpigrnnumber",
	"invoicelinenum", "invoiceqty", "itemnum", "linecost", "linetype", "polinenum", "ponum", "positeid", "taxcode1",
	"taxcode2", "unitcost", "costlinenum", "gldebitacct", "transid", "transseq",
}

func nullTime(t *time.Time) interface{} {
	if t == nil {
		return sql.NullTime{}
	}
	return *t
}

func nullInt(v *int) interface{} {
	if v == nil {
		return sql.NullInt64{}
	}
	return int64(*v)
}

func nullString(s string) interface{} {
	if strings.TrimSpace(s) == "" {
		return sql.NullString{}
	}
	return s
}

func costLineNumArg(s string, fallback int) int {
	v, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || v <= 0 || v > 2147483647 {
		if fallback <= 0 {
			return 1
		}
		return fallback
	}
	return v
}

// mxInvoiceArgs mengembalikan nilai kolom sesuai urutan mxInvoiceColumns.
func mxInvoiceArgs(r model.MxInvoiceRow) []interface{} {
	return []interface{}{
		r.CurrencyCode, r.InvoiceDesc, r.InvoiceType, nullTime(r.DueDate), nullTime(r.GLPostDate), nullTime(r.InvoiceDate),
		r.InvoiceNum, r.Paid, nullTime(r.PaidDate), r.SiteID, r.Status, r.Vendor, r.BudgetCode, r.BudgetNum, r.BPIChargeCode,
		r.BPIChargeValue, r.ItemDesc, r.BPIGRNNumber, r.InvoiceLineNum, r.InvoiceQty, nullString(r.ItemNum), r.LineCost, r.LineType,
		nullInt(r.POLineNum), r.PONum, r.POSiteID, r.TaxCode1, r.TaxCode2, r.UnitCost, costLineNumArg(r.CostLineNum, r.InvoiceLineNum), r.GLDebitAcct,
		r.TransID, r.TransSeq,
	}
}

// MxInvoiceInsertSQL membangun INSERT dbo.mxinvoice dengan parameter @p1..@pN.
func MxInvoiceInsertSQL() string {
	ph := make([]string, len(mxInvoiceColumns))
	for i := range ph {
		ph[i] = fmt.Sprintf("@p%d", i+1)
	}
	return fmt.Sprintf("INSERT INTO dbo.mxinvoice (%s) VALUES (%s)", strings.Join(mxInvoiceColumns, ", "), strings.Join(ph, ", "))
}

func envDefault(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// WriteMxInvoiceMessage menulis seluruh baris satu dokumen langsung ke dbo.mxinvoice
// dalam satu transaksi (tanpa perlu mengisi tabel mxin_inter_trans). transid diambil dari
// MAX(transid)+1 (dengan UPDLOCK & HOLDLOCK) pada dbo.mxinvoice.
// Bila replace = true, data lama untuk invoicenum tersebut di dbo.mxinvoice dihapus terlebih dahulu
// sehingga data ter-replace bersih dan baris detail terbaru ditambahkan.
func (r *SQLServerRepository) WriteMxInvoiceMessage(ctx context.Context, rows []model.MxInvoiceRow, replace bool) ([]int64, error) {
	if r == nil || r.DB == nil {
		return nil, fmt.Errorf("Maximo SQL Server is not configured (SQL_CONN_STRING empty)")
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("no rows to write")
	}

	tx, err := r.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	// Double check: periksa apakah nomor dokumen sudah ada di dbo.mxinvoice Maximo
	invoiceNum := strings.TrimSpace(rows[0].InvoiceNum)
	if invoiceNum != "" {
		var existingCount int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(1) FROM dbo.mxinvoice WITH (UPDLOCK, HOLDLOCK) WHERE invoicenum = @p1`, invoiceNum).Scan(&existingCount); err != nil {
			return nil, fmt.Errorf("cek duplikasi dbo.mxinvoice: %w", err)
		}
		if existingCount > 0 {
			if !replace {
				return nil, fmt.Errorf("document %s already exists in Maximo (%d row(s) in dbo.mxinvoice); not sent to avoid duplicates (use Resend to replace)", invoiceNum, existingCount)
			}
			// Mode replace: Hapus baris lama di dbo.mxinvoice murni via query DELETE tanpa mengubah kondisi/skema DB Maximo
			if _, err := tx.ExecContext(ctx, `DELETE FROM dbo.mxinvoice WHERE invoicenum = @p1`, invoiceNum); err != nil {
				return nil, fmt.Errorf("replace baris lama dbo.mxinvoice: %w", err)
			}
		}
	}

	var baseTransID int64
	if err := tx.QueryRowContext(ctx, `SELECT ISNULL(MAX(transid), 0) FROM dbo.mxinvoice WITH (UPDLOCK, HOLDLOCK)`).Scan(&baseTransID); err != nil {
		return nil, fmt.Errorf("ambil transid baru dbo.mxinvoice: %w", err)
	}

	insertSQL := MxInvoiceInsertSQL()
	transIDs := make([]int64, 0, len(rows))
	for _, row := range rows {
		baseTransID++
		row.TransID = baseTransID
		if row.TransSeq == 0 {
			row.TransSeq = 1
		}
		if _, err := tx.ExecContext(ctx, insertSQL, mxInvoiceArgs(row)...); err != nil {
			return nil, fmt.Errorf("insert mxinvoice line %d: %w", row.InvoiceLineNum, err)
		}
		transIDs = append(transIDs, baseTransID)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return transIDs, nil
}

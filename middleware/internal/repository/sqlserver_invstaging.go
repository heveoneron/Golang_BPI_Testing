package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// InventoryStagingRow adalah satu baris staging Maximo [axinvissue] (Goods Issue) atau [axinvtrans] (Stock Adjustment).
type InventoryStagingRow struct {
	Source        string // "axinvissue" | "axinvtrans"
	SourceID      int64  // matusetransid | invtransid
	TransID       int64  `json:"TRANSID,omitempty"`
	TransSeq      int64  `json:"TRANSSEQ,omitempty"`
	Action        string `json:"ACTION,omitempty"`
	ItemNum       string
	Quantity      float64
	LineCost      float64
	CurrencyCode  string
	SiteID        string
	StoreLoc      string
	TransDate     time.Time
	ActualDate    time.Time
	TransType     string // issuetype (axinvissue) | transtype (axinvtrans)
	RefWO         string
	InvUseNum     string
	Description   string
	ConditionCode string
}

type invQuerySpec struct {
	table    string
	idCol    string
	typeExpr string
	extraSel string
}

func invSpecFor(name string) invQuerySpec {
	if strings.EqualFold(name, "axinvtrans") || strings.EqualFold(name, "AXINVTRANS") {
		return invQuerySpec{
			table:    "dbo.axinvtrans",
			idCol:    "invtransid",
			typeExpr: "ISNULL(transtype,'')",
			extraSel: "'', '', '', ISNULL(conditioncode,'')",
		}
	}
	return invQuerySpec{
		table:    "dbo.axinvissue",
		idCol:    "matusetransid",
		typeExpr: "ISNULL(issuetype,'')",
		extraSel: "ISNULL(refwo,''), ISNULL(invusenum,''), ISNULL(description,''), ISNULL(conditioncode,'')",
	}
}

func buildInvOptionalCols(cols map[string]bool) (lineCostCol, ccyCol, actualCol string) {
	actualCol = "CAST(NULL AS DATETIME)"
	if len(cols) == 0 || cols["actualdate"] {
		actualCol = "actualdate"
	}
	lineCostCol = "CAST(0 AS FLOAT)"
	if len(cols) == 0 || cols["linecost"] {
		lineCostCol = "ISNULL(linecost, 0)"
	}
	ccyCol = "''"
	if len(cols) == 0 || cols["currencycode"] {
		ccyCol = "ISNULL(currencycode, '')"
	}
	return lineCostCol, ccyCol, actualCol
}

func buildInvIssueQuery(cols map[string]bool) string {
	return buildInvStagingSelectQuery("axinvissue", cols)
}

func buildInvTransQuery(cols map[string]bool) string {
	return buildInvStagingSelectQuery("axinvtrans", cols)
}

func buildInvStagingSelectQuery(name string, cols map[string]bool) string {
	spec := invSpecFor(name)
	lineCostCol, ccyCol, actualCol := buildInvOptionalCols(cols)
	return fmt.Sprintf(`
SELECT TOP (@p1) ISNULL(%s, 0), ISNULL(itemnum,''), ISNULL(quantity,0), %s, %s, ISNULL(siteid,''), ISNULL(storeloc,''),
       transdate, %s, %s, %s
FROM %s
WHERE transdate >= @p2 AND %s > @p3
ORDER BY %s`, spec.idCol, lineCostCol, ccyCol, actualCol, spec.typeExpr, spec.extraSel, spec.table, spec.idCol, spec.idCol)
}

func buildInvQueueByTransIDQuery(name string, cols map[string]bool) string {
	spec := invSpecFor(name)
	lineCostCol, ccyCol, actualCol := buildInvOptionalCols(cols)
	idExpr := fmt.Sprintf("ISNULL(%s, 0)", spec.idCol)
	if len(cols) > 0 && !cols[spec.idCol] {
		idExpr = "CAST(0 AS BIGINT)"
	}
	seqExpr := "CAST(1 AS BIGINT)"
	if len(cols) == 0 || cols["transseq"] {
		seqExpr = "ISNULL(transseq, 1)"
	}
	return fmt.Sprintf(`
SELECT %s, %s, ISNULL(itemnum,''), ISNULL(quantity,0), %s, %s, ISNULL(siteid,''), ISNULL(storeloc,''),
       transdate, %s, %s, %s
FROM %s
WHERE transid = @p1
ORDER BY %s ASC`, idExpr, seqExpr, lineCostCol, ccyCol, actualCol, spec.typeExpr, spec.extraSel, spec.table, strings.ReplaceAll(seqExpr, "ISNULL(transseq, 1)", "transseq"))
}

func scanInventoryFields(rows *sql.Rows, name string, withSeq bool) (InventoryStagingRow, error) {
	var row InventoryStagingRow
	var transDate, actualDate sql.NullTime
	var err error
	if withSeq {
		err = rows.Scan(&row.SourceID, &row.TransSeq, &row.ItemNum, &row.Quantity, &row.LineCost, &row.CurrencyCode, &row.SiteID, &row.StoreLoc, &transDate, &actualDate,
			&row.TransType, &row.RefWO, &row.InvUseNum, &row.Description, &row.ConditionCode)
	} else {
		err = rows.Scan(&row.SourceID, &row.ItemNum, &row.Quantity, &row.LineCost, &row.CurrencyCode, &row.SiteID, &row.StoreLoc, &transDate, &actualDate,
			&row.TransType, &row.RefWO, &row.InvUseNum, &row.Description, &row.ConditionCode)
	}
	if err != nil {
		return row, fmt.Errorf("scan %s: %w", name, err)
	}
	row.Source = strings.ToLower(strings.TrimSpace(name))
	row.TransDate = transDate.Time
	row.ActualDate = actualDate.Time
	row.ItemNum = strings.TrimSpace(row.ItemNum)
	row.CurrencyCode = strings.ToUpper(strings.TrimSpace(row.CurrencyCode))
	row.TransType = strings.ToUpper(strings.TrimSpace(row.TransType))
	row.ConditionCode = strings.ToUpper(strings.TrimSpace(row.ConditionCode))
	return row, nil
}

// extractInventoryQueue membaca baris detail [axinvissue] atau [axinvtrans] berdasarkan transid
// dari antrean mxout_inter_trans dan membentuk record JOURNAL_GI / JOURNAL_ADJ untuk Tracking Data.
func (r *SQLServerRepository) extractInventoryQueue(ctx context.Context, transID int64, ifacetbname, action string) ([]ExtractedRecord, error) {
	if r.DB == nil {
		return nil, nil
	}
	tbUpper := strings.ToUpper(strings.TrimSpace(ifacetbname))
	srcName := "axinvissue"
	docType := "JOURNAL_GI"
	prefix := "GI-"
	if tbUpper == "AXINVTRANS" || tbUpper == "INVTRANS" {
		srcName = "axinvtrans"
		docType = "JOURNAL_ADJ"
		prefix = "ADJ-"
	}

	cols := r.getTableColumns(ctx, srcName)
	query := buildInvQueueByTransIDQuery(srcName, cols)
	rows, err := r.DB.QueryContext(ctx, query, transID)
	if err != nil {
		return nil, fmt.Errorf("query %s transid=%d: %w", srcName, transID, err)
	}
	defer rows.Close()

	var invRows []InventoryStagingRow
	for rows.Next() {
		row, err := scanInventoryFields(rows, srcName, true)
		if err != nil {
			return nil, err
		}
		row.TransID = transID
		row.Action = action
		invRows = append(invRows, row)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(invRows) == 0 {
		return nil, nil
	}

	records := make([]ExtractedRecord, 0, len(invRows))
	usedDocNos := make(map[string]bool, len(invRows))
	for _, row := range invRows {
		docID := row.SourceID
		if docID <= 0 {
			docID = transID
		}
		docNo := prefix + strconv.FormatInt(docID, 10)
		if usedDocNos[docNo] {
			seq := row.TransSeq
			if seq <= 0 {
				seq = int64(len(records) + 1)
			}
			docNo = fmt.Sprintf("%s-%d", docNo, seq)
		}
		usedDocNos[docNo] = true
		if row.SourceID <= 0 {
			row.SourceID = docID
		}

		payloadBytes, _ := json.Marshal(row)
		records = append(records, ExtractedRecord{
			TransID:       strconv.FormatInt(transID, 10),
			IfaceTbName:   ifacetbname,
			DocType:       docType,
			DocumentNo:    docNo,
			PayloadJSON:   payloadBytes,
			LastUpdatedAt: time.Now(),
		})
	}
	return records, nil
}

// maxInventoryPages membatasi satu siklus agar tidak memuat seluruh histori sekaligus.
const maxInventoryPages = 20

// ExtractInventoryStaging membaca semua baris GI & Stock Adjustment sejak waktu tertentu (read-only),
// dipaginasi per ID agar baris baru tidak tertahan di belakang baris lama yang sudah diproses.
func (r *SQLServerRepository) ExtractInventoryStaging(ctx context.Context, since time.Time, pageSize int) ([]InventoryStagingRow, error) {
	if r == nil || r.DB == nil {
		return nil, nil
	}
	if pageSize <= 0 {
		pageSize = 500
	}
	var out []InventoryStagingRow
	for _, src := range []struct {
		name  string
		build func(map[string]bool) string
	}{
		{"axinvissue", buildInvIssueQuery},
		{"axinvtrans", buildInvTransQuery},
	} {
		cols := r.getTableColumns(ctx, src.name)
		query := src.build(cols)
		var lastID int64
		for page := 0; page < maxInventoryPages; page++ {
			n, err := r.scanInventoryPage(ctx, src.name, query, pageSize, since, &lastID, &out)
			if err != nil {
				return out, err
			}
			if n < pageSize {
				break
			}
		}
	}
	return out, nil
}

func (r *SQLServerRepository) scanInventoryPage(ctx context.Context, name, query string, pageSize int, since time.Time, lastID *int64, out *[]InventoryStagingRow) (int, error) {
	rows, err := r.DB.QueryContext(ctx, query, pageSize, since, *lastID)
	if err != nil {
		return 0, fmt.Errorf("query %s: %w", name, err)
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		row, err := scanInventoryFields(rows, name, false)
		if err != nil {
			return n, err
		}
		*out = append(*out, row)
		*lastID = row.SourceID
		n++
	}
	return n, rows.Err()
}

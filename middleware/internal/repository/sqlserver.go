package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"os"
	"strings"
	"time"
)

type SQLServerRepository struct {
	DB *sql.DB
}

type ExtractedRecord struct {
	TransID            string
	IfaceTbName        string
	QueueIfaceTbName   string
	DocType            string
	DocumentNo         string
	PayloadJSON        json.RawMessage
	AssociatedTransIDs []int64
	SkipPull           bool
	LastUpdatedAt      time.Time
}

// InboundControlRecord merepresentasikan data kontrol integrasi masuk ke Maximo (mxin_inter_trans)
// sebagaimana didefinisikan pada makro STG_DATA_INSERT_MXIN di dokumen Doc Staging.
type InboundControlRecord struct {
	IfaceName     string
	TransID       int64
	Action        string
	ExtSysName    string
	TransLanguage string
}

func NewSQLServerRepository(db *sql.DB) *SQLServerRepository {
	return &SQLServerRepository{DB: db}
}

func parseTableListEnv(envKey string) []string {
	raw := strings.TrimSpace(os.Getenv(envKey))
	if raw == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	for _, part := range strings.Split(raw, ",") {
		clean := strings.ToUpper(strings.TrimSpace(part))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

// ParseOnlyIfaceTables membaca daftar whitelist ifacetbname dari ENV PULL_ONLY_TABLES (dipisah koma).
func ParseOnlyIfaceTables() []string {
	return parseTableListEnv("PULL_ONLY_TABLES")
}

// ParseIgnoredIfaceTables membaca daftar nama tabel ifacetbname yang diabaikan dari ENV PULL_IGNORE_TABLES (dipisah koma).
func ParseIgnoredIfaceTables() []string {
	return parseTableListEnv("PULL_IGNORE_TABLES")
}

// ParsePullMinDate membaca batas tanggal minimum penarikan Maximo dari ENV PULL_MIN_DATE (format YYYY-MM-DD).
// Kosong atau "none"/"off" berarti tarik semua tanggal.
func ParsePullMinDate() (time.Time, bool) {
	raw := strings.TrimSpace(os.Getenv("PULL_MIN_DATE"))
	if raw == "" || strings.EqualFold(raw, "none") || strings.EqualFold(raw, "off") || raw == "0" {
		return time.Time{}, false
	}
	for _, layout := range []string{"2006-01-02", time.RFC3339, "2006-01-02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			if layout == "2006-01-02" {
				t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
			}
			return t, true
		}
	}
	log.Printf("[WARN] Format PULL_MIN_DATE=%q tidak valid (gunakan YYYY-MM-DD, mis. 2026-08-01); filter tanggal diabaikan.", raw)
	return time.Time{}, false
}

func appendInClause(conds []string, args []interface{}, paramIdx int, tables []string, negate bool) ([]string, []interface{}, int) {
	if len(tables) == 0 {
		return conds, args, paramIdx
	}
	var placeholders []string
	for _, tbl := range tables {
		placeholders = append(placeholders, fmt.Sprintf("@p%d", paramIdx))
		args = append(args, tbl)
		paramIdx++
	}
	op := "IN"
	if negate {
		op = "NOT IN"
	}
	conds = append(conds, fmt.Sprintf("UPPER(LTRIM(RTRIM(ISNULL(ifacetbname, '')))) %s (%s)", op, strings.Join(placeholders, ", ")))
	return conds, args, paramIdx
}

func appendInt64InClause(conds []string, args []interface{}, paramIdx int, col string, vals []int64) ([]string, []interface{}, int) {
	if len(vals) == 0 {
		return conds, args, paramIdx
	}
	placeholders := make([]string, 0, len(vals))
	for _, v := range vals {
		placeholders = append(placeholders, fmt.Sprintf("@p%d", paramIdx))
		args = append(args, v)
		paramIdx++
	}
	conds = append(conds, fmt.Sprintf("%s IN (%s)", col, strings.Join(placeholders, ", ")))
	return conds, args, paramIdx
}

func sanitizeTransIDs(transIDs []int64) []int64 {
	if len(transIDs) == 0 {
		return nil
	}
	seen := make(map[int64]bool, len(transIDs))
	out := make([]int64, 0, len(transIDs))
	for _, id := range transIDs {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// mxoutPrioritySQLExpr menentukan urutan prioritas eksekusi Maximo -> SAP:
// 1: Master Data (Vendor & Item) -> 2: PO -> 3: GRN / Service Receipt -> 4: GI / Stock Adj -> 9: Lainnya.
const mxoutPrioritySQLExpr = `CASE UPPER(LTRIM(RTRIM(ISNULL(ifacetbname, ''))))
			WHEN 'AXVENDOR' THEN 1
			WHEN 'VENDOR' THEN 1
			WHEN 'COMPANIES' THEN 1
			WHEN 'AXITEM' THEN 1
			WHEN 'ITEM' THEN 1
			WHEN 'AXMXPO' THEN 2
			WHEN 'AXRECEIPT' THEN 3
			WHEN 'MATRECTRANS' THEN 3
			WHEN 'RECEIPT' THEN 3
			WHEN 'AXSERVICERECEIPT' THEN 3
			WHEN 'SERVICERECEIPT' THEN 3
			WHEN 'AXINVISSUE' THEN 4
			WHEN 'INVISSUE' THEN 4
			WHEN 'AXINVTRANS' THEN 4
			WHEN 'INVTRANS' THEN 4
			ELSE 9
		END`

func mxoutIfacePriority(tb string) int {
	switch strings.ToUpper(strings.TrimSpace(tb)) {
	case "AXVENDOR", "VENDOR", "COMPANIES", "AXITEM", "ITEM":
		return 1
	case "AXMXPO":
		return 2
	case "AXRECEIPT", "MATRECTRANS", "RECEIPT", "AXSERVICERECEIPT", "SERVICERECEIPT":
		return 3
	case "AXINVISSUE", "INVISSUE", "AXINVTRANS", "INVTRANS":
		return 4
	default:
		return 9
	}
}

func buildMxoutQueueQuery(batchSize int, lastTransID int64, only []string, ignored []string) (string, []interface{}) {
	return buildMxoutQueueQueryWithCursor(batchSize, 0, lastTransID, nil, only, ignored)
}

func buildMxoutQueueQueryWithTransIDs(batchSize int, lastTransID int64, transIDs []int64, only []string, ignored []string) (string, []interface{}) {
	return buildMxoutQueueQueryWithCursor(batchSize, 0, lastTransID, transIDs, only, ignored)
}

type mxoutDateTableSpec struct {
	tableSQL string
	dateExpr string
}

var defaultMxoutDateCandidates = []struct {
	ifaceTables []string
	sqlTable    string
	colOrder    []string
}{
	{[]string{"AXMXPO"}, "dbo.axmxpo", []string{"orderdate", "transdate", "changedate", "statusdate"}},
	{[]string{"AXPR"}, "dbo.axpr", []string{"issuedate", "transdate", "reqdate"}},
	{[]string{"AXRECEIPT", "RECEIPT"}, "dbo.axreceipt", []string{"transdate", "actualdate", "enterdate"}},
	{[]string{"MATRECTRANS"}, "dbo.MATRECTRANS", []string{"transdate", "actualdate", "enterdate"}},
	{[]string{"AXSERVICERECEIPT", "SERVICERECEIPT"}, "dbo.axservicereceipt", []string{"transdate", "actualdate", "enterdate"}},
	{[]string{"AXINVISSUE", "INVISSUE"}, "dbo.axinvissue", []string{"transdate", "actualdate", "enterdate"}},
	{[]string{"AXINVTRANS", "INVTRANS"}, "dbo.axinvtrans", []string{"transdate", "actualdate", "enterdate"}},
	{[]string{"AXVENDOR", "VENDOR", "COMPANIES"}, "dbo.axvendor", []string{"transdate", "changedate", "enterdate", "statusdate", "createddate"}},
	{[]string{"AXITEM", "ITEM"}, "dbo.axitem", []string{"transdate", "changedate", "enterdate", "statusdate", "createddate"}},
}

func buildDateCoalesceExpr(alias string, cols map[string]bool, candidates []string) string {
	var present []string
	for _, c := range candidates {
		if cols[c] {
			present = append(present, alias+"."+c)
		}
	}
	if len(present) == 0 {
		return ""
	}
	if len(present) == 1 {
		return present[0]
	}
	return "COALESCE(" + strings.Join(present, ", ") + ")"
}

func (r *SQLServerRepository) detectMxoutDateSpecs(ctx context.Context) map[string]mxoutDateTableSpec {
	specs := make(map[string]mxoutDateTableSpec)
	if r == nil || r.DB == nil {
		return specs
	}
	for _, item := range defaultMxoutDateCandidates {
		rawTable := strings.TrimPrefix(item.sqlTable, "dbo.")
		cols := r.getTableColumns(ctx, rawTable)
		expr := buildDateCoalesceExpr("d", cols, item.colOrder)
		if expr == "" {
			continue
		}
		for _, tb := range item.ifaceTables {
			specs[tb] = mxoutDateTableSpec{tableSQL: item.sqlTable, dateExpr: expr}
		}
	}
	return specs
}

func appendMxoutMinDateClause(conds []string, args []interface{}, paramIdx int, minDate time.Time, specs map[string]mxoutDateTableSpec) ([]string, []interface{}, int) {
	if minDate.IsZero() || len(specs) == 0 {
		return conds, args, paramIdx
	}
	paramName := fmt.Sprintf("@p%d", paramIdx)
	var whenClauses []string
	for _, item := range defaultMxoutDateCandidates {
		for _, tb := range item.ifaceTables {
			sp, ok := specs[tb]
			if !ok || sp.tableSQL == "" || sp.dateExpr == "" {
				continue
			}
			whenClauses = append(whenClauses, fmt.Sprintf(
				"WHEN '%s' THEN CASE WHEN EXISTS (SELECT 1 FROM %s d WHERE d.transid = mxout_inter_trans.transid AND %s >= %s) THEN 1 ELSE 0 END",
				tb, sp.tableSQL, sp.dateExpr, paramName,
			))
		}
	}
	if len(whenClauses) == 0 {
		return conds, args, paramIdx
	}
	clause := fmt.Sprintf(
		"(CASE UPPER(LTRIM(RTRIM(ISNULL(ifacetbname, '')))) %s ELSE 1 END) = 1",
		strings.Join(whenClauses, " "),
	)
	conds = append(conds, clause)
	args = append(args, minDate)
	return conds, args, paramIdx + 1
}

func buildMxoutQueueQueryWithCursor(batchSize int, lastPriority int, lastTransID int64, transIDs []int64, only []string, ignored []string) (string, []interface{}) {
	return buildMxoutQueueQueryFull(batchSize, lastPriority, lastTransID, transIDs, only, ignored, time.Time{}, nil)
}

func buildMxoutQueueQueryFull(batchSize int, lastPriority int, lastTransID int64, transIDs []int64, only []string, ignored []string, minDate time.Time, dateSpecs map[string]mxoutDateTableSpec) (string, []interface{}) {
	var conds []string
	var args []interface{}
	conds = append(conds, "(ax = 0 OR ax IS NULL)")
	paramIdx := 1

	if lastPriority > 0 && lastTransID > 0 {
		conds = append(conds, fmt.Sprintf("(%s > @p%d OR (%s = @p%d AND transid > @p%d))", mxoutPrioritySQLExpr, paramIdx, mxoutPrioritySQLExpr, paramIdx, paramIdx+1))
		args = append(args, lastPriority, lastTransID)
		paramIdx += 2
	} else if lastTransID > 0 {
		conds = append(conds, fmt.Sprintf("transid > @p%d", paramIdx))
		args = append(args, lastTransID)
		paramIdx++
	}

	cleanTransIDs := sanitizeTransIDs(transIDs)
	conds, args, paramIdx = appendInt64InClause(conds, args, paramIdx, "transid", cleanTransIDs)
	conds, args, paramIdx = appendInClause(conds, args, paramIdx, only, false)
	conds, args, paramIdx = appendInClause(conds, args, paramIdx, ignored, true)
	if len(cleanTransIDs) == 0 {
		conds, args, _ = appendMxoutMinDateClause(conds, args, paramIdx, minDate, dateSpecs)
	}

	query := fmt.Sprintf(`
		SELECT TOP (%d) transid, ISNULL(ifacename, ''), ISNULL(ifacetbname, ''), ISNULL([action], '')
		FROM mxout_inter_trans
		WHERE %s
		ORDER BY %s ASC, transid ASC
	`, batchSize, strings.Join(conds, " AND "), mxoutPrioritySQLExpr)

	return query, args
}

// ExtractData menarik data antrean dari mxout_inter_trans dengan batas limit data valid.
// Hanya data yang terbukti memiliki baris detail di tabel ifacetbname yang akan ditarik.
func (r *SQLServerRepository) ExtractData(ctx context.Context, limit int) ([]ExtractedRecord, error) {
	return r.ExtractDataWithTransIDs(ctx, limit, nil)
}

// ExtractDataWithTransIDs menarik data antrean dari mxout_inter_trans yang berstatus ax = 0 / NULL,
// dengan filter opsional daftar transid tertentu.
func (r *SQLServerRepository) ExtractDataWithTransIDs(ctx context.Context, limit int, transIDs []int64) ([]ExtractedRecord, error) {
	if r.DB == nil {
		return nil, nil
	}

	if limit <= 0 {
		limit = 1
	}
	cleanTransIDs := sanitizeTransIDs(transIDs)
	if len(cleanTransIDs) > 0 && limit < len(cleanTransIDs) {
		limit = len(cleanTransIDs)
	}

	onlyList := ParseOnlyIfaceTables()
	onlySet := make(map[string]bool, len(onlyList))
	for _, tbl := range onlyList {
		onlySet[tbl] = true
	}

	ignoredList := ParseIgnoredIfaceTables()
	ignoredSet := make(map[string]bool, len(ignoredList))
	for _, tbl := range ignoredList {
		ignoredSet[tbl] = true
	}

	minDate, hasMinDate := ParsePullMinDate()
	var dateSpecs map[string]mxoutDateTableSpec
	// When specific transIDs are requested manually, bypass PULL_MIN_DATE so older backlog rows still pull.
	if hasMinDate && len(cleanTransIDs) == 0 {
		dateSpecs = r.detectMxoutDateSpecs(ctx)
	} else if len(cleanTransIDs) > 0 {
		minDate = time.Time{}
	}

	var records []ExtractedRecord
	seenTransIDs := make(map[int64]bool)
	var lastPriority int = 0
	var lastTransID int64 = 0

	// Scan antrean sampai terkumpul sejumlah 'limit' data valid yang memiliki data detail di kedua tabel,
	// atau sampai tidak ada lagi antrean yang belum diproses.
	for len(records) < limit {
		batchSize := 50
		if len(cleanTransIDs) > batchSize {
			batchSize = len(cleanTransIDs)
		}
		query, args := buildMxoutQueueQueryFull(batchSize, lastPriority, lastTransID, cleanTransIDs, onlyList, ignoredList, minDate, dateSpecs)
		rows, err := r.DB.QueryContext(ctx, query, args...)

		if err != nil {
			return nil, fmt.Errorf("error query mxout_inter_trans: %w", err)
		}

		type queueItem struct {
			transID     int64
			ifacename   string
			ifacetbname string
			action      string
		}

		var items []queueItem
		for rows.Next() {
			var it queueItem
			if err := rows.Scan(&it.transID, &it.ifacename, &it.ifacetbname, &it.action); err == nil {
				items = append(items, it)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, fmt.Errorf("error iterating mxout_inter_trans rows: %w", err)
		}
		rows.Close()

		if len(items) == 0 {
			// Tidak ada lagi antrean yang belum diproses
			break
		}

		// Update cursor pagination ke pasangan (priority, transid) terakhir di batch ini
		lastItem := items[len(items)-1]
		lastPriority = mxoutIfacePriority(lastItem.ifacetbname)
		lastTransID = lastItem.transID

		for _, it := range items {
			if seenTransIDs[it.transID] {
				continue
			}
			seenTransIDs[it.transID] = true

			tbUpper := strings.ToUpper(strings.TrimSpace(it.ifacetbname))
			if tbUpper == "" {
				log.Printf("[SKIP] mxout_inter_trans transid=%d di-skip: ifacetbname kosong. Status ax tetap 0.", it.transID)
				// Status ax TETAP 0 (jangan di-markProcessed agar tidak hilang tanpa jejak)
				continue
			}
			if (len(onlySet) > 0 && !onlySet[tbUpper]) || ignoredSet[tbUpper] {
				continue
			}

			var rec *ExtractedRecord
			var extraRecs []ExtractedRecord
			var extractErr error

			switch tbUpper {
			case "AXMXPO":
				rec, extractErr = r.extractPO(ctx, it.transID, it.action)
			case "AXPR":
				rec, extractErr = r.extractPR(ctx, it.transID, it.action)
			case "AXRECEIPT", "MATRECTRANS", "RECEIPT", "AXSERVICERECEIPT", "SERVICERECEIPT":
				rec, extractErr = r.extractReceipt(ctx, it.transID, it.ifacetbname, it.action)
			case "AXVENDOR", "VENDOR":
				rec, extractErr = r.extractVendor(ctx, it.transID, it.action)
			case "AXITEM", "ITEM":
				rec, extractErr = r.extractItem(ctx, it.transID, it.action)
			case "AXINVISSUE", "AXINVTRANS":
				extraRecs, extractErr = r.extractInventoryQueue(ctx, it.transID, it.ifacetbname, it.action)
			default:
				rec, extractErr = r.extractGeneric(ctx, it.transID, it.ifacetbname, it.action)
			}

			if extractErr != nil {
				log.Printf("[WARN] Gagal query detail transid %d (%s): %v. Status ax tetap 0.", it.transID, it.ifacetbname, extractErr)
				// Status ax TETAP 0 jika query detail error
				continue
			}

			if len(extraRecs) > 0 {
				for i := range extraRecs {
					if extraRecs[i].QueueIfaceTbName == "" {
						extraRecs[i].QueueIfaceTbName = it.ifacetbname
					}
					if extraRecs[i].IfaceTbName == "" {
						extraRecs[i].IfaceTbName = it.ifacetbname
					}
				}
				records = append(records, extraRecs...)
				if len(records) >= limit {
					break
				}
				continue
			}

			// VALIDASI: Hanya proses jika data detail benar-benar ada di kedua tabel
			if rec == nil {
				log.Printf("[SKIP] mxout_inter_trans transid=%d (%s) di-skip: TIDAK ADA data detail terkait di tabel dbo.[%s]. Status ax tetap 0 (belum diposting ke staging).", it.transID, it.ifacename, it.ifacetbname)
				// PENTING: Status ax TETAP 0! Jangan tandai ax = 1 jika data detail belum ada di SQL Server.
				continue
			}

			// VALIDASI GR & Cancel GR (TransDate menit, PO, POLineNum, Qty +/- sama -> mark ax = 1 tanpa ditarik ke Golang)
			if rec.SkipPull {
				log.Printf("[SKIP-GR-CANCEL] mxout_inter_trans transid=%d (partner=%v, table=%s) dibatalkan di menit yang sama -> set ax=1 tanpa ditarik ke Golang.", it.transID, rec.AssociatedTransIDs, it.ifacetbname)
				allSkipIDs := append([]string{rec.TransID}, int64SliceToStrings(rec.AssociatedTransIDs)...)
				for _, aid := range rec.AssociatedTransIDs {
					seenTransIDs[aid] = true
				}
				if err := r.MarkProcessedBatch(ctx, allSkipIDs, it.ifacetbname); err != nil {
					log.Printf("[WARN] Gagal set ax=1 untuk skip GR transids %v (%s): %v", allSkipIDs, it.ifacetbname, err)
				}
				continue
			}

			// Pastikan IfaceTbName selalu terisi dan QueueIfaceTbName menyimpan nilai asli mxout_inter_trans.ifacetbname.
			if rec.QueueIfaceTbName == "" {
				rec.QueueIfaceTbName = it.ifacetbname
			}
			if rec.IfaceTbName == "" {
				rec.IfaceTbName = it.ifacetbname
			}

			// Data valid ditemukan lengkap di kedua tabel!
			records = append(records, *rec)
			for _, aid := range rec.AssociatedTransIDs {
				seenTransIDs[aid] = true
			}
			if len(records) >= limit {
				break
			}
		}
	}

	return records, nil
}

func int64SliceToStrings(ids []int64) []string {
	if len(ids) == 0 {
		return nil
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id > 0 {
			out = append(out, fmt.Sprintf("%d", id))
		}
	}
	return out
}

func ifaceTableAliases(tbName string) []string {
	clean := strings.ToUpper(strings.TrimSpace(tbName))
	if clean == "" {
		return nil
	}
	switch clean {
	case "AXSERVICERECEIPT", "SERVICERECEIPT":
		return []string{"AXSERVICERECEIPT", "SERVICERECEIPT"}
	case "AXRECEIPT", "RECEIPT", "MATRECTRANS":
		return []string{"AXRECEIPT", "RECEIPT", "MATRECTRANS"}
	case "AXVENDOR", "VENDOR", "COMPANIES":
		return []string{"AXVENDOR", "VENDOR", "COMPANIES"}
	case "AXITEM", "ITEM":
		return []string{"AXITEM", "ITEM"}
	case "AXINVISSUE", "INVISSUE":
		return []string{"AXINVISSUE", "INVISSUE"}
	case "AXINVTRANS", "INVTRANS":
		return []string{"AXINVTRANS", "INVTRANS"}
	default:
		return []string{clean}
	}
}

func buildMarkProcessedQuery(transIDs []string, tbName string) (string, []interface{}) {
	cleanIDs := make([]string, 0, len(transIDs))
	seen := make(map[string]bool, len(transIDs))
	for _, id := range transIDs {
		s := strings.TrimSpace(id)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		cleanIDs = append(cleanIDs, s)
	}
	if len(cleanIDs) == 0 {
		return "", nil
	}

	args := make([]interface{}, 0, len(cleanIDs)+4)
	paramIdx := 1
	idPlaceholders := make([]string, 0, len(cleanIDs))
	for _, id := range cleanIDs {
		idPlaceholders = append(idPlaceholders, fmt.Sprintf("@p%d", paramIdx))
		args = append(args, id)
		paramIdx++
	}

	where := fmt.Sprintf("transid IN (%s)", strings.Join(idPlaceholders, ", "))
	if aliases := ifaceTableAliases(tbName); len(aliases) > 0 {
		tbPlaceholders := make([]string, 0, len(aliases))
		for _, a := range aliases {
			tbPlaceholders = append(tbPlaceholders, fmt.Sprintf("@p%d", paramIdx))
			args = append(args, a)
			paramIdx++
		}
		where += fmt.Sprintf(" AND UPPER(LTRIM(RTRIM(ISNULL(ifacetbname, '')))) IN (%s)", strings.Join(tbPlaceholders, ", "))
	}

	return "UPDATE mxout_inter_trans SET ax = 1 WHERE " + where, args
}

// MarkProcessedBatch menandai status ax = 1 pada banyak transid sekaligus di mxout_inter_trans.
func (r *SQLServerRepository) MarkProcessedBatch(ctx context.Context, transIDs []string, ifacetbname string) error {
	if r == nil || r.DB == nil {
		return nil
	}
	const chunkSize = 200
	for start := 0; start < len(transIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(transIDs) {
			end = len(transIDs)
		}
		query, args := buildMarkProcessedQuery(transIDs[start:end], ifacetbname)
		if query == "" {
			continue
		}
		if _, err := r.DB.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

// MarkProcessed menandai status ax = 1 pada mxout_inter_trans agar record tidak ditarik berulang.
// Menggunakan pasangan transid dan alias ifacetbname secara case-insensitive agar semua baris GRN/master ikut ter-update.
func (r *SQLServerRepository) MarkProcessed(ctx context.Context, transID string, ifacetbname ...string) error {
	if r == nil || r.DB == nil {
		return nil
	}
	tbName := ""
	if len(ifacetbname) > 0 {
		tbName = strings.TrimSpace(ifacetbname[0])
	}
	return r.MarkProcessedBatch(ctx, []string{transID}, tbName)
}

// InsertInboundControl mencatat transaksi masuk ke Maximo melalui tabel mxin_inter_trans
// untuk skenario feedback status atau data dari SAP kembali ke Maximo (sesuai makro STG_DATA_INSERT_MXIN).
func (r *SQLServerRepository) InsertInboundControl(ctx context.Context, rec InboundControlRecord) error {
	if r.DB == nil {
		return nil
	}
	if rec.Action == "" {
		rec.Action = "INSERT"
	}
	if rec.ExtSysName == "" {
		rec.ExtSysName = "SAP_GROW"
	}
	if rec.TransLanguage == "" {
		rec.TransLanguage = "EN"
	}

	query := `
		INSERT INTO mxin_inter_trans (ifacename, transid, [action], extsysname, translanguage)
		VALUES (@p1, @p2, @p3, @p4, @p5)
	`
	_, err := r.DB.ExecContext(ctx, query, rec.IfaceName, rec.TransID, rec.Action, rec.ExtSysName, rec.TransLanguage)
	return err
}

// getTableColumns returns lowercase column names present on tableName via INFORMATION_SCHEMA.COLUMNS.
func (r *SQLServerRepository) getTableColumns(ctx context.Context, tableName string) map[string]bool {
	cols := make(map[string]bool)
	if r == nil || r.DB == nil {
		return cols
	}
	rows, err := r.DB.QueryContext(ctx, "SELECT LOWER(COLUMN_NAME) FROM INFORMATION_SCHEMA.COLUMNS WHERE LOWER(TABLE_NAME) = LOWER(@p1)", tableName)
	if err != nil {
		return cols
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if scanErr := rows.Scan(&name); scanErr == nil && name != "" {
			cols[strings.ToLower(strings.TrimSpace(name))] = true
		}
	}
	return cols
}

// buildExtractPOQuery constructs the SELECT query for axmxpo, substituting defaults for optional columns missing in Maximo DB.
func buildExtractPOQuery(cols map[string]bool) string {
	strCol := func(candidates ...string) string {
		for _, c := range candidates {
			if cols[strings.ToLower(c)] {
				return fmt.Sprintf("ISNULL(%s, '')", c)
			}
		}
		return "''"
	}
	numCol := func(name string) string {
		if cols[strings.ToLower(name)] {
			return fmt.Sprintf("ISNULL(%s, 0)", name)
		}
		return "0"
	}
	dateCol := func(name string) string {
		if cols[strings.ToLower(name)] {
			return name
		}
		return "CAST(NULL AS DATETIME)"
	}

	colDesc := "''"
	hasPolDesc := cols["pol_desc_ld"]
	hasRemark := cols["remark_ld"]
	if hasPolDesc && hasRemark {
		colDesc = "ISNULL(NULLIF(CONVERT(NVARCHAR(MAX), pol_desc_ld), ''), ISNULL(CONVERT(NVARCHAR(MAX), remark_ld), ''))"
	} else if hasPolDesc {
		colDesc = "ISNULL(CONVERT(NVARCHAR(MAX), pol_desc_ld), '')"
	} else if hasRemark {
		colDesc = "ISNULL(CONVERT(NVARCHAR(MAX), remark_ld), '')"
	}

	return fmt.Sprintf(`
		SELECT 
			ISNULL(ponum, ''), ISNULL(vendor, ''), orderdate, ISNULL(currencycode, 'IDR'),
			ISNULL(status, 'APPR'), %s, %s,
			ISNULL(polinenum, 0), %s, %s, ISNULL(linetype, 'ITEM'),
			ISNULL(itemnum, ''), ISNULL(orderqty, 0), ISNULL(orderunit, 'PCS'), ISNULL(unitcost, 0),
			%s, %s, %s,
			%s, %s, %s,
			%s, %s, %s, transseq
		FROM axmxpo
		WHERE transid = @p1
		ORDER BY transseq ASC
	`,
		numCol("revisionnum"),
		strCol("siteid"),
		strCol("prnum"),
		numCol("prlinenum"),
		strCol("bpibudgetcode"),
		strCol("bpidepartment"),
		strCol("bpicoa", "gldebitacct"),
		strCol("taxcode1"),
		strCol("storeloc"),
		strCol("budgetyear"),
		colDesc,
		numCol("dppercent"),
		dateCol("dpreqdate"),
	)
}

func shouldProcessPOStatus(status string) bool {
	stUpper := strings.ToUpper(strings.TrimSpace(status))
	return stUpper == "APPR" || stUpper == "CAN" || stUpper == "CLOSE"
}

func resolvePODocType(status string, revisionNum int) string {
	stUpper := strings.ToUpper(strings.TrimSpace(status))
	if revisionNum > 0 || stUpper == "CAN" || stUpper == "CLOSE" {
		return "PO_CHANGE"
	}
	return "PO"
}

// Ekstraksi data PO Maximo (Header + Lines) dari tabel axmxpo
func (r *SQLServerRepository) extractPO(ctx context.Context, transID int64, action string) (*ExtractedRecord, error) {
	cols := r.getTableColumns(ctx, "axmxpo")
	query := buildExtractPOQuery(cols)
	rows, err := r.DB.QueryContext(ctx, query, transID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var poNum, vendor, currCode, status, siteID string
	var orderDate, dpReqDate sql.NullTime
	var revisionNum int
	var dpPercent float64
	var lines []map[string]interface{}
	isFirst := true

	for rows.Next() {
		var pNum, vnd, cCode, st, sID, prNum, lType, itm, unit, bCode, dept, coa, tax1, sLoc, bYear, polDesc string
		var oDate, dReqDate sql.NullTime
		var rev, pLine, prLine, seq int
		var qty, cost, dPct float64

		if err := rows.Scan(
			&pNum, &vnd, &oDate, &cCode, &st, &rev, &sID,
			&pLine, &prNum, &prLine, &lType, &itm, &qty, &unit, &cost,
			&bCode, &dept, &coa, &tax1, &sLoc, &bYear, &polDesc, &dPct, &dReqDate, &seq,
		); err != nil {
			continue
		}

		if isFirst {
			poNum = pNum
			vendor = vnd
			orderDate = oDate
			currCode = cCode
			status = st
			revisionNum = rev
			siteID = sID
			dpPercent = dPct
			dpReqDate = dReqDate
			isFirst = false
		} else {
			if dpPercent <= 0 && dPct > 0 {
				dpPercent = dPct
			}
			if !dpReqDate.Valid && dReqDate.Valid {
				dpReqDate = dReqDate
			}
		}

		lines = append(lines, map[string]interface{}{
			"POLINENUM":     pLine,
			"PRNUM":         prNum,
			"PRLINENUM":     prLine,
			"LINETYPE":      lType,
			"ITEMNUM":       itm,
			"DESCRIPTION":   polDesc,
			"POL_DESC_LD":   polDesc,
			"ORDERUNIT":     unit,
			"QTY":           qty,
			"UNITCOST":      cost,
			"BUDGETCODE":    bCode,
			"BPIBUDGETCODE": bCode,
			"DEPARTMENT":    dept,
			"MAINACCOUNT":   coa,
			"TAXCODE1":      tax1,
			"STORELOC":      sLoc,
			"BUDGETYEAR":    bYear,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating axmxpo rows: %w", err)
	}

	// Jika tidak ada line/data detail sama sekali di axmxpo untuk transid ini
	if isFirst || len(lines) == 0 {
		return nil, nil
	}

	// Filter status Maximo: Hanya status APPR, CAN, dan CLOSE yang diproses (baik rev 0 maupun rev > 0).
	if !shouldProcessPOStatus(status) {
		log.Printf("[SKIP] PO %s rev=%d (transid=%d) dilewati: status '%s' di luar filter (hanya APPR, CAN, dan CLOSE)", poNum, revisionNum, transID, status)
		return nil, nil
	}

	dateStr := time.Now().Format("2006-01-02")
	if orderDate.Valid {
		dateStr = orderDate.Time.Format("2006-01-02")
	}

	poPayload := map[string]interface{}{
		"PONUM":        poNum,
		"VENDOR":       vendor,
		"ORDERDATE":    dateStr,
		"CURRENCYCODE": currCode,
		"STATUS":       status,
		"REVISIONNUM":  revisionNum,
		"SITEID":       siteID,
		"ACTION":       action,
		"LINES":        lines,
	}
	if dpPercent > 0 || dpReqDate.Valid {
		dpDueStr := ""
		if dpReqDate.Valid {
			dpDueStr = dpReqDate.Time.Format("2006-01-02")
		}
		poPayload["DOWNPAYMENTTYPE"] = "V"
		poPayload["DPPERCENT"] = dpPercent
		poPayload["DOWNPAYMENTPERCENTAGE"] = dpPercent
		if dpDueStr != "" {
			poPayload["DPREQDATE"] = dpDueStr
			poPayload["DOWNPAYMENTDUEDATE"] = dpDueStr
		}
	}

	payloadBytes, err := json.Marshal(poPayload)
	if err != nil {
		return nil, err
	}

	docType := resolvePODocType(status, revisionNum)

	return &ExtractedRecord{
		TransID:       fmt.Sprintf("%d", transID),
		IfaceTbName:   "axmxpo",
		DocType:       docType,
		DocumentNo:    poNum,
		PayloadJSON:   payloadBytes,
		LastUpdatedAt: time.Now(),
	}, nil
}

// buildExtractPRQuery constructs the SELECT query for axpr, substituting defaults for optional columns missing in Maximo DB.
func buildExtractPRQuery(cols map[string]bool) string {
	strCol := func(candidates ...string) string {
		for _, c := range candidates {
			if cols[strings.ToLower(c)] {
				return fmt.Sprintf("ISNULL(%s, '')", c)
			}
		}
		return "''"
	}
	return fmt.Sprintf(`
		SELECT 
			ISNULL(prnum, ''), %s, issuedate, ISNULL(status, 'APPR'), %s,
			ISNULL(prlinenum, 0), ISNULL(itemnum, ''), ISNULL(linetype, 'ITEM'), ISNULL(orderqty, 0),
			ISNULL(orderunit, 'PCS'), %s, %s, %s, transseq
		FROM axpr
		WHERE transid = @p1
		ORDER BY transseq ASC
	`,
		strCol("requestedby"),
		strCol("siteid"),
		strCol("bpibudgetcode"),
		strCol("bpidepartment"),
		strCol("bpicoa", "gldebitacct"),
	)
}

// Ekstraksi data PR Maximo dari tabel axpr
func (r *SQLServerRepository) extractPR(ctx context.Context, transID int64, action string) (*ExtractedRecord, error) {
	cols := r.getTableColumns(ctx, "axpr")
	query := buildExtractPRQuery(cols)
	rows, err := r.DB.QueryContext(ctx, query, transID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var prNum, reqBy, status, siteID string
	var issueDate sql.NullTime
	var lines []map[string]interface{}
	isFirst := true

	for rows.Next() {
		var pNum, rBy, st, sID, itm, lType, unit, bCode, dept, coa string
		var iDate sql.NullTime
		var prLine, seq int
		var qty float64

		if err := rows.Scan(&pNum, &rBy, &iDate, &st, &sID, &prLine, &itm, &lType, &qty, &unit, &bCode, &dept, &coa, &seq); err != nil {
			continue
		}

		if isFirst {
			prNum = pNum
			reqBy = rBy
			issueDate = iDate
			status = st
			siteID = sID
			isFirst = false
		}

		lines = append(lines, map[string]interface{}{
			"PRLINENUM":     prLine,
			"ITEMNUM":       itm,
			"LINETYPE":      lType,
			"ORDERQTY":      qty,
			"ORDERUNIT":     unit,
			"BUDGETCODE":    bCode,
			"BPIBUDGETCODE": bCode,
			"DEPARTMENT":    dept,
			"MAINACCOUNT":   coa,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating axpr rows: %w", err)
	}

	// Jika tidak ada data detail sama sekali di axpr untuk transid ini
	if isFirst || len(lines) == 0 {
		return nil, nil
	}

	dateStr := time.Now().Format("2006-01-02")
	if issueDate.Valid {
		dateStr = issueDate.Time.Format("2006-01-02")
	}

	prPayload := map[string]interface{}{
		"PRNUM":       prNum,
		"REQUESTEDBY": reqBy,
		"ISSUEDATE":   dateStr,
		"STATUS":      status,
		"SITEID":      siteID,
		"ACTION":      action,
		"LINES":       lines,
	}

	payloadBytes, _ := json.Marshal(prPayload)
	return &ExtractedRecord{
		TransID:       fmt.Sprintf("%d", transID),
		IfaceTbName:   "axpr",
		DocType:       "PR",
		DocumentNo:    prNum,
		PayloadJSON:   payloadBytes,
		LastUpdatedAt: time.Now(),
	}, nil
}

// Ekstraksi data Penerimaan Barang/Jasa (GRN/Receipt/Return/Void) dari tabel axreceipt, axservicereceipt, atau MATRECTRANS
func (r *SQLServerRepository) extractReceipt(ctx context.Context, transID int64, ifacetbname string, action string) (*ExtractedRecord, error) {
	if r.DB == nil {
		return nil, nil
	}

	targetTable := "axreceipt"
	isServiceReceipt := false
	if strings.EqualFold(strings.TrimSpace(ifacetbname), "MATRECTRANS") {
		targetTable = "MATRECTRANS"
	} else if strings.EqualFold(strings.TrimSpace(ifacetbname), "AXSERVICERECEIPT") || strings.EqualFold(strings.TrimSpace(ifacetbname), "SERVICERECEIPT") {
		targetTable = "axservicereceipt"
		isServiceReceipt = true
	}

	grnCol := "bpigrnnumber"
	qtyCol := "qty"
	packSlipCol := "ISNULL(packingslipnum, '')"
	condCodeCol := "ISNULL(conditioncode, '')"

	if isServiceReceipt {
		grnCol = "grnnumber"
		qtyCol = "quantity"
		// Sesuai catatan spesifikasi Gambar 7: packingslipnum disamakan dengan grnnumber
		packSlipCol = "ISNULL(grnnumber, '')"
		condCodeCol = "''"
	}

	cols := r.getTableColumns(ctx, targetTable)
	if !isServiceReceipt && len(cols) > 0 && !cols["bpigrnnumber"] && cols["grnnumber"] {
		grnCol = "grnnumber"
	} else if isServiceReceipt && len(cols) > 0 && !cols["grnnumber"] && cols["bpigrnnumber"] {
		grnCol = "bpigrnnumber"
	}
	receiptRefNumCol := "''"
	if cols["receiptrefnum"] {
		receiptRefNumCol = "ISNULL(CONVERT(NVARCHAR(100), receiptrefnum), '')"
	}

	// 1. Ambil data baris awal berdasarkan transid
	querySingle := fmt.Sprintf(`
		SELECT 
			ISNULL(%s, ''), 
			ISNULL(issuetype, 'RECEIPT'), 
			%s, 
			ISNULL(ponum, ''), 
			ISNULL(polinenum, 0), 
			ISNULL(itemnum, ''),
			ISNULL(%s, 0), 
			ISNULL(receiptref, ''), 
			%s,
			ISNULL(matrectransid, 0), 
			%s,
			actualdate, 
			transdate, 
			ISNULL(status, 'COMP'), 
			transseq,
			ISNULL(siteid, '')
		FROM %s
		WHERE transid = @p1
		ORDER BY transseq ASC
	`, grnCol, packSlipCol, qtyCol, receiptRefNumCol, condCodeCol, targetTable)

	rows, err := r.DB.QueryContext(ctx, querySingle, transID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var grnNo, issueType, packSlip, poNum, status, receiptRef, receiptRefNum, condCode, headerSiteID string
	var actDate, trDate sql.NullTime
	var lines []map[string]interface{}
	var selfCancelRows []receiptCancelMatchRow
	var associatedTransIDs []int64
	isFirst := true

	for rows.Next() {
		var gNo, iType, pSlip, pNo, itm, rRef, rRefNum, cCode, st, sID string
		var pLine, seq int
		var matID int64
		var qty float64
		var aDate, tDate sql.NullTime

		if err := rows.Scan(
			&gNo, &iType, &pSlip, &pNo, &pLine, &itm,
			&qty, &rRef, &rRefNum, &matID, &cCode, &aDate, &tDate, &st, &seq, &sID,
		); err != nil {
			continue
		}

		minuteKey := ""
		if tDate.Valid {
			minuteKey = tDate.Time.Format("2006-01-02 15:04")
		}
		selfCancelRows = append(selfCancelRows, receiptCancelMatchRow{
			TransID:   transID,
			PONum:     strings.TrimSpace(pNo),
			POLineNum: pLine,
			MinuteKey: minuteKey,
			Qty:       qty,
		})

		if isFirst {
			grnNo = strings.TrimSpace(gNo)
			issueType = strings.ToUpper(strings.TrimSpace(iType))
			if issueType == "" {
				issueType = "RECEIPT"
			}
			packSlip = strings.TrimSpace(pSlip)
			poNum = strings.TrimSpace(pNo)
			status = strings.TrimSpace(st)
			receiptRef = strings.TrimSpace(rRef)
			receiptRefNum = strings.TrimSpace(rRefNum)
			condCode = strings.TrimSpace(cCode)
			actDate = aDate
			trDate = tDate
			headerSiteID = strings.TrimSpace(sID)
			isFirst = false
		} else if receiptRefNum == "" && strings.TrimSpace(rRefNum) != "" {
			receiptRefNum = strings.TrimSpace(rRefNum)
		}

		lines = append(lines, map[string]interface{}{
			"POLINENUM":     pLine,
			"ITEMNUM":       itm,
			"QTY":           qty,
			"RECEIPTREF":    rRef,
			"RECEIPTREFNUM": strings.TrimSpace(rRefNum),
			"MATRECTRANSID": matID,
			"CONDITIONCODE": cCode,
			"TRANSID":       transID,
			"TRANSSEQ":      seq,
			"PONUM":         pNo,
			"SITEID":        strings.TrimSpace(sID),
		})
	}
	_ = rows.Close()

	if isFirst || len(lines) == 0 {
		return nil, nil
	}

	// Cek apakah seluruh line GR/Cancel GR pada transid ini berpasangan +/- di TransDate (sampai menit), PO, & POLineNum yang sama.
	if partnerIDs, cancelled := r.findSameMinuteCancelledPartners(ctx, targetTable, qtyCol, transID, selfCancelRows); cancelled {
		return &ExtractedRecord{
			TransID:            fmt.Sprintf("%d", transID),
			IfaceTbName:        targetTable,
			DocType:            "GRN",
			AssociatedTransIDs: partnerIDs,
			SkipPull:           true,
			LastUpdatedAt:      time.Now(),
		}, nil
	}

	// 2. Jika grnNo ada, kumpulkan seluruh line item dengan nomor GRN dan issuetype yang sama
	if grnNo != "" {
		queryMulti := fmt.Sprintf(`
			SELECT 
				ISNULL(polinenum, 0), 
				ISNULL(itemnum, ''), 
				ISNULL(%s, 0), 
				ISNULL(receiptref, ''), 
				%s,
				ISNULL(matrectransid, 0), 
				%s, 
				transid, 
				transseq, 
				ISNULL(ponum, ''),
				ISNULL(siteid, '')
			FROM %s
			WHERE LTRIM(RTRIM(ISNULL(%s, ''))) = @p1
			  AND UPPER(LTRIM(RTRIM(ISNULL(NULLIF(issuetype, ''), 'RECEIPT')))) = @p2
			ORDER BY polinenum ASC, transseq ASC
		`, qtyCol, receiptRefNumCol, condCodeCol, targetTable, grnCol)

		mRows, mErr := r.DB.QueryContext(ctx, queryMulti, grnNo, issueType)
		if mErr == nil {
			var combinedLines []map[string]interface{}
			seenLines := make(map[string]bool)
			seenPartners := map[int64]bool{transID: true}

			for mRows.Next() {
				var pLine, seq int
				var itm, rRef, rRefNum, cCode, pNo, sID string
				var matID, tID int64
				var qty float64

				if err := mRows.Scan(&pLine, &itm, &qty, &rRef, &rRefNum, &matID, &cCode, &tID, &seq, &pNo, &sID); err == nil {
					if receiptRefNum == "" && strings.TrimSpace(rRefNum) != "" {
						receiptRefNum = strings.TrimSpace(rRefNum)
					}
					key := fmt.Sprintf("%d|%s|%d|%d", pLine, itm, tID, seq)
					if !seenLines[key] {
						seenLines[key] = true
						if tID > 0 && !seenPartners[tID] {
							seenPartners[tID] = true
							associatedTransIDs = append(associatedTransIDs, tID)
						}
						combinedLines = append(combinedLines, map[string]interface{}{
							"POLINENUM":     pLine,
							"ITEMNUM":       itm,
							"QTY":           qty,
							"RECEIPTREF":    rRef,
							"RECEIPTREFNUM": strings.TrimSpace(rRefNum),
							"MATRECTRANSID": matID,
							"CONDITIONCODE": cCode,
							"TRANSID":       tID,
							"TRANSSEQ":      seq,
							"PONUM":         pNo,
							"SITEID":        strings.TrimSpace(sID),
						})
					}
				}
			}
			mRows.Close()

			if len(combinedLines) > 0 {
				lines = combinedLines
			}
		}
	}

	// 3. Jika issuetype/status adalah RETURN / CANCEL GR / VOIDRECEIPT / VOIDRETURN / CANCEL / CAN
	// dan ada receiptref (matrectransid), cari nomor GRN aslinya sebagai cadangan di samping receiptrefnum.
	refBPIGRNNumber := ""
	stUpper := strings.ToUpper(strings.TrimSpace(status))
	isGRNRevOrCancel := issueType == "RETURN" || issueType == "VOIDRETURN" || issueType == "VOIDRECEIPT" ||
		issueType == "CANCEL GR" || issueType == "CANCELGR" || issueType == "CANCEL" || issueType == "CAN" ||
		stUpper == "RETURN" || stUpper == "VOIDRETURN" || stUpper == "VOIDRECEIPT" ||
		stUpper == "CANCEL GR" || stUpper == "CANCELGR" || stUpper == "CANCEL" || stUpper == "CAN"
	if receiptRef != "" && isGRNRevOrCancel {
		var origGRN string
		qOrig := fmt.Sprintf("SELECT TOP 1 ISNULL(%s, '') FROM %s WHERE matrectransid = @p1", grnCol, targetTable)
		if err := r.DB.QueryRowContext(ctx, qOrig, receiptRef).Scan(&origGRN); err == nil && origGRN != "" {
			refBPIGRNNumber = origGRN
		}
	}

	docNo := grnNo
	if docNo == "" {
		docNo = fmt.Sprintf("GRN-%s-%d", poNum, transID)
	}

	dateStr := time.Now().Format("2006-01-02")
	if actDate.Valid {
		dateStr = actDate.Time.Format("2006-01-02")
	}
	transDateStr := time.Now().Format("2006-01-02 15:04:05")
	if trDate.Valid {
		transDateStr = trDate.Time.Format("2006-01-02 15:04:05")
	}

	receiptPayload := map[string]interface{}{
		"BPIGRNUMBER":     grnNo,
		"PACKINGSLIPNUM":  packSlip,
		"ISSUETYPE":       issueType,
		"PONUM":           poNum,
		"ACTUALDATE":      dateStr,
		"TRANSDATE":       transDateStr,
		"STATUS":          status,
		"ACTION":          action,
		"CONDITIONCODE":   condCode,
		"RECEIPTREF":      receiptRef,
		"RECEIPTREFNUM":   receiptRefNum,
		"REF_BPIGRNUMBER": refBPIGRNNumber,
		"SITEID":          headerSiteID,
		"IFACETBNAME":     targetTable,
		"LINES":           lines,
	}

	payloadBytes, _ := json.Marshal(receiptPayload)
	return &ExtractedRecord{
		TransID:            fmt.Sprintf("%d", transID),
		IfaceTbName:        targetTable,
		DocType:            "GRN",
		DocumentNo:         docNo,
		PayloadJSON:        payloadBytes,
		AssociatedTransIDs: associatedTransIDs,
		LastUpdatedAt:      time.Now(),
	}, nil
}

type receiptCancelMatchRow struct {
	TransID   int64
	PONum     string
	POLineNum int
	MinuteKey string
	Qty       float64
}

// matchOpposingSameMinuteReceipts mengecek apakah seluruh baris selfRows berpasangan 1-ke-1
// dengan candidateRows yang memiliki PO, POLineNum, TransDate (YYYY-MM-DD HH:MM) sama dan Qty +/- berlawanan,
// dan memastikan setiap partner TransID yang terpakai seluruh barisnya ikut ter-net-zero-kan.
func matchOpposingSameMinuteReceipts(selfRows []receiptCancelMatchRow, partnerRowsByID map[int64][]receiptCancelMatchRow) ([]int64, bool) {
	if len(selfRows) == 0 || len(partnerRowsByID) == 0 {
		return nil, false
	}
	for _, s := range selfRows {
		if strings.TrimSpace(s.PONum) == "" || s.POLineNum <= 0 || s.MinuteKey == "" || math.Abs(s.Qty) < 1e-6 {
			return nil, false
		}
	}

	type candRef struct {
		transID int64
		idx     int
		row     receiptCancelMatchRow
	}
	var pool []candRef
	for tid, rows := range partnerRowsByID {
		for idx, row := range rows {
			pool = append(pool, candRef{transID: tid, idx: idx, row: row})
		}
	}
	usedPool := make([]bool, len(pool))
	usedPerPartner := make(map[int64]int)

	for _, s := range selfRows {
		matchedIdx := -1
		for i, c := range pool {
			if usedPool[i] {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(c.row.PONum), strings.TrimSpace(s.PONum)) &&
				c.row.POLineNum == s.POLineNum &&
				c.row.MinuteKey == s.MinuteKey &&
				math.Abs(s.Qty+c.row.Qty) < 1e-6 {
				matchedIdx = i
				break
			}
		}
		if matchedIdx < 0 {
			return nil, false
		}
		usedPool[matchedIdx] = true
		usedPerPartner[pool[matchedIdx].transID]++
	}

	var matchedPartners []int64
	for tid, usedCount := range usedPerPartner {
		if usedCount != len(partnerRowsByID[tid]) {
			return nil, false
		}
		matchedPartners = append(matchedPartners, tid)
	}
	return matchedPartners, len(matchedPartners) > 0
}

func (r *SQLServerRepository) findSameMinuteCancelledPartners(ctx context.Context, targetTable, qtyCol string, transID int64, selfRows []receiptCancelMatchRow) ([]int64, bool) {
	if r == nil || r.DB == nil || len(selfRows) == 0 {
		return nil, false
	}
	for _, s := range selfRows {
		if strings.TrimSpace(s.PONum) == "" || s.POLineNum <= 0 || s.MinuteKey == "" || math.Abs(s.Qty) < 1e-6 {
			return nil, false
		}
	}

	candidateTIDs := make(map[int64]bool)
	qCand := fmt.Sprintf(`
		SELECT DISTINCT transid
		FROM %s
		WHERE transid <> @p1
		  AND transdate IS NOT NULL
		  AND LTRIM(RTRIM(ISNULL(ponum, ''))) = @p2
		  AND ISNULL(polinenum, 0) = @p3
		  AND CONVERT(VARCHAR(16), transdate, 120) = @p4
		  AND ABS(ISNULL(%s, 0) + @p5) < 0.0001
	`, targetTable, qtyCol)

	for _, s := range selfRows {
		rows, err := r.DB.QueryContext(ctx, qCand, transID, s.PONum, s.POLineNum, s.MinuteKey, s.Qty)
		if err != nil {
			return nil, false
		}
		for rows.Next() {
			var tid int64
			if err := rows.Scan(&tid); err == nil && tid != 0 {
				candidateTIDs[tid] = true
			}
		}
		_ = rows.Close()
	}
	if len(candidateTIDs) == 0 {
		return nil, false
	}

	partnerRowsByID := make(map[int64][]receiptCancelMatchRow, len(candidateTIDs))
	qPartner := fmt.Sprintf(`
		SELECT LTRIM(RTRIM(ISNULL(ponum, ''))), ISNULL(polinenum, 0),
		       ISNULL(CONVERT(VARCHAR(16), transdate, 120), ''), ISNULL(%s, 0)
		FROM %s
		WHERE transid = @p1
	`, qtyCol, targetTable)

	for tid := range candidateTIDs {
		rows, err := r.DB.QueryContext(ctx, qPartner, tid)
		if err != nil {
			return nil, false
		}
		var list []receiptCancelMatchRow
		for rows.Next() {
			var pr receiptCancelMatchRow
			pr.TransID = tid
			if err := rows.Scan(&pr.PONum, &pr.POLineNum, &pr.MinuteKey, &pr.Qty); err == nil {
				list = append(list, pr)
			}
		}
		_ = rows.Close()
		if len(list) > 0 {
			partnerRowsByID[tid] = list
		}
	}

	return matchOpposingSameMinuteReceipts(selfRows, partnerRowsByID)
}

// Ekstraksi data Vendor / Business Partner Maximo dari tabel axvendor
func (r *SQLServerRepository) extractVendor(ctx context.Context, transID int64, action string) (*ExtractedRecord, error) {
	if r.DB == nil {
		return nil, nil
	}
	query := `
		SELECT 
			ISNULL(bpivendorgroup, ''), 
			ISNULL(company, ''), 
			ISNULL(currencycode, 'IDR'), 
			ISNULL(name, ''), 
			ISNULL(orgid, 'BPI'), 
			transseq
		FROM axvendor
		WHERE transid = @p1
		ORDER BY transseq ASC
	`
	rows, err := r.DB.QueryContext(ctx, query, transID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var bpiVendorGroup, company, currCode, name, orgID string
	var seq int
	found := false

	for rows.Next() {
		var bvg, comp, cCode, nm, org string
		var sq int
		if err := rows.Scan(&bvg, &comp, &cCode, &nm, &org, &sq); err != nil {
			continue
		}
		if !found {
			bpiVendorGroup = bvg
			company = comp
			currCode = cCode
			name = nm
			orgID = org
			seq = sq
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating axvendor rows: %w", err)
	}

	if !found || strings.TrimSpace(company) == "" {
		log.Printf("[DEBUG] extractVendor: tidak ada baris di axvendor dengan transid=%d (periksa kecocokan transid antara mxout_inter_trans dan axvendor)", transID)
		return nil, nil
	}

	if action == "" {
		action = "Add"
	}

	vendorPayload := map[string]interface{}{
		"BPIVENDORGROUP": bpiVendorGroup,
		"COMPANY":        company,
		"CURRENCYCODE":   currCode,
		"NAME":           name,
		"ORGID":          orgID,
		"TRANSID":        fmt.Sprintf("%d", transID),
		"TRANSSEQ":       seq,
		"ACTION":         action,
	}

	payloadBytes, err := json.Marshal(vendorPayload)
	if err != nil {
		return nil, err
	}

	return &ExtractedRecord{
		TransID:       fmt.Sprintf("%d", transID),
		IfaceTbName:   "axvendor",
		DocType:       "AXVENDOR",
		DocumentNo:    company,
		PayloadJSON:   payloadBytes,
		LastUpdatedAt: time.Now(),
	}, nil
}

// ExtractVendorByTransID mengekstrak vendor tertentu berdasarkan transid (bisa dipakai untuk pengujian atau manual ingestion)
func (r *SQLServerRepository) ExtractVendorByTransID(ctx context.Context, transID int64) (*ExtractedRecord, error) {
	return r.extractVendor(ctx, transID, "Add")
}

// extractItem mengekstrak data Item Master / Material dari dbo.axitem
func (r *SQLServerRepository) extractItem(ctx context.Context, transID int64, action string) (*ExtractedRecord, error) {
	// 1. Cek keberadaan tabel dbo.axitem
	var tableExists int
	_ = r.DB.QueryRowContext(ctx, "IF OBJECT_ID('dbo.[axitem]', 'U') IS NOT NULL SELECT 1 ELSE SELECT 0").Scan(&tableExists)
	if tableExists == 0 {
		return r.extractGeneric(ctx, transID, "axitem", action)
	}

	query := `
		SELECT 
			ISNULL(itemnum, ''),
			ISNULL(itemgroupid, ''),
			ISNULL(NULLIF(LTRIM(RTRIM(itemtype)), ''), 'ITEM'),
			ISNULL(NULLIF(LTRIM(RTRIM(stocktype)), ''), 'STOCK'),
			ISNULL(NULLIF(LTRIM(RTRIM(issueunit)), ''), 'PC'),
			ISNULL(NULLIF(LTRIM(RTRIM(orderunit)), ''), 'PC'),
			ISNULL(description, ''),
			ISNULL(status, 'ACTIVE'),
			ISNULL(siteid, ''),
			ISNULL(location, '')
		FROM dbo.axitem
		WHERE transid = @p1
	`
	var itemNum, itemGroupID, itemType, stockType, issueUnit, orderUnit, desc, status, siteID, loc string
	err := r.DB.QueryRowContext(ctx, query, transID).Scan(
		&itemNum, &itemGroupID, &itemType, &stockType, &issueUnit, &orderUnit, &desc, &status, &siteID, &loc,
	)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return r.extractGeneric(ctx, transID, "axitem", action)
	}

	itemNum = strings.TrimSpace(itemNum)
	if itemNum == "" {
		return nil, nil
	}

	rawPayload := map[string]interface{}{
		"ITEMNUM":     itemNum,
		"ITEMGROUPID": strings.TrimSpace(itemGroupID),
		"ITEMTYPE":    strings.TrimSpace(itemType),
		"STOCKTYPE":   strings.TrimSpace(stockType),
		"ISSUEUNIT":   strings.TrimSpace(issueUnit),
		"ORDERUNIT":   strings.TrimSpace(orderUnit),
		"DESCRIPTION": strings.TrimSpace(desc),
		"STATUS":      strings.TrimSpace(status),
		"SITEID":      strings.TrimSpace(siteID),
		"LOCATION":    strings.TrimSpace(loc),
		"TRANSID":     transID,
		"ACTION":      action,
	}

	payloadBytes, _ := json.Marshal(rawPayload)
	return &ExtractedRecord{
		TransID:       fmt.Sprintf("%d", transID),
		IfaceTbName:   "AXITEM",
		DocType:       "ITEM",
		DocumentNo:    fmt.Sprintf("ITEM-%s", itemNum),
		PayloadJSON:   payloadBytes,
		LastUpdatedAt: time.Now(),
	}, nil
}

// ExtractItemByTransID mengekstrak item tertentu berdasarkan transid
func (r *SQLServerRepository) ExtractItemByTransID(ctx context.Context, transID int64) (*ExtractedRecord, error) {
	return r.extractItem(ctx, transID, "Add")
}

// Ekstraksi umum untuk tabel-tabel lainnya (AXITEM, AXUOM, AXVENDOR, AXBUDGET, AXINVISSUE, dll)
func (r *SQLServerRepository) extractGeneric(ctx context.Context, transID int64, tableName, action string) (*ExtractedRecord, error) {
	// Sanitasi nama tabel untuk keamanan query
	cleanTable := strings.ReplaceAll(tableName, ";", "")
	cleanTable = strings.ReplaceAll(cleanTable, "--", "")
	cleanTable = strings.ReplaceAll(cleanTable, " ", "")

	if cleanTable == "" {
		return nil, nil
	}

	// Cek apakah tabel ada di database
	var tableExists int
	checkQuery := fmt.Sprintf("IF OBJECT_ID('dbo.[%s]', 'U') IS NOT NULL SELECT 1 ELSE SELECT 0", cleanTable)
	if err := r.DB.QueryRowContext(ctx, checkQuery).Scan(&tableExists); err != nil || tableExists == 0 {
		return nil, nil
	}

	query := fmt.Sprintf("SELECT * FROM dbo.[%s] WHERE transid = @p1", cleanTable)
	rows, err := r.DB.QueryContext(ctx, query, transID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}

	var results []map[string]interface{}
	for rows.Next() {
		columns := make([]interface{}, len(cols))
		columnPointers := make([]interface{}, len(cols))
		for i := range columns {
			columnPointers[i] = &columns[i]
		}

		if err := rows.Scan(columnPointers...); err != nil {
			continue
		}

		m := make(map[string]interface{})
		for i, colName := range cols {
			val := columns[i]
			if b, ok := val.([]byte); ok {
				m[colName] = string(b)
			} else {
				m[colName] = val
			}
		}
		results = append(results, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating generic table rows: %w", err)
	}

	// JIKA TIDAK ADA DATA DETAIL (results kosong), JANGAN DIKIRIM!
	if len(results) == 0 {
		return nil, nil
	}

	docNo := fmt.Sprintf("%s-%d", cleanTable, transID)
	payload := map[string]interface{}{
		"TABLENAME": cleanTable,
		"TRANSID":   transID,
		"ACTION":    action,
		"DATA":      results,
	}

	payloadBytes, _ := json.Marshal(payload)
	return &ExtractedRecord{
		TransID:       fmt.Sprintf("%d", transID),
		IfaceTbName:   cleanTable,
		DocType:       cleanTable,
		DocumentNo:    docNo,
		PayloadJSON:   payloadBytes,
		LastUpdatedAt: time.Now(),
	}, nil
}

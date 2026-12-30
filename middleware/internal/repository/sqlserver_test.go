package repository

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/joho/godotenv"
	_ "github.com/microsoft/go-mssqldb"
)

func TestExtractDataOnlyValidDetails(t *testing.T) {
	_ = godotenv.Load("../../.env")
	connStr := os.Getenv("SQL_CONN_STRING")
	if connStr == "" {
		t.Skip("SQL_CONN_STRING not set")
	}

	db, err := sql.Open("sqlserver", connStr)
	if err != nil {
		t.Fatalf("db open err: %v", err)
	}
	defer db.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		t.Skipf("SQL Server not reachable: %v", err)
	}

	repo := NewSQLServerRepository(db)

	records, err := repo.ExtractData(ctx, 1)
	if err != nil {
		t.Fatalf("ExtractData error: %v", err)
	}

	t.Logf("Extracted records count: %d", len(records))
	for _, r := range records {
		t.Logf("Doc: %s | Type: %s | TransID: %s", r.DocumentNo, r.DocType, r.TransID)
		t.Logf("Payload: %s", string(r.PayloadJSON))
	}
}

func TestBuildExtractPOQuery_HandlesMissingBPICOA(t *testing.T) {
	colsWithoutBPICOA := map[string]bool{
		"bpibudgetcode": true,
		"bpidepartment": true,
		"siteid":        true,
		"revisionnum":   true,
	}
	q := buildExtractPOQuery(colsWithoutBPICOA)
	if strings.Contains(strings.ToLower(q), "bpicoa") {
		t.Fatalf("query must not reference missing bpicoa column: %s", q)
	}
	if !strings.Contains(q, "ISNULL(bpibudgetcode, '')") || !strings.Contains(q, "ISNULL(bpidepartment, '')") {
		t.Fatalf("query should still select existing optional columns: %s", q)
	}

	colsWithGL := map[string]bool{
		"gldebitacct": true,
	}
	qGL := buildExtractPOQuery(colsWithGL)
	if !strings.Contains(qGL, "ISNULL(gldebitacct, '')") {
		t.Fatalf("expected fallback to gldebitacct when bpicoa is absent: %s", qGL)
	}

	qPR := buildExtractPRQuery(colsWithoutBPICOA)
	if strings.Contains(strings.ToLower(qPR), "bpicoa") {
		t.Fatalf("PR query must not reference missing bpicoa column: %s", qPR)
	}
}

func TestBuildMxoutQueueQuery_AndParseTableFilters(t *testing.T) {
	t.Setenv("PULL_IGNORE_TABLES", " axbudget , AXBUDGETTRANS, axpr , AXBUDGET ")
	t.Setenv("PULL_ONLY_TABLES", " axmxpo , axitem, AXVENDOR, axmxpo ")

	only := ParseOnlyIfaceTables()
	if len(only) != 3 || only[0] != "AXMXPO" || only[1] != "AXITEM" || only[2] != "AXVENDOR" {
		t.Fatalf("unexpected whitelist: %+v", only)
	}

	ignored := ParseIgnoredIfaceTables()
	if len(ignored) != 3 || ignored[0] != "AXBUDGET" || ignored[1] != "AXBUDGETTRANS" || ignored[2] != "AXPR" {
		t.Fatalf("unexpected ignored list: %+v", ignored)
	}

	q1, args1 := buildMxoutQueueQuery(50, 0, only, nil)
	if !strings.Contains(q1, ") IN (@p1, @p2, @p3)") || strings.Contains(q1, "NOT IN") || len(args1) != 3 {
		t.Fatalf("unexpected whitelist query without cursor: q=%s args=%+v", q1, args1)
	}
	if !strings.Contains(q1, "ORDER BY CASE") || !strings.Contains(q1, "transid ASC") {
		t.Fatalf("expected priority CASE and transid ASC ordering: q=%s", q1)
	}

	q2, args2 := buildMxoutQueueQueryWithCursor(50, 2, 999, nil, only, ignored)
	if !strings.Contains(q2, "> @p1") || !strings.Contains(q2, "transid > @p2") || !strings.Contains(q2, ") IN (@p3, @p4, @p5)") || !strings.Contains(q2, "NOT IN (@p6, @p7, @p8)") || len(args2) != 8 {
		t.Fatalf("unexpected combined query with cursor: q=%s args=%+v", q2, args2)
	}
	if args2[0] != 2 || args2[1] != int64(999) {
		t.Fatalf("expected cursor (priority=2, transid=999), got %+v", args2)
	}

	q3, args3 := buildMxoutQueueQueryWithTransIDs(50, 0, []int64{1021477, 1021478, 1021477, -5}, only, ignored)
	if !strings.Contains(q3, "(ax = 0 OR ax IS NULL)") || !strings.Contains(q3, "transid IN (@p1, @p2)") || !strings.Contains(q3, ") IN (@p3, @p4, @p5)") || !strings.Contains(q3, "NOT IN (@p6, @p7, @p8)") || len(args3) != 8 {
		t.Fatalf("unexpected query with transid filter: q=%s args=%+v", q3, args3)
	}
	if args3[0] != int64(1021477) || args3[1] != int64(1021478) {
		t.Fatalf("expected deduplicated positive transids first, got %+v", args3)
	}

	if mxoutIfacePriority("AXVENDOR") >= mxoutIfacePriority("AXMXPO") ||
		mxoutIfacePriority("AXITEM") >= mxoutIfacePriority("AXMXPO") ||
		mxoutIfacePriority("AXMXPO") >= mxoutIfacePriority("AXSERVICERECEIPT") ||
		mxoutIfacePriority("AXRECEIPT") >= mxoutIfacePriority("AXINVISSUE") ||
		mxoutIfacePriority("AXINVTRANS") >= mxoutIfacePriority("AXBUDGET") {
		t.Fatalf("unexpected priority ordering: vendor=%d item=%d po=%d receipt=%d issue=%d trans=%d other=%d",
			mxoutIfacePriority("AXVENDOR"), mxoutIfacePriority("AXITEM"), mxoutIfacePriority("AXMXPO"),
			mxoutIfacePriority("AXSERVICERECEIPT"), mxoutIfacePriority("AXINVISSUE"), mxoutIfacePriority("AXINVTRANS"), mxoutIfacePriority("AXBUDGET"))
	}

	mQuery, mArgs := buildMarkProcessedQuery([]string{"101", "102", "101", ""}, "axservicereceipt")
	if !strings.Contains(mQuery, "transid IN (@p1, @p2)") || !strings.Contains(mQuery, "IN (@p3, @p4)") || len(mArgs) != 4 || mArgs[2] != "AXSERVICERECEIPT" || mArgs[3] != "SERVICERECEIPT" {
		t.Fatalf("unexpected batch mark processed query: q=%s args=%+v", mQuery, mArgs)
	}
}

func TestBuildExtractPOQuery_DownPaymentColumns(t *testing.T) {
	qWithoutDP := buildExtractPOQuery(map[string]bool{"siteid": true})
	if strings.Contains(strings.ToLower(qWithoutDP), "dpreqdate") || strings.Contains(strings.ToLower(qWithoutDP), "dppercent") {
		t.Fatalf("query must not reference missing dppercent/dpreqdate columns: %s", qWithoutDP)
	}
	if !strings.Contains(qWithoutDP, "CAST(NULL AS DATETIME)") {
		t.Fatalf("expected NULL datetime placeholder when dpreqdate is missing: %s", qWithoutDP)
	}

	qWithDP := buildExtractPOQuery(map[string]bool{"dppercent": true, "dpreqdate": true})
	if !strings.Contains(qWithDP, "ISNULL(dppercent, 0)") || !strings.Contains(qWithDP, "dpreqdate") {
		t.Fatalf("expected dppercent and dpreqdate to be selected when present: %s", qWithDP)
	}
}

func TestMatchOpposingSameMinuteReceipts(t *testing.T) {
	self := []receiptCancelMatchRow{
		{TransID: 100, PONum: "4500001234", POLineNum: 1, MinuteKey: "2026-12-09 10:15", Qty: 5},
	}
	partnersOK := map[int64][]receiptCancelMatchRow{
		101: {{TransID: 101, PONum: "4500001234", POLineNum: 1, MinuteKey: "2026-12-09 10:15", Qty: -5}},
	}
	matched, ok := matchOpposingSameMinuteReceipts(self, partnersOK)
	if !ok || len(matched) != 1 || matched[0] != 101 {
		t.Fatalf("expected same-minute +/- pair match, got matched=%v ok=%v", matched, ok)
	}

	// Beda menit -> tidak boleh di-skip
	partnersDiffMin := map[int64][]receiptCancelMatchRow{
		102: {{TransID: 102, PONum: "4500001234", POLineNum: 1, MinuteKey: "2026-12-09 10:16", Qty: -5}},
	}
	if _, ok := matchOpposingSameMinuteReceipts(self, partnersDiffMin); ok {
		t.Fatal("different minute must not cancel out")
	}

	// Partial multi-line partner -> tidak boleh menandai partner
	partnersExtraLine := map[int64][]receiptCancelMatchRow{
		103: {
			{TransID: 103, PONum: "4500001234", POLineNum: 1, MinuteKey: "2026-12-09 10:15", Qty: -5},
			{TransID: 103, PONum: "4500001234", POLineNum: 2, MinuteKey: "2026-12-09 10:15", Qty: -2},
		},
	}
	if _, ok := matchOpposingSameMinuteReceipts(self, partnersExtraLine); ok {
		t.Fatal("partial partner match must not cancel out")
	}
}

func TestBuildInvQueueByTransIDQuery(t *testing.T) {
	qIssue := buildInvQueueByTransIDQuery("axinvissue", map[string]bool{
		"matusetransid": true, "transseq": true, "linecost": true, "currencycode": true, "actualdate": true,
	})
	if !strings.Contains(qIssue, "FROM dbo.axinvissue") || !strings.Contains(qIssue, "WHERE transid = @p1") || !strings.Contains(qIssue, "ISNULL(matusetransid, 0)") {
		t.Fatalf("unexpected axinvissue queue query: %s", qIssue)
	}

	qTransMissing := buildInvQueueByTransIDQuery("axinvtrans", map[string]bool{"itemnum": true})
	if !strings.Contains(qTransMissing, "FROM dbo.axinvtrans") || !strings.Contains(qTransMissing, "CAST(0 AS BIGINT)") || !strings.Contains(qTransMissing, "CAST(NULL AS DATETIME)") {
		t.Fatalf("unexpected axinvtrans fallback query: %s", qTransMissing)
	}
}

func TestPOStatusFilterAndDocType(t *testing.T) {
	for _, st := range []string{"APPR", "CAN", "CLOSE", " can ", "close"} {
		if !shouldProcessPOStatus(st) {
			t.Fatalf("expected status %q to be processed", st)
		}
	}
	for _, st := range []string{"WAPPR", "INPRG", ""} {
		if shouldProcessPOStatus(st) {
			t.Fatalf("expected status %q to be skipped", st)
		}
	}
	if got := resolvePODocType("APPR", 0); got != "PO" {
		t.Fatalf("expected APPR rev=0 -> PO, got %q", got)
	}
	for _, tc := range []struct {
		st  string
		rev int
	}{
		{"CAN", 0}, {"CAN", 1}, {"CLOSE", 0}, {"CLOSE", 1}, {"APPR", 1},
	} {
		if got := resolvePODocType(tc.st, tc.rev); got != "PO_CHANGE" {
			t.Fatalf("expected status=%s rev=%d -> PO_CHANGE, got %q", tc.st, tc.rev, got)
		}
	}
}

func TestParsePullMinDateAndQueueDateFilter(t *testing.T) {
	t.Setenv("PULL_MIN_DATE", "")
	if _, ok := ParsePullMinDate(); ok {
		t.Fatal("empty PULL_MIN_DATE should disable min-date filter")
	}
	t.Setenv("PULL_MIN_DATE", "none")
	if _, ok := ParsePullMinDate(); ok {
		t.Fatal("'none' PULL_MIN_DATE should disable min-date filter")
	}
	t.Setenv("PULL_MIN_DATE", "2026-08-01")
	minDate, ok := ParsePullMinDate()
	if !ok || minDate.Format("2006-01-02") != "2026-08-01" {
		t.Fatalf("expected 2026-08-01, got ok=%v date=%v", ok, minDate)
	}

	if got := buildDateCoalesceExpr("d", map[string]bool{"transdate": true, "actualdate": true}, []string{"transdate", "actualdate"}); got != "COALESCE(d.transdate, d.actualdate)" {
		t.Fatalf("unexpected coalesce expr: %s", got)
	}
	if got := buildDateCoalesceExpr("d", map[string]bool{"orderdate": true}, []string{"orderdate", "transdate"}); got != "d.orderdate" {
		t.Fatalf("unexpected single-col expr: %s", got)
	}

	specs := map[string]mxoutDateTableSpec{
		"AXMXPO":           {tableSQL: "dbo.axmxpo", dateExpr: "d.orderdate"},
		"AXRECEIPT":        {tableSQL: "dbo.axreceipt", dateExpr: "COALESCE(d.transdate, d.actualdate)"},
		"AXSERVICERECEIPT": {tableSQL: "dbo.axservicereceipt", dateExpr: "COALESCE(d.transdate, d.actualdate)"},
	}
	q, args := buildMxoutQueueQueryFull(50, 0, 0, nil, []string{"AXMXPO", "AXVENDOR"}, nil, minDate, specs)
	if !strings.Contains(q, "FROM dbo.axmxpo d WHERE d.transid = mxout_inter_trans.transid AND d.orderdate >= @p3") {
		t.Fatalf("expected AXMXPO EXISTS date filter in query: %s", q)
	}
	if !strings.Contains(q, "ELSE 1 END) = 1") {
		t.Fatalf("expected tables without date columns (e.g. AXVENDOR) to pass via ELSE 1: %s", q)
	}
	if len(args) != 3 || args[2] != minDate {
		t.Fatalf("expected minDate at @p3, got %+v", args)
	}

	qManual, argsManual := buildMxoutQueueQueryFull(50, 0, 0, []int64{1148119}, []string{"AXITEM"}, nil, minDate, map[string]mxoutDateTableSpec{
		"AXITEM": {tableSQL: "dbo.axitem", dateExpr: "d.statusdate"},
	})
	if strings.Contains(qManual, "d.statusdate >=") {
		t.Fatalf("expected manual transid filter to bypass PULL_MIN_DATE, got query: %s", qManual)
	}
	if !strings.Contains(qManual, "transid IN (@p1)") || len(argsManual) != 2 {
		t.Fatalf("expected transid filter without minDate arg, got query=%s args=%+v", qManual, argsManual)
	}
}

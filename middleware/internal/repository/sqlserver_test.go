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

	q2, args2 := buildMxoutQueueQuery(50, 999, only, ignored)
	if !strings.Contains(q2, "transid < @p1") || !strings.Contains(q2, ") IN (@p2, @p3, @p4)") || !strings.Contains(q2, "NOT IN (@p5, @p6, @p7)") || len(args2) != 7 {
		t.Fatalf("unexpected combined query with cursor: q=%s args=%+v", q2, args2)
	}

	q3, args3 := buildMxoutQueueQueryWithTransIDs(50, 0, []int64{1021477, 1021478, 1021477, -5}, only, ignored)
	if !strings.Contains(q3, "(ax = 0 OR ax IS NULL)") || !strings.Contains(q3, "transid IN (@p1, @p2)") || !strings.Contains(q3, ") IN (@p3, @p4, @p5)") || !strings.Contains(q3, "NOT IN (@p6, @p7, @p8)") || len(args3) != 8 {
		t.Fatalf("unexpected query with transid filter: q=%s args=%+v", q3, args3)
	}
	if args3[0] != int64(1021477) || args3[1] != int64(1021478) {
		t.Fatalf("expected deduplicated positive transids first, got %+v", args3)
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

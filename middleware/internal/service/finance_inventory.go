package service

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

// InventoryStagingReader membaca staging Maximo [axinvissue] & [axinvtrans].
type InventoryStagingReader interface {
	ExtractInventoryStaging(ctx context.Context, since time.Time, limit int) ([]repository.InventoryStagingRow, error)
}

type InventorySyncResult struct {
	Fetched int      `json:"fetched"`
	Queued  int      `json:"queued"`
	Skipped int      `json:"skipped"`
	Failed  int      `json:"failed"`
	Errors  []string `json:"errors,omitempty"`
}

func envSet(key, def string) map[string]bool {
	set := map[string]bool{}
	for _, v := range strings.Split(envOr(key, def), ",") {
		if v = strings.ToUpper(strings.TrimSpace(v)); v != "" {
			set[v] = true
		}
	}
	return set
}

// GIInputFromStaging memetakan baris staging ke input determinasi GL (FSD DJ-MM-ENH-ZME003).
// ok=false bila baris tidak diproses (issuetype/transtype di luar filter, RETURN non-NEW conditioncode, atau quantity nol).
func GIInputFromStaging(row repository.InventoryStagingRow) (model.GIOrAdjustmentInput, bool) {
	in, reason := mapInventoryStagingInput(row)
	return in, reason == ""
}

func mapInventoryStagingInput(row repository.InventoryStagingRow) (model.GIOrAdjustmentInput, string) {
	row.ItemNum = strings.TrimSpace(row.ItemNum)
	row.TransType = strings.ToUpper(strings.TrimSpace(row.TransType))
	row.ConditionCode = strings.ToUpper(strings.TrimSpace(row.ConditionCode))
	if row.Quantity == 0 && !(strings.EqualFold(strings.TrimSpace(row.Source), "axinvtrans") && row.TransType == "AVGCSTADJ" && row.LineCost != 0) {
		return model.GIOrAdjustmentInput{}, "quantity is zero"
	}
	if row.ItemNum == "" {
		return model.GIOrAdjustmentInput{}, "itemnum is empty"
	}
	transDateStr := ""
	if !row.TransDate.IsZero() {
		transDateStr = row.TransDate.Format("2006-01-02")
	}
	docDateStr := transDateStr
	if !row.ActualDate.IsZero() {
		docDateStr = row.ActualDate.Format("2006-01-02")
	}
	totalAmt := math.Abs(row.LineCost)
	// Untuk AVGCSTADJ (update price) saat qty=0, pertahankan tanda linecost negatif agar arah S/H Stock Adjustment akurat.
	if row.Quantity == 0 && row.LineCost < 0 {
		totalAmt = row.LineCost
	}
	in := model.GIOrAdjustmentInput{
		ItemNum:      row.ItemNum,
		Quantity:     row.Quantity,
		TotalAmount:  totalAmt,
		Currency:     strings.ToUpper(strings.TrimSpace(row.CurrencyCode)),
		TransDate:    transDateStr,
		DocumentDate: docDateStr,
		PostingDate:  transDateStr,
		Reference2:   truncate(row.SiteID, 10),
	}
	idVal := row.SourceID
	if idVal <= 0 {
		idVal = row.TransID
	}
	id := strconv.FormatInt(idVal, 10)
	switch strings.ToLower(strings.TrimSpace(row.Source)) {
	case "axinvissue":
		if !envSet("FIN_GI_ISSUETYPES", "ISSUE,RETURN")[row.TransType] {
			return in, fmt.Sprintf("issuetype %q is outside FIN_GI_ISSUETYPES", row.TransType)
		}
		in.TransactionType = "GOODS_ISSUE"
		if row.TransType == "RETURN" {
			// FSD: RETURN hanya memakai condition code NEW (bila conditioncode terisi selain NEW -> skip).
			if cc := row.ConditionCode; cc != "" && cc != "NEW" {
				return in, fmt.Sprintf("RETURN conditioncode %q is not NEW", cc)
			}
			in.TransactionType = "GOODS_RETURN"
		}
		in.Reference = "GI-" + id
		in.Reference1 = truncate(row.InvUseNum, 20)
		text := row.Description
		if row.RefWO != "" {
			text = "WO " + row.RefWO + " " + text
		}
		in.ItemText = truncate(strings.TrimSpace(text), 50)
	case "axinvtrans":
		if !envSet("FIN_ADJ_TRANSTYPES", "AVGCSTADJ,RECBALADJ")[row.TransType] {
			return in, fmt.Sprintf("transtype %q is outside FIN_ADJ_TRANSTYPES", row.TransType)
		}
		in.TransactionType = "STOCK_ADJUSTMENT"
		in.Reference = "ADJ-" + id
		in.Reference1 = truncate(row.StoreLoc, 20)
		in.ItemText = truncate("Stock Adj "+row.ItemNum+" "+row.StoreLoc, 50)
	default:
		return in, fmt.Sprintf("unsupported inventory source %q", row.Source)
	}
	return in, ""
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// SyncInventoryJournals menarik GI & Stock Adj dari Maximo lalu mengantrekan Journal Entry SOAP ke SAP.
func (f *FinanceService) SyncInventoryJournals(ctx context.Context, reader InventoryStagingReader, since time.Time, limit int) InventorySyncResult {
	var res InventorySyncResult
	if reader == nil {
		res.Errors = append(res.Errors, "Maximo SQL Server connection is not available")
		return res
	}
	rows, err := reader.ExtractInventoryStaging(ctx, since, limit)
	res.Fetched = len(rows)
	if err != nil {
		res.Errors = append(res.Errors, err.Error())
	}
	inputs := make([]model.GIOrAdjustmentInput, 0, len(rows))
	refs := make([]string, 0, len(rows))
	for _, row := range rows {
		in, ok := GIInputFromStaging(row)
		if !ok {
			res.Skipped++
			continue
		}
		inputs = append(inputs, in)
		refs = append(refs, in.Reference)
	}
	existing, err := f.PGRepo.ExistingDocumentNos(ctx, model.DocTypeJournalGI, refs)
	if err != nil {
		res.Errors = append(res.Errors, "checking existing documents: "+err.Error())
		return res
	}
	for _, in := range inputs {
		if _, outOfScope := f.outOfScopeInventory.Load(in.Reference); existing[in.Reference] || outOfScope {
			res.Skipped++
			continue
		}
		if _, err := f.ProcessGoodsIssueOrAdjustment(ctx, in); err != nil {
			if errors.Is(err, ErrValuationClassOutOfScope) {
				f.outOfScopeInventory.Store(in.Reference, true)
				res.Skipped++
				continue
			}
			res.Failed++
			if len(res.Errors) < 20 {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", in.Reference, err))
			}
			continue
		}
		res.Queued++
	}
	return res
}

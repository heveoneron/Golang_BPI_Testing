package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

// MaximoInvoiceWriter menulis satu dokumen (beberapa baris) ke dbo.mxinvoice dan mengembalikan transid.
// replace = true menghapus data lama untuk invoicenum tersebut sebelum insert data terbaru.
type MaximoInvoiceWriter interface {
	WriteMxInvoiceMessage(ctx context.Context, rows []model.MxInvoiceRow, replace bool) ([]int64, error)
}

// Batas panjang kolom INVOICENUM di dokumen mapping (UPPER 8).
const mxInvoiceNumMaxLen = 8

func toDate(s *string) *time.Time {
	if s == nil || *s == "" {
		return nil
	}
	t, err := time.Parse("2006-01-02", *s)
	if err != nil {
		return nil
	}
	return &t
}

func round2f(v float64) float64 { return math.Round(v*100) / 100 }

func maximoSiteID() string   { return envOr("FIN_MAXIMO_SITEID", "BTNG") }
func maximoLineType() string { return envOr("FIN_MAXIMO_LINETYPE", "SERVICE") }

func mapProfitCenterToSiteID(pc string) string {
	switch strings.ToUpper(strings.TrimSpace(pc)) {
	case "1000":
		return "JKT"
	case "2000":
		return "BTNG"
	default:
		return strings.TrimSpace(pc)
	}
}

// determineMxLineType menentukan LINETYPE Maximo dari kode Product/Material:
// prefix 91- ke bawah -> ITEM, 92- ke atas -> SERVICE (kosong -> fallback SERVICE).
func determineMxLineType(product string) string {
	p := strings.TrimSpace(product)
	if p == "" {
		return maximoLineType()
	}
	head := p
	if idx := strings.Index(p, "-"); idx > 0 {
		head = p[:idx]
	}
	if n, err := strconv.Atoi(head); err == nil {
		if n <= 91 {
			return "ITEM"
		}
		return "SERVICE"
	}
	return maximoLineType()
}

// glExtra adalah field GLAccountLineItem yang tidak punya kolom sendiri di sap_gl_line_items dan dibaca dari raw.
type glExtra struct {
	LineNo         string
	AmountGlobal   float64
	GlobalCurrency string
	Quantity       float64
	Product        string
	PurchasingDoc  string
	PurchasingItem string
	Assignment     string
	WHTCode        string
}

func glExtras(it model.GLLineItem) glExtra {
	var m map[string]interface{}
	_ = json.Unmarshal(it.Raw, &m)
	line := str(m, "AccountingDocumentItem")
	if line == "" {
		line = it.LedgerGLLineItem
	}
	if t := strings.TrimLeft(line, "0"); t != "" {
		line = t
	}
	amount := parseODataNumber(m["AmountInGlobalCurrency"])
	if _, ok := m["AmountInGlobalCurrency"]; !ok {
		amount = it.AmountInCompanyCodeCurrency
	}
	return glExtra{
		LineNo:         line,
		AmountGlobal:   amount,
		GlobalCurrency: str(m, "GlobalCurrency"),
		Quantity:       math.Abs(parseODataNumber(m["Quantity"])),
		Product:        str(m, "Product", "Material"),
		PurchasingDoc:  str(m, "PurchasingDocument"),
		PurchasingItem: strings.TrimLeft(str(m, "PurchasingDocumentItem"), "0"),
		Assignment:     str(m, "AssignmentReference"),
		WHTCode:        str(m, "WithholdingTaxCode", "WithholdingTaxType"),
	}
}

func glHasGlobalAmount(it model.GLLineItem) bool {
	var m map[string]interface{}
	_ = json.Unmarshal(it.Raw, &m)
	_, ok := m["AmountInGlobalCurrency"]
	return ok
}

// BuildMxInvoiceFromGL membentuk SATU baris mxinvoice dari satu dokumen akuntansi SAP (GLAccountLineItem),
// mengikuti dokumen BPI_MAPPING_API_MAXIMO_to_SAP (FinanceModule):
//   - INVOICE (sheet Invoice, RE/KR): vendor, nilai, teks, assignment & GL diambil dari baris supplier (AP);
//     ITEMNUM, quantity & PO dari baris tanpa supplier.
//   - JOURNAL (sheet GJ, SA): LINECOST = jumlah nilai baris yang punya cost center, quantity 1.
//
// Nilai memakai Amount in Global Currency; SITEID = Profit Center; BUDGETNUM = Cost Center + tahun posting;
// COSTLINENUM = nomor dokumen SAP; TRANSSEQ = 0.
func BuildMxInvoiceFromGL(sourceType string, items []model.GLLineItem) (model.MaximoExportMessage, error) {
	if len(items) == 0 {
		return model.MaximoExportMessage{}, fmt.Errorf("document has no line items")
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].LedgerGLLineItem < items[j].LedgerGLLineItem })
	first := items[0]
	msg := model.MaximoExportMessage{SourceType: sourceType,
		SourceKey: first.CompanyCode + "/" + first.FiscalYear + "/" + first.AccountingDocument}
	extras := make([]glExtra, len(items))
	for i := range items {
		extras[i] = glExtras(items[i])
		if !glHasGlobalAmount(items[i]) {
			msg.Warnings = append(msg.Warnings, fmt.Sprintf("line %s has no AmountInGlobalCurrency; using company code currency amount", extras[i].LineNo))
		}
	}

	postDate := toDate(first.PostingDate)
	docDate := toDate(first.DocumentDate)
	if docDate == nil {
		docDate = postDate
	}
	year := first.FiscalYear
	if first.PostingDate != nil && len(*first.PostingDate) >= 4 {
		year = (*first.PostingDate)[:4]
	}
	site, costCenter, currency := "", "", ""
	for i, it := range items {
		if site == "" && strings.TrimSpace(it.ProfitCenter) != "" {
			site = mapProfitCenterToSiteID(it.ProfitCenter)
		}
		if costCenter == "" {
			costCenter = it.CostCenter
		}
		if currency == "" {
			currency = extras[i].GlobalCurrency
		}
	}
	if site == "" {
		site = maximoSiteID()
		msg.Warnings = append(msg.Warnings, "document has no profit center; SITEID uses FIN_MAXIMO_SITEID")
	}
	if currency == "" {
		currency = envOr("FIN_MAXIMO_GLOBAL_CURRENCY", "USD")
	}
	budgetNum := ""
	if year != "" {
		budgetNum = "BC" + year
	}

	row := model.MxInvoiceRow{
		CurrencyCode: currency, GLPostDate: postDate, InvoiceDate: docDate, InvoiceNum: first.AccountingDocument,
		Paid: 0, PaidDate: postDate, SiteID: site, Status: "POSTED", BudgetCode: costCenter, BudgetNum: budgetNum,
		LineType: maximoLineType(), POSiteID: site, CostLineNum: first.AccountingDocument, TransSeq: 0,
	}

	switch sourceType {
	case repository.MaximoSourceInvoice:
		// Cari baris AP (Hutang Dagang / Supplier).
		// Baris AP adalah baris dengan Supplier terisi dan bernilai kredit "H" atau akun AP/recon (211...) atau tanpa cost center.
		ap := -1
		for i, it := range items {
			if strings.TrimSpace(it.Supplier) != "" {
				if it.DebitCreditCode == "H" || strings.HasPrefix(it.GLAccount, "211") || it.CostCenter == "" {
					ap = i
					break
				}
			}
		}
		if ap < 0 {
			// Fallback: ambil baris pertama dengan supplier terisi
			for i, it := range items {
				if strings.TrimSpace(it.Supplier) != "" {
					ap = i
					break
				}
			}
		}
		if ap < 0 {
			return msg, fmt.Errorf("invoice %s has no supplier line", msg.SourceKey)
		}

		apItem, apX := items[ap], extras[ap]
		row.InvoiceType = "INVOICE"
		row.Vendor = strings.Trim(apItem.Supplier, "\"")
		row.InvoiceLineNum, _ = strconv.Atoi(apX.LineNo)
		if row.InvoiceLineNum <= 0 {
			row.InvoiceLineNum = 1
		}
		row.LineCost = round2f(math.Abs(apX.AmountGlobal))
		row.InvoiceDesc, row.ItemDesc = apItem.DocumentItemText, apItem.DocumentItemText
		row.BPIGRNNumber = apX.Assignment
		row.GLDebitAcct = apItem.GLAccount
		row.InvoiceQty = 0

		// Ambil data item (ITEMNUM dari Product, PO, Quantity, WHT, BudgetCode) dari baris selain AP:
		for i, it := range items {
			x := extras[i]
			if row.TaxCode2 == "" {
				row.TaxCode2 = x.WHTCode
			}
			if i == ap {
				continue // Lewati baris AP
			}
			if row.ItemNum == "" && x.Product != "" {
				row.ItemNum = x.Product
			}
			if row.PONum == "" && x.PurchasingDoc != "" {
				row.PONum = x.PurchasingDoc
				if n, err := strconv.Atoi(x.PurchasingItem); err == nil {
					row.POLineNum = &n
				}
			}
			if row.InvoiceQty == 0 && x.Quantity > 0 {
				row.InvoiceQty = x.Quantity
			}
			if row.BudgetCode == "" && it.CostCenter != "" {
				row.BudgetCode = it.CostCenter
			}
		}
		if row.ItemNum == "" {
			row.ItemNum = apX.Product
		}
		row.LineType = determineMxLineType(row.ItemNum)
		if row.InvoiceQty <= 0 {
			row.InvoiceQty = 1
		}
		row.UnitCost = round2f(row.LineCost / row.InvoiceQty)
		if len(row.InvoiceNum) > mxInvoiceNumMaxLen {
			msg.Warnings = append(msg.Warnings, fmt.Sprintf("INVOICENUM %s is longer than %d characters (mapping limit)", row.InvoiceNum, mxInvoiceNumMaxLen))
		}
		msg.Rows = []model.MxInvoiceRow{row}
		return msg, nil
	case repository.MaximoSourceJournal:
		// Saring baris detail jurnal sesuai aturan mapping:
		// "IF Cost center not blank then post data to maximo table invoice type journal"
		var journalIndices []int
		for i, it := range items {
			if strings.TrimSpace(it.CostCenter) != "" {
				journalIndices = append(journalIndices, i)
			}
		}
		if len(journalIndices) == 0 {
			return msg, fmt.Errorf("journal %s has no cost center line", msg.SourceKey)
		}

		for lineIdx, i := range journalIndices {
			it := items[i]
			x := extras[i]
			r := row // salin atribut umum dokumen
			r.InvoiceType = "JOURNAL"
			r.Vendor = "VND-JOURNAL"
			r.ItemNum = "" // ITEMNUM = NULL untuk Journal (GJ)
			lineNo, convErr := strconv.Atoi(x.LineNo)
			if convErr != nil || lineNo <= 0 {
				lineNo = lineIdx + 1
			}
			r.InvoiceLineNum = lineNo
			r.InvoiceQty = 1
			r.LineType = determineMxLineType(x.Product)
			r.GLDebitAcct = it.GLAccount
			r.BudgetCode = it.CostCenter
			if it.ProfitCenter != "" {
				converted := mapProfitCenterToSiteID(it.ProfitCenter)
				r.SiteID = converted
				r.POSiteID = converted
			}
			if it.DocumentItemText != "" {
				r.InvoiceDesc = it.DocumentItemText
				r.ItemDesc = it.DocumentItemText
			}
			r.LineCost = round2f(math.Abs(x.AmountGlobal))
			r.UnitCost = r.LineCost
			if len(r.InvoiceNum) > mxInvoiceNumMaxLen {
				msg.Warnings = append(msg.Warnings, fmt.Sprintf("INVOICENUM %s is longer than %d characters (mapping limit)", r.InvoiceNum, mxInvoiceNumMaxLen))
			}
			msg.Rows = append(msg.Rows, r)
		}
		return msg, nil
	default:
		return msg, fmt.Errorf("unknown source type %q", sourceType)
	}
}

// MaximoExportOptions mengatur proses tulis ke Maximo.
type MaximoExportOptions struct {
	DryRun     bool     `json:"dry_run"`
	Limit      int      `json:"limit"`
	Types      []string `json:"types"`
	DocKeys    []string `json:"doc_keys,omitempty"`    // e.g. ["1000/2026/5100000007", "1000/2026/100000001"]
	DocNumbers []string `json:"doc_numbers,omitempty"` // e.g. ["5100000007", "100000001"]
	Replace    bool     `json:"replace,omitempty"`     // true jika kirim ulang (replace baris lama di Maximo & tambah detail terbaru)
}

// MaximoExportResult meringkas satu proses tulis ke Maximo.
type MaximoExportResult struct {
	DryRun   bool                        `json:"dry_run"`
	Exported int                         `json:"exported"`
	Failed   int                         `json:"failed"`
	Messages []model.MaximoExportMessage `json:"messages"`
	Errors   []string                    `json:"errors,omitempty"`
}

func wantType(types []string, t string) bool {
	if len(types) == 0 {
		return true
	}
	for _, x := range types {
		if strings.EqualFold(x, t) {
			return true
		}
	}
	return false
}

// ExportToMaximo membentuk baris mxinvoice dari dokumen GL SAP (invoice RE/KR, termasuk reimbursement
// RICEF 7 yang sudah terposting, dan jurnal SA) yang belum ditulis, lalu (kecuali DryRun) menulisnya ke
// Maximo dan mencatat hasilnya. Dokumen yang gagal dicatat FAILED dan dicoba lagi pada proses berikutnya.
func (f *FinanceService) ExportToMaximo(ctx context.Context, o MaximoExportOptions) (*MaximoExportResult, error) {
	if !o.DryRun && f.MaximoWriter == nil {
		return nil, newValidation("Maximo SQL Server is not configured; use dry_run to preview")
	}
	res := &MaximoExportResult{DryRun: o.DryRun}
	var msgs []model.MaximoExportMessage

	for _, src := range []struct{ sourceType, category string }{
		{repository.MaximoSourceInvoice, "invoice"},
		{repository.MaximoSourceJournal, "journal"},
	} {
		if !wantType(o.Types, src.sourceType) {
			continue
		}
		filterKeys := append([]string{}, o.DocKeys...)
		filterKeys = append(filterKeys, o.DocNumbers...)
		docTypes := f.GLDocTypes(ctx, src.category, "export")
		if len(docTypes) == 0 {
			// Daftar kosong berarti "semua tipe" di repository; kategori tanpa tipe ekspor dilewati.
			continue
		}
		order, docs, err := f.PGRepo.ListGLDocumentsForExport(ctx, src.sourceType, docTypes, o.Limit, o.Replace, filterKeys...)
		if err != nil {
			return nil, err
		}
		for _, k := range order {
			msg, err := BuildMxInvoiceFromGL(src.sourceType, docs[k])
			if err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", k, err))
				continue
			}
			msgs = append(msgs, msg)
		}
	}

	if len(msgs) == 0 && (len(o.DocKeys) > 0 || len(o.DocNumbers) > 0) {
		res.Errors = append(res.Errors, "The selected documents were already sent to Maximo (EXPORTED) or do not meet the export rules. Use Resend to update them.")
		return res, nil
	}

	for _, msg := range msgs {
		if o.DryRun {
			res.Messages = append(res.Messages, msg)
			continue
		}

		// Double check: lewati jika dokumen sudah tercatat EXPORTED dan BUKAN mode replace
		exportRec, _ := f.PGRepo.GetMaximoExport(ctx, msg.SourceType, msg.SourceKey)
		if !o.Replace && exportRec != nil && exportRec.Status == "EXPORTED" {
			res.Errors = append(res.Errors, fmt.Sprintf("%s %s: already sent to Maximo on %s; skipped to avoid duplicates (use Resend to replace)", msg.SourceType, msg.SourceKey, exportRec.UpdatedAt.Format("2006-01-02 15:04:05")))
			continue
		}

		ids, err := f.MaximoWriter.WriteMxInvoiceMessage(ctx, msg.Rows, o.Replace)
		rec := model.MaximoExport{SourceType: msg.SourceType, SourceKey: msg.SourceKey, LineCount: len(msg.Rows)}
		if err != nil {
			rec.Status, rec.Error = "FAILED", err.Error()
			res.Failed++
			res.Errors = append(res.Errors, fmt.Sprintf("%s %s: %v", msg.SourceType, msg.SourceKey, err))
		} else {
			strIDs := make([]string, len(ids))
			for i, id := range ids {
				strIDs[i] = strconv.FormatInt(id, 10)
				msg.Rows[i].TransID = id
			}
			rec.Status, rec.TransIDs = "EXPORTED", strings.Join(strIDs, ",")
			res.Exported++
			actionWord := "written"
			if o.Replace {
				actionWord = "replaced"
			}
			_ = f.PGRepo.InsertIntegrationLog(ctx, "MXINV-"+msg.SourceKey, "SAP GROW", "MAXIMO", "MX_"+msg.SourceType, msg.SourceKey, "SUCCESS", "",
				fmt.Sprintf("%d row(s) %s to dbo.mxinvoice (transid %s)", len(ids), actionWord, rec.TransIDs))
		}
		if err := f.PGRepo.RecordMaximoExport(ctx, rec); err != nil {
			return nil, err
		}
		res.Messages = append(res.Messages, msg)
	}
	return res, nil
}

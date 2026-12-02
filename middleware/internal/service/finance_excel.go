package service

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

// maxUploadRows membatasi ukuran satu file upload.
const maxUploadRows = 5000

// ===================== Pembaca XLSX minimal (tanpa dependensi eksternal) =====================

type xlsxSST struct {
	Items []struct {
		T string `xml:"t"`
		R []struct {
			T string `xml:"t"`
		} `xml:"r"`
	} `xml:"si"`
}

type xlsxSheet struct {
	Rows []struct {
		R     int `xml:"r,attr"`
		Cells []struct {
			Ref string `xml:"r,attr"`
			T   string `xml:"t,attr"`
			V   string `xml:"v"`
			IS  struct {
				T string `xml:"t"`
				R []struct {
					T string `xml:"t"`
				} `xml:"r"`
			} `xml:"is"`
		} `xml:"c"`
	} `xml:"sheetData>row"`
}

type xlsxWorkbook struct {
	Sheets []struct {
		RID string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
	} `xml:"sheets>sheet"`
}

type xlsxRels struct {
	Rels []struct {
		ID     string `xml:"Id,attr"`
		Target string `xml:"Target,attr"`
	} `xml:"Relationship"`
}

func readZipFile(files map[string]*zip.File, name string) ([]byte, error) {
	f, ok := files[name]
	if !ok {
		return nil, fmt.Errorf("bagian %s tidak ada di file xlsx", name)
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, 64<<20))
}

// columnIndex mengubah referensi sel (mis. "AB12") menjadi indeks kolom berbasis 0.
func columnIndex(ref string) int {
	idx := 0
	for _, c := range ref {
		if c >= 'A' && c <= 'Z' {
			idx = idx*26 + int(c-'A'+1)
		} else if c >= 'a' && c <= 'z' {
			idx = idx*26 + int(c-'a'+1)
		} else {
			break
		}
	}
	return idx - 1
}

// readXLSX membaca sheet pertama sebagai baris string. Nilai numerik dikembalikan apa adanya
// (tanggal Excel tetap berupa nomor seri dan diolah oleh parseFlexibleDate).
func readXLSX(data []byte) ([][]string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, fmt.Errorf("file bukan xlsx yang valid: %w", err)
	}
	files := map[string]*zip.File{}
	for _, f := range zr.File {
		files[f.Name] = f
	}

	var shared []string
	if b, err := readZipFile(files, "xl/sharedStrings.xml"); err == nil {
		var sst xlsxSST
		if err := xml.Unmarshal(b, &sst); err != nil {
			return nil, fmt.Errorf("sharedStrings tidak valid: %w", err)
		}
		for _, si := range sst.Items {
			s := si.T
			for _, r := range si.R {
				s += r.T
			}
			shared = append(shared, s)
		}
	}

	sheetPath := "xl/worksheets/sheet1.xml"
	if wb, err := readZipFile(files, "xl/workbook.xml"); err == nil {
		var w xlsxWorkbook
		if xml.Unmarshal(wb, &w) == nil && len(w.Sheets) > 0 {
			if rb, err := readZipFile(files, "xl/_rels/workbook.xml.rels"); err == nil {
				var rels xlsxRels
				if xml.Unmarshal(rb, &rels) == nil {
					for _, rel := range rels.Rels {
						if rel.ID == w.Sheets[0].RID {
							t := strings.TrimPrefix(rel.Target, "/")
							if !strings.HasPrefix(t, "xl/") {
								t = path.Join("xl", t)
							}
							sheetPath = t
						}
					}
				}
			}
		}
	}

	sb, err := readZipFile(files, sheetPath)
	if err != nil {
		return nil, err
	}
	var sheet xlsxSheet
	if err := xml.Unmarshal(sb, &sheet); err != nil {
		return nil, fmt.Errorf("sheet tidak valid: %w", err)
	}

	var rows [][]string
	for _, r := range sheet.Rows {
		var row []string
		for i, c := range r.Cells {
			col := i
			if c.Ref != "" {
				col = columnIndex(c.Ref)
			}
			if col < 0 {
				continue
			}
			for len(row) <= col {
				row = append(row, "")
			}
			val := c.V
			switch c.T {
			case "s":
				if n, err := strconv.Atoi(strings.TrimSpace(c.V)); err == nil && n >= 0 && n < len(shared) {
					val = shared[n]
				}
			case "inlineStr":
				val = c.IS.T
				for _, rr := range c.IS.R {
					val += rr.T
				}
			case "b":
				if c.V == "1" {
					val = "TRUE"
				} else {
					val = "FALSE"
				}
			}
			row[col] = strings.TrimSpace(val)
		}
		// Sisipkan baris kosong agar nomor baris tetap sesuai dengan Excel.
		for r.R > 0 && len(rows) < r.R-1 {
			rows = append(rows, nil)
		}
		rows = append(rows, row)
		if len(rows) > maxUploadRows+1 {
			return nil, fmt.Errorf("file melebihi batas %d baris", maxUploadRows)
		}
	}
	return rows, nil
}

func readCSV(data []byte) ([][]string, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	firstLine := string(data)
	if i := strings.IndexAny(firstLine, "\r\n"); i >= 0 {
		firstLine = firstLine[:i]
	}
	r := csv.NewReader(bytes.NewReader(data))
	if strings.Count(firstLine, ";") > strings.Count(firstLine, ",") {
		r.Comma = ';'
	}
	r.FieldsPerRecord = -1
	r.TrimLeadingSpace = true
	rows, err := r.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("CSV tidak valid: %w", err)
	}
	if len(rows) > maxUploadRows+1 {
		return nil, fmt.Errorf("file melebihi batas %d baris", maxUploadRows)
	}
	return rows, nil
}

// ===================== Konversi nilai =====================

// parseFlexibleDate menerima YYYY-MM-DD, DD/MM/YYYY, DD-MM-YYYY, atau nomor seri tanggal Excel.
func parseFlexibleDate(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	for _, layout := range []string{"2006-01-02", "02/01/2006", "2/1/2006", "02-01-2006", "2006/01/02", "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.Format("2006-01-02"), true
		}
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil && f > 20000 && f < 80000 {
		base := time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)
		return base.AddDate(0, 0, int(f)).Format("2006-01-02"), true
	}
	return "", false
}

// parseAmount menerima 1500000, 1500000.50, 1.500.000,50, 1,500,000.50.
func parseAmount(s string) (float64, bool) {
	s = strings.TrimSpace(strings.ReplaceAll(s, " ", ""))
	s = strings.TrimPrefix(strings.TrimPrefix(s, "Rp"), "IDR")
	if s == "" {
		return 0, false
	}
	lastDot, lastComma := strings.LastIndex(s, "."), strings.LastIndex(s, ",")
	switch {
	case lastDot >= 0 && lastComma >= 0:
		if lastComma > lastDot { // 1.500.000,50
			s = strings.ReplaceAll(s, ".", "")
			s = strings.Replace(s, ",", ".", 1)
		} else { // 1,500,000.50
			s = strings.ReplaceAll(s, ",", "")
		}
	case lastComma >= 0:
		if len(s)-lastComma-1 <= 2 && strings.Count(s, ",") == 1 { // 1500000,50
			s = strings.Replace(s, ",", ".", 1)
		} else { // 1,500,000
			s = strings.ReplaceAll(s, ",", "")
		}
	case lastDot >= 0 && strings.Count(s, ".") > 1: // 1.500.000
		s = strings.ReplaceAll(s, ".", "")
	case lastDot >= 0 && len(s)-lastDot-1 == 3: // 500.000 (ribuan format Indonesia), bukan 500,000 desimal
		s = strings.ReplaceAll(s, ".", "")
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func normalizeHeader(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	return strings.NewReplacer(" ", "", "_", "", "-", "", ".", "").Replace(h)
}

// ===================== RICEF 7: parsing & validasi =====================

// GLAccount tidak wajib bila file memakai kolom nama kebijakan (GL ditentukan oleh mapping).
var invoiceRequiredColumns = []string{"invoiceref", "documentdate", "postingdate", "invoicingparty", "grossamount", "amount"}

// Alias header kolom nama kebijakan & status CIP (setelah normalizeHeader).
var policyHeaderAliases = []string{"policyname", "reimpolicename", "reimbursepolicy", "reimbursementpolicy", "policy"}
var cipHeaderAliases = []string{"cip", "cipflag", "cipnoncip", "comment(cip/noncip)"}

// readTable membaca .xlsx / .csv menjadi baris string.
func readTable(fileName string, data []byte) ([][]string, error) {
	switch strings.ToLower(path.Ext(fileName)) {
	case ".xlsx":
		return readXLSX(data)
	case ".csv":
		return readCSV(data)
	case ".xls":
		return readLegacyXLS(data)
	}
	return nil, fmt.Errorf("format file harus .xlsx, .xls (ekspor Talenta) atau .csv")
}

// headerIndex mencari baris header pertama yang tidak kosong dan memetakan nama kolom ternormalisasi.
func headerIndex(table [][]string) (int, map[string]int) {
	for i, r := range table {
		if strings.TrimSpace(strings.Join(r, "")) != "" {
			idx := map[string]int{}
			for c, h := range r {
				idx[normalizeHeader(h)] = c
			}
			return i, idx
		}
	}
	return -1, nil
}

func firstColumn(colIdx map[string]int, aliases []string) string {
	for _, a := range aliases {
		if _, ok := colIdx[a]; ok {
			return a
		}
	}
	return ""
}

// ParseSupplierInvoiceFile membaca file .xlsx / .csv menjadi baris supplier invoice beserta error per baris.
func ParseSupplierInvoiceFile(fileName string, data []byte) ([]model.SupplierInvoiceRow, []model.UploadRowError, error) {
	table, err := readTable(fileName, data)
	if err != nil {
		return nil, nil, newValidation(err.Error())
	}
	if normalized, ok := NormalizeTalentaTable(table, time.Now()); ok {
		table = normalized
	}
	headerRow, colIdx := headerIndex(table)
	if headerRow < 0 {
		return nil, nil, newValidation("file kosong")
	}
	var missing []string
	for _, c := range invoiceRequiredColumns {
		if _, ok := colIdx[c]; !ok {
			missing = append(missing, c)
		}
	}
	policyCol := firstColumn(colIdx, policyHeaderAliases)
	cipCol := firstColumn(colIdx, cipHeaderAliases)
	if _, ok := colIdx["glaccount"]; !ok && policyCol == "" {
		missing = append(missing, "glaccount atau policyname")
	}
	if len(missing) > 0 {
		return nil, nil, newValidation("kolom wajib tidak ditemukan: " + strings.Join(missing, ", "))
	}

	get := func(r []string, col string) string {
		if i, ok := colIdx[col]; ok && i < len(r) {
			return strings.TrimSpace(r[i])
		}
		return ""
	}

	var rows []model.SupplierInvoiceRow
	var rowErrs []model.UploadRowError
	for i := headerRow + 1; i < len(table); i++ {
		r := table[i]
		if strings.TrimSpace(strings.Join(r, "")) == "" {
			continue
		}
		rowNo := i + 1
		addErr := func(field, msg string) {
			rowErrs = append(rowErrs, model.UploadRowError{Row: rowNo, Field: field, Message: msg})
		}
		row := model.SupplierInvoiceRow{
			RowNumber:      rowNo,
			InvoiceRef:     get(r, "invoiceref"),
			CompanyCode:    get(r, "companycode"),
			InvoicingParty: get(r, "invoicingparty"),
			Currency:       strings.ToUpper(get(r, "currency")),
			HeaderText:     get(r, "headertext"),
			DocType:        strings.ToUpper(get(r, "doctype")),
			GLAccount:      get(r, "glaccount"),
			CostCenter:     get(r, "costcenter"),
			TaxCode:        strings.ToUpper(get(r, "taxcode")),
			ItemText:       get(r, "itemtext"),
		}
		if row.CompanyCode == "" {
			row.CompanyCode = DefaultCompanyCode()
		}
		if row.Currency == "" {
			row.Currency = "IDR"
		}
		if policyCol != "" {
			row.PolicyName = get(r, policyCol)
		}
		if cipCol != "" {
			if raw := get(r, cipCol); raw != "" {
				if flag, ok := model.NormalizeCIPFlag(raw); ok {
					row.CIPFlag = flag
				} else {
					addErr("CIP", "harus CIP atau Non CIP")
				}
			}
		}
		row.AssignmentRef = get(r, "assignmentref")
		if row.AssignmentRef == "" {
			row.AssignmentRef = get(r, "assignmentreference")
		}
		row.PaymentTerms = strings.ToUpper(get(r, "paymentterms"))
		row.DocCategory = strings.ToUpper(get(r, "doccategory"))
		row.EmployeeID = get(r, "employeeid")
		row.EmployeeName = firstNonEmpty(get(r, "employeename"), get(r, "fullname"))
		if row.TaxCode == "" {
			row.TaxCode = envOr("FIN_INVOICE_DEFAULT_TAX_CODE", "V0")
		}
		if row.InvoiceRef == "" {
			addErr("InvoiceRef", "wajib diisi")
		} else if len(row.InvoiceRef) > 16 {
			addErr("InvoiceRef", "maksimal 16 karakter (batas SupplierInvoiceIDByInvcgParty)")
		}
		if row.InvoicingParty == "" {
			addErr("InvoicingParty", "wajib diisi")
		}
		if row.GLAccount == "" && row.PolicyName == "" {
			addErr("GLAccount", "wajib diisi bila PolicyName kosong")
		}
		if d, ok := parseFlexibleDate(get(r, "documentdate")); ok {
			row.DocumentDate = d
		} else {
			addErr("DocumentDate", "tanggal tidak valid")
		}
		if d, ok := parseFlexibleDate(get(r, "postingdate")); ok {
			row.PostingDate = d
		} else {
			addErr("PostingDate", "tanggal tidak valid")
		}
		if v, ok := parseAmount(get(r, "grossamount")); ok && v > 0 {
			row.GrossAmount = round2(v)
		} else {
			addErr("GrossAmount", "harus angka lebih dari 0")
		}
		if v, ok := parseAmount(get(r, "amount")); ok && v > 0 {
			row.Amount = round2(v)
		} else {
			addErr("Amount", "harus angka lebih dari 0")
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil, nil, newValidation("tidak ada baris data di bawah header")
	}
	return rows, rowErrs, nil
}

// GLLookup mencari GL & budget code dari kebijakan + CIP; VendorCIPLookup mencari status CIP vendor.
type GLLookup func(policyName, cipFlag string) (gl, budgetCode string, found bool, err error)
type VendorCIPLookup func(vendorCode string) (cipFlag string, found bool, err error)

// ResolveReimbursementGL mengisi GLAccount & BudgetCode untuk baris yang memakai PolicyName.
// Status CIP diambil dari kolom CIP, atau dari mapping vendor karyawan (InvoicingParty).
// Baris yang sudah berisi GLAccount dibiarkan (GL eksplisit diutamakan).
func ResolveReimbursementGL(rows []model.SupplierInvoiceRow, glLookup GLLookup, cipLookup VendorCIPLookup) ([]model.UploadRowError, error) {
	var errs []model.UploadRowError
	cipCache := map[string]string{}
	for i := range rows {
		r := &rows[i]
		if r.PolicyName == "" || r.GLAccount != "" {
			continue
		}
		flag := r.CIPFlag
		if flag == "" {
			if cached, ok := cipCache[r.InvoicingParty]; ok {
				flag = cached
			} else {
				f, found, err := cipLookup(r.InvoicingParty)
				if err != nil {
					return nil, err
				}
				if found {
					flag = f
				}
				cipCache[r.InvoicingParty] = flag
			}
		}
		if flag == "" {
			errs = append(errs, model.UploadRowError{Row: r.RowNumber, Field: "InvoicingParty",
				Message: fmt.Sprintf("vendor karyawan %s belum terdaftar CIP/Non CIP; isi kolom CIP atau daftarkan di mapping vendor karyawan", r.InvoicingParty)})
			continue
		}
		r.CIPFlag = flag
		gl, bc, found, err := glLookup(r.PolicyName, flag)
		if err != nil {
			return nil, err
		}
		if !found {
			errs = append(errs, model.UploadRowError{Row: r.RowNumber, Field: "PolicyName",
				Message: fmt.Sprintf("kebijakan %q (%s) tidak ada di mapping GL reimbursement", r.PolicyName, flag)})
			continue
		}
		r.GLAccount, r.BudgetCode = gl, bc
		if r.CostCenter == "" {
			// Kolom "Budget Code / Cost Center" di mapping reimbursement dipakai sebagai Cost Center SAP.
			r.CostCenter = bc
		}
	}
	return errs, nil
}

// ParseEmployeeVendorFile membaca daftar vendor karyawan (.xlsx / .csv) dengan kolom
// VendorCode dan CIP (atau "Comment (CIP/Non CIP)"), opsional Description.
func ParseEmployeeVendorFile(fileName string, data []byte) ([]model.EmployeeVendorMapping, []model.UploadRowError, error) {
	table, err := readTable(fileName, data)
	if err != nil {
		return nil, nil, newValidation(err.Error())
	}
	headerRow, colIdx := headerIndex(table)
	if headerRow < 0 {
		return nil, nil, newValidation("file kosong")
	}
	vendorCol := firstColumn(colIdx, []string{"vendorcode", "vendor", "invoicingparty"})
	cipCol := firstColumn(colIdx, cipHeaderAliases)
	if vendorCol == "" || cipCol == "" {
		return nil, nil, newValidation("kolom wajib: Vendor Code dan CIP / Comment (CIP/Non CIP)")
	}
	descCol := firstColumn(colIdx, []string{"description", "name", "nama"})
	get := func(r []string, col string) string {
		if i, ok := colIdx[col]; ok && i < len(r) {
			return strings.TrimSpace(r[i])
		}
		return ""
	}
	var out []model.EmployeeVendorMapping
	var errs []model.UploadRowError
	seen := map[string]int{}
	for i := headerRow + 1; i < len(table); i++ {
		r := table[i]
		if strings.TrimSpace(strings.Join(r, "")) == "" {
			continue
		}
		code := get(r, vendorCol)
		flag, ok := model.NormalizeCIPFlag(get(r, cipCol))
		switch {
		case code == "":
			errs = append(errs, model.UploadRowError{Row: i + 1, Field: "VendorCode", Message: "wajib diisi"})
		case !ok:
			errs = append(errs, model.UploadRowError{Row: i + 1, Field: "CIP", Message: "harus CIP atau Non CIP"})
		case seen[code] > 0:
			errs = append(errs, model.UploadRowError{Row: i + 1, Field: "VendorCode", Message: fmt.Sprintf("duplikat dengan baris %d", seen[code])})
		default:
			seen[code] = i + 1
			desc := ""
			if descCol != "" {
				desc = get(r, descCol)
			}
			out = append(out, model.EmployeeVendorMapping{VendorCode: code, CIPFlag: flag, Description: desc, IsActive: true})
		}
	}
	return out, errs, nil
}

// ImportEmployeeVendors memvalidasi seluruh file lalu menyimpan; satu baris salah = tidak ada yang disimpan.
func (f *FinanceService) ImportEmployeeVendors(ctx context.Context, fileName string, data []byte) (int, []model.UploadRowError, error) {
	items, errs, err := ParseEmployeeVendorFile(fileName, data)
	if err != nil {
		return 0, nil, err
	}
	if len(errs) > 0 {
		return 0, errs, nil
	}
	n, err := f.PGRepo.UpsertEmployeeVendors(ctx, items)
	return n, nil, err
}

// SupplierInvoiceDraft adalah satu invoice hasil penggabungan baris per InvoiceRef.
type SupplierInvoiceDraft struct {
	InvoiceRef string
	Rows       []model.SupplierInvoiceRow
	Payload    model.SAPSupplierInvoicePayload
}

// isZeroTaxCode bernilai true untuk kode pajak nol (default V0) yang tidak memerlukan hitung pajak otomatis.
func isZeroTaxCode(code string) bool {
	return code == "" || strings.EqualFold(code, envOr("FIN_INVOICE_DEFAULT_TAX_CODE", "V0"))
}

// sapDateTime memformat tanggal seperti template BPI ("2026-10-28T00:00").
func sapDateTime(d string) string {
	return d + "T00:00"
}

// BuildSupplierInvoices menggabungkan baris per InvoiceRef, memeriksa konsistensi header dan total,
// lalu membentuk payload A_SupplierInvoice sesuai template "BPI - Payload API BT & Reimbursement.txt".
func BuildSupplierInvoices(rows []model.SupplierInvoiceRow) ([]SupplierInvoiceDraft, []model.UploadRowError) {
	groups := map[string][]model.SupplierInvoiceRow{}
	var order []string
	for _, r := range rows {
		if _, ok := groups[r.InvoiceRef]; !ok {
			order = append(order, r.InvoiceRef)
		}
		groups[r.InvoiceRef] = append(groups[r.InvoiceRef], r)
	}
	sort.Strings(order)

	var drafts []SupplierInvoiceDraft
	var errs []model.UploadRowError
	for _, ref := range order {
		g := groups[ref]
		h := g[0]
		var sum float64
		hasTax := false
		items := make([]model.SAPSupplierInvoiceGLAcctItem, 0, len(g))
		for i, r := range g {
			if r.CompanyCode != h.CompanyCode || r.InvoicingParty != h.InvoicingParty || r.Currency != h.Currency ||
				r.DocumentDate != h.DocumentDate || r.PostingDate != h.PostingDate || r.GrossAmount != h.GrossAmount ||
				r.DocType != h.DocType || r.PaymentTerms != h.PaymentTerms {
				errs = append(errs, model.UploadRowError{Row: r.RowNumber, Field: "InvoiceRef",
					Message: fmt.Sprintf("kolom header (CompanyCode, InvoicingParty, Currency, tanggal, GrossAmount, DocType, PaymentTerms) berbeda dengan baris %d untuk invoice %s", h.RowNumber, ref)})
			}
			sum += r.Amount
			if !isZeroTaxCode(r.TaxCode) {
				hasTax = true
			}
			items = append(items, model.SAPSupplierInvoiceGLAcctItem{
				SupplierInvoiceItem:       fmt.Sprintf("%d", i+1),
				DocumentCurrency:          r.Currency,
				SupplierInvoiceItemAmount: fmt.Sprintf("%.2f", r.Amount),
				DebitCreditCode:           "S",
				GLAccount:                 r.GLAccount,
				CostCenter:                r.CostCenter,
				TaxCode:                   r.TaxCode,
				SupplierInvoiceItemText:   truncateRunes(r.ItemText, 50),
				AssignmentReference:       truncateRunes(r.AssignmentRef, 18),
			})
		}
		sum = round2(sum)
		if !hasTax && sum != h.GrossAmount {
			errs = append(errs, model.UploadRowError{Row: h.RowNumber, Field: "GrossAmount",
				Message: fmt.Sprintf("GrossAmount %.2f tidak sama dengan jumlah Amount %.2f untuk invoice %s", h.GrossAmount, sum, ref)})
		}
		if hasTax && sum > h.GrossAmount {
			errs = append(errs, model.UploadRowError{Row: h.RowNumber, Field: "GrossAmount",
				Message: fmt.Sprintf("jumlah Amount %.2f melebihi GrossAmount %.2f untuk invoice %s", sum, h.GrossAmount, ref)})
		}
		purOrdRefs := []model.SAPSupplierInvoicePurOrdRefItem{{
			SupplierInvoiceItem:         "1",
			PurchaseOrder:               "0",
			PurchaseOrderItem:           "10",
			DocumentCurrency:            h.Currency,
			SupplierInvoiceItemAmount:   "0",
			QuantityInPurchaseOrderUnit: "0",
			PurchaseOrderQuantityUnit:   "",
			TaxCode:                     firstNonEmpty(h.TaxCode, envOr("FIN_INVOICE_DEFAULT_TAX_CODE", "V0")),
			SupplierInvoiceItemText:     "",
		}}
		drafts = append(drafts, SupplierInvoiceDraft{
			InvoiceRef: ref,
			Rows:       g,
			Payload: model.SAPSupplierInvoicePayload{
				CompanyCode:                   h.CompanyCode,
				DocumentDate:                  sapDateTime(h.DocumentDate),
				PostingDate:                   sapDateTime(h.PostingDate),
				TaxDeterminationDate:          sapDateTime(h.PostingDate),
				SupplierInvoiceIDByInvcgParty: firstNonEmpty(h.InvoicingParty, ref),
				InvoicingParty:                h.InvoicingParty,
				DocumentCurrency:              h.Currency,
				InvoiceGrossAmount:            fmt.Sprintf("%.2f", h.GrossAmount),
				DocumentHeaderText:            truncateRunes(h.HeaderText, 25),
				SupplierInvoiceStatus:         envOr("FIN_INVOICE_STATUS", "A"),
				AccountingDocumentType:        h.DocType,
				TaxIsCalculatedAutomatically:  hasTax,
				PaymentTerms:                  firstNonEmpty(h.PaymentTerms, envOr("FIN_INVOICE_PAYMENT_TERMS", "NT15")),
				DueCalculationBaseDate:        sapDateTime(h.DocumentDate),
				AssignmentReference:           truncateRunes(h.EmployeeName, 50),
				SupplierPostingLineItemText:   truncateRunes(h.ItemText, 50),
				ToSuplrInvcItemPurOrdRef:      purOrdRefs,
				ToSupplierInvoiceItemGLAcct:   items,
			},
		})
	}
	return drafts, errs
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// SkippedInvoice mencatat invoice pada file upload yang dilewati karena sudah sukses/sedang diproses di SAP.
type SkippedInvoice struct {
	InvoiceRef string `json:"invoice_ref"`
	Row        int    `json:"row"`
	Status     string `json:"status"`
	Reason     string `json:"reason"`
}

// UploadResult adalah hasil upload satu file supplier invoice.
type UploadResult struct {
	Batch    model.ExcelUploadBatch `json:"batch"`
	Invoices []string               `json:"invoices,omitempty"`
	Skipped  []SkippedInvoice       `json:"skipped,omitempty"`
}

// UploadSupplierInvoices memvalidasi file lalu mengantrekan invoice yang belum sukses di SAP.
// Invoice yang sudah success/processing di SAP otomatis dilewati bila masih ada invoice lain yang perlu diproses.
func (f *FinanceService) UploadSupplierInvoices(ctx context.Context, fileName, uploadedBy string, data []byte) (*UploadResult, error) {
	rows, rowErrs, err := ParseSupplierInvoiceFile(fileName, data)
	if err != nil {
		return nil, err
	}
	glErrs, err := ResolveReimbursementGL(rows,
		func(p, c string) (string, string, bool, error) { return f.PGRepo.LookupReimbursementGL(ctx, p, c) },
		func(v string) (string, bool, error) { return f.PGRepo.LookupEmployeeVendorCIP(ctx, v) })
	if err != nil {
		return nil, err
	}
	rowErrs = append(rowErrs, glErrs...)
	drafts, groupErrs := BuildSupplierInvoices(rows)
	rowErrs = append(rowErrs, groupErrs...)

	rowToRef := make(map[int]string, len(rows))
	for _, r := range rows {
		rowToRef[r.RowNumber] = r.InvoiceRef
	}

	skippedSet := map[string]bool{}
	var skipped []SkippedInvoice
	var activeDrafts []SupplierInvoiceDraft
	for _, d := range drafts {
		status, found, err := f.PGRepo.GetDocumentStatus(ctx, model.DocTypeSupplierInvoice, d.InvoiceRef)
		if err != nil {
			return nil, err
		}
		if found && (status == "success" || status == "processing") {
			skippedSet[d.InvoiceRef] = true
			skipped = append(skipped, SkippedInvoice{
				InvoiceRef: d.InvoiceRef,
				Row:        d.Rows[0].RowNumber,
				Status:     status,
				Reason:     fmt.Sprintf("invoice %s sudah %s di SAP / sedang dikirim", d.InvoiceRef, status),
			})
			continue
		}
		activeDrafts = append(activeDrafts, d)
	}

	// Pertahankan error validasi hanya untuk baris yang tidak masuk daftar skip SAP.
	var activeErrs []model.UploadRowError
	for _, re := range rowErrs {
		if ref, ok := rowToRef[re.Row]; ok && skippedSet[ref] {
			continue
		}
		activeErrs = append(activeErrs, re)
	}
	// Jika semua invoice di file sudah success/processing dan tidak ada yang tersisa untuk diproses, tolak agar user tahu.
	if len(activeErrs) == 0 && len(activeDrafts) == 0 && len(skipped) > 0 {
		for _, s := range skipped {
			activeErrs = append(activeErrs, model.UploadRowError{
				Row:     s.Row,
				Field:   "InvoiceRef",
				Message: s.Reason,
			})
		}
	}
	sort.SliceStable(activeErrs, func(i, j int) bool { return activeErrs[i].Row < activeErrs[j].Row })

	batch := model.ExcelUploadBatch{FileName: fileName, UploadedBy: uploadedBy, TotalRows: len(rows), TotalInvoices: len(drafts)}
	if len(activeErrs) > 0 {
		batch.Status = "REJECTED"
		batch.Errors = activeErrs
		_ = f.PGRepo.InsertUploadBatch(ctx, &batch)
		return &UploadResult{Batch: batch, Skipped: skipped}, nil
	}

	res := &UploadResult{Skipped: skipped}
	for _, d := range activeDrafts {
		raw, _ := json.Marshal(map[string]interface{}{"file": fileName, "uploaded_by": uploadedBy, "rows": d.Rows})
		sap, _ := json.Marshal(d.Payload)
		err := f.PGRepo.QueueDocument(ctx, model.Document{
			DocType: model.DocTypeSupplierInvoice, DocumentNo: d.InvoiceRef, RawPayload: raw, SAPPayload: sap,
		})
		if err != nil {
			if errors.Is(err, repository.ErrAlreadyPosted) {
				skippedSet[d.InvoiceRef] = true
				res.Skipped = append(res.Skipped, SkippedInvoice{
					InvoiceRef: d.InvoiceRef,
					Row:        d.Rows[0].RowNumber,
					Status:     "success",
					Reason:     err.Error(),
				})
				continue
			}
			return nil, err
		}
		res.Invoices = append(res.Invoices, d.InvoiceRef)
		_ = f.PGRepo.InsertIntegrationLog(ctx, "GRP-SUPPLIER_INVOICE-"+d.InvoiceRef, "TALENTA/MEKARI", "MIDDLEWARE", model.DocTypeSupplierInvoice, d.InvoiceRef, "RECEIVED", "",
			fmt.Sprintf("Supplier invoice dari %s (%d baris) diantre oleh %s", fileName, len(d.Rows), uploadedBy))
	}
	if len(res.Invoices) == 0 && len(res.Skipped) > 0 {
		for _, s := range res.Skipped {
			batch.Errors = append(batch.Errors, model.UploadRowError{Row: s.Row, Field: "InvoiceRef", Message: s.Reason})
		}
		batch.Status = "REJECTED"
		_ = f.PGRepo.InsertUploadBatch(ctx, &batch)
		res.Batch = batch
		return res, nil
	}

	var reqs []model.ReimbursementRequest
	for _, r := range rows {
		if skippedSet[r.InvoiceRef] {
			continue
		}
		cat := r.DocCategory
		if cat == "" {
			if strings.HasPrefix(r.InvoiceRef, "BT") {
				cat = "BUSINESS_TRIP"
			} else {
				cat = "REIMBURSEMENT"
			}
		}
		rawJSON, _ := json.Marshal(r)
		reqs = append(reqs, model.ReimbursementRequest{
			DocType:              cat,
			TransactionID:        r.InvoiceRef,
			EmployeeID:           firstNonEmpty(r.EmployeeID, r.InvoicingParty),
			EmployeeName:         r.EmployeeName,
			PolicyOrTripType:     r.PolicyName,
			BenefitOrDestination: r.AssignmentRef,
			DescriptionOrNotes:   r.ItemText,
			EffectiveDate:        r.DocumentDate,
			PostingDate:          r.PostingDate,
			Currency:             r.Currency,
			GrossAmount:          r.GrossAmount,
			PaidAmount:           r.Amount,
			CIPFlag:              r.CIPFlag,
			GLAccount:            r.GLAccount,
			CostCenter:           r.CostCenter,
			Status:               "QUEUED",
			RawData:              string(rawJSON),
		})
	}
	batch.TotalRows = len(reqs)
	batch.TotalInvoices = len(res.Invoices)
	batch.Status = "QUEUED"
	_ = f.PGRepo.InsertUploadBatch(ctx, &batch)
	res.Batch = batch

	for i := range reqs {
		reqs[i].BatchID = &batch.ID
	}
	_ = f.PGRepo.DeleteReimbursementRequestsByTxIDs(ctx, res.Invoices)
	_ = f.PGRepo.SaveReimbursementRequests(ctx, reqs)
	return res, nil
}

// SupplierInvoiceView adalah ringkasan monitoring invoice hasil upload.
type SupplierInvoiceView struct {
	ID                   int64   `json:"id"`
	BatchID              *int64  `json:"batch_id,omitempty"`
	FileName             string  `json:"file_name"`
	IsInTrackingQueue    bool    `json:"is_in_tracking_queue"`
	TrackingStatus       string  `json:"tracking_status,omitempty"`
	InvoiceRef           string  `json:"invoice_ref"`
	DocCategory          string  `json:"doc_category"` // REIMBURSEMENT / BUSINESS_TRIP
	EmployeeID           string  `json:"employee_id"`
	EmployeeName         string  `json:"employee_name"`
	PolicyOrTripType     string  `json:"policy_or_trip_type"`
	BenefitOrDestination string  `json:"benefit_or_destination"`
	ItemText             string  `json:"item_text"`
	CIPFlag              string  `json:"cip_flag,omitempty"`
	GLAccount            string  `json:"gl_account"`
	CostCenter           string  `json:"cost_center"`
	InvoicingParty       string  `json:"invoicing_party"`
	DocumentDate         string  `json:"document_date"`
	PostingDate          string  `json:"posting_date,omitempty"`
	GrossAmount          string  `json:"gross_amount"`
	PaidAmount           string  `json:"paid_amount,omitempty"`
	Currency             string  `json:"currency"`
	Status               string  `json:"status"`
	SAPDocumentNo        *string `json:"sap_document_no"`
	ErrorMessage         *string `json:"error_message"`
	UpdatedAt            string  `json:"updated_at"`
}

// cleanSAPErrorMessage mengekstrak pesan error ramah manusia dari respons JSON mentah SAP Gateway/OData.
func cleanSAPErrorMessage(msg string) string {
	if msg == "" {
		return ""
	}
	idx := strings.Index(msg, `{"error":`)
	if idx == -1 {
		idx = strings.Index(msg, `{"Error":`)
	}
	if idx != -1 {
		var parsed struct {
			Error struct {
				Message struct {
					Value string `json:"value"`
				} `json:"message"`
				Code string `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(msg[idx:]), &parsed); err == nil && parsed.Error.Message.Value != "" {
			return parsed.Error.Message.Value
		}
	}
	return msg
}

func (f *FinanceService) ListSupplierInvoices(ctx context.Context, batchID int64, limit int) ([]SupplierInvoiceView, error) {
	reqs, err := f.PGRepo.ListReimbursementRequestsByBatch(ctx, batchID, limit)
	if err != nil {
		return nil, err
	}
	if len(reqs) > 0 {
		out := make([]SupplierInvoiceView, 0, len(reqs))
		for _, r := range reqs {
			var cleanErr *string
			if r.ErrorMessage != nil && *r.ErrorMessage != "" {
				c := cleanSAPErrorMessage(*r.ErrorMessage)
				cleanErr = &c
			}
			out = append(out, SupplierInvoiceView{
				ID:                   r.ID,
				BatchID:              r.BatchID,
				FileName:             r.FileName,
				IsInTrackingQueue:    r.IsInTracking,
				TrackingStatus:       r.TrackingStatus,
				InvoiceRef:           r.TransactionID,
				DocCategory:          r.DocType,
				EmployeeID:           r.EmployeeID,
				EmployeeName:         r.EmployeeName,
				PolicyOrTripType:     r.PolicyOrTripType,
				BenefitOrDestination: r.BenefitOrDestination,
				ItemText:             r.DescriptionOrNotes,
				CIPFlag:              r.CIPFlag,
				GLAccount:            r.GLAccount,
				CostCenter:           r.CostCenter,
				InvoicingParty:       r.EmployeeID,
				DocumentDate:         r.EffectiveDate,
				PostingDate:          r.PostingDate,
				GrossAmount:          fmt.Sprintf("%.2f", r.GrossAmount),
				PaidAmount:           fmt.Sprintf("%.2f", r.PaidAmount),
				Currency:             r.Currency,
				Status:               r.Status,
				SAPDocumentNo:        r.SAPDocumentNo,
				ErrorMessage:         cleanErr,
				UpdatedAt:            r.UpdatedAt.Format(time.RFC3339),
			})
		}
		return out, nil
	}

	if batchID > 0 {
		return []SupplierInvoiceView{}, nil
	}

	docs, err := f.PGRepo.ListDocumentsByType(ctx, model.DocTypeSupplierInvoice, limit)
	if err != nil {
		return nil, err
	}
	out := make([]SupplierInvoiceView, 0, len(docs))
	for _, d := range docs {
		var p model.SAPSupplierInvoicePayload
		_ = json.Unmarshal(d.SAPPayload, &p)
		var raw struct {
			Rows []model.SupplierInvoiceRow `json:"rows"`
		}
		_ = json.Unmarshal(d.RawPayload, &raw)
		cat := "REIMBURSEMENT"
		empID := p.InvoicingParty
		empName := ""
		policy := ""
		benefit := ""
		itemText := ""
		gl := ""
		cc := ""
		if len(raw.Rows) > 0 {
			r0 := raw.Rows[0]
			if r0.DocCategory != "" {
				cat = r0.DocCategory
			} else if strings.HasPrefix(d.DocumentNo, "BT") {
				cat = "BUSINESS_TRIP"
			}
			if r0.EmployeeID != "" {
				empID = r0.EmployeeID
			}
			empName = r0.EmployeeName
			policy = r0.PolicyName
			benefit = r0.AssignmentRef
			itemText = r0.ItemText
			gl = r0.GLAccount
			cc = r0.CostCenter
		} else if len(p.ToSupplierInvoiceItemGLAcct) > 0 {
			gl = p.ToSupplierInvoiceItemGLAcct[0].GLAccount
			cc = p.ToSupplierInvoiceItemGLAcct[0].CostCenter
			itemText = p.ToSupplierInvoiceItemGLAcct[0].SupplierInvoiceItemText
			benefit = p.ToSupplierInvoiceItemGLAcct[0].AssignmentReference
		}
		out = append(out, SupplierInvoiceView{
			InvoiceRef:           d.DocumentNo,
			DocCategory:          cat,
			EmployeeID:           empID,
			EmployeeName:         empName,
			PolicyOrTripType:     policy,
			BenefitOrDestination: benefit,
			ItemText:             itemText,
			GLAccount:            gl,
			CostCenter:           cc,
			InvoicingParty:       p.InvoicingParty,
			DocumentDate:         strings.SplitN(p.DocumentDate, "T", 2)[0],
			GrossAmount:          p.InvoiceGrossAmount,
			Currency:             p.DocumentCurrency,
			Status:               d.Status,
			SAPDocumentNo:        d.SAPDocumentNo,
			ErrorMessage:         d.ErrorMessage,
			UpdatedAt:            d.UpdatedAt.Format(time.RFC3339),
		})
	}
	return out, nil
}

func reimbursementRequestToRow(req *model.ReimbursementRequest) model.SupplierInvoiceRow {
	var row model.SupplierInvoiceRow
	if req.RawData != "" {
		_ = json.Unmarshal([]byte(req.RawData), &row)
	}
	if row.InvoiceRef == "" {
		row.InvoiceRef = req.TransactionID
	}
	if row.InvoicingParty == "" {
		row.InvoicingParty = req.EmployeeID
	}
	if row.CompanyCode == "" {
		row.CompanyCode = DefaultCompanyCode()
	}
	if row.Currency == "" {
		row.Currency = firstNonEmpty(req.Currency, "IDR")
	}
	if row.DocumentDate == "" {
		row.DocumentDate = req.EffectiveDate
	}
	if row.PostingDate == "" {
		row.PostingDate = req.PostingDate
	}
	if row.GrossAmount == 0 {
		row.GrossAmount = req.GrossAmount
	}
	if row.Amount == 0 {
		row.Amount = req.PaidAmount
	}
	if row.GLAccount == "" {
		row.GLAccount = req.GLAccount
	}
	if row.CostCenter == "" {
		row.CostCenter = req.CostCenter
	}
	if row.TaxCode == "" {
		row.TaxCode = envOr("FIN_INVOICE_DEFAULT_TAX_CODE", "V0")
	}
	if row.ItemText == "" {
		row.ItemText = req.DescriptionOrNotes
	}
	if row.AssignmentRef == "" {
		row.AssignmentRef = req.BenefitOrDestination
	}
	if row.EmployeeID == "" {
		row.EmployeeID = req.EmployeeID
	}
	if row.EmployeeName == "" {
		row.EmployeeName = req.EmployeeName
	}
	if row.PolicyName == "" {
		row.PolicyName = req.PolicyOrTripType
	}
	if row.CIPFlag == "" {
		row.CIPFlag = req.CIPFlag
	}
	if row.DocCategory == "" {
		row.DocCategory = req.DocType
	}
	if row.DocType == "" {
		row.DocType = envOr("FIN_INVOICE_DOC_TYPE", "ZB")
	}
	if row.PaymentTerms == "" {
		row.PaymentTerms = envOr("FIN_INVOICE_PAYMENT_TERMS", "Z014")
	}
	return row
}

func buildDocumentFromReimbursementRequests(reqs []model.ReimbursementRequest, source string) (model.Document, string, error) {
	if len(reqs) == 0 {
		return model.Document{}, "", fmt.Errorf("tidak ada baris invoice")
	}
	rows := make([]model.SupplierInvoiceRow, 0, len(reqs))
	for i := range reqs {
		r := reimbursementRequestToRow(&reqs[i])
		if r.RowNumber <= 0 {
			r.RowNumber = i + 2
		}
		rows = append(rows, r)
	}
	drafts, rowErrs := BuildSupplierInvoices(rows)
	if len(rowErrs) > 0 {
		return model.Document{}, "", fmt.Errorf("validasi gagal: %s", rowErrs[0].Message)
	}
	if len(drafts) == 0 {
		return model.Document{}, "", fmt.Errorf("tidak ada payload invoice yang dapat dibentuk")
	}
	d := drafts[0]
	raw, _ := json.Marshal(map[string]interface{}{"source": source, "file": reqs[0].FileName, "rows": d.Rows})
	sap, _ := json.Marshal(d.Payload)
	return model.Document{
		DocType:    model.DocTypeSupplierInvoice,
		DocumentNo: d.InvoiceRef,
		RawPayload: raw,
		SAPPayload: sap,
	}, d.InvoiceRef, nil
}

func buildSupplierInvoiceDocument(req *model.ReimbursementRequest, source string) (model.Document, string, error) {
	return buildDocumentFromReimbursementRequests([]model.ReimbursementRequest{*req}, source)
}

// UpdateSupplierInvoiceInput adalah payload edit baris pengajuan reimbursement/business trip sebelum retry ke SAP.
type UpdateSupplierInvoiceInput struct {
	EmployeeID           string  `json:"employee_id"`
	EmployeeName         string  `json:"employee_name"`
	PolicyOrTripType     string  `json:"policy_or_trip_type"`
	BenefitOrDestination string  `json:"benefit_or_destination"`
	DescriptionOrNotes   string  `json:"description_or_notes"`
	DocumentDate         string  `json:"document_date"`
	PostingDate          string  `json:"posting_date"`
	Currency             string  `json:"currency"`
	GrossAmount          float64 `json:"gross_amount"`
	PaidAmount           float64 `json:"paid_amount"`
	CIPFlag              string  `json:"cip_flag"`
	GLAccount            string  `json:"gl_account"`
	CostCenter           string  `json:"cost_center"`
	RetryNow             bool    `json:"retry_now"`
}

// UpdateSupplierInvoice memperbarui data pengajuan yang belum sukses di SAP, membangun ulang payload, dan opsional langsung mengirim ulang.
func (f *FinanceService) UpdateSupplierInvoice(ctx context.Context, id int64, input UpdateSupplierInvoiceInput) (string, error) {
	req, err := f.PGRepo.GetReimbursementRequestByID(ctx, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return "", fmt.Errorf("data pengajuan tidak ditemukan: %w", repository.ErrNotFound)
		}
		return "", err
	}
	status, found, err := f.PGRepo.GetDocumentStatus(ctx, model.DocTypeSupplierInvoice, req.TransactionID)
	if err != nil {
		return "", err
	}
	if found && (status == "success" || status == "processing") {
		return "", fmt.Errorf("invoice %s sudah %s di SAP sehingga tidak dapat diubah: %w", req.TransactionID, status, repository.ErrAlreadyPosted)
	}

	row := reimbursementRequestToRow(req)
	if v := strings.TrimSpace(input.EmployeeID); v != "" {
		row.EmployeeID = v
		row.InvoicingParty = v
		req.EmployeeID = v
	}
	if v := strings.TrimSpace(input.EmployeeName); v != "" {
		row.EmployeeName = v
		req.EmployeeName = v
	}
	if v := strings.TrimSpace(input.PolicyOrTripType); v != "" {
		row.PolicyName = v
		req.PolicyOrTripType = v
	}
	row.AssignmentRef = strings.TrimSpace(input.BenefitOrDestination)
	req.BenefitOrDestination = row.AssignmentRef
	row.ItemText = strings.TrimSpace(input.DescriptionOrNotes)
	req.DescriptionOrNotes = row.ItemText

	if v := strings.TrimSpace(input.DocumentDate); v != "" {
		d, ok := parseFlexibleDate(v)
		if !ok {
			return "", &ValidationError{Messages: []string{"document_date harus berformat YYYY-MM-DD"}}
		}
		row.DocumentDate = d
		req.EffectiveDate = d
	}
	if v := strings.TrimSpace(input.PostingDate); v != "" {
		d, ok := parseFlexibleDate(v)
		if !ok {
			return "", &ValidationError{Messages: []string{"posting_date harus berformat YYYY-MM-DD"}}
		}
		row.PostingDate = d
		req.PostingDate = d
	}
	if v := strings.TrimSpace(input.Currency); v != "" {
		row.Currency = strings.ToUpper(v)
		req.Currency = row.Currency
	}
	if input.GrossAmount > 0 {
		row.GrossAmount = round2(input.GrossAmount)
		req.GrossAmount = row.GrossAmount
	}
	if input.PaidAmount > 0 {
		row.Amount = round2(input.PaidAmount)
		req.PaidAmount = row.Amount
	}
	if v := strings.TrimSpace(input.CIPFlag); v != "" {
		row.CIPFlag = strings.ToUpper(v)
		req.CIPFlag = row.CIPFlag
	}
	row.GLAccount = strings.TrimSpace(input.GLAccount)
	req.GLAccount = row.GLAccount
	row.CostCenter = strings.TrimSpace(input.CostCenter)
	req.CostCenter = row.CostCenter

	if row.GLAccount == "" {
		glErrs, err := ResolveReimbursementGL([]model.SupplierInvoiceRow{row},
			func(p, c string) (string, string, bool, error) { return f.PGRepo.LookupReimbursementGL(ctx, p, c) },
			func(v string) (string, bool, error) { return f.PGRepo.LookupEmployeeVendorCIP(ctx, v) })
		if err != nil {
			return "", err
		}
		if len(glErrs) > 0 {
			return "", &ValidationError{Messages: []string{glErrs[0].Message}}
		}
	}

	rawBytes, _ := json.Marshal(row)
	req.RawData = string(rawBytes)

	siblings, err := f.PGRepo.ListReimbursementRequestsByTransactionID(ctx, req.TransactionID)
	if err != nil {
		return "", err
	}
	if len(siblings) == 0 {
		siblings = []model.ReimbursementRequest{*req}
	} else {
		for i := range siblings {
			if siblings[i].ID == req.ID {
				siblings[i] = *req
			} else {
				// Samakan field header pada baris lain yang berbagi InvoiceRef agar tetap konsisten.
				siblings[i].EmployeeID = req.EmployeeID
				siblings[i].EffectiveDate = req.EffectiveDate
				siblings[i].PostingDate = req.PostingDate
				siblings[i].Currency = req.Currency
				siblings[i].GrossAmount = req.GrossAmount
			}
		}
	}
	doc, _, err := buildDocumentFromReimbursementRequests(siblings, "edit")
	if err != nil {
		return "", &ValidationError{Messages: []string{err.Error()}}
	}

	if err := f.PGRepo.UpdateReimbursementRequest(ctx, req); err != nil {
		return "", err
	}
	if err := f.PGRepo.QueueDocument(ctx, doc); err != nil {
		return "", err
	}
	_ = f.PGRepo.InsertIntegrationLog(ctx, "GRP-SUPPLIER_INVOICE-"+req.TransactionID, "TALENTA/MEKARI", "MIDDLEWARE", model.DocTypeSupplierInvoice, req.TransactionID, "RECEIVED", "",
		fmt.Sprintf("Supplier invoice %s diperbarui dari panel", req.TransactionID))

	if input.RetryNow {
		return f.RetrySupplierInvoice(ctx, id)
	}
	return "", nil
}

// EnqueueSupplierInvoice mengambil satu baris pengajuan reimbursement berdasarkan ID dan memasukkannya ke antrean tracking documents.
func (f *FinanceService) EnqueueSupplierInvoice(ctx context.Context, id int64) error {
	req, err := f.PGRepo.GetReimbursementRequestByID(ctx, id)
	if err != nil {
		return fmt.Errorf("data pengajuan tidak ditemukan: %w", err)
	}

	siblings, _ := f.PGRepo.ListReimbursementRequestsByTransactionID(ctx, req.TransactionID)
	if len(siblings) == 0 {
		siblings = []model.ReimbursementRequest{*req}
	}
	doc, invoiceRef, err := buildDocumentFromReimbursementRequests(siblings, "re-enqueue")
	if err != nil {
		return err
	}
	if err := f.PGRepo.QueueDocument(ctx, doc); err != nil {
		return err
	}

	_ = f.PGRepo.InsertIntegrationLog(ctx, "GRP-SUPPLIER_INVOICE-"+invoiceRef, "TALENTA/MEKARI", "MIDDLEWARE", model.DocTypeSupplierInvoice, invoiceRef, "RECEIVED", "",
		fmt.Sprintf("Supplier invoice %s dimasukkan ke antrean tracking manual", invoiceRef))

	if f.PGRepo.Pool != nil {
		_, _ = f.PGRepo.Pool.Exec(ctx, `UPDATE reimbursement_requests SET status = 'QUEUED', error_message = NULL, updated_at = NOW() WHERE transaction_id = $1`, req.TransactionID)
	}
	return nil
}

// DeleteSupplierInvoice menghapus pengajuan reimbursement dan antrean trackingnya.
func (f *FinanceService) DeleteSupplierInvoice(ctx context.Context, id int64) error {
	return f.PGRepo.DeleteSingleReimbursementRequest(ctx, id)
}

// RetrySupplierInvoice mengirim ulang satu dokumen supplier invoice ke SAP secara langsung.
func (f *FinanceService) RetrySupplierInvoice(ctx context.Context, id int64) (string, error) {
	req, err := f.PGRepo.GetReimbursementRequestByID(ctx, id)
	if err != nil {
		return "", fmt.Errorf("data pengajuan tidak ditemukan: %w", err)
	}

	// 1. Pastikan dokumen ada di documents dengan payload terbaru dan status 'pending'
	if f.PGRepo.Pool != nil {
		var exists bool
		_ = f.PGRepo.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM documents WHERE doc_type = $1 AND document_no = $2)`, model.DocTypeSupplierInvoice, req.TransactionID).Scan(&exists)
		if !exists {
			if err := f.EnqueueSupplierInvoice(ctx, id); err != nil {
				return "", err
			}
		} else {
			siblings, _ := f.PGRepo.ListReimbursementRequestsByTransactionID(ctx, req.TransactionID)
			if len(siblings) == 0 {
				siblings = []model.ReimbursementRequest{*req}
			}
			if doc, _, buildErr := buildDocumentFromReimbursementRequests(siblings, "retry"); buildErr == nil {
				_, err = f.PGRepo.Pool.Exec(ctx, `
					UPDATE documents
					SET raw_payload = $3, sap_payload = $4, status = 'pending', error_message = NULL, retry_count = retry_count + 1, updated_at = NOW()
					WHERE doc_type = $1 AND document_no = $2 AND status <> 'success'
				`, model.DocTypeSupplierInvoice, req.TransactionID, doc.RawPayload, doc.SAPPayload)
			} else {
				_, err = f.PGRepo.Pool.Exec(ctx, `
					UPDATE documents
					SET status = 'pending', error_message = NULL, retry_count = retry_count + 1, updated_at = NOW()
					WHERE doc_type = $1 AND document_no = $2 AND status <> 'success'
				`, model.DocTypeSupplierInvoice, req.TransactionID)
			}
			if err != nil {
				return "", fmt.Errorf("gagal mereset status antrean dokumen: %w", err)
			}
		}

		// Update status reimbursement_requests jadi QUEUED
		_, _ = f.PGRepo.Pool.Exec(ctx, `
			UPDATE reimbursement_requests
			SET status = 'QUEUED', error_message = NULL, updated_at = NOW()
			WHERE transaction_id = $1
		`, req.TransactionID)
	}

	// 2. Trigger push langsung ke SAP jika SyncSvc tersedia
	if f.SyncSvc != nil {
		f.SyncSvc.PushDocumentsToSAP(ctx)

		// 3. Baca status terkini dokumen setelah push
		if f.PGRepo.Pool != nil {
			var status, errMsg, sapDocNo string
			err := f.PGRepo.Pool.QueryRow(ctx, `
				SELECT status, COALESCE(error_message, ''), COALESCE(sap_document_no, '')
				FROM documents
				WHERE doc_type = $1 AND document_no = $2
			`, model.DocTypeSupplierInvoice, req.TransactionID).Scan(&status, &errMsg, &sapDocNo)
			if err == nil {
				if status == "success" {
					_, _ = f.PGRepo.Pool.Exec(ctx, `
						UPDATE reimbursement_requests
						SET status = 'SUCCESS', sap_document_no = $1, error_message = NULL, updated_at = NOW()
						WHERE transaction_id = $2
					`, sapDocNo, req.TransactionID)
					return sapDocNo, nil
				} else if status == "error_data" || status == "error_conn" {
					clean := cleanSAPErrorMessage(errMsg)
					_, _ = f.PGRepo.Pool.Exec(ctx, `
						UPDATE reimbursement_requests
						SET status = 'FAILED', error_message = $1, updated_at = NOW()
						WHERE transaction_id = $2
					`, errMsg, req.TransactionID)
					return "", errors.New(clean)
				}
			}
		}
	}

	return "", nil
}

// SupplierInvoiceTemplateXLSX membuat template upload reimbursement & business trip (.xlsx)
// dengan kolom standar dan contoh baris bertanggal hari ini.
func SupplierInvoiceTemplateXLSX(now time.Time) ([]byte, error) {
	headers := []string{"InvoiceRef", "CompanyCode", "DocumentDate", "PostingDate", "InvoicingParty", "Currency", "GrossAmount", "HeaderText", "PaymentTerms", "PolicyName", "CIP", "CostCenter", "Amount", "TaxCode", "ItemText", "AssignmentRef"}
	d := now.Format("2006-01-02")
	rows := [][]interface{}{
		{"BT-2026-001", "5110", d, d, "VND-5072", "IDR", 1500000.0, "Perjalanan dinas", "NT15", "Domestic", "", "51101101", 1000000.0, "V0", "Tiket pesawat", "BT-2026-001"},
		{"BT-2026-001", "5110", d, d, "VND-5072", "IDR", 1500000.0, "Perjalanan dinas", "NT15", "Domestic", "", "51101101", 500000.0, "V0", "Uang harian", "BT-2026-001"},
		{"MED-2026-001", "5110", d, d, "VND-5072", "IDR", 350000.0, "Rawat jalan", "NT15", "Medical Claim - Outpatient", "", "51101101", 350000.0, "V0", "Klinik", "MED-2026-001"},
	}
	return buildMinimalXLSX("Reimbursement", headers, rows)
}

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"
)

// ===================== RICEF 9: Excel Upload CreateMasterFixedAsset =====================

// FixedAssetCreateRow merepresentasikan satu baris template "Asset Master Data (RICEF 9).xlsx" (Sheet 1).
type FixedAssetCreateRow struct {
	RowNumber     int    `json:"row_number"`
	CompanyCode   string `json:"company_code"`
	AssetClass    string `json:"asset_class"`
	Description   string `json:"description"`
	Additional    string `json:"additional_description"`
	SerialNumber  string `json:"serial_number"`
	CostCenter    string `json:"cost_center"`
	ProfitCenter  string `json:"profit_center"`
	Plant         string `json:"plant"`
}

type FixedAssetCreateItemResult struct {
	RowNumber        int    `json:"row_number"`
	CompanyCode      string `json:"company_code"`
	AssetClass       string `json:"asset_class"`
	Description      string `json:"description"`
	Status           string `json:"status"` // CREATED / FAILED
	MasterFixedAsset string `json:"master_fixed_asset,omitempty"`
	FixedAsset       string `json:"fixed_asset,omitempty"`
	Error            string `json:"error,omitempty"`
}

type FixedAssetUploadResult struct {
	TotalRows int                          `json:"total_rows"`
	Created   int                          `json:"created"`
	Failed    int                          `json:"failed"`
	Results   []FixedAssetCreateItemResult `json:"results,omitempty"`
	Errors    []model.UploadRowError       `json:"errors,omitempty"`
}

const (
	hardcodedAssetCostCenter   = "99997"
	hardcodedAssetProfitCenter = "1000"
)

// FixedAssetMasterTemplateXLSX menghasilkan template Excel sesuai Sheet 1 "Asset Master Data (RICEF 9) (1).xlsx".
func FixedAssetMasterTemplateXLSX() ([]byte, error) {
	headers := []string{
		"Company Code", "Asset Class", "Asset Descriptions", "Additional Descriptions",
		"Serial Number", "Cost Center", "Profit Center", "Plant",
	}
	rows := [][]interface{}{
		{"1000", "Z0120", "TEST 1", "TEST 1", "123", hardcodedAssetCostCenter, hardcodedAssetProfitCenter, "1000"},
		{"1000", "Z0130", "TEST 2", "TEST 2", "12345", hardcodedAssetCostCenter, hardcodedAssetProfitCenter, "1000"},
		{"1000", "Z0140", "TEST 3", "TEST 3", "12346", hardcodedAssetCostCenter, hardcodedAssetProfitCenter, "2000"},
	}
	return buildMinimalXLSX("Asset Master Data", headers, rows)
}

// ParseFixedAssetMasterFile memvalidasi upload Excel/CSV Master Data Fixed Asset (RICEF 9).
func ParseFixedAssetMasterFile(fileName string, data []byte) ([]FixedAssetCreateRow, []model.UploadRowError, error) {
	table, err := readTable(fileName, data)
	if err != nil {
		return nil, nil, newValidation(err.Error())
	}
	hdrRow, col := headerIndex(table)
	if hdrRow < 0 {
		return nil, nil, newValidation("file is empty")
	}
	// Deteksi kolom wajib dengan memeriksa keberadaan key header yang benar-benar ada
	hasCol := func(aliases ...string) (int, bool) {
		for _, a := range aliases {
			if idx, ok := col[a]; ok {
				return idx, true
			}
		}
		return -1, false
	}
	cCompany, okCo := hasCol("companycode")
	cClass, okCl := hasCol("assetclass")
	cDesc, okDe := hasCol("assetdescriptions", "assetdescription", "fixedassetdescription", "description")
	cAdd, okAd := hasCol("additionaldescriptions", "additionaldescription", "assetadditionaldescription")
	cSer, okSe := hasCol("serialnumber", "assetserialnumber")
	cPlant, okPl := hasCol("plant")

	var missing []string
	if !okCo {
		missing = append(missing, "Company Code")
	}
	if !okCl {
		missing = append(missing, "Asset Class")
	}
	if !okDe {
		missing = append(missing, "Asset Descriptions")
	}
	if !okPl {
		missing = append(missing, "Plant")
	}
	if len(missing) > 0 {
		return nil, nil, newValidation("required columns missing: " + strings.Join(missing, ", "))
	}

	cell := func(r []string, idx int, ok bool) string {
		if !ok || idx < 0 || idx >= len(r) {
			return ""
		}
		return strings.TrimSpace(r[idx])
	}

	var rowsOut []FixedAssetCreateRow
	var errs []model.UploadRowError
	for i := hdrRow + 1; i < len(table); i++ {
		r := table[i]
		if strings.TrimSpace(strings.Join(r, "")) == "" {
			continue
		}
		rowNo := i + 1
		item := FixedAssetCreateRow{
			RowNumber:    rowNo,
			CompanyCode:  cell(r, cCompany, okCo),
			AssetClass:   cell(r, cClass, okCl),
			Description:  cell(r, cDesc, okDe),
			Additional:   cell(r, cAdd, okAd),
			SerialNumber: cell(r, cSer, okSe),
			CostCenter:   hardcodedAssetCostCenter,
			ProfitCenter: hardcodedAssetProfitCenter,
			Plant:        cell(r, cPlant, okPl),
		}
		if item.CompanyCode == "" {
			errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Company Code", Message: "required"})
		}
		if item.AssetClass == "" {
			errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Asset Class", Message: "required"})
		}
		if item.Description == "" {
			errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Asset Descriptions", Message: "required"})
		}
		if item.Plant == "" {
			errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Plant", Message: "required"})
		}
		rowsOut = append(rowsOut, item)
	}
	if len(rowsOut) == 0 && len(errs) == 0 {
		return nil, nil, newValidation("no data rows")
	}
	return rowsOut, errs, nil
}

// BuildCreateMasterFixedAssetPayload membentuk JSON OData v4 sesuai Sheet 3 "Asset Master Data (RICEF 9) (1).xlsx".
// CostCenter di-hardcode "99997" dan ProfitCenter di-hardcode "1000".
func BuildCreateMasterFixedAssetPayload(row FixedAssetCreateRow, orderDate time.Time) map[string]interface{} {
	return map[string]interface{}{
		"CompanyCode":                  row.CompanyCode,
		"AssetClass":                   row.AssetClass,
		"AssetIsForPostCapitalization": false,
		"_AccountAssignment": map[string]interface{}{
			"CostCenter":   hardcodedAssetCostCenter,
			"ProfitCenter": hardcodedAssetProfitCenter,
			"Plant":        row.Plant,
		},
		"_General": map[string]interface{}{
			"FixedAssetDescription":      row.Description,
			"AssetAdditionalDescription": row.Additional,
			"AssetSerialNumber":          row.SerialNumber,
			"FixedAssetOrderDate":        orderDate.Format("2006-01-02"),
			"BaseUnitSAPCode":            "ST",
			"BaseUnitISOCode":            "PCE",
		},
	}
}

// UploadAndPostFixedAssetMasters memvalidasi Excel dan langsung mengirim POST CreateMasterFixedAsset ke SAP.
func (f *FinanceService) UploadAndPostFixedAssetMasters(ctx context.Context, fileName string, data []byte) (*FixedAssetUploadResult, error) {
	rows, errs, err := ParseFixedAssetMasterFile(fileName, data)
	if err != nil {
		return nil, err
	}
	res := &FixedAssetUploadResult{TotalRows: len(rows)}
	if len(errs) > 0 {
		res.Errors = errs
		return res, nil
	}

	ep, err := f.PGRepo.GetSAPEndpointByCode(ctx, model.ServiceFixedAssetCreate)
	if err != nil || ep == nil {
		// Fallback dari FIXED_ASSET GET endpoint
		ep, err = f.PGRepo.GetSAPEndpointByCode(ctx, model.ServiceFixedAsset)
		if err != nil || ep == nil {
			return nil, fmt.Errorf("SAP endpoint '%s' is not registered", model.ServiceFixedAssetCreate)
		}
		cp := *ep
		basePath := strings.TrimRight(cp.EndpointPath, "/")
		cp.CSRFPath = basePath
		cp.EndpointPath = basePath + "/SAP__self.CreateMasterFixedAsset"
		ep = &cp
	}
	if !ep.IsActive {
		return nil, fmt.Errorf("SAP endpoint '%s' is inactive", ep.ServiceCode)
	}

	now := time.Now()
	var upserts []model.FixedAsset
	for _, row := range rows {
		payload := BuildCreateMasterFixedAssetPayload(row, now)
		payloadBytes, _ := json.Marshal(payload)
		_, docNo, respBody, postErr := f.SAPClient.ExecuteOData(ep, "POST", payloadBytes)
		itemRes := FixedAssetCreateItemResult{
			RowNumber:   row.RowNumber,
			CompanyCode: row.CompanyCode,
			AssetClass:  row.AssetClass,
			Description: row.Description,
		}
		if postErr != nil {
			itemRes.Status = "FAILED"
			itemRes.Error = cleanSAPErrorMessage(postErr.Error())
			res.Failed++
			res.Results = append(res.Results, itemRes)
			continue
		}

		masterNo, subNo := extractCreatedFixedAssetNumbers(respBody, docNo)
		itemRes.Status = "CREATED"
		itemRes.MasterFixedAsset = masterNo
		itemRes.FixedAsset = subNo
		res.Created++
		res.Results = append(res.Results, itemRes)

		if masterNo != "" {
			rawJSON := []byte(respBody)
			if !json.Valid(rawJSON) {
				rawJSON = payloadBytes
			}
			upserts = append(upserts, model.FixedAsset{
				CompanyCode:      row.CompanyCode,
				MasterFixedAsset: masterNo,
				FixedAsset:       subNo,
				Description:      row.Description,
				AdditionalDesc:   row.Additional,
				AssetClass:       row.AssetClass,
				CostCenter:       hardcodedAssetCostCenter,
				ProfitCenter:     hardcodedAssetProfitCenter,
				Plant:            row.Plant,
				Raw:              rawJSON,
			})
		}
	}

	if len(upserts) > 0 && f.PGRepo != nil && f.PGRepo.Pool != nil {
		_, _ = f.PGRepo.UpsertFixedAssets(ctx, upserts)
		_ = f.PGRepo.BackfillAssetAcquisitionsMasterFields(ctx)
	}
	return res, nil
}

func extractCreatedFixedAssetNumbers(respBody, fallbackDoc string) (string, string) {
	masterNo := strings.TrimSpace(fallbackDoc)
	subNo := "0"
	var parsed map[string]interface{}
	if err := json.Unmarshal([]byte(respBody), &parsed); err == nil {
		if d, ok := parsed["d"].(map[string]interface{}); ok {
			parsed = d
		}
		if v := str(parsed, "MasterFixedAsset"); v != "" {
			masterNo = v
		}
		if v := str(parsed, "FixedAsset"); v != "" {
			subNo = v
		}
	}
	if subNo == "" {
		subNo = "0"
	}
	return masterNo, subNo
}

// ===================== RICEF 8: Excel Upload Parking Asset Acquisition =====================

type AssetAcquisitionUploadResult struct {
	TotalRows int                    `json:"total_rows"`
	Saved     int                    `json:"saved"`
	Errors    []model.UploadRowError `json:"errors,omitempty"`
}

func AssetAcquisitionTemplateXLSX() ([]byte, error) {
	headers := []string{
		"Reference", "Company Code", "Master Fixed Asset", "Sub Number",
		"Document Date", "Posting Date", "Asset Value Date", "Exchange Rate Date",
		"Currency", "Amount", "Offsetting Account", "Header Text", "Item Text",
	}
	today := time.Now().Format("2006-01-02")
	rows := [][]interface{}{
		{"AQ-2026-0001", "1000", "50000001", "0", today, today, today, today, "IDR", 15000000, "121112", "Akuisisi Aset", "Pengakuan aset pompa"},
	}
	return buildMinimalXLSX("Asset Parking", headers, rows)
}

func ParseAssetAcquisitionFile(fileName string, data []byte, parkedBy string) ([]model.AssetAcquisitionRequest, []model.UploadRowError, error) {
	table, err := readTable(fileName, data)
	if err != nil {
		return nil, nil, newValidation(err.Error())
	}
	hdrRow, col := headerIndex(table)
	if hdrRow < 0 {
		return nil, nil, newValidation("file is empty")
	}
	hasCol := func(aliases ...string) (int, bool) {
		for _, a := range aliases {
			if idx, ok := col[a]; ok {
				return idx, true
			}
		}
		return -1, false
	}
	cRef, okRef := hasCol("reference", "referenceno")
	cCo, okCo := hasCol("companycode")
	cMaster, okMa := hasCol("masterfixedasset", "masterasset")
	cSub, okSub := hasCol("subnumber", "fixedasset")
	cDocD, okDoc := hasCol("documentdate")
	cPostD, okPost := hasCol("postingdate")
	cValD, okVal := hasCol("assetvaluedate", "valuedate")
	cExchD, okExch := hasCol("exchangeratedate", "exchratedate")
	cCur, okCur := hasCol("currency")
	cAmt, okAmt := hasCol("amount")
	cOff, okOff := hasCol("offsettingaccount")
	cHdr, okHdr := hasCol("headertext", "documentheadertext")
	cItm, okItm := hasCol("itemtext")

	var missing []string
	if !okRef {
		missing = append(missing, "Reference")
	}
	if !okMa {
		missing = append(missing, "Master Fixed Asset")
	}
	if !okAmt {
		missing = append(missing, "Amount")
	}
	if !okOff {
		missing = append(missing, "Offsetting Account")
	}
	if len(missing) > 0 {
		return nil, nil, newValidation("required columns missing: " + strings.Join(missing, ", "))
	}

	cell := func(r []string, idx int, ok bool) string {
		if !ok || idx < 0 || idx >= len(r) {
			return ""
		}
		return strings.TrimSpace(r[idx])
	}

	var out []model.AssetAcquisitionRequest
	var errs []model.UploadRowError
	seenRef := map[string]int{}
	today := time.Now().Format("2006-01-02")

	for i := hdrRow + 1; i < len(table); i++ {
		r := table[i]
		if strings.TrimSpace(strings.Join(r, "")) == "" {
			continue
		}
		rowNo := i + 1
		req := model.AssetAcquisitionRequest{
			Reference:          cell(r, cRef, okRef),
			CompanyCode:        cell(r, cCo, okCo),
			MasterFixedAsset:   cell(r, cMaster, okMa),
			FixedAsset:         cell(r, cSub, okSub),
			DocumentDate:       today,
			PostingDate:        today,
			AssetValueDate:     today,
			ExchangeRateDate:   today,
			Currency:           cell(r, cCur, okCur),
			OffsettingAccount:  cell(r, cOff, okOff),
			DocumentHeaderText: cell(r, cHdr, okHdr),
			ItemText:           cell(r, cItm, okItm),
			ParkedBy:           parkedBy,
		}
		if d := cell(r, cDocD, okDoc); d != "" {
			if parsed, ok := parseFlexibleDate(d); ok {
				req.DocumentDate = parsed
			} else {
				errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Document Date", Message: "invalid date"})
			}
		}
		if d := cell(r, cPostD, okPost); d != "" {
			if parsed, ok := parseFlexibleDate(d); ok {
				req.PostingDate = parsed
			} else {
				errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Posting Date", Message: "invalid date"})
			}
		} else {
			// keep today
		}
		if d := cell(r, cValD, okVal); d != "" {
			if parsed, ok := parseFlexibleDate(d); ok {
				req.AssetValueDate = parsed
			} else {
				errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Asset Value Date", Message: "invalid date"})
			}
		}
		if d := cell(r, cExchD, okExch); d != "" {
			if parsed, ok := parseFlexibleDate(d); ok {
				req.ExchangeRateDate = parsed
			} else {
				errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Exchange Rate Date", Message: "invalid date"})
			}
		} else {
			req.ExchangeRateDate = req.PostingDate
		}
		if amt, ok := parseAmount(cell(r, cAmt, okAmt)); !ok || amt <= 0 {
			errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Amount", Message: "must be > 0"})
		} else {
			req.Amount = amt
		}
		if err := ValidateAssetAcquisition(&req); err != nil {
			errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Row", Message: err.Error()})
		}
		if req.Reference != "" {
			if prev, dup := seenRef[req.Reference]; dup {
				errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Reference", Message: fmt.Sprintf("duplicate reference in file (row %d)", prev)})
			}
			seenRef[req.Reference] = rowNo
		}
		out = append(out, req)
	}
	if len(out) == 0 && len(errs) == 0 {
		return nil, nil, newValidation("no data rows")
	}
	return out, errs, nil
}

// UploadAssetAcquisitions memvalidasi file upload dan menyimpannya ke asset_acquisitions dengan status PARKED.
func (f *FinanceService) UploadAssetAcquisitions(ctx context.Context, fileName, uploadedBy string, data []byte) (*AssetAcquisitionUploadResult, error) {
	if strings.TrimSpace(uploadedBy) == "" {
		uploadedBy = "system"
	}
	reqs, errs, err := ParseAssetAcquisitionFile(fileName, data, uploadedBy)
	if err != nil {
		return nil, err
	}
	res := &AssetAcquisitionUploadResult{TotalRows: len(reqs)}
	if len(errs) > 0 {
		res.Errors = errs
		return res, nil
	}

	refs := make([]string, 0, len(reqs))
	for _, r := range reqs {
		refs = append(refs, r.Reference)
	}
	existingRefs, err := f.PGRepo.ExistingAssetReferences(ctx, refs)
	if err != nil {
		return nil, err
	}

	for i := range reqs {
		rowNo := i + 2
		if existingRefs[reqs[i].Reference] {
			errs = append(errs, model.UploadRowError{Row: rowNo, Field: "Reference", Message: fmt.Sprintf("reference %s is already used", reqs[i].Reference)})
			continue
		}
		asset, exists, err := f.PGRepo.GetFixedAsset(ctx, reqs[i].CompanyCode, reqs[i].MasterFixedAsset, reqs[i].FixedAsset)
		if err != nil {
			return nil, err
		}
		if !exists {
			errs = append(errs, model.UploadRowError{
				Row: rowNo, Field: "Master Fixed Asset",
				Message: fmt.Sprintf("asset %s/%s/%s is not synced yet; run Fixed assets pull (RICEF 9) first", reqs[i].CompanyCode, reqs[i].MasterFixedAsset, reqs[i].FixedAsset),
			})
			continue
		}
		enrichAssetReqFromMaster(&reqs[i], asset)
	}
	if len(errs) > 0 {
		res.Errors = errs
		return res, nil
	}

	saved, err := f.PGRepo.CreateAssetAcquisitionsBatch(ctx, reqs)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, newValidation("one or more references are already used")
		}
		return nil, err
	}
	res.Saved = len(saved)
	return res, nil
}

package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

// PODPConditionTemplateHeaders mengikuti "Template PO DP and TAX.xlsx".
var PODPConditionTemplateHeaders = []string{"ponum", "polinenum", "taxcode1", "dppercent", "dpdate", "currency"}

type PODPConditionUploadResult struct {
	BatchID   string                 `json:"batch_id"`
	TotalRows int                    `json:"total_rows"`
	Saved     int                    `json:"saved"`
	POCount   int                    `json:"po_count"`
	Errors    []model.UploadRowError `json:"errors,omitempty"`
}

type PODPConditionSyncResult struct {
	Requested int                     `json:"requested"`
	Synced    int                     `json:"synced"`
	Failed    int                     `json:"failed"`
	Skipped   int                     `json:"skipped"`
	Details   []PODPConditionSyncItem `json:"details"`
}

type PODPConditionSyncItem struct {
	PONum       string `json:"ponum"`
	SAPPONumber string `json:"sap_po_number,omitempty"`
	Status      string `json:"status"`
	Message     string `json:"message,omitempty"`
}

// PODPConditionTemplateXLSX menghasilkan file .xlsx contoh sesuai Template PO DP and TAX.xlsx.
func PODPConditionTemplateXLSX() ([]byte, error) {
	rows := [][]interface{}{
		{"45000010135", 1, "11", 20, "2026-11-30", "IDR"},
		{"45000010135", 2, "11", 20, "2026-11-30", "IDR"},
		{"45000010405", 1, "11", 40, "2026-11-30", "USD"},
		{"45000010405", 2, "11", 40, "2026-11-30", "USD"},
	}
	return buildMinimalXLSX("PO DP and TAX", PODPConditionTemplateHeaders, rows)
}

func poDPCondHeaderKey(h string) string {
	switch poHeaderKey(h) {
	case "dppercentage":
		return "dppercent"
	case "dpreqdate", "downpaymentduedate":
		return "dpdate"
	case "currencycode", "documentcurrency":
		return "currency"
	default:
		return poHeaderKey(h)
	}
}

// ParsePODPConditionFile memvalidasi file upload Template PO DP and TAX.xlsx (.xlsx / .csv).
func ParsePODPConditionFile(fileName string, data []byte) ([]repository.PODPConditionLine, []model.UploadRowError, error) {
	table, err := readTable(fileName, data)
	if err != nil {
		return nil, nil, newValidation(err.Error())
	}
	hdrRow := -1
	col := map[string]int{}
	for i, r := range table {
		if strings.TrimSpace(strings.Join(r, "")) == "" {
			continue
		}
		hdrRow = i
		for c, h := range r {
			col[poDPCondHeaderKey(h)] = c
		}
		break
	}
	if hdrRow < 0 {
		return nil, nil, newValidation("file is empty")
	}
	var missing []string
	for _, req := range []string{"ponum", "polinenum"} {
		if _, ok := col[req]; !ok {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		return nil, nil, newValidation("required columns missing: " + strings.Join(missing, ", ") + " (use Download Template)")
	}

	get := func(r []string, key string) string {
		if i, ok := col[key]; ok && i < len(r) {
			return strings.TrimSpace(r[i])
		}
		return ""
	}

	var lines []repository.PODPConditionLine
	var errs []model.UploadRowError
	seen := map[string]int{}
	headerOf := map[string]repository.PODPConditionLine{}

	for i := hdrRow + 1; i < len(table); i++ {
		r := table[i]
		if strings.TrimSpace(strings.Join(r, "")) == "" {
			continue
		}
		rowNo := i + 1
		addErr := func(field, msg string) {
			errs = append(errs, model.UploadRowError{Row: rowNo, Field: field, Message: msg})
		}

		l := repository.PODPConditionLine{
			RowNumber: rowNo,
			PONum:     get(r, "ponum"),
			TaxCode1:  get(r, "taxcode1"),
			Currency:  strings.ToUpper(get(r, "currency")),
		}
		if l.PONum == "" {
			addErr("ponum", "required")
		}
		if n, ok := parseAmount(get(r, "polinenum")); !ok || n <= 0 || n != float64(int(n)) {
			addErr("polinenum", "must be a whole number > 0")
		} else {
			l.POLineNum = int(n)
		}
		if s := get(r, "dppercent"); s != "" {
			p, ok := parseAmount(strings.TrimSuffix(s, "%"))
			if !ok || p < 0 || p > 100 {
				addErr("dppercent", "must be 0-100")
			} else {
				l.DPPercentage = math.Round(p*100) / 100
			}
		}
		if d := get(r, "dpdate"); d != "" {
			parsed, ok := parseFlexibleDate(d)
			if !ok {
				addErr("dpdate", "invalid date (use YYYY-MM-DD)")
			} else {
				l.DPDate = parsed
			}
		}
		if l.DPPercentage > 0 && l.DPDate == "" {
			addErr("dpdate", "required when dppercent > 0")
		}
		if l.DPPercentage > 0 && l.Currency == "" {
			addErr("currency", "required when dppercent > 0")
		}
		if l.PONum != "" && l.POLineNum > 0 {
			key := fmt.Sprintf("%s#%d", l.PONum, l.POLineNum)
			if prev, dup := seen[key]; dup {
				addErr("polinenum", fmt.Sprintf("duplicate of PO %s line %d (row %d)", l.PONum, l.POLineNum, prev))
			}
			seen[key] = rowNo
		}
		if h, ok := headerOf[l.PONum]; ok && l.PONum != "" {
			if h.DPPercentage != l.DPPercentage {
				addErr("dppercent", fmt.Sprintf("differs from other lines of PO %s (%.2f vs %.2f)", l.PONum, h.DPPercentage, l.DPPercentage))
			}
			if h.DPDate != l.DPDate {
				addErr("dpdate", fmt.Sprintf("differs from other lines of PO %s (%q vs %q)", l.PONum, h.DPDate, l.DPDate))
			}
			if h.Currency != l.Currency {
				addErr("currency", fmt.Sprintf("differs from other lines of PO %s (%q vs %q)", l.PONum, h.Currency, l.Currency))
			}
		} else if l.PONum != "" {
			headerOf[l.PONum] = l
		}
		lines = append(lines, l)
	}
	if len(lines) == 0 && len(errs) == 0 {
		return nil, nil, newValidation("no data rows")
	}
	return lines, errs, nil
}

func (s *SyncService) UploadPODPCondition(ctx context.Context, fileName string, data []byte, uploadedBy string) (PODPConditionUploadResult, error) {
	res := PODPConditionUploadResult{BatchID: strings.ReplaceAll(fmt.Sprintf("DPDRG-%s", time.Now().Format("20060102150405.000")), ".", "")}
	lines, errs, err := ParsePODPConditionFile(fileName, data)
	if err != nil {
		return res, err
	}
	inLines := map[int]bool{}
	pos := map[string]bool{}
	for _, l := range lines {
		inLines[l.RowNumber] = true
		pos[l.PONum] = true
	}
	extraErrRows := map[int]bool{}
	for _, e := range errs {
		if !inLines[e.Row] {
			extraErrRows[e.Row] = true
		}
	}
	res.TotalRows = len(lines) + len(extraErrRows)
	res.POCount = len(pos)

	ponums := make([]string, 0, len(pos))
	for po := range pos {
		ponums = append(ponums, po)
	}
	synced, err := s.PGRepo.SyncedPODPConditionPONums(ctx, ponums)
	if err != nil {
		return res, err
	}
	for _, l := range lines {
		if sapPO, ok := synced[l.PONum]; ok {
			errs = append(errs, model.UploadRowError{Row: l.RowNumber, Field: "ponum",
				Message: fmt.Sprintf("PO %s is already sent or being sent to SAP (SAP PO %s)", l.PONum, sapPO)})
		}
	}
	if len(errs) > 0 {
		res.Errors = errs
		return res, nil
	}
	saved, err := s.PGRepo.UpsertPODPCondition(ctx, res.BatchID, uploadedBy, lines)
	res.Saved = saved
	return res, err
}

func (s *SyncService) SyncPODPCondition(ctx context.Context, ids []int64, allPending bool) (PODPConditionSyncResult, error) {
	var res PODPConditionSyncResult
	if !allPending && len(ids) == 0 {
		return res, newValidation("select rows to send or use Sync All Pending")
	}
	poNums, err := s.PGRepo.PODPConditionPONums(ctx, ids, allPending)
	if err != nil {
		return res, err
	}
	if len(poNums) > maxPOOutstandingPerSync {
		poNums = poNums[:maxPOOutstandingPerSync]
	}
	res.Requested = len(poNums)
	ep, epErr := s.PGRepo.GetSAPEndpointByCode(ctx, envOr("PO_OUTSTANDING_ENDPOINT_CODE", "PO"))

	for _, poNum := range poNums {
		item := PODPConditionSyncItem{PONum: poNum}
		lines, err := s.PGRepo.ClaimPODPCondition(ctx, poNum)
		if err != nil {
			return res, err
		}
		if len(lines) == 0 {
			item.Status, item.Message = "SKIPPED", "already sent or in progress"
			res.Skipped++
			res.Details = append(res.Details, item)
			continue
		}
		lineIDs := make([]int64, len(lines))
		for i, l := range lines {
			lineIDs[i] = l.ID
		}
		sapPO, sapPayload, sendErr := s.sendPODPCondition(ctx, ep, epErr, lines)
		groupID := "GRP-PO_DP_DRG1-" + poNum
		if sendErr != nil {
			item.Status, item.Message = "FAILED", sendErr.Error()
			res.Failed++
			_ = s.PGRepo.FinishPODPCondition(ctx, lineIDs, "", sendErr.Error(), string(sapPayload))
			_ = s.PGRepo.InsertIntegrationLog(ctx, groupID, "MIDDLEWARE", "SAP GROW", "PO_DP_DRG1", poNum, "FAILED", sendErr.Error(), "Upload PO DP & DRG1 gagal: "+sendErr.Error())
		} else {
			item.Status, item.SAPPONumber = "SYNCED", sapPO
			res.Synced++
			_ = s.PGRepo.FinishPODPCondition(ctx, lineIDs, sapPO, "", string(sapPayload))
			_ = s.PGRepo.InsertIntegrationLog(ctx, groupID, "MIDDLEWARE", "SAP GROW", "PO_DP_DRG1", poNum, "SUCCESS", "", "Upload PO DP & DRG1 terkirim (SAP PO "+sapPO+")")
		}
		res.Details = append(res.Details, item)
	}
	return res, nil
}

func (s *SyncService) sendPODPCondition(ctx context.Context, ep *model.SAPEndpoint, epErr error, lines []repository.PODPConditionLine) (string, []byte, error) {
	if epErr != nil || ep == nil {
		return "", nil, fmt.Errorf("SAP PO endpoint not found in SAP Integration: %v", epErr)
	}
	if !ep.IsActive {
		return "", nil, fmt.Errorf("SAP endpoint %s is inactive", ep.ServiceCode)
	}
	if len(lines) == 0 {
		return "", nil, fmt.Errorf("PO has no lines")
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i].POLineNum < lines[j].POLineNum })

	if s.PGRepo != nil {
		if gBase := s.PGRepo.GetEffectiveGlobalBaseURL(ctx); gBase != "" {
			cp := *ep
			cp.BaseURL = gBase
			ep = &cp
		}
	}

	sapPONum := ConvertMaximoPOToSAP(lines[0].PONum)
	root := client.ServiceRoot(ep.EndpointPath)
	if root == "" {
		root = "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001"
	}
	csrfPath := root + "/PurchaseOrder"

	type stepAudit struct {
		Step    string      `json:"step"`
		Method  string      `json:"method"`
		Path    string      `json:"path"`
		Payload interface{} `json:"payload,omitempty"`
	}
	var auditSteps []stepAudit
	marshalAudit := func() []byte {
		b, _ := json.Marshal(map[string]interface{}{
			"purchase_order": sapPONum,
			"requests":       auditSteps,
		})
		return b
	}

	// 1. Edit DP Header jika dppercent > 0 (bila kosong/0, tidak PATCH DP sesuai FSD)
	if lines[0].DPPercentage > 0 {
		docCurrency := strings.ToUpper(strings.TrimSpace(lines[0].Currency))
		if docCurrency == "" {
			docCurrency = firstNonEmpty(strings.ToUpper(strings.TrimSpace(s.dv(ctx, "PO_DEFAULT_CURRENCY"))), "IDR")
		}
		dpPayload := map[string]interface{}{
			"DownPaymentType":               "V",
			"DownPaymentPercentageOfTotAmt": math.Round(lines[0].DPPercentage*100) / 100,
			"DownPaymentAmount":             0,
			"DocumentCurrency":              docCurrency,
		}
		if lines[0].DPDate != "" {
			dpPayload["DownPaymentDueDate"] = lines[0].DPDate
		}
		dpBytes, _ := json.Marshal(dpPayload)
		patchEP := *ep
		patchEP.EndpointPath = fmt.Sprintf("%s/PurchaseOrder('%s')", root, sapPONum)
		patchEP.CSRFPath = csrfPath
		auditSteps = append(auditSteps, stepAudit{Step: "PATCH DP Header", Method: "PATCH", Path: patchEP.EndpointPath, Payload: dpPayload})
		if _, _, _, err := s.SAPClient.ExecuteOData(&patchEP, "PATCH", dpBytes); err != nil {
			return "", marshalAudit(), fmt.Errorf("PATCH DP Header PO %s failed: %w", sapPONum, err)
		}
	}

	// 2. Update/Post DRG1 per line item: bila DRG1 sudah ada -> DELETE dulu, lalu POST DRG1 (rate = 0 bila blank/null).
	for _, l := range lines {
		itemNum := fmt.Sprintf("%d", l.POLineNum)
		itemNum5Digit := fmt.Sprintf("%05d", l.POLineNum)
		elements, fetchErr := s.fetchPOItemPricingElements(ep, root, sapPONum, itemNum, itemNum5Digit)
		if fetchErr == nil && len(elements) > 0 {
			for i := range elements {
				el := &elements[i]
				if strings.EqualFold(el.ConditionType, "DRG1") || strings.TrimLeft(strings.TrimSpace(el.PricingProcedureStep), "0") == "200" {
					if el.PricingDocument != "" {
						pDocItem := "000001"
						if strings.TrimSpace(el.PricingDocumentItem) != "" {
							pDocItem = strings.TrimSpace(el.PricingDocumentItem)
						}
						pStep := "200"
						if strings.TrimSpace(el.PricingProcedureStep) != "" {
							pStep = strings.TrimSpace(el.PricingProcedureStep)
						}
						pCounter := "001"
						if strings.TrimSpace(el.PricingProcedureCounter) != "" {
							pCounter = strings.TrimSpace(el.PricingProcedureCounter)
						}
						delEP := *ep
						delEP.EndpointPath = fmt.Sprintf("%s/PurOrderItemPricingElement(PurchaseOrder='%s',PurchaseOrderItem='%s',PricingDocument='%s',PricingDocumentItem='%s',PricingProcedureStep='%s',PricingProcedureCounter='%s')",
							root, sapPONum, itemNum5Digit, el.PricingDocument, pDocItem, pStep, pCounter)
						delEP.CSRFPath = csrfPath
						auditSteps = append(auditSteps, stepAudit{Step: "DELETE DRG1 Item " + itemNum, Method: "DELETE", Path: delEP.EndpointPath})
						code, _, _, delErr := s.SAPClient.ExecuteOData(&delEP, "DELETE", nil)
						if delErr != nil && code != 404 {
							return "", marshalAudit(), fmt.Errorf("DELETE existing DRG1 PO %s line %s failed: %w", sapPONum, itemNum, delErr)
						}
					}
					break
				}
			}
		}

		rate := parseTaxRate(l.TaxCode1)
		postTaxPayload := map[string]interface{}{
			"ConditionType":          "DRG1",
			"ConditionRateAmount":    rate,
			"ConditionRateRatioUnit": "%",
		}
		postTaxEP := *ep
		postTaxEP.EndpointPath = fmt.Sprintf("%s/PurchaseOrderItem/%s/%s/_PurOrdPricingElement", root, sapPONum, itemNum)
		postTaxEP.CSRFPath = csrfPath
		postTaxBytes, _ := json.Marshal(postTaxPayload)
		auditSteps = append(auditSteps, stepAudit{Step: "POST DRG1 Item " + itemNum, Method: "POST", Path: postTaxEP.EndpointPath, Payload: postTaxPayload})
		if _, _, _, err := s.SAPClient.ExecuteOData(&postTaxEP, "POST", postTaxBytes); err != nil {
			return "", marshalAudit(), fmt.Errorf("POST DRG1 PO %s line %s failed: %w", sapPONum, itemNum, err)
		}
	}

	return sapPONum, marshalAudit(), nil
}

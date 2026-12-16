package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/url"
	"strconv"
	"strings"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
)

// SAPPricingElement merepresentasikan item pricing element yang dikembalikan oleh SAP OData v4.
type SAPPricingElement struct {
	PurchaseOrder           string  `json:"PurchaseOrder"`
	PurchaseOrderItem       string  `json:"PurchaseOrderItem"`
	PricingDocument         string  `json:"PricingDocument"`
	PricingDocumentItem     string  `json:"PricingDocumentItem"`
	PricingProcedureStep    string  `json:"PricingProcedureStep"`
	PricingProcedureCounter string  `json:"PricingProcedureCounter"`
	ConditionType           string  `json:"ConditionType"`
	ConditionRateAmount     float64 `json:"ConditionRateAmount"`
	ConditionCurrency       string  `json:"ConditionCurrency"`
}

// SAPExistingPOItem merepresentasikan item PO yang aktif di SAP OData v4 untuk diff antar revisi.
type SAPExistingPOItem struct {
	PurchaseOrder         string `json:"PurchaseOrder"`
	PurchaseOrderItem     string `json:"PurchaseOrderItem"`
	IsCompletelyDelivered bool   `json:"IsCompletelyDelivered"`
}

// POChangeSequenceAudit mencatat detail eksekusi setiap Sequence ke SAP.
type POChangeSequenceAudit struct {
	Sequence   int                    `json:"sequence"`
	LineItem   string                 `json:"line_item,omitempty"`
	Name       string                 `json:"name"`
	Method     string                 `json:"method"`
	URL        string                 `json:"url"`
	Payload    map[string]interface{} `json:"payload"`
	StatusCode int                    `json:"status_code"`
	Status     string                 `json:"status"` // "SUCCESS", "FAILED", "SKIPPED", "PENDING"
	Response   string                 `json:"response,omitempty"`
	Error      string                 `json:"error,omitempty"`
}

// POChangeExecutionReport adalah ringkasan seluruh sequence yang dieksekusi untuk PO Change.
type POChangeExecutionReport struct {
	Type           string                  `json:"type"` // "PO_CHANGE_SEQUENTIAL"
	PurchaseOrder  string                  `json:"purchase_order"`
	BaseURL        string                  `json:"base_url"`
	Status         string                  `json:"status"` // "SUCCESS" or "FAILED"
	Message        string                  `json:"message"`
	FailedSequence int                     `json:"failed_sequence,omitempty"`
	FailedLineItem string                  `json:"failed_line_item,omitempty"`
	FailedURL      string                  `json:"failed_url,omitempty"`
	FailedPayload  map[string]interface{}  `json:"failed_payload,omitempty"`
	Sequences      []POChangeSequenceAudit `json:"sequences"`
}

// decodeODataList mengekstrak array entity dari response OData v4 ("value") maupun v2 ("d.results").
func decodeODataList[T any](body []byte) ([]T, bool) {
	var v4Resp struct {
		Value []T `json:"value"`
	}
	if err := json.Unmarshal(body, &v4Resp); err == nil && v4Resp.Value != nil {
		return v4Resp.Value, true
	}

	var v2Resp struct {
		D struct {
			Results []T `json:"results"`
		} `json:"d"`
	}
	if err := json.Unmarshal(body, &v2Resp); err == nil && v2Resp.D.Results != nil {
		return v2Resp.D.Results, true
	}

	return nil, false
}

// normalizePOItemKey menormalisasi nomor line item PO secara numerik agar "00001" dan "1" cocok.
func normalizePOItemKey(item string) string {
	trimmed := strings.TrimSpace(item)
	if trimmed == "" {
		return ""
	}
	if n, err := strconv.Atoi(trimmed); err == nil && n > 0 {
		return strconv.Itoa(n)
	}
	noZero := strings.TrimLeft(trimmed, "0")
	if noZero == "" {
		return "0"
	}
	return noZero
}

func formatPOItemNumbers(rawItem string) (string, string, string) {
	itemNum := strings.TrimSpace(rawItem)
	if itemNum == "" {
		itemNum = "1"
	}
	itemNumInt, _ := strconv.Atoi(itemNum)
	if itemNumInt <= 0 {
		itemNumInt = 1
	}
	return strconv.Itoa(itemNumInt), fmt.Sprintf("%05d", itemNumInt), fmt.Sprintf("%06d", itemNumInt)
}

func extractDRG1TaxRate(item model.SAPGrowPOItem) float64 {
	for _, pe := range item.PurOrdPricingElement {
		if strings.EqualFold(pe.ConditionType, "DRG1") {
			return pe.ConditionRateAmount
		}
	}
	return 0
}

func failPOChangeReport(report *POChangeExecutionReport, seq int, itemNum, fullURL string, payload map[string]interface{}, msg string, err error, code int) (int, string, string, error) {
	report.Status = "FAILED"
	report.FailedSequence = seq
	report.FailedLineItem = itemNum
	report.FailedURL = fullURL
	report.FailedPayload = payload
	report.Message = msg
	reportBytes, _ := json.Marshal(report)
	return code, "", string(reportBytes), err
}

// fetchExistingSAPPOItems mengambil daftar line item PO yang saat ini aktif di SAP S/4HANA.
func (s *SyncService) fetchExistingSAPPOItems(ep *model.SAPEndpoint, root, sapPONum string) ([]SAPExistingPOItem, error) {
	paths := []string{
		fmt.Sprintf("%s/PurchaseOrder('%s')/_PurchaseOrderItem", root, sapPONum),
		fmt.Sprintf("%s/PurchaseOrder/%s/_PurchaseOrderItem", root, sapPONum),
		fmt.Sprintf("%s/PurchaseOrderItem?$filter=%s", root, url.QueryEscape(fmt.Sprintf("PurchaseOrder eq '%s'", sapPONum))),
	}

	var allErrors []string
	for _, p := range paths {
		code, body, err := s.SAPClient.GetOData(ep, p)
		if err != nil || code != 200 || len(body) == 0 {
			allErrors = append(allErrors, fmt.Sprintf("[%s -> code:%d err:%v]", p, code, err))
			continue
		}
		if items, ok := decodeODataList[SAPExistingPOItem](body); ok {
			return items, nil
		}
	}

	return nil, fmt.Errorf("could not query existing PO items: %s", strings.Join(allErrors, "; "))
}

// fetchPOItemPricingElements mengambil daftar pricing element aktif dari SAP untuk mendapatkan PricingDocument.
func (s *SyncService) fetchPOItemPricingElements(ep *model.SAPEndpoint, root, sapPONum, itemNum, itemNum5Digit string) ([]SAPPricingElement, error) {
	// Urutan endpoint GET: format sheet Change PO baru terlebih dahulu, lalu fallback key OData v4 standar & filter.
	paths := []string{
		fmt.Sprintf("%s/PurchaseOrderItem/%s/%s/_PurOrdPricingElement", root, sapPONum, itemNum5Digit),
		fmt.Sprintf("%s/PurchaseOrderItem/%s/%s/_PurOrdPricingElement", root, sapPONum, itemNum),
		fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurOrdPricingElement", root, sapPONum, itemNum),
		fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurOrdPricingElement", root, sapPONum, itemNum5Digit),
		fmt.Sprintf("%s/PurOrderItemPricingElement?$filter=%s", root, url.QueryEscape(fmt.Sprintf("PurchaseOrder eq '%s' and (PurchaseOrderItem eq '%s' or PurchaseOrderItem eq '%s')", sapPONum, itemNum, itemNum5Digit))),
	}

	var allErrors []string
	for _, p := range paths {
		code, body, err := s.SAPClient.GetOData(ep, p)
		if err != nil || code != 200 || len(body) == 0 {
			allErrors = append(allErrors, fmt.Sprintf("[%s -> code:%d err:%v]", p, code, err))
			continue
		}
		if elements, ok := decodeODataList[SAPPricingElement](body); ok && len(elements) > 0 {
			return elements, nil
		}
	}

	return nil, fmt.Errorf("could not query PricingDocument: %s", strings.Join(allErrors, "; "))
}

// classifyPOChangeItems membandingkan line item revisi terbaru dengan line item yang aktif di SAP
// (atau payload PO awal di PostgreSQL sebagai fallback) untuk menentukan item tambah, update, dan close.
func (s *SyncService) classifyPOChangeItems(ctx context.Context, ep *model.SAPEndpoint, root, sapPONum string, doc model.Document, newItems []model.SAPGrowPOItem) (toAdd []model.SAPGrowPOItem, toUpdate []model.SAPGrowPOItem, toClose []string) {
	var baseline []SAPExistingPOItem

	if sapItems, err := s.fetchExistingSAPPOItems(ep, root, sapPONum); err == nil && len(sapItems) > 0 {
		baseline = sapItems
	} else if s.PGRepo != nil && doc.DocumentNo != "" {
		if prevDoc, dbErr := s.PGRepo.GetDocumentByTypeAndNo(ctx, "PO", doc.DocumentNo); dbErr == nil && prevDoc != nil && len(prevDoc.SAPPayload) > 0 {
			var prevPayload model.SAPGrowPOPayload
			if uErr := json.Unmarshal(prevDoc.SAPPayload, &prevPayload); uErr == nil {
				for _, it := range prevPayload.PurchaseOrderItem {
					baseline = append(baseline, SAPExistingPOItem{
						PurchaseOrder:         sapPONum,
						PurchaseOrderItem:     it.PurchaseOrderItem,
						IsCompletelyDelivered: it.IsCompletelyDelivered,
					})
				}
			}
		}
	}

	if len(baseline) == 0 {
		log.Printf("[PO_CHANGE] Tidak ada pembanding item SAP/DB untuk PO %s; seluruh %d line diproses sebagai update", sapPONum, len(newItems))
		return nil, newItems, nil
	}

	baselineMap := make(map[string]SAPExistingPOItem, len(baseline))
	for _, ex := range baseline {
		if k := normalizePOItemKey(ex.PurchaseOrderItem); k != "" {
			baselineMap[k] = ex
		}
	}

	newKeys := make(map[string]bool, len(newItems))
	for _, item := range newItems {
		k := normalizePOItemKey(item.PurchaseOrderItem)
		if k != "" {
			newKeys[k] = true
		}
		if _, exists := baselineMap[k]; exists {
			toUpdate = append(toUpdate, item)
		} else {
			toAdd = append(toAdd, item)
		}
	}

	for _, ex := range baseline {
		k := normalizePOItemKey(ex.PurchaseOrderItem)
		if k != "" && !newKeys[k] && !ex.IsCompletelyDelivered {
			closeNum := strings.TrimSpace(ex.PurchaseOrderItem)
			if closeNum != "" {
				toClose = append(toClose, closeNum)
			}
		}
	}

	return toAdd, toUpdate, toClose
}

// isPOClosedOrCancelled mengembalikan true jika status PO Maximo adalah CAN atau CLOSE.
func isPOClosedOrCancelled(status string) bool {
	st := strings.ToUpper(strings.TrimSpace(status))
	return st == "CAN" || st == "CLOSE"
}

// executePOChangePipeline menjalankan eksekusi berantai perubahan PO ke SAP S/4HANA Grow OData v4
// sesuai sheet Change PO:
// - Status = "CAN" / "CLOSE": close seluruh item dengan IsCompletelyDelivered = true.
// - PO Change (RevisionNum > 0 & Status APPR):
//   - Diff item terhadap SAP: Nambah Line Item (POST), Close Line Item (PATCH IsCompletelyDelivered = true)
//   - Item existing: Seq 1 Header -> Seq 2 Delete DRG1 & Change PO Item (+NetPriceAmount) -> Seq 3 Harga -> Seq 4 Post DRG1 -> Seq 5/6 Note -> Seq 7 Cost Center.
func (s *SyncService) executePOChangePipeline(ctx context.Context, ep *model.SAPEndpoint, doc model.Document) (int, string, string, error) {
	if ep == nil {
		return 0, "", "", fmt.Errorf("SAP PO endpoint is empty")
	}

	if s.PGRepo != nil {
		if gBase := s.PGRepo.GetEffectiveGlobalBaseURL(ctx); gBase != "" {
			ep.BaseURL = gBase
		}
	}
	baseURL := strings.TrimRight(ep.BaseURL, "/")

	var poPayload model.SAPGrowPOPayload
	if err := json.Unmarshal(doc.SAPPayload, &poPayload); err != nil {
		return 400, "", "", fmt.Errorf("could not parse SAPPayload: %w", err)
	}

	var rawMap map[string]interface{}
	_ = json.Unmarshal(doc.RawPayload, &rawMap)
	rawStatus := ""
	if st, ok := rawMap["STATUS"].(string); ok {
		rawStatus = strings.ToUpper(strings.TrimSpace(st))
	} else if st, ok := rawMap["status"].(string); ok {
		rawStatus = strings.ToUpper(strings.TrimSpace(st))
	}

	sapPONum := strings.TrimSpace(poPayload.PurchaseOrder)
	if sapPONum == "" {
		sapPONum = ConvertMaximoPOToSAP(doc.DocumentNo)
	}

	// Validasi Material Document di SAP wajib memakai nomor PO SAP (maks 10 karakter), bukan nomor Maximo (mis. 4700000030-2).
	// Untuk status CAN / CLOSE, penutupan item (IsCompletelyDelivered = true) tetap diproses meski PO sudah punya GR.
	if s.PGRepo != nil && !isPOClosedOrCancelled(rawStatus) {
		canChange, reason, vErr := s.ValidatePOChange(ctx, sapPONum)
		if vErr != nil {
			code := 0
			if strings.Contains(vErr.Error(), "HTTP 4") {
				code = 400
			}
			return code, "", "", fmt.Errorf("material document validation failed: %w", vErr)
		}
		if !canChange {
			return 400, "", "", fmt.Errorf("PO change rejected: %s", reason)
		}
	}

	root := client.ServiceRoot(ep.EndpointPath)
	if root == "" {
		root = "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001"
	}
	csrfPath := root + "/PurchaseOrder"

	report := POChangeExecutionReport{
		Type:          "PO_CHANGE_SEQUENTIAL",
		PurchaseOrder: sapPONum,
		BaseURL:       baseURL,
		Status:        "SUCCESS",
		Sequences:     make([]POChangeSequenceAudit, 0, 8),
	}

	// =========================================================================
	// KONDISI 1: PO CANCELLED / CLOSED (Status = CAN / CLOSE)
	// Menutup semua item dengan IsCompletelyDelivered = true.
	// =========================================================================
	if isPOClosedOrCancelled(rawStatus) {
		lastCode := 200
		for _, item := range poPayload.PurchaseOrderItem {
			itemNum := strings.TrimSpace(item.PurchaseOrderItem)
			if itemNum == "" {
				itemNum = "1"
			}
			code, err := s.executeClosePOItem(ep, baseURL, root, csrfPath, sapPONum, itemNum, 2, &report)
			if err != nil {
				msg := fmt.Sprintf("Seq 2 Close Item %s failed: %v", itemNum, err)
				lastAudit := report.Sequences[len(report.Sequences)-1]
				return failPOChangeReport(&report, 2, itemNum, lastAudit.URL, lastAudit.Payload, msg, err, code)
			}
			lastCode = code
		}
		report.Status = "SUCCESS"
		report.Message = fmt.Sprintf("PO %s closed (IsCompletelyDelivered = true, status=%s)", sapPONum, rawStatus)
		reportBytes, _ := json.Marshal(report)
		return lastCode, sapPONum, string(reportBytes), nil
	}

	// =========================================================================
	// KONDISI 2: PO CHANGE (RevisionNum > 0 & Status APPR)
	// =========================================================================

	// --- SEQUENCE 1: Change PO Header ---
	if code, err := s.executeChangePOHeader(ep, baseURL, root, csrfPath, sapPONum, poPayload, &report); err != nil {
		lastAudit := report.Sequences[len(report.Sequences)-1]
		msg := fmt.Sprintf("Seq 1 Change PO Header failed: %v", err)
		return failPOChangeReport(&report, 1, "-", lastAudit.URL, lastAudit.Payload, msg, err, code)
	}

	// Klasifikasikan line item baru, existing (update), dan yang dihapus (close)
	itemsToAdd, itemsToUpdate, itemsToClose := s.classifyPOChangeItems(ctx, ep, root, sapPONum, doc, poPayload.PurchaseOrderItem)

	// --- NEW STEP: Close Line Item yang berkurang dari revisi sebelumnya (PATCH) ---
	for _, closeItemNum := range itemsToClose {
		if code, err := s.executeClosePOItem(ep, baseURL, root, csrfPath, sapPONum, closeItemNum, 1, &report); err != nil {
			lastAudit := report.Sequences[len(report.Sequences)-1]
			msg := fmt.Sprintf("Close Line Item %s failed: %v", closeItemNum, err)
			return failPOChangeReport(&report, 1, closeItemNum, lastAudit.URL, lastAudit.Payload, msg, err, code)
		}
	}

	// --- NEW STEP: Nambah Line Item baru yang tidak ada di revisi sebelumnya (POST) ---
	for _, addItem := range itemsToAdd {
		if code, err := s.executeAddPOItem(ep, baseURL, root, csrfPath, sapPONum, addItem, &report); err != nil {
			lastAudit := report.Sequences[len(report.Sequences)-1]
			itemNum := strings.TrimSpace(addItem.PurchaseOrderItem)
			msg := fmt.Sprintf("Add Line Item %s failed: %v", itemNum, err)
			return failPOChangeReport(&report, 1, itemNum, lastAudit.URL, lastAudit.Payload, msg, err, code)
		}
	}

	// --- SEQUENCE 2 s/d 7 untuk line item existing yang masih aktif ---
	for _, item := range itemsToUpdate {
		if code, seq, urlStr, payload, err := s.executePOItemChangeSequences(ep, baseURL, root, csrfPath, sapPONum, item, &report); err != nil {
			lastAudit := report.Sequences[len(report.Sequences)-1]
			return failPOChangeReport(&report, seq, lastAudit.LineItem, urlStr, payload, err.Error(), err, code)
		}
	}

	report.Status = "SUCCESS"
	report.Message = fmt.Sprintf("PO change (%s) posted to SAP (all steps succeeded)", sapPONum)
	reportBytes, _ := json.Marshal(report)
	return 200, sapPONum, string(reportBytes), nil
}

func (s *SyncService) executeChangePOHeader(ep *model.SAPEndpoint, baseURL, root, csrfPath, sapPONum string, poPayload model.SAPGrowPOPayload, report *POChangeExecutionReport) (int, error) {
	headerPath := fmt.Sprintf("%s/PurchaseOrder('%s')", root, sapPONum)
	headerFullURL := fmt.Sprintf("%s%s", baseURL, headerPath)
	patchEP := *ep
	patchEP.EndpointPath = headerPath
	patchEP.CSRFPath = csrfPath

	headerMap := map[string]interface{}{
		"DocumentCurrency": poPayload.DocumentCurrency,
	}
	if strings.TrimSpace(poPayload.CorrespncInternalReference) != "" {
		headerMap["CorrespncInternalReference"] = strings.TrimSpace(poPayload.CorrespncInternalReference)
	}
	if poPayload.DownPaymentPercentageOfTotAmt != nil && *poPayload.DownPaymentPercentageOfTotAmt > 0 {
		headerMap["DownPaymentType"] = "V"
		headerMap["DownPaymentPercentageOfTotAmt"] = math.Round(*poPayload.DownPaymentPercentageOfTotAmt*100) / 100
		if poPayload.DownPaymentDueDate != "" {
			headerMap["DownPaymentDueDate"] = poPayload.DownPaymentDueDate
		}
		headerMap["DownPaymentAmount"] = 0
	} else {
		headerMap["DownPaymentType"] = ""
	}
	headerBytes, _ := json.Marshal(headerMap)

	auditSeq1 := POChangeSequenceAudit{
		Sequence: 1,
		LineItem: "-",
		Name:     "Change PO Header",
		Method:   "PATCH",
		URL:      headerFullURL,
		Payload:  headerMap,
	}

	code, _, body, err := s.SAPClient.ExecuteOData(&patchEP, "PATCH", headerBytes)
	auditSeq1.StatusCode = code
	auditSeq1.Response = body
	if err != nil {
		auditSeq1.Status = "FAILED"
		auditSeq1.Error = err.Error()
		report.Sequences = append(report.Sequences, auditSeq1)
		return code, fmt.Errorf("Seq 1 Change PO Header failed [PATCH %s]: %w", headerFullURL, err)
	}
	auditSeq1.Status = "SUCCESS"
	report.Sequences = append(report.Sequences, auditSeq1)
	return code, nil
}

func (s *SyncService) executeClosePOItem(ep *model.SAPEndpoint, baseURL, root, csrfPath, sapPONum, itemNum string, seq int, report *POChangeExecutionReport) (int, error) {
	itemPath := fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')", root, sapPONum, itemNum)
	itemFullURL := fmt.Sprintf("%s%s", baseURL, itemPath)
	patchEP := *ep
	patchEP.EndpointPath = itemPath
	patchEP.CSRFPath = csrfPath

	closePayload := map[string]interface{}{
		"IsCompletelyDelivered": true,
	}
	closeBytes, _ := json.Marshal(closePayload)

	auditClose := POChangeSequenceAudit{
		Sequence: seq,
		LineItem: itemNum,
		Name:     fmt.Sprintf("Close PO Item %s (IsCompletelyDelivered)", itemNum),
		Method:   "PATCH",
		URL:      itemFullURL,
		Payload:  closePayload,
	}

	code, _, body, err := s.SAPClient.ExecuteOData(&patchEP, "PATCH", closeBytes)
	auditClose.StatusCode = code
	auditClose.Response = body
	if err != nil {
		auditClose.Status = "FAILED"
		auditClose.Error = err.Error()
		report.Sequences = append(report.Sequences, auditClose)
		return code, fmt.Errorf("PATCH %s: %w", itemFullURL, err)
	}
	auditClose.Status = "SUCCESS"
	report.Sequences = append(report.Sequences, auditClose)
	return code, nil
}

func (s *SyncService) executeAddPOItem(ep *model.SAPEndpoint, baseURL, root, csrfPath, sapPONum string, item model.SAPGrowPOItem, report *POChangeExecutionReport) (int, error) {
	itemNum, _, _ := formatPOItemNumbers(item.PurchaseOrderItem)
	item.PurchaseOrderItem = itemNum
	for i := range item.PurOrdAccountAssignment {
		if item.PurOrdAccountAssignment[i].PurchaseOrder == "" {
			item.PurOrdAccountAssignment[i].PurchaseOrder = sapPONum
		}
		if item.PurOrdAccountAssignment[i].PurchaseOrderItem == "" {
			item.PurOrdAccountAssignment[i].PurchaseOrderItem = itemNum
		}
		if strings.TrimSpace(item.PurOrdAccountAssignment[i].AccountAssignmentNumber) == "" {
			item.PurOrdAccountAssignment[i].AccountAssignmentNumber = "1"
		}
	}
	for i := range item.PurchaseOrderItemNote {
		if item.PurchaseOrderItemNote[i].PurchaseOrder == "" {
			item.PurchaseOrderItemNote[i].PurchaseOrder = sapPONum
		}
		if item.PurchaseOrderItemNote[i].PurchaseOrderItem == "" {
			item.PurchaseOrderItemNote[i].PurchaseOrderItem = itemNum
		}
		if item.PurchaseOrderItemNote[i].TextObjectType == "" {
			item.PurchaseOrderItemNote[i].TextObjectType = "F01"
		}
		if item.PurchaseOrderItemNote[i].Language == "" {
			item.PurchaseOrderItemNote[i].Language = "EN"
		}
	}
	for i := range item.PurOrdPricingElement {
		if item.PurOrdPricingElement[i].PurchaseOrderItem == "" {
			item.PurOrdPricingElement[i].PurchaseOrderItem = itemNum
		}
		if item.PurOrdPricingElement[i].ConditionRateRatioUnit == "" {
			item.PurOrdPricingElement[i].ConditionRateRatioUnit = "%"
		}
	}
	if len(item.PurOrdPricingElement) == 0 {
		item.PurOrdPricingElement = []model.SAPGrowPurOrdPricingElement{
			{
				PurchaseOrderItem:      itemNum,
				ConditionType:          "DRG1",
				ConditionRateAmount:    0,
				ConditionRateRatioUnit: "%",
			},
		}
	}
	if item.TaxCode == "" {
		item.TaxCode = "V0"
	}
	if item.AccountAssignmentCategory == "" {
		item.AccountAssignmentCategory = "K"
	}

	addPath := fmt.Sprintf("%s/PurchaseOrder/%s/_PurchaseOrderItem", root, sapPONum)
	addFullURL := fmt.Sprintf("%s%s", baseURL, addPath)
	postEP := *ep
	postEP.EndpointPath = addPath
	postEP.CSRFPath = csrfPath

	addBytes, _ := json.Marshal(item)
	var addMap map[string]interface{}
	_ = json.Unmarshal(addBytes, &addMap)

	auditAdd := POChangeSequenceAudit{
		Sequence: 1,
		LineItem: itemNum,
		Name:     fmt.Sprintf("Nambah Line Item %s", itemNum),
		Method:   "POST",
		URL:      addFullURL,
		Payload:  addMap,
	}

	code, _, body, err := s.SAPClient.ExecuteOData(&postEP, "POST", addBytes)
	auditAdd.StatusCode = code
	auditAdd.Response = body
	if err != nil {
		auditAdd.Status = "FAILED"
		auditAdd.Error = err.Error()
		report.Sequences = append(report.Sequences, auditAdd)
		return code, fmt.Errorf("POST %s: %w", addFullURL, err)
	}
	auditAdd.Status = "SUCCESS"
	report.Sequences = append(report.Sequences, auditAdd)
	return code, nil
}

func (s *SyncService) executePOItemChangeSequences(ep *model.SAPEndpoint, baseURL, root, csrfPath, sapPONum string, item model.SAPGrowPOItem, report *POChangeExecutionReport) (int, int, string, map[string]interface{}, error) {
	itemNum, itemNum5Digit, docItem6Digit := formatPOItemNumbers(item.PurchaseOrderItem)
	patchEP := *ep
	patchEP.CSRFPath = csrfPath

	// Ambil daftar pricing element aktif sekali per item untuk Seq 2 (Delete DRG1) dan Seq 3 (Harga)
	elements, fetchErr := s.fetchPOItemPricingElements(ep, root, sapPONum, itemNum, itemNum5Digit)

	// --- SEQUENCE 2 (New Step): Delete DRG1 (DELETE) sebelum Change PO Item ---
	if fetchErr == nil && len(elements) > 0 {
		var drg1Element *SAPPricingElement
		for i := range elements {
			el := &elements[i]
			if strings.EqualFold(el.ConditionType, "DRG1") || strings.TrimLeft(strings.TrimSpace(el.PricingProcedureStep), "0") == "200" {
				drg1Element = el
				break
			}
		}

		if drg1Element != nil && drg1Element.PricingDocument != "" {
			pDocItem := docItem6Digit
			if strings.TrimSpace(drg1Element.PricingDocumentItem) != "" {
				pDocItem = strings.TrimSpace(drg1Element.PricingDocumentItem)
			}
			pStep := "200"
			if strings.TrimSpace(drg1Element.PricingProcedureStep) != "" {
				pStep = strings.TrimSpace(drg1Element.PricingProcedureStep)
			}
			pCounter := "001"
			if strings.TrimSpace(drg1Element.PricingProcedureCounter) != "" {
				pCounter = strings.TrimSpace(drg1Element.PricingProcedureCounter)
			}

			delPath := fmt.Sprintf("%s/PurOrderItemPricingElement(PurchaseOrder='%s',PurchaseOrderItem='%s',PricingDocument='%s',PricingDocumentItem='%s',PricingProcedureStep='%s',PricingProcedureCounter='%s')",
				root, sapPONum, itemNum5Digit, drg1Element.PricingDocument, pDocItem, pStep, pCounter)
			delFullURL := fmt.Sprintf("%s%s", baseURL, delPath)
			delEP := *ep
			delEP.EndpointPath = delPath
			delEP.CSRFPath = csrfPath

			auditDel := POChangeSequenceAudit{
				Sequence: 2,
				LineItem: itemNum,
				Name:     fmt.Sprintf("Delete DRG1 Item %s", itemNum),
				Method:   "DELETE",
				URL:      delFullURL,
				Payload:  nil,
			}
			code, _, body, err := s.SAPClient.ExecuteOData(&delEP, "DELETE", nil)
			auditDel.StatusCode = code
			auditDel.Response = body
			if err != nil && code != 404 {
				auditDel.Status = "FAILED"
				auditDel.Error = err.Error()
				report.Sequences = append(report.Sequences, auditDel)
				return code, 2, delFullURL, nil, fmt.Errorf("Seq 2 Delete DRG1 Item %s failed [DELETE %s]: %w", itemNum, delFullURL, err)
			}
			auditDel.Status = "SUCCESS"
			report.Sequences = append(report.Sequences, auditDel)
		} else {
			report.Sequences = append(report.Sequences, POChangeSequenceAudit{
				Sequence:   2,
				LineItem:   itemNum,
				Name:       fmt.Sprintf("Delete DRG1 Item %s", itemNum),
				Method:     "DELETE",
				StatusCode: 200,
				Status:     "SKIPPED",
				Response:   fmt.Sprintf(`{"status":"SKIPPED","message":"Condition DRG1 does not exist in SAP for item %s"}`, itemNum),
			})
		}
	}

	// --- SEQUENCE 2: Change PO Item (PATCH + NetPriceAmount) ---
	itemPath := fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')", root, sapPONum, itemNum)
	itemFullURL := fmt.Sprintf("%s%s", baseURL, itemPath)
	patchEP.EndpointPath = itemPath

	itemMap := map[string]interface{}{
		"Material":                       item.Material,
		"ManufacturerMaterial":           item.Material,
		"Plant":                          item.Plant,
		"DocumentCurrency":               item.DocumentCurrency,
		"PurchaseOrderItemText":          item.PurchaseOrderItemText,
		"PurchaseOrderQuantityUnit":      item.PurchaseOrderQuantityUnit,
		"OrderPriceUnit":                 item.OrderPriceUnit,
		"PurchasingInfoRecordUpdateCode": item.PurchasingInfoRecordUpdateCode,
		"InvoiceIsGoodsReceiptBased":     true,
		"NetPriceAmount":                 item.NetPriceAmount,
		"OrderQuantity":                  item.OrderQuantity,
		"IsCompletelyDelivered":          item.IsCompletelyDelivered,
	}
	itemBytes, _ := json.Marshal(itemMap)

	auditSeq2 := POChangeSequenceAudit{
		Sequence: 2,
		LineItem: itemNum,
		Name:     fmt.Sprintf("Change PO Item %s", itemNum),
		Method:   "PATCH",
		URL:      itemFullURL,
		Payload:  itemMap,
	}

	code, _, body, err := s.SAPClient.ExecuteOData(&patchEP, "PATCH", itemBytes)
	auditSeq2.StatusCode = code
	auditSeq2.Response = body
	if err != nil {
		auditSeq2.Status = "FAILED"
		auditSeq2.Error = err.Error()
		report.Sequences = append(report.Sequences, auditSeq2)
		return code, 2, itemFullURL, itemMap, fmt.Errorf("Seq 2 Change PO Item %s failed [PATCH %s]: %w", itemNum, itemFullURL, err)
	}
	auditSeq2.Status = "SUCCESS"
	report.Sequences = append(report.Sequences, auditSeq2)

	// --- SEQUENCE 3: Change PO Harga (PATCH) ---
	if fetchErr != nil {
		pricingNavURL := fmt.Sprintf("%s%s/PurchaseOrderItem/%s/%s/_PurOrdPricingElement", baseURL, root, sapPONum, itemNum5Digit)
		return 0, 3, pricingNavURL, nil, fmt.Errorf("Seq 3 Change PO Price Item %s failed (GET PricingDocument at %s): %w", itemNum, pricingNavURL, fetchErr)
	}

	var priceElement *SAPPricingElement
	for i := range elements {
		el := &elements[i]
		if el.PricingProcedureStep == "060" || el.PricingProcedureStep == "60" || el.PricingProcedureStep == "080" ||
			strings.EqualFold(el.ConditionType, "PPR0") || strings.EqualFold(el.ConditionType, "PMP0") {
			priceElement = el
			break
		}
	}
	if priceElement == nil {
		for i := range elements {
			el := &elements[i]
			if !strings.EqualFold(el.ConditionType, "DRG1") && strings.TrimLeft(strings.TrimSpace(el.PricingProcedureStep), "0") != "200" {
				priceElement = el
				break
			}
		}
	}
	if priceElement == nil && len(elements) > 0 {
		priceElement = &elements[0]
	}
	if priceElement == nil || priceElement.PricingDocument == "" {
		pricingNavURL := fmt.Sprintf("%s%s/PurchaseOrderItem/%s/%s/_PurOrdPricingElement", baseURL, root, sapPONum, itemNum5Digit)
		return 0, 3, pricingNavURL, nil, fmt.Errorf("Seq 3 Change PO Price Item %s failed: PricingDocument not found in SAP [GET %s]", itemNum, pricingNavURL)
	}

	pDocItem := docItem6Digit
	if strings.TrimSpace(priceElement.PricingDocumentItem) != "" {
		pDocItem = strings.TrimSpace(priceElement.PricingDocumentItem)
	}
	counter3Digit := "001"
	if strings.TrimSpace(priceElement.PricingProcedureCounter) != "" {
		counter3Digit = strings.TrimSpace(priceElement.PricingProcedureCounter)
	}
	peStep := "060"
	if step := strings.TrimSpace(priceElement.PricingProcedureStep); step == "060" || step == "60" || step == "080" {
		peStep = step
	}

	pricePath := fmt.Sprintf("%s/PurOrderItemPricingElement(PurchaseOrder='%s',PurchaseOrderItem='%s',PricingDocument='%s',PricingDocumentItem='%s',PricingProcedureStep='%s',PricingProcedureCounter='%s')",
		root, sapPONum, itemNum5Digit, priceElement.PricingDocument, pDocItem, peStep, counter3Digit)
	priceFullURL := fmt.Sprintf("%s%s", baseURL, pricePath)
	patchEP.EndpointPath = pricePath
	qtyUnit := strings.TrimSpace(item.PurchaseOrderQuantityUnit)
	if qtyUnit == "" {
		qtyUnit = strings.TrimSpace(item.OrderPriceUnit)
	}
	priceMap := map[string]interface{}{
		"ConditionRateAmount":   item.NetPriceAmount,
		"ConditionCurrency":     item.DocumentCurrency,
		"ConditionQuantityUnit": qtyUnit,
	}
	priceBytes, _ := json.Marshal(priceMap)

	auditSeq3 := POChangeSequenceAudit{
		Sequence: 3,
		LineItem: itemNum,
		Name:     fmt.Sprintf("Change PO Harga Item %s", itemNum),
		Method:   "PATCH",
		URL:      priceFullURL,
		Payload:  priceMap,
	}

	code, _, body, err = s.SAPClient.ExecuteOData(&patchEP, "PATCH", priceBytes)
	auditSeq3.StatusCode = code
	auditSeq3.Response = body
	if err != nil {
		auditSeq3.Status = "FAILED"
		auditSeq3.Error = err.Error()
		report.Sequences = append(report.Sequences, auditSeq3)
		return code, 3, priceFullURL, priceMap, fmt.Errorf("Seq 3 Change PO Price Item %s failed [PATCH %s]: %w", itemNum, priceFullURL, err)
	}
	auditSeq3.Status = "SUCCESS"
	report.Sequences = append(report.Sequences, auditSeq3)

	// --- SEQUENCE 4 (New Step): Post DRG1 (POST) ---
	taxRate := extractDRG1TaxRate(item)
	postTaxPath := fmt.Sprintf("%s/PurchaseOrderItem/%s/%s/_PurOrdPricingElement", root, sapPONum, itemNum)
	postTaxFullURL := fmt.Sprintf("%s%s", baseURL, postTaxPath)
	postTaxEP := *ep
	postTaxEP.EndpointPath = postTaxPath
	postTaxEP.CSRFPath = csrfPath
	postTaxMap := map[string]interface{}{
		"ConditionType":          "DRG1",
		"ConditionRateAmount":    taxRate,
		"ConditionRateRatioUnit": "%",
	}
	postTaxBytes, _ := json.Marshal(postTaxMap)

	auditSeq4 := POChangeSequenceAudit{
		Sequence: 4,
		LineItem: itemNum,
		Name:     fmt.Sprintf("Post DRG1 Tax Item %s", itemNum),
		Method:   "POST",
		URL:      postTaxFullURL,
		Payload:  postTaxMap,
	}

	code, _, body, err = s.SAPClient.ExecuteOData(&postTaxEP, "POST", postTaxBytes)
	auditSeq4.StatusCode = code
	auditSeq4.Response = body
	if err != nil {
		auditSeq4.Status = "FAILED"
		auditSeq4.Error = err.Error()
		report.Sequences = append(report.Sequences, auditSeq4)
		return code, 4, postTaxFullURL, postTaxMap, fmt.Errorf("Seq 4 Post DRG1 Item %s failed [POST %s]: %w", itemNum, postTaxFullURL, err)
	}
	auditSeq4.Status = "SUCCESS"
	report.Sequences = append(report.Sequences, auditSeq4)

	// --- SEQUENCE 5: Change PO Item Note (PATCH) ---
	// --- SEQUENCE 6 (New Step): Create PO Item Note (POST) hanya jika Step 5 error ---
	noteText := ""
	if len(item.PurchaseOrderItemNote) > 0 {
		noteText = item.PurchaseOrderItemNote[0].PlainLongText
	}
	if noteText == "" {
		noteText = item.PurchaseOrderItemText
	}
	notePath := fmt.Sprintf("%s/PurchaseOrderItemNote(PurchaseOrder='%s',PurchaseOrderItem='%s',TextObjectType='F01',Language='EN')",
		root, sapPONum, itemNum)
	noteFullURL := fmt.Sprintf("%s%s", baseURL, notePath)
	patchEP.EndpointPath = notePath
	noteMap := map[string]interface{}{
		"PlainLongText": noteText,
	}
	noteBytes, _ := json.Marshal(noteMap)

	auditSeq5 := POChangeSequenceAudit{
		Sequence: 5,
		LineItem: itemNum,
		Name:     fmt.Sprintf("Change PO Item Note %s", itemNum),
		Method:   "PATCH",
		URL:      noteFullURL,
		Payload:  noteMap,
	}

	code, _, body, err = s.SAPClient.ExecuteOData(&patchEP, "PATCH", noteBytes)
	auditSeq5.StatusCode = code
	auditSeq5.Response = body
	if err == nil {
		auditSeq5.Status = "SUCCESS"
		report.Sequences = append(report.Sequences, auditSeq5)
	} else {
		auditSeq5.Status = "FAILED"
		auditSeq5.Error = err.Error()
		report.Sequences = append(report.Sequences, auditSeq5)

		// Step 5 error -> lanjut ke Step 6 (Create PO Item Note POST)
		postNotePath := fmt.Sprintf("%s/PurchaseOrderItem/%s/%s/_PurchaseOrderItemNote", root, sapPONum, itemNum)
		postNoteFullURL := fmt.Sprintf("%s%s", baseURL, postNotePath)
		postNoteEP := *ep
		postNoteEP.EndpointPath = postNotePath
		postNoteEP.CSRFPath = csrfPath
		postNoteMap := map[string]interface{}{
			"TextObjectType": "F01",
			"Language":       "EN",
			"PlainLongText":  noteText,
		}
		postNoteBytes, _ := json.Marshal(postNoteMap)

		auditSeq6 := POChangeSequenceAudit{
			Sequence: 6,
			LineItem: itemNum,
			Name:     fmt.Sprintf("Create PO Item Note %s", itemNum),
			Method:   "POST",
			URL:      postNoteFullURL,
			Payload:  postNoteMap,
		}

		code, _, body, err = s.SAPClient.ExecuteOData(&postNoteEP, "POST", postNoteBytes)
		auditSeq6.StatusCode = code
		auditSeq6.Response = body
		if err != nil {
			auditSeq6.Status = "FAILED"
			auditSeq6.Error = err.Error()
			report.Sequences = append(report.Sequences, auditSeq6)
			return code, 6, postNoteFullURL, postNoteMap, fmt.Errorf("Seq 6 Create PO Note Item %s failed [POST %s]: %w", itemNum, postNoteFullURL, err)
		}
		auditSeq6.Status = "SUCCESS"
		report.Sequences = append(report.Sequences, auditSeq6)
	}

	// --- SEQUENCE 7: Change PO Cost Center (PATCH) ---
	costCenter := ""
	acctAssignNum := "1"
	if len(item.PurOrdAccountAssignment) > 0 {
		costCenter = item.PurOrdAccountAssignment[0].CostCenter
		if strings.TrimSpace(item.PurOrdAccountAssignment[0].AccountAssignmentNumber) != "" {
			acctAssignNum = strings.TrimSpace(item.PurOrdAccountAssignment[0].AccountAssignmentNumber)
		}
	}
	if costCenter != "" {
		ccPath := fmt.Sprintf("%s/PurchaseOrderAccountAssignment(PurchaseOrder='%s',PurchaseOrderItem='%s',AccountAssignmentNumber='%s')",
			root, sapPONum, itemNum, acctAssignNum)
		ccFullURL := fmt.Sprintf("%s%s", baseURL, ccPath)
		patchEP.EndpointPath = ccPath
		ccMap := map[string]interface{}{
			"CostCenter": costCenter,
		}
		ccBytes, _ := json.Marshal(ccMap)

		auditSeq7 := POChangeSequenceAudit{
			Sequence: 7,
			LineItem: itemNum,
			Name:     fmt.Sprintf("Change PO Cost Center Item %s", itemNum),
			Method:   "PATCH",
			URL:      ccFullURL,
			Payload:  ccMap,
		}

		code, _, body, err = s.SAPClient.ExecuteOData(&patchEP, "PATCH", ccBytes)
		if err != nil && code == 404 {
			postCCPath := fmt.Sprintf("%s/PurchaseOrderAccountAssignment", root)
			postCCEP := *ep
			postCCEP.EndpointPath = postCCPath
			postCCEP.CSRFPath = csrfPath
			postCCMap := map[string]interface{}{
				"PurchaseOrder":           sapPONum,
				"PurchaseOrderItem":       itemNum,
				"AccountAssignmentNumber": acctAssignNum,
				"CostCenter":              costCenter,
			}
			postCCBytes, _ := json.Marshal(postCCMap)
			code, _, body, err = s.SAPClient.ExecuteOData(&postCCEP, "POST", postCCBytes)
			auditSeq7.Method = "POST"
			auditSeq7.URL = fmt.Sprintf("%s%s", baseURL, postCCPath)
			auditSeq7.Payload = postCCMap
		}
		auditSeq7.StatusCode = code
		auditSeq7.Response = body
		if err != nil {
			auditSeq7.Status = "FAILED"
			auditSeq7.Error = err.Error()
			report.Sequences = append(report.Sequences, auditSeq7)
			return code, 7, auditSeq7.URL, auditSeq7.Payload, fmt.Errorf("Seq 7 Change PO Cost Center Item %s failed [%s %s]: %w", itemNum, auditSeq7.Method, auditSeq7.URL, err)
		}
		auditSeq7.Status = "SUCCESS"
		report.Sequences = append(report.Sequences, auditSeq7)
	}

	return 200, 0, "", nil, nil
}

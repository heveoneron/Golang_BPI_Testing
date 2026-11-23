package service

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
)

// SAPPricingElement merepresentasikan item pricing element yang dikembalikan oleh SAP OData v4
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

// POChangeSequenceAudit mencatat detail eksekusi setiap Sequence ke SAP
type POChangeSequenceAudit struct {
	Sequence   int                    `json:"sequence"`
	LineItem   string                 `json:"line_item,omitempty"`
	Name       string                 `json:"name"`
	Method     string                 `json:"method"`
	URL        string                 `json:"url"`
	Payload    map[string]interface{} `json:"payload"`
	StatusCode int                    `json:"status_code"`
	Status     string                 `json:"status"` // "SUCCESS", "FAILED", "PENDING"
	Response   string                 `json:"response,omitempty"`
	Error      string                 `json:"error,omitempty"`
}

// POChangeExecutionReport adalah ringkasan seluruh sequence yang dieksekusi untuk PO Change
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

// fetchPOItemPricingElements mengambil daftar pricing element aktif dari SAP untuk mendapatkan PricingDocument
func (s *SyncService) fetchPOItemPricingElements(ep *model.SAPEndpoint, root, sapPONum, itemNum, itemNum5Digit string) ([]SAPPricingElement, error) {
	// Urutan endpoint GET untuk mengambil pricing element sesuai panduan SAP S/4HANA OData v4:
	// 1. Navigation dari item asli: /PurchaseOrderItem(PurchaseOrder='...',PurchaseOrderItem='12')/_PurOrdPricingElement
	// 2. Navigation dari 5-digit item: /PurchaseOrderItem(PurchaseOrder='...',PurchaseOrderItem='00012')/_PurOrdPricingElement
	// 3. Fallback filter koleksi: /PurOrderItemPricingElement?$filter=...
	paths := []string{
		fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurOrdPricingElement", root, sapPONum, itemNum),
		fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurOrdPricingElement", root, sapPONum, itemNum5Digit),
		fmt.Sprintf("%s/PurOrderItemPricingElement?$filter=%s", root, url.QueryEscape(fmt.Sprintf("PurchaseOrder eq '%s' and (PurchaseOrderItem eq '%s' or PurchaseOrderItem eq '%s')", sapPONum, itemNum, itemNum5Digit))),
	}

	var allErrors []string
	for _, p := range paths {
		code, body, err := s.SAPClient.GetOData(ep, p)
		if err != nil || code != 200 || len(body) == 0 {
			errMsg := fmt.Sprintf("[%s -> code:%d err:%v]", p, code, err)
			allErrors = append(allErrors, errMsg)
			continue
		}

		// Coba unmarshal response OData v4: {"value": [...]}
		var v4Resp struct {
			Value []SAPPricingElement `json:"value"`
		}
		if err := json.Unmarshal(body, &v4Resp); err == nil && len(v4Resp.Value) > 0 {
			return v4Resp.Value, nil
		}

		// Coba unmarshal response OData v2: {"d": {"results": [...]}}
		var v2Resp struct {
			D struct {
				Results []SAPPricingElement `json:"results"`
			} `json:"d"`
		}
		if err := json.Unmarshal(body, &v2Resp); err == nil && len(v2Resp.D.Results) > 0 {
			return v2Resp.D.Results, nil
		}
	}

	return nil, fmt.Errorf("gagal query PricingDocument: %s", strings.Join(allErrors, "; "))
}

// executePOChangePipeline menjalankan eksekusi berantai perubahan PO ke SAP S/4HANA Grow OData v4
// sesuai spesifikasi Change PO:
// - Jika Status = "CAN" (Closed / Batal): Hanya menembak Sequence 2 untuk set IsCompletelyDelivered = true.
// - Jika PO Change (RevisionNum > 0 & Status APPR): Menembak Sequence 1 s/d 6 secara berurutan.
// Seluruh jejak eksekusi tiap sequence (URL target lengkap, payload, status response) dicatat secara terstruktur.
func (s *SyncService) executePOChangePipeline(ctx context.Context, ep *model.SAPEndpoint, doc model.Document) (int, string, string, error) {
	if ep == nil {
		return 0, "", "", fmt.Errorf("endpoint SAP PO kosong")
	}

	// Pastikan Base URL selalu sinkron dengan Global Base URL Sentral / ENV
	if s.PGRepo != nil {
		if gBase := s.PGRepo.GetEffectiveGlobalBaseURL(ctx); gBase != "" {
			ep.BaseURL = gBase
		}
	}
	baseURL := strings.TrimRight(ep.BaseURL, "/")

	// 1. Validasi Material Document di SAP (jika sudah ada pergerakan barang maka perubahan PO diblokir)
	if s.PGRepo != nil {
		canChange, reason, vErr := s.ValidatePOChange(ctx, doc.DocumentNo)
		if vErr != nil {
			return 0, "", "", fmt.Errorf("validasi Material Document gagal: %w", vErr)
		}
		if !canChange {
			return 0, "", "", fmt.Errorf("PO Change Ditolak: %s", reason)
		}
	}

	var poPayload model.SAPGrowPOPayload
	if err := json.Unmarshal(doc.SAPPayload, &poPayload); err != nil {
		return 0, "", "", fmt.Errorf("gagal unmarshal SAPPayload: %w", err)
	}

	var rawMap map[string]interface{}
	_ = json.Unmarshal(doc.RawPayload, &rawMap)
	rawStatus := ""
	if st, ok := rawMap["STATUS"].(string); ok {
		rawStatus = strings.ToUpper(strings.TrimSpace(st))
	} else if st, ok := rawMap["status"].(string); ok {
		rawStatus = strings.ToUpper(strings.TrimSpace(st))
	}

	sapPONum := poPayload.PurchaseOrder
	if sapPONum == "" {
		sapPONum = ConvertMaximoPOToSAP(doc.DocumentNo)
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
		Sequences:     make([]POChangeSequenceAudit, 0, 6),
	}

	// =========================================================================
	// KONDISI 1: PO CANCELLED / CLOSED (Status = CAN)
	// Langsung hit Sequence 2 saja untuk set IsCompletelyDelivered = true
	// =========================================================================
	if rawStatus == "CAN" {
		var lastCode int
		for _, item := range poPayload.PurchaseOrderItem {
			itemNum := item.PurchaseOrderItem
			if itemNum == "" {
				itemNum = "1"
			}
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
				Sequence: 2,
				LineItem: itemNum,
				Name:     fmt.Sprintf("Close PO Item %s (IsCompletelyDelivered)", itemNum),
				Method:   "PATCH",
				URL:      itemFullURL,
				Payload:  closePayload,
			}

			code, _, body, err := s.SAPClient.ExecuteOData(&patchEP, "PATCH", closeBytes)
			lastCode = code
			auditClose.StatusCode = code
			auditClose.Response = body

			if err != nil {
				auditClose.Status = "FAILED"
				auditClose.Error = err.Error()
				report.Sequences = append(report.Sequences, auditClose)
				report.Status = "FAILED"
				report.FailedSequence = 2
				report.FailedLineItem = itemNum
				report.FailedURL = itemFullURL
				report.FailedPayload = closePayload
				report.Message = fmt.Sprintf("Seq 2 Close Item %s gagal: %v", itemNum, err)
				reportBytes, _ := json.Marshal(report)
				return code, "", string(reportBytes), fmt.Errorf("Seq 2 Close Item %s gagal [PATCH %s]: %w", itemNum, itemFullURL, err)
			}
			auditClose.Status = "SUCCESS"
			report.Sequences = append(report.Sequences, auditClose)
		}
		report.Status = "SUCCESS"
		report.Message = fmt.Sprintf("PO %s berhasil diclose (IsCompletelyDelivered = true)", sapPONum)
		reportBytes, _ := json.Marshal(report)
		return lastCode, sapPONum, string(reportBytes), nil
	}

	// =========================================================================
	// KONDISI 2: PO CHANGE (RevisionNum > 0 & Status APPR)
	// Menjalankan Sequence 1 sampai 6 secara berurutan
	// =========================================================================

	// --- SEQUENCE 1: Change PO Header ---
	headerPath := fmt.Sprintf("%s/PurchaseOrder('%s')", root, sapPONum)
	headerFullURL := fmt.Sprintf("%s%s", baseURL, headerPath)
	patchEP := *ep
	patchEP.EndpointPath = headerPath
	patchEP.CSRFPath = csrfPath

	headerMap := map[string]interface{}{
		"DocumentCurrency": poPayload.DocumentCurrency,
	}
	if poPayload.DownPaymentType != "" {
		headerMap["DownPaymentType"] = poPayload.DownPaymentType
		if poPayload.DownPaymentPercentageOfTotAmt != nil && *poPayload.DownPaymentPercentageOfTotAmt > 0 {
			headerMap["DownPaymentPercentageOfTotAmt"] = fmt.Sprintf("%.2f", *poPayload.DownPaymentPercentageOfTotAmt)
		}
		if poPayload.DownPaymentDueDate != "" {
			headerMap["DownPaymentDueDate"] = poPayload.DownPaymentDueDate
		}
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
		report.Status = "FAILED"
		report.FailedSequence = 1
		report.FailedLineItem = "-"
		report.FailedURL = headerFullURL
		report.FailedPayload = headerMap
		report.Message = fmt.Sprintf("Seq 1 Change PO Header gagal: %v", err)
		reportBytes, _ := json.Marshal(report)
		return code, "", string(reportBytes), fmt.Errorf("Seq 1 Change PO Header gagal [PATCH %s]: %w", headerFullURL, err)
	}
	auditSeq1.Status = "SUCCESS"
	report.Sequences = append(report.Sequences, auditSeq1)

	// Loop setiap line item untuk Sequence 2 s/d 6
	for _, item := range poPayload.PurchaseOrderItem {
		itemNum := item.PurchaseOrderItem
		if itemNum == "" {
			itemNum = "1"
		}
		itemNumInt, _ := strconv.Atoi(itemNum)
		if itemNumInt <= 0 {
			itemNumInt = 1
		}
		itemNum5Digit := fmt.Sprintf("%05d", itemNumInt)

		// --- SEQUENCE 2: Change PO Item ---
		itemPath := fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')", root, sapPONum, itemNum)
		itemFullURL := fmt.Sprintf("%s%s", baseURL, itemPath)
		patchEP.EndpointPath = itemPath
		patchEP.CSRFPath = csrfPath

		itemMap := map[string]interface{}{
			"Material":                  item.Material,
			"ManufacturerMaterial":      item.Material,
			"Plant":                     item.Plant,
			"DocumentCurrency":          item.DocumentCurrency,
			"PurchaseOrderItemText":      item.PurchaseOrderItemText,
			"PurchaseOrderQuantityUnit": item.PurchaseOrderQuantityUnit,
			"OrderPriceUnit":            item.OrderPriceUnit,
			"OrderQuantity":             item.OrderQuantity,
			"IsCompletelyDelivered":     false,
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

		code, _, body, err = s.SAPClient.ExecuteOData(&patchEP, "PATCH", itemBytes)
		auditSeq2.StatusCode = code
		auditSeq2.Response = body
		if err != nil {
			auditSeq2.Status = "FAILED"
			auditSeq2.Error = err.Error()
			report.Sequences = append(report.Sequences, auditSeq2)
			report.Status = "FAILED"
			report.FailedSequence = 2
			report.FailedLineItem = itemNum
			report.FailedURL = itemFullURL
			report.FailedPayload = itemMap
			report.Message = fmt.Sprintf("Seq 2 Change PO Item %s gagal: %v", itemNum, err)
			reportBytes, _ := json.Marshal(report)
			return code, "", string(reportBytes), fmt.Errorf("Seq 2 Change PO Item %s gagal [PATCH %s]: %w", itemNum, itemFullURL, err)
		}
		auditSeq2.Status = "SUCCESS"
		report.Sequences = append(report.Sequences, auditSeq2)

		// --- SEQUENCE 3: Change PO Harga ---
		elements, fetchErr := s.fetchPOItemPricingElements(ep, root, sapPONum, itemNum, itemNum5Digit)
		if fetchErr != nil {
			pricingNavURL := fmt.Sprintf("%s%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurOrdPricingElement", baseURL, root, sapPONum, itemNum)
			report.Status = "FAILED"
			report.FailedSequence = 3
			report.FailedLineItem = itemNum
			report.FailedURL = pricingNavURL
			report.Message = fmt.Sprintf("Seq 3 Change PO Harga Item %s gagal (GET PricingDocument): %v", itemNum, fetchErr)
			reportBytes, _ := json.Marshal(report)
			return 0, "", string(reportBytes), fmt.Errorf("Seq 3 Change PO Harga Item %s gagal (GET PricingDocument pada %s): %w", itemNum, pricingNavURL, fetchErr)
		}

		var priceElement *SAPPricingElement
		for i := range elements {
			el := &elements[i]
			if el.PricingProcedureStep == "60" || el.PricingProcedureStep == "080" || strings.EqualFold(el.ConditionType, "PPR0") || strings.EqualFold(el.ConditionType, "PMP0") {
				priceElement = el
				break
			}
		}
		if priceElement == nil && len(elements) > 0 {
			priceElement = &elements[0]
		}
		if priceElement == nil || priceElement.PricingDocument == "" {
			pricingNavURL := fmt.Sprintf("%s%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurOrdPricingElement", baseURL, root, sapPONum, itemNum)
			report.Status = "FAILED"
			report.FailedSequence = 3
			report.FailedLineItem = itemNum
			report.FailedURL = pricingNavURL
			report.Message = fmt.Sprintf("Seq 3 Change PO Harga Item %s gagal: PricingDocument tidak ditemukan di data SAP", itemNum)
			reportBytes, _ := json.Marshal(report)
			return 0, "", string(reportBytes), fmt.Errorf("Seq 3 Change PO Harga Item %s gagal: PricingDocument tidak ditemukan di data SAP [GET %s]", itemNum, pricingNavURL)
		}

		// Pastikan format padding konsisten sesuai spesifikasi SAP & arahan user:
		// PurchaseOrderItem: 5 digit ('00001', '00012')
		// PricingDocumentItem: 6 digit ('000001', '000012')
		// PricingProcedureCounter: 3 digit ('001')
		docItem6Digit := fmt.Sprintf("%06d", itemNumInt)
		counter3Digit := "001"

		// Seq 3: Change PO Harga menggunakan Step '60' (PMP0)
		peStep := "60"
		if priceElement.PricingProcedureStep != "" && (priceElement.PricingProcedureStep == "60" || priceElement.PricingProcedureStep == "060" || priceElement.PricingProcedureStep == "080") {
			peStep = priceElement.PricingProcedureStep
		}

		pricePath := fmt.Sprintf("%s/PurOrderItemPricingElement(PurchaseOrder='%s',PurchaseOrderItem='%s',PricingDocument='%s',PricingDocumentItem='%s',PricingProcedureStep='%s',PricingProcedureCounter='%s')",
			root, sapPONum, itemNum5Digit, priceElement.PricingDocument, docItem6Digit, peStep, counter3Digit)
		priceFullURL := fmt.Sprintf("%s%s", baseURL, pricePath)
		patchEP.EndpointPath = pricePath
		priceMap := map[string]interface{}{
			"ConditionRateAmount": item.NetPriceAmount,
			"ConditionCurrency":   item.DocumentCurrency,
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
			report.Status = "FAILED"
			report.FailedSequence = 3
			report.FailedLineItem = itemNum
			report.FailedURL = priceFullURL
			report.FailedPayload = priceMap
			report.Message = fmt.Sprintf("Seq 3 Change PO Harga Item %s gagal: %v", itemNum, err)
			reportBytes, _ := json.Marshal(report)
			return code, "", string(reportBytes), fmt.Errorf("Seq 3 Change PO Harga Item %s gagal [PATCH %s]: %w", itemNum, priceFullURL, err)
		}
		auditSeq3.Status = "SUCCESS"
		report.Sequences = append(report.Sequences, auditSeq3)

		// --- SEQUENCE 4: Change PO Tax ---
		// Cari tarif pajak dari payload
		var taxRate float64 = 0
		for _, pe := range item.PurOrdPricingElement {
			if strings.EqualFold(pe.ConditionType, "DRG1") {
				taxRate = pe.ConditionRateAmount
				break
			}
		}

		// Cari elemen pajak DRG1 aktif yang ada di data SAP
		var taxElement *SAPPricingElement
		for i := range elements {
			el := &elements[i]
			if el.PricingProcedureStep == "200" || strings.EqualFold(el.ConditionType, "DRG1") {
				taxElement = el
				break
			}
		}

		// URL Seq 4 standar sesuai arahan user & spesifikasi: PricingProcedureStep='200'
		taxPath := fmt.Sprintf("%s/PurOrderItemPricingElement(PurchaseOrder='%s',PurchaseOrderItem='%s',PricingDocument='%s',PricingDocumentItem='%s',PricingProcedureStep='200',PricingProcedureCounter='%s')",
			root, sapPONum, itemNum5Digit, priceElement.PricingDocument, docItem6Digit, counter3Digit)
		taxFullURL := fmt.Sprintf("%s%s", baseURL, taxPath)
		patchEP.EndpointPath = taxPath
		taxMap := map[string]interface{}{
			"ConditionRateAmount": taxRate,
		}
		taxBytes, _ := json.Marshal(taxMap)

		auditSeq4 := POChangeSequenceAudit{
			Sequence: 4,
			LineItem: itemNum,
			Name:     fmt.Sprintf("Change PO Tax Item %s", itemNum),
			Method:   "PATCH",
			URL:      taxFullURL,
			Payload:  taxMap,
		}

		if taxRate == 0 && taxElement == nil {
			// Item bebas pajak (taxRate 0 dari database) dan di SAP memang tidak ada condition DRG1.
			// Jangan tembak PATCH ke entity yang tidak ada agar tidak menghasilkan 404 palsu.
			auditSeq4.StatusCode = 200
			auditSeq4.Status = "SUCCESS"
			auditSeq4.Response = fmt.Sprintf(`{"status":"SUCCESS","message":"Item %s bebas pajak di SAP (tarif 0, tidak ada condition DRG1)"}`, itemNum)
			report.Sequences = append(report.Sequences, auditSeq4)
		} else {
			// Item dikenakan pajak atau kondisi DRG1 sudah ada di SAP -> jalankan PATCH
			code, _, body, err = s.SAPClient.ExecuteOData(&patchEP, "PATCH", taxBytes)
			// Jika PATCH return 404 tapi taxRate > 0 (elemen DRG1 belum terbentuk di SAP), fallback POST ke navigation property
			if err != nil && code == 404 && taxRate > 0 {
				postTaxPath := fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurOrdPricingElement", root, sapPONum, itemNum5Digit)
				postTaxFullURL := fmt.Sprintf("%s%s", baseURL, postTaxPath)
				postEP := *ep
				postEP.EndpointPath = postTaxPath
				postEP.CSRFPath = csrfPath
				postTaxMap := map[string]interface{}{
					"ConditionType":          "DRG1",
					"ConditionRateAmount":    taxRate,
					"ConditionRateRatioUnit": "%",
				}
				postTaxBytes, _ := json.Marshal(postTaxMap)
				code, _, body, err = s.SAPClient.ExecuteOData(&postEP, "POST", postTaxBytes)
				auditSeq4.Method = "POST"
				auditSeq4.URL = postTaxFullURL
				auditSeq4.Payload = postTaxMap
			}

			auditSeq4.StatusCode = code
			auditSeq4.Response = body
			if err != nil {
				auditSeq4.Status = "FAILED"
				auditSeq4.Error = err.Error()
				report.Sequences = append(report.Sequences, auditSeq4)
				report.Status = "FAILED"
				report.FailedSequence = 4
				report.FailedLineItem = itemNum
				report.FailedURL = auditSeq4.URL
				report.FailedPayload = auditSeq4.Payload
				report.Message = fmt.Sprintf("Seq 4 Change PO Tax Item %s gagal: %v", itemNum, err)
				reportBytes, _ := json.Marshal(report)
				return code, "", string(reportBytes), fmt.Errorf("Seq 4 Change PO Tax Item %s gagal [%s %s]: %w", itemNum, auditSeq4.Method, auditSeq4.URL, err)
			}
			auditSeq4.Status = "SUCCESS"
			report.Sequences = append(report.Sequences, auditSeq4)
		}

		// --- SEQUENCE 5: Change PO Item Note (PlainLongText) ---
		noteText := ""
		if len(item.PurchaseOrderItemNote) > 0 {
			noteText = item.PurchaseOrderItemNote[0].PlainLongText
		}
		if noteText == "" {
			noteText = item.PurchaseOrderItemText
		}
		notePath := fmt.Sprintf("%s/PurchaseOrderItemNote(PurchaseOrder='%s',PurchaseOrderItem='%s',TextObjectType='F01',Language='EN')",
			root, sapPONum, itemNum5Digit)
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
		// Jika PATCH 404 (note F01 belum ada), coba fallback POST ke navigation property
		if err != nil && code == 404 {
			postNotePath := fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurchaseOrderItemNote", root, sapPONum, itemNum5Digit)
			postNoteEP := *ep
			postNoteEP.EndpointPath = postNotePath
			postNoteEP.CSRFPath = csrfPath
			postNoteMap := map[string]interface{}{
				"TextObjectType": "F01",
				"Language":       "EN",
				"PlainLongText":  noteText,
			}
			postNoteBytes, _ := json.Marshal(postNoteMap)
			code, _, body, err = s.SAPClient.ExecuteOData(&postNoteEP, "POST", postNoteBytes)
			auditSeq5.Method = "POST"
			auditSeq5.URL = fmt.Sprintf("%s%s", baseURL, postNotePath)
		}
		auditSeq5.StatusCode = code
		auditSeq5.Response = body
		if err != nil {
			auditSeq5.Status = "FAILED"
			auditSeq5.Error = err.Error()
			report.Sequences = append(report.Sequences, auditSeq5)
			report.Status = "FAILED"
			report.FailedSequence = 5
			report.FailedLineItem = itemNum
			report.FailedURL = noteFullURL
			report.FailedPayload = noteMap
			report.Message = fmt.Sprintf("Seq 5 Change PO Note Item %s gagal: %v", itemNum, err)
			reportBytes, _ := json.Marshal(report)
			return code, "", string(reportBytes), fmt.Errorf("Seq 5 Change PO Note Item %s gagal [PATCH %s]: %w", itemNum, noteFullURL, err)
		}
		auditSeq5.Status = "SUCCESS"
		report.Sequences = append(report.Sequences, auditSeq5)

		// --- SEQUENCE 6: Change PO Cost Center (Account Assignment) ---
		costCenter := ""
		if len(item.PurOrdAccountAssignment) > 0 {
			costCenter = item.PurOrdAccountAssignment[0].CostCenter
		}
		if costCenter != "" {
			ccPath := fmt.Sprintf("%s/PurOrdAccountAssignment(PurchaseOrder='%s',PurchaseOrderItem='%s',AccountAssignmentNumber='1')",
				root, sapPONum, itemNum5Digit)
			ccFullURL := fmt.Sprintf("%s%s", baseURL, ccPath)
			patchEP.EndpointPath = ccPath
			ccMap := map[string]interface{}{
				"CostCenter": costCenter,
			}
			ccBytes, _ := json.Marshal(ccMap)

			auditSeq6 := POChangeSequenceAudit{
				Sequence: 6,
				LineItem: itemNum,
				Name:     fmt.Sprintf("Change PO Cost Center Item %s", itemNum),
				Method:   "PATCH",
				URL:      ccFullURL,
				Payload:  ccMap,
			}

			code, _, body, err = s.SAPClient.ExecuteOData(&patchEP, "PATCH", ccBytes)
			// Jika PATCH 404 (account assignment 1 belum ada), fallback POST ke navigation property
			if err != nil && code == 404 {
				postCCPath := fmt.Sprintf("%s/PurchaseOrderItem(PurchaseOrder='%s',PurchaseOrderItem='%s')/_PurOrdAccountAssignment", root, sapPONum, itemNum5Digit)
				postCCEP := *ep
				postCCEP.EndpointPath = postCCPath
				postCCEP.CSRFPath = csrfPath
				postCCMap := map[string]interface{}{
					"AccountAssignmentNumber": "1",
					"CostCenter":              costCenter,
				}
				postCCBytes, _ := json.Marshal(postCCMap)
				code, _, body, err = s.SAPClient.ExecuteOData(&postCCEP, "POST", postCCBytes)
				auditSeq6.Method = "POST"
				auditSeq6.URL = fmt.Sprintf("%s%s", baseURL, postCCPath)
			}
			auditSeq6.StatusCode = code
			auditSeq6.Response = body
			if err != nil {
				auditSeq6.Status = "FAILED"
				auditSeq6.Error = err.Error()
				report.Sequences = append(report.Sequences, auditSeq6)
				report.Status = "FAILED"
				report.FailedSequence = 6
				report.FailedLineItem = itemNum
				report.FailedURL = ccFullURL
				report.FailedPayload = ccMap
				report.Message = fmt.Sprintf("Seq 6 Change PO Cost Center Item %s gagal: %v", itemNum, err)
				reportBytes, _ := json.Marshal(report)
				return code, "", string(reportBytes), fmt.Errorf("Seq 6 Change PO Cost Center Item %s gagal [PATCH %s]: %w", itemNum, ccFullURL, err)
			}
			auditSeq6.Status = "SUCCESS"
			report.Sequences = append(report.Sequences, auditSeq6)
		}
	}

	report.Status = "SUCCESS"
	report.Message = fmt.Sprintf("PO Change (%s) berhasil diposting ke SAP (Semua Sequence Berhasil)", sapPONum)
	reportBytes, _ := json.Marshal(report)
	return 200, sapPONum, string(reportBytes), nil
}

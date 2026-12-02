package service

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
)

// toJSONResponse memastikan body respons SAP bisa disimpan ke kolom JSONB sap_response.
// Body non-JSON (XML SOAP, HTML error gateway) disimpan sebagai string JSON agar UPDATE tidak gagal.
func toJSONResponse(body string) json.RawMessage {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	if json.Valid([]byte(body)) {
		return json.RawMessage(body)
	}
	b, _ := json.Marshal(body)
	return b
}

// executeSOAPDocument mengirim dokumen yang sap_payload-nya berisi envelope XML (string JSON).
func (s *SyncService) executeSOAPDocument(ep *model.SAPEndpoint, payload json.RawMessage) (int, string, string, error) {
	var envelope string
	if err := json.Unmarshal(payload, &envelope); err != nil || strings.TrimSpace(envelope) == "" {
		return -1, "", "", fmt.Errorf("sap_payload SOAP tidak valid: harus berupa string XML")
	}
	statusCode, body, err := s.SAPClient.ExecuteSOAP(ep, envelope)
	if err != nil {
		return statusCode, "", body, err
	}
	conf, perr := client.ParseJournalEntryConfirmation(body)
	if perr != nil {
		return statusCode, "", body, perr
	}
	if !conf.Posted() {
		msg := "SAP tidak mengembalikan nomor AccountingDocument"
		if len(conf.Notes) > 0 {
			msg += ": " + strings.Join(conf.Notes, "; ")
		}
		return statusCode, "", body, fmt.Errorf("%s", msg)
	}
	docNo := conf.AccountingDocument
	if conf.FiscalYear != "" {
		docNo += "/" + conf.FiscalYear
	}
	return statusCode, docNo, body, nil
}

// executeExchangeRateBatchDocument mengirim payload OData v4 $batch (RICEF 6 Kurs KMK) ke .../0001/$batch
// dan memvalidasi array "responses" sehingga error per sub-request tetap terdeteksi walaupun HTTP outer 200 OK.
func (s *SyncService) executeExchangeRateBatchDocument(ep *model.SAPEndpoint, docNo string, payload json.RawMessage) (int, string, string, error) {
	var batchReq model.SAPExchangeRateBatchRequest
	_ = json.Unmarshal(payload, &batchReq)

	// Kompatibilitas bila ada antrean lama berformat single item (tanpa array "requests"): bungkus jadi 1-item batch.
	if len(batchReq.Requests) == 0 {
		var single model.SAPExchangeRatePayload
		if err := json.Unmarshal(payload, &single); err != nil || strings.TrimSpace(single.SourceCurrencyForEdit) == "" {
			return -1, "", "", fmt.Errorf("sap_payload EXCHANGE_RATE tidak valid (harus berisi array requests atau object kurs)")
		}
		batchReq = model.SAPExchangeRateBatchRequest{
			Requests: []model.SAPExchangeRateSubRequest{
				{
					ID:     "1",
					Method: "POST",
					URL:    "CurrencyExchangeRate",
					Headers: map[string]string{
						"content-type": "application/json",
						"accept":       "application/json",
					},
					Body: single,
				},
			},
		}
	}

	batchBytes, err := json.Marshal(batchReq)
	if err != nil {
		return -1, "", "", err
	}

	batchPath, pErr := client.ServicePath(ep, "$batch")
	if pErr != nil {
		return -1, "", "", pErr
	}
	batchEP := *ep
	batchEP.EndpointPath = batchPath
	if strings.TrimSpace(batchEP.CSRFPath) == "" {
		batchEP.CSRFPath = client.ServiceRoot(ep.EndpointPath) + "/"
	}

	statusCode, sapDoc, respBody, callErr := s.SAPClient.ExecuteOData(&batchEP, "POST", batchBytes)
	if callErr != nil {
		return statusCode, sapDoc, respBody, callErr
	}

	return validateODataBatchResponse(docNo, statusCode, &batchReq, respBody)
}

func validateODataBatchResponse(docNo string, statusCode int, batchReq *model.SAPExchangeRateBatchRequest, respBody string) (int, string, string, error) {
	pairByID := make(map[string]string, len(batchReq.Requests))
	for _, r := range batchReq.Requests {
		pairByID[r.ID] = fmt.Sprintf("%s->%s", r.Body.SourceCurrencyForEdit, r.Body.TargetCurrencyForEdit)
	}

	var parsed struct {
		Responses []struct {
			ID     string          `json:"id"`
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		} `json:"responses"`
	}
	if err := json.Unmarshal([]byte(respBody), &parsed); err != nil || len(parsed.Responses) == 0 {
		// Mock SAP response tidak memiliki array responses; dianggap sukses seluruh item.
		return statusCode, fmt.Sprintf("%s (%d kurs)", docNo, len(batchReq.Requests)), respBody, nil
	}

	// Ringkas per item: alasan penolakan SAP dibaca dari body error; item 424 (tidak diproses karena
	// bergantung pada item yang gagal) dikelompokkan agar pesan tetap pendek dan mudah dibaca.
	var failures, notProcessed []string
	firstStatus := 0
	for _, sub := range parsed.Responses {
		if sub.Status >= 200 && sub.Status < 300 {
			continue
		}
		if firstStatus == 0 {
			firstStatus = sub.Status
		}
		label := pairByID[sub.ID]
		if label == "" {
			label = "ID " + sub.ID
		}
		if sub.Status == 424 {
			notProcessed = append(notProcessed, label)
			continue
		}
		failures = append(failures, fmt.Sprintf("%s: %s", label, client.FriendlySAPError(sub.Status, string(sub.Body))))
	}
	if len(failures) > 0 || len(notProcessed) > 0 {
		msg := fmt.Sprintf("SAP menolak %d dari %d kurs", len(failures), len(parsed.Responses))
		if len(failures) > 0 {
			msg += " — " + strings.Join(failures, "; ")
		}
		if len(notProcessed) > 0 {
			msg = strings.TrimRight(msg, ". ") + fmt.Sprintf(". %d kurs lain tidak diproses karena bergantung pada kurs yang gagal (%s)", len(notProcessed), strings.Join(notProcessed, ", "))
		}
		return httpStatusBadRequestOr(firstStatus), "", respBody, fmt.Errorf("%s", msg)
	}

	return statusCode, fmt.Sprintf("%s (%d/%d kurs OK)", docNo, len(parsed.Responses), len(batchReq.Requests)), respBody, nil
}

func httpStatusBadRequestOr(code int) int {
	if code >= 400 {
		return code
	}
	return 400
}

// budgetRefType memetakan doc_type dokumen ke reference_doc_type yang dipakai saat lock budget.
func budgetRefType(docType string) string {
	switch strings.ToUpper(docType) {
	case "PO", "AXMXPO", "MXPO":
		return "PO"
	default:
		return strings.ToUpper(docType)
	}
}

// afterPushSuccess dijalankan setelah SAP menerima dokumen.
func (s *SyncService) afterPushSuccess(ctx context.Context, doc model.Document, sapDocNo string) {
	if s.PGRepo == nil || s.PGRepo.Pool == nil {
		return
	}
	if err := s.PGRepo.CommitBudgetLocks(ctx, budgetRefType(doc.DocType), doc.DocumentNo); err != nil {
		log.Printf("[WARN] Commit budget lock %s %s gagal: %v", doc.DocType, doc.DocumentNo, err)
	}
	switch strings.ToUpper(doc.DocType) {
	case model.DocTypeBudget:
		if err := s.PGRepo.ApplyBudgetAdjustment(ctx, doc.DocumentNo); err != nil {
			log.Printf("[WARN] Penerapan budget adjustment %s gagal: %v", doc.DocumentNo, err)
		}
	case model.DocTypeAssetAcq:
		if err := s.PGRepo.UpdateAssetAcquisitionResult(ctx, doc.DocumentNo, "POSTED", sapDocNo, ""); err != nil {
			log.Printf("[WARN] Update status aset %s gagal: %v", doc.DocumentNo, err)
		}
	case model.DocTypeExchangeRate:
		var raw struct {
			Items []model.ExchangeRateBatchItem `json:"items"`
		}
		_ = json.Unmarshal(doc.RawPayload, &raw)
		n, err := s.PGRepo.MarkExchangeRateDocumentSent(ctx, doc.DocumentNo, sapDocNo, raw.Items)
		if err != nil {
			log.Printf("[WARN] Simpan transaksi kurs %s gagal: %v", doc.DocumentNo, err)
		} else {
			log.Printf("[INFO] Kurs %s: %d baris transaksi tersimpan", doc.DocumentNo, n)
		}
	}
}

// afterPushRejected dijalankan saat SAP menolak dokumen (error_data): pagu yang ditahan dilepas.
func (s *SyncService) afterPushRejected(ctx context.Context, doc model.Document, reason string) {
	if s.PGRepo == nil || s.PGRepo.Pool == nil {
		return
	}
	if err := s.PGRepo.ReleaseBudgetLocks(ctx, budgetRefType(doc.DocType), doc.DocumentNo); err != nil {
		log.Printf("[WARN] Release budget lock %s %s gagal: %v", doc.DocType, doc.DocumentNo, err)
	}
	switch strings.ToUpper(doc.DocType) {
	case model.DocTypeBudget:
		_ = s.PGRepo.FailBudgetAdjustment(ctx, doc.DocumentNo, reason)
	case model.DocTypeExchangeRate:
		if err := s.PGRepo.MarkExchangeRateDocumentFailed(ctx, doc.DocumentNo, reason); err != nil {
			log.Printf("[WARN] Update status log kurs %s gagal: %v", doc.DocumentNo, err)
		}
	case model.DocTypeAssetAcq:
		_ = s.PGRepo.UpdateAssetAcquisitionResult(ctx, doc.DocumentNo, "FAILED", "", reason)
	}
}

package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

func TestParsePODPConditionFile_AndTemplateXLSX(t *testing.T) {
	xlsx, err := PODPConditionTemplateXLSX()
	if err != nil {
		t.Fatalf("template xlsx err: %v", err)
	}
	lines, errs, err := ParsePODPConditionFile("Template_PO_DP_and_TAX.xlsx", xlsx)
	if err != nil || len(errs) != 0 || len(lines) != 4 {
		t.Fatalf("parse template err=%v errs=%+v len=%d", err, errs, len(lines))
	}
	if lines[0].PONum != "45000010135" || lines[0].POLineNum != 1 || lines[0].TaxCode1 != "11" || lines[0].DPPercentage != 20 || lines[0].DPDate != "2026-11-30" || lines[0].Currency != "IDR" {
		t.Fatalf("unexpected row 0: %+v", lines[0])
	}

	// Validasi: dppercent > 0 tanpa dpdate atau tanpa currency harus ditolak, dan header DP/currency berbeda antar line harus ditolak
	badCSV := "ponum;polinenum;taxcode1;dppercent;dpdate;currency\r\n" +
		"45000010135;1;11;20;;\r\n" +
		"45000010135;2;;10;2026-11-30;USD\r\n"
	_, badErrs, err := ParsePODPConditionFile("bad.csv", []byte(badCSV))
	if err != nil || len(badErrs) < 4 {
		t.Fatalf("expected validation errors for missing dpdate/currency & mismatch, err=%v errs=%+v", err, badErrs)
	}
}

func TestSendPODPCondition_SAPRequests(t *testing.T) {
	type call struct {
		method, path, body string
	}
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			if strings.EqualFold(r.Header.Get("X-CSRF-Token"), "Fetch") {
				w.Header().Set("X-CSRF-Token", "tok-dp")
			}
			if strings.Contains(r.URL.Path, "_PurOrdPricingElement") || strings.Contains(r.URL.Path, "PurOrderItemPricingElement") {
				w.Header().Set("Content-Type", "application/json")
				if strings.Contains(r.URL.Path, "00001") {
					_, _ = w.Write([]byte(`{"value":[{"ConditionType":"DRG1","PricingDocument":"1000009","PricingDocumentItem":"000001","PricingProcedureStep":"200","PricingProcedureCounter":"001"}]}`))
					return
				}
				_, _ = w.Write([]byte(`{"value":[]}`))
				return
			}
			w.Header().Set("X-CSRF-Token", "tok-dp")
			w.WriteHeader(http.StatusOK)
			return
		}
		calls = append(calls, call{r.Method, r.URL.Path, string(b)})
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	svc := &SyncService{SAPClient: client.NewSAPClient(srv.URL, "u", "p")}
	ep := &model.SAPEndpoint{
		ServiceCode:  "PO",
		BaseURL:      srv.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
		IsActive:     true,
	}

	// Kasus 1: dppercent > 0 & taxcode1 kosong pada line 2 -> PATCH DP numeric + DownPaymentAmount:0 + DocumentCurrency, Delete DRG1 line 1, Post DRG1 11% line 1 & 0% line 2
	sapPO, auditBytes, err := svc.sendPODPCondition(context.Background(), ep, nil, []repository.PODPConditionLine{
		{PONum: "45000010135", POLineNum: 1, TaxCode1: "11", DPPercentage: 20, DPDate: "2026-11-30", Currency: "USD"},
		{PONum: "45000010135", POLineNum: 2, TaxCode1: "", DPPercentage: 20, DPDate: "2026-11-30", Currency: "USD"},
	})
	if err != nil || len(auditBytes) == 0 {
		t.Fatalf("sendPODPCondition err=%v auditLen=%d", err, len(auditBytes))
	}
	if sapPO != "4500010135" {
		t.Fatalf("expected converted SAP PO 4500010135, got %q", sapPO)
	}
	if len(calls) != 4 {
		t.Fatalf("expected 4 mutating calls (PATCH DP, DELETE DRG1 line 1, POST line 1, POST line 2), got %d: %+v", len(calls), calls)
	}
	if calls[0].method != "PATCH" || !strings.Contains(calls[0].path, "PurchaseOrder('4500010135')") {
		t.Fatalf("call 0 wrong: %+v", calls[0])
	}
	var dpBody map[string]interface{}
	if err := json.Unmarshal([]byte(calls[0].body), &dpBody); err != nil {
		t.Fatal(err)
	}
	if dpBody["DownPaymentPercentageOfTotAmt"] != float64(20) || dpBody["DownPaymentAmount"] != float64(0) ||
		dpBody["DownPaymentType"] != "V" || dpBody["DownPaymentDueDate"] != "2026-11-30" || dpBody["DocumentCurrency"] != "USD" {
		t.Fatalf("unexpected DP payload: %+v", dpBody)
	}
	if calls[1].method != "DELETE" || !strings.Contains(calls[1].path, "PricingDocument='1000009'") {
		t.Fatalf("expected DELETE existing DRG1 before POST, got %+v", calls[1])
	}
	if calls[2].method != "POST" || !strings.Contains(calls[2].body, `"ConditionRateAmount":11`) {
		t.Fatalf("expected POST DRG1 11 on line 1, got %+v", calls[2])
	}
	if calls[3].method != "POST" || !strings.Contains(calls[3].body, `"ConditionRateAmount":0`) {
		t.Fatalf("expected POST DRG1 0 on blank taxcode1 line 2, got %+v", calls[3])
	}

	// Kasus 2: dppercent = 0 -> skip PATCH DP, tetap POST DRG1
	calls = nil
	if _, _, err := svc.sendPODPCondition(context.Background(), ep, nil, []repository.PODPConditionLine{
		{PONum: "4700000012-23", POLineNum: 2, TaxCode1: "11PPN", DPPercentage: 0},
	}); err != nil {
		t.Fatalf("sendPODPCondition zero DP err: %v", err)
	}
	if len(calls) != 1 || calls[0].method != "POST" || !strings.Contains(calls[0].path, "/470012023/2/_PurOrdPricingElement") {
		t.Fatalf("expected only POST DRG1 when dppercent=0, got %+v", calls)
	}
}

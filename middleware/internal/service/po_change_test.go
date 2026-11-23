package service

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
)

func TestExecutePOChangePipeline_CancelStatus_HitsSeq2Only(t *testing.T) {
	hitSeq2 := false
	hitOther := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		path := r.URL.Path
		if strings.Contains(path, "PurchaseOrderItem") {
			hitSeq2 = true
			var body map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if delivered, ok := body["IsCompletelyDelivered"].(bool); !ok || !delivered {
				t.Errorf("Expected IsCompletelyDelivered=true, got %+v", body)
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "450005678"})
			return
		}
		hitOther = true
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	sapClient := client.NewSAPClient(server.URL, "user", "pass")
	sync := &SyncService{
		SAPClient: sapClient,
	}

	ep := &model.SAPEndpoint{
		ServiceCode:  "PO",
		BaseURL:      server.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
		ODataVersion: "v4",
	}

	rawPayload := json.RawMessage(`{
		"PONUM": "450005678",
		"STATUS": "CAN",
		"REVISIONNUM": 0
	}`)

	sapPayload := json.RawMessage(`{
		"PurchaseOrder": "450005678",
		"_PurchaseOrderItem": [
			{
				"PurchaseOrderItem": "1",
				"Material": "92-00307",
				"IsCompletelyDelivered": true
			}
		]
	}`)

	doc := model.Document{
		DocType:    "PO_CHANGE",
		DocumentNo: "450005678",
		RawPayload: rawPayload,
		SAPPayload: sapPayload,
	}

	code, docNo, _, err := sync.executePOChangePipeline(context.Background(), ep, doc)
	if err != nil {
		t.Fatalf("executePOChangePipeline failed: %v", err)
	}
	if code != http.StatusOK {
		t.Errorf("expected 200, got %d", code)
	}
	if docNo != "450005678" {
		t.Errorf("expected 450005678, got %s", docNo)
	}
	if !hitSeq2 {
		t.Errorf("expected Sequence 2 to be hit")
	}
	if hitOther {
		t.Errorf("expected only Sequence 2 to be hit for CAN, but other sequences were hit")
	}
}

func TestExecutePOChangePipeline_NormalChange_HitsAllSequences(t *testing.T) {
	var hitPaths []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		path := r.URL.Path
		if r.Method == "GET" && (strings.Contains(path, "PricingElement") || strings.Contains(path, "_PurOrdPricingElement")) {
			// Mock response GET pricing document
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00001",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000001",
						"PricingProcedureStep":    "080",
						"PricingProcedureCounter": "001",
					},
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00001",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000001",
						"PricingProcedureStep":    "200",
						"PricingProcedureCounter": "001",
						"ConditionType":           "DRG1",
					},
				},
			})
			return
		}

		hitPaths = append(hitPaths, path)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "450005678"})
	}))
	defer server.Close()

	sapClient := client.NewSAPClient(server.URL, "user", "pass")
	sync := &SyncService{
		SAPClient: sapClient,
	}

	ep := &model.SAPEndpoint{
		ServiceCode:  "PO",
		BaseURL:      server.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
		ODataVersion: "v4",
	}

	rawPayload := json.RawMessage(`{
		"PONUM": "450005678",
		"STATUS": "APPR",
		"REVISIONNUM": 1
	}`)

	sapPayload := json.RawMessage(`{
		"PurchaseOrder": "450005678",
		"DocumentCurrency": "IDR",
		"_PurchaseOrderItem": [
			{
				"PurchaseOrderItem": "1",
				"Material": "92-00307",
				"Plant": "2000",
				"DocumentCurrency": "IDR",
				"PurchaseOrderItemText": "Routine Service",
				"PurchaseOrderQuantityUnit": "LS",
				"OrderPriceUnit": "LS",
				"OrderQuantity": 1,
				"NetPriceAmount": 16000000,
				"_PurOrdPricingElement": [
					{
						"ConditionType": "DRG1",
						"ConditionRateAmount": 11
					}
				],
				"_PurchaseOrderItemNote": [
					{
						"PlainLongText": "Routine Service for Pest Control Period"
					}
				],
				"_PurOrdAccountAssignment": [
					{
						"CostCenter": "10061"
					}
				]
			}
		]
	}`)

	doc := model.Document{
		DocType:    "PO_CHANGE",
		DocumentNo: "450005678",
		RawPayload: rawPayload,
		SAPPayload: sapPayload,
	}

	code, docNo, _, err := sync.executePOChangePipeline(context.Background(), ep, doc)
	if err != nil {
		t.Fatalf("executePOChangePipeline failed: %v", err)
	}
	if code != http.StatusOK {
		t.Errorf("expected 200, got %d", code)
	}
	if docNo != "450005678" {
		t.Errorf("expected 450005678, got %s", docNo)
	}

	// Verifikasi ke-6 Sequence terpanggil:
	// 1: PurchaseOrder('450005678')
	// 2: PurchaseOrderItem(PurchaseOrder='450005678',PurchaseOrderItem='1')
	// 3: PurOrderItemPricingElement(...PricingProcedureStep='080'...)
	// 4: PurOrderItemPricingElement(...PricingProcedureStep='200'...)
	// 5: PurchaseOrderItemNote(...)
	// 6: PurchaseOrderAccountAssignment(...)
	if len(hitPaths) < 6 {
		t.Fatalf("Expected at least 6 PATCH calls, got %d: %+v", len(hitPaths), hitPaths)
	}
	t.Logf("Successfully executed all 6 Sequences: %+v", hitPaths)
}

func TestExecutePOChangePipeline_MultipleLines_HitsSeq2To6PerLine(t *testing.T) {
	var hitPaths []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		path := r.URL.Path
		if r.Method == "GET" && (strings.Contains(path, "PricingElement") || strings.Contains(path, "_PurOrdPricingElement")) {
			// Mock response GET pricing document
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00001",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000001",
						"PricingProcedureStep":    "080",
						"PricingProcedureCounter": "001",
					},
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00001",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000001",
						"PricingProcedureStep":    "200",
						"PricingProcedureCounter": "001",
						"ConditionType":           "DRG1",
					},
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00002",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000002",
						"PricingProcedureStep":    "080",
						"PricingProcedureCounter": "001",
					},
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00002",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000002",
						"PricingProcedureStep":    "200",
						"PricingProcedureCounter": "001",
						"ConditionType":           "DRG1",
					},
				},
			})
			return
		}

		hitPaths = append(hitPaths, path)
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "450005678"})
	}))
	defer server.Close()

	sapClient := client.NewSAPClient(server.URL, "user", "pass")
	sync := &SyncService{
		SAPClient: sapClient,
	}

	ep := &model.SAPEndpoint{
		ServiceCode:  "PO",
		BaseURL:      server.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
		ODataVersion: "v4",
	}

	rawPayload := json.RawMessage(`{
		"PONUM": "450005678",
		"STATUS": "APPR",
		"REVISIONNUM": 1
	}`)

	// PO dengan 2 line item (Line 1 dan Line 2)
	sapPayload := json.RawMessage(`{
		"PurchaseOrder": "450005678",
		"DocumentCurrency": "IDR",
		"_PurchaseOrderItem": [
			{
				"PurchaseOrderItem": "1",
				"Material": "92-00307",
				"Plant": "2000",
				"DocumentCurrency": "IDR",
				"PurchaseOrderItemText": "Item 1 Description",
				"PurchaseOrderQuantityUnit": "LS",
				"OrderPriceUnit": "LS",
				"OrderQuantity": 1,
				"NetPriceAmount": 10000000,
				"_PurOrdPricingElement": [
					{ "ConditionType": "DRG1", "ConditionRateAmount": 11 }
				],
				"_PurchaseOrderItemNote": [
					{ "PlainLongText": "Item 1 Long Note" }
				],
				"_PurOrdAccountAssignment": [
					{ "CostCenter": "10061" }
				]
			},
			{
				"PurchaseOrderItem": "2",
				"Material": "92-00308",
				"Plant": "2000",
				"DocumentCurrency": "IDR",
				"PurchaseOrderItemText": "Item 2 Description",
				"PurchaseOrderQuantityUnit": "PC",
				"OrderPriceUnit": "PC",
				"OrderQuantity": 5,
				"NetPriceAmount": 2000000,
				"_PurOrdPricingElement": [
					{ "ConditionType": "DRG1", "ConditionRateAmount": 11 }
				],
				"_PurchaseOrderItemNote": [
					{ "PlainLongText": "Item 2 Long Note" }
				],
				"_PurOrdAccountAssignment": [
					{ "CostCenter": "10062" }
				]
			}
		]
	}`)

	doc := model.Document{
		DocType:    "PO_CHANGE",
		DocumentNo: "450005678",
		RawPayload: rawPayload,
		SAPPayload: sapPayload,
	}

	code, docNo, reportJson, err := sync.executePOChangePipeline(context.Background(), ep, doc)
	if err != nil {
		t.Fatalf("executePOChangePipeline failed: %v", err)
	}
	if code != http.StatusOK {
		t.Errorf("expected 200, got %d", code)
	}
	if docNo != "450005678" {
		t.Errorf("expected 450005678, got %s", docNo)
	}

	// 1 Header + 5 Calls Line 1 + 5 Calls Line 2 = 11 Calls
	if len(hitPaths) != 11 {
		t.Fatalf("Expected 11 PATCH calls (1 Header + 5 for Line 1 + 5 for Line 2), got %d: %+v", len(hitPaths), hitPaths)
	}

	var report POChangeExecutionReport
	if err := json.Unmarshal([]byte(reportJson), &report); err != nil {
		t.Fatalf("Failed to unmarshal report: %v", err)
	}

	if len(report.Sequences) != 11 {
		t.Fatalf("Expected 11 sequences in audit report, got %d", len(report.Sequences))
	}

	// Cek LineItem terisi dengan benar di audit
	if report.Sequences[0].Sequence != 1 || report.Sequences[0].LineItem != "-" {
		t.Errorf("Seq 1 mismatch: %+v", report.Sequences[0])
	}
	if report.Sequences[1].Sequence != 2 || report.Sequences[1].LineItem != "1" {
		t.Errorf("Seq 2 Line 1 mismatch: %+v", report.Sequences[1])
	}
	if report.Sequences[6].Sequence != 2 || report.Sequences[6].LineItem != "2" {
		t.Errorf("Seq 2 Line 2 mismatch: %+v", report.Sequences[6])
	}

	t.Logf("Success! Verified 11 calls across 2 lines. Total sequences: %d", len(report.Sequences))
}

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

type recordedCall struct {
	Method string
	Path   string
	Body   map[string]interface{}
}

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
	var calls []recordedCall

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		path := r.URL.Path
		if r.Method == "GET" && strings.HasSuffix(path, "/_PurchaseOrderItem") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{"PurchaseOrder": "450005678", "PurchaseOrderItem": "00001", "IsCompletelyDelivered": false},
				},
			})
			return
		}
		if r.Method == "GET" && strings.Contains(path, "_PurOrdPricingElement") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00001",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000001",
						"PricingProcedureStep":    "060",
						"PricingProcedureCounter": "001",
						"ConditionType":           "PMP0",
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

		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, recordedCall{Method: r.Method, Path: path, Body: body})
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

	// Urutan baru (7 call mutasi untuk 1 item ketika Note PATCH sukses):
	// 0: PATCH PurchaseOrder('450005678') (Seq 1 Header)
	// 1: DELETE PurOrderItemPricingElement(...,Step='200',...) (Seq 2 Delete DRG1)
	// 2: PATCH PurchaseOrderItem(...,PurchaseOrderItem='1') (Seq 2 Item + NetPriceAmount)
	// 3: PATCH PurOrderItemPricingElement(...,Step='060',...) (Seq 3 Harga)
	// 4: POST PurchaseOrderItem/450005678/1/_PurOrdPricingElement (Seq 4 Post DRG1)
	// 5: PATCH PurchaseOrderItemNote(PurchaseOrder='450005678',PurchaseOrderItem='1',...) (Seq 5 Note)
	// 6: PATCH PurchaseOrderAccountAssignment(...) (Seq 7 Cost Center)
	if len(calls) != 7 {
		t.Fatalf("Expected 7 mutation calls, got %d: %+v", len(calls), calls)
	}
	if calls[1].Method != "DELETE" || !strings.Contains(calls[1].Path, "PricingProcedureStep='200'") {
		t.Errorf("Expected call[1] DELETE DRG1 step 200, got %+v", calls[1])
	}
	if calls[2].Method != "PATCH" || calls[2].Body["NetPriceAmount"] != float64(16000000) || calls[2].Body["InvoiceIsGoodsReceiptBased"] != true {
		t.Errorf("Expected call[2] PATCH Item with NetPriceAmount=16000000 and InvoiceIsGoodsReceiptBased=true, got %+v", calls[2])
	}
	if calls[4].Method != "POST" || !strings.Contains(calls[4].Path, "PurchaseOrderItem/450005678/1/_PurOrdPricingElement") {
		t.Errorf("Expected call[4] POST _PurOrdPricingElement sheet URL, got %+v", calls[4])
	}
	expectedSeq5Path := "PurchaseOrderItemNote(PurchaseOrder='450005678',PurchaseOrderItem='1',TextObjectType='F01',Language='EN')"
	if calls[5].Method != "PATCH" || !strings.Contains(calls[5].Path, expectedSeq5Path) {
		t.Errorf("Expected call[5] Note PATCH path %q, got %+v", expectedSeq5Path, calls[5])
	}
	if calls[4].Body["ConditionType"] != "DRG1" || calls[4].Body["ConditionRateAmount"] != float64(11) {
		t.Errorf("Expected call[4] DRG1 rate 11, got %+v", calls[4].Body)
	}
	expectedSeq7Path := "PurchaseOrderAccountAssignment(PurchaseOrder='450005678',PurchaseOrderItem='1',AccountAssignmentNumber='1')"
	if calls[6].Method != "PATCH" || !strings.Contains(calls[6].Path, expectedSeq7Path) {
		t.Errorf("Expected call[6] Cost Center path %q, got %+v", expectedSeq7Path, calls[6])
	}
}

func TestExecutePOChangePipeline_MultipleLines_HitsSeq2To7PerLine(t *testing.T) {
	var hitPaths []string

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		path := r.URL.Path
		if r.Method == "GET" && strings.HasSuffix(path, "/_PurchaseOrderItem") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{"PurchaseOrder": "450005678", "PurchaseOrderItem": "00001", "IsCompletelyDelivered": false},
					{"PurchaseOrder": "450005678", "PurchaseOrderItem": "00002", "IsCompletelyDelivered": false},
				},
			})
			return
		}
		if r.Method == "GET" && strings.Contains(path, "_PurOrdPricingElement") {
			itemID := "00001"
			docItem := "000001"
			if strings.Contains(path, "/00002/") || strings.Contains(path, "'00002'") || strings.Contains(path, "'2'") {
				itemID = "00002"
				docItem = "000002"
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       itemID,
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     docItem,
						"PricingProcedureStep":    "060",
						"PricingProcedureCounter": "001",
					},
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       itemID,
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     docItem,
						"PricingProcedureStep":    "200",
						"PricingProcedureCounter": "001",
						"ConditionType":           "DRG1",
					},
				},
			})
			return
		}

		hitPaths = append(hitPaths, r.Method+" "+path)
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

	// 1 Header + 6 Calls Line 1 + 6 Calls Line 2 = 13 Calls
	if len(hitPaths) != 13 {
		t.Fatalf("Expected 13 calls (1 Header + 6 for Line 1 + 6 for Line 2), got %d: %+v", len(hitPaths), hitPaths)
	}

	var report POChangeExecutionReport
	if err := json.Unmarshal([]byte(reportJson), &report); err != nil {
		t.Fatalf("Failed to unmarshal report: %v", err)
	}

	if len(report.Sequences) != 13 {
		t.Fatalf("Expected 13 sequences in audit report, got %d", len(report.Sequences))
	}
	if report.Sequences[0].Sequence != 1 || report.Sequences[0].LineItem != "-" {
		t.Errorf("Seq 1 mismatch: %+v", report.Sequences[0])
	}
	if report.Sequences[1].Sequence != 2 || report.Sequences[1].Method != "DELETE" || report.Sequences[1].LineItem != "1" {
		t.Errorf("Seq 2 Delete DRG1 Line 1 mismatch: %+v", report.Sequences[1])
	}
	if report.Sequences[6].Sequence != 7 || report.Sequences[6].LineItem != "1" {
		t.Errorf("Seq 7 Cost Center Line 1 mismatch: %+v", report.Sequences[6])
	}
	if report.Sequences[7].Sequence != 2 || report.Sequences[7].Method != "DELETE" || report.Sequences[7].LineItem != "2" {
		t.Errorf("Seq 2 Delete DRG1 Line 2 mismatch: %+v", report.Sequences[7])
	}
}

func TestExecutePOChangePipeline_NotePatchError_FallbacksToSeq6Post(t *testing.T) {
	var calls []recordedCall

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		path := r.URL.Path
		if r.Method == "GET" && strings.HasSuffix(path, "/_PurchaseOrderItem") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{"PurchaseOrder": "450005678", "PurchaseOrderItem": "00001", "IsCompletelyDelivered": false},
				},
			})
			return
		}
		if r.Method == "GET" && strings.Contains(path, "_PurOrdPricingElement") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00001",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000001",
						"PricingProcedureStep":    "060",
						"PricingProcedureCounter": "001",
					},
				},
			})
			return
		}

		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, recordedCall{Method: r.Method, Path: path, Body: body})

		// Simulasikan Seq 5 PATCH Note gagal (error 404/400 -> lanjut ke Seq 6 POST)
		if r.Method == "PATCH" && strings.Contains(path, "PurchaseOrderItemNote") {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"message":"Resource not found"}}`))
			return
		}

		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "450005678"})
	}))
	defer server.Close()

	sync := &SyncService{SAPClient: client.NewSAPClient(server.URL, "user", "pass")}
	ep := &model.SAPEndpoint{
		ServiceCode:  "PO",
		BaseURL:      server.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
		ODataVersion: "v4",
	}

	doc := model.Document{
		DocType:    "PO_CHANGE",
		DocumentNo: "450005678",
		RawPayload: json.RawMessage(`{"PONUM":"450005678","STATUS":"APPR","REVISIONNUM":1}`),
		SAPPayload: json.RawMessage(`{
			"PurchaseOrder": "450005678",
			"DocumentCurrency": "IDR",
			"_PurchaseOrderItem": [{
				"PurchaseOrderItem": "1",
				"Material": "92-00307",
				"Plant": "2000",
				"DocumentCurrency": "IDR",
				"PurchaseOrderItemText": "Item Desc",
				"PurchaseOrderQuantityUnit": "PCS",
				"OrderPriceUnit": "PCS",
				"OrderQuantity": 2,
				"NetPriceAmount": 50000,
				"_PurchaseOrderItemNote": [{"PlainLongText": "Barang Deskripsi Lengkap"}],
				"_PurOrdAccountAssignment": [{"CostCenter": "51101101"}]
			}]
		}`),
	}

	code, _, reportJSON, err := sync.executePOChangePipeline(context.Background(), ep, doc)
	if err != nil {
		t.Fatalf("executePOChangePipeline failed: %v", err)
	}
	if code != http.StatusOK {
		t.Errorf("expected 200, got %d", code)
	}

	foundSeq6Post := false
	foundSeq4ZeroTax := false
	for _, c := range calls {
		if c.Method == "POST" && strings.Contains(c.Path, "PurchaseOrderItem/450005678/1/_PurchaseOrderItemNote") {
			foundSeq6Post = true
			if c.Body["TextObjectType"] != "F01" || c.Body["Language"] != "EN" || c.Body["PlainLongText"] != "Barang Deskripsi Lengkap" {
				t.Errorf("Unexpected Seq 6 Note POST payload: %+v", c.Body)
			}
		}
		if c.Method == "POST" && strings.Contains(c.Path, "PurchaseOrderItem/450005678/1/_PurOrdPricingElement") {
			if c.Body["ConditionType"] == "DRG1" && c.Body["ConditionRateAmount"] == float64(0) {
				foundSeq4ZeroTax = true
			}
		}
	}
	if !foundSeq6Post {
		t.Errorf("Expected Seq 6 Create PO Item Note POST after Seq 5 PATCH error, got calls: %+v", calls)
	}
	if !foundSeq4ZeroTax {
		t.Errorf("Expected Seq 4 POST DRG1 with ConditionRateAmount=0 when tax blank, got calls: %+v", calls)
	}

	var report POChangeExecutionReport
	_ = json.Unmarshal([]byte(reportJSON), &report)
	if report.Status != "SUCCESS" {
		t.Errorf("Expected report Status SUCCESS, got %s", report.Status)
	}
}

func TestExecutePOChangePipeline_AddAndCloseLineItems(t *testing.T) {
	var calls []recordedCall

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		path := r.URL.Path
		// Simulasikan SAP saat ini punya Line 1, 2, 3
		if r.Method == "GET" && strings.HasSuffix(path, "/_PurchaseOrderItem") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{"PurchaseOrder": "450005678", "PurchaseOrderItem": "1", "IsCompletelyDelivered": false},
					{"PurchaseOrder": "450005678", "PurchaseOrderItem": "2", "IsCompletelyDelivered": false},
					{"PurchaseOrder": "450005678", "PurchaseOrderItem": "3", "IsCompletelyDelivered": false},
				},
			})
			return
		}
		if r.Method == "GET" && strings.Contains(path, "_PurOrdPricingElement") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{
						"PurchaseOrder":           "450005678",
						"PurchaseOrderItem":       "00001",
						"PricingDocument":         "DOC12345",
						"PricingDocumentItem":     "000001",
						"PricingProcedureStep":    "060",
						"PricingProcedureCounter": "001",
					},
				},
			})
			return
		}

		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, recordedCall{Method: r.Method, Path: path, Body: body})
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "450005678"})
	}))
	defer server.Close()

	sync := &SyncService{SAPClient: client.NewSAPClient(server.URL, "user", "pass")}
	ep := &model.SAPEndpoint{
		ServiceCode:  "PO",
		BaseURL:      server.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
		ODataVersion: "v4",
	}

	// Revisi baru Maximo memiliki Line 1, 3, 4 (Line 2 dihapus -> Close, Line 4 baru -> Add POST)
	doc := model.Document{
		DocType:    "PO_CHANGE",
		DocumentNo: "450005678",
		RawPayload: json.RawMessage(`{"PONUM":"450005678","STATUS":"APPR","REVISIONNUM":1}`),
		SAPPayload: json.RawMessage(`{
			"PurchaseOrder": "450005678",
			"DocumentCurrency": "IDR",
			"_PurchaseOrderItem": [
				{
					"PurchaseOrderItem": "1",
					"Material": "92-00307",
					"Plant": "2000",
					"DocumentCurrency": "IDR",
					"PurchaseOrderItemText": "Line 1 Existing",
					"PurchaseOrderQuantityUnit": "LS",
					"OrderPriceUnit": "LS",
					"OrderQuantity": 1,
					"NetPriceAmount": 1000000,
					"_PurchaseOrderItemNote": [{"PlainLongText": "Note 1"}],
					"_PurOrdAccountAssignment": [{"CostCenter": "10061"}]
				},
				{
					"PurchaseOrderItem": "3",
					"Material": "92-00309",
					"Plant": "2000",
					"DocumentCurrency": "IDR",
					"PurchaseOrderItemText": "Line 3 Existing",
					"PurchaseOrderQuantityUnit": "LS",
					"OrderPriceUnit": "LS",
					"OrderQuantity": 3,
					"NetPriceAmount": 3000000,
					"_PurchaseOrderItemNote": [{"PlainLongText": "Note 3"}],
					"_PurOrdAccountAssignment": [{"CostCenter": "10061"}]
				},
				{
					"PurchaseOrderItem": "4",
					"Material": "92-00159",
					"Plant": "2000",
					"DocumentCurrency": "IDR",
					"PurchaseOrderItemText": "Line 4 New",
					"AccountAssignmentCategory": "K",
					"PurchaseOrderQuantityUnit": "LS",
					"OrderPriceUnit": "LS",
					"OrderQuantity": 69,
					"NetPriceAmount": 1234567,
					"TaxCode": "V0",
					"InvoiceIsGoodsReceiptBased": true,
					"_PurchaseOrderItemNote": [{"PlainLongText": "gta 6 november 19"}],
					"_PurOrdAccountAssignment": [{"CostCenter": "10061"}],
					"_PurOrdPricingElement": [{"ConditionType": "DRG1", "ConditionRateAmount": 11, "ConditionRateRatioUnit": "%"}]
				}
			]
		}`),
	}

	code, _, _, err := sync.executePOChangePipeline(context.Background(), ep, doc)
	if err != nil {
		t.Fatalf("executePOChangePipeline failed: %v", err)
	}
	if code != http.StatusOK {
		t.Errorf("expected 200, got %d", code)
	}

	closedLine2 := false
	addedLine4 := false
	patchedLine4 := false
	for _, c := range calls {
		if c.Method == "PATCH" && strings.Contains(c.Path, "PurchaseOrderItem(PurchaseOrder='450005678',PurchaseOrderItem='2')") {
			if delivered, ok := c.Body["IsCompletelyDelivered"].(bool); ok && delivered {
				closedLine2 = true
			}
		}
		if c.Method == "POST" && strings.HasSuffix(c.Path, "PurchaseOrder/450005678/_PurchaseOrderItem") {
			if c.Body["PurchaseOrderItem"] == "4" && c.Body["Material"] == "92-00159" {
				addedLine4 = true
			}
		}
		if c.Method == "PATCH" && strings.Contains(c.Path, "PurchaseOrderItem='4'") {
			patchedLine4 = true
		}
	}

	if !closedLine2 {
		t.Errorf("Expected Line 2 to be closed (IsCompletelyDelivered=true), calls: %+v", calls)
	}
	if !addedLine4 {
		t.Errorf("Expected Line 4 to be added via POST PurchaseOrder/450005678/_PurchaseOrderItem, calls: %+v", calls)
	}
	if patchedLine4 {
		t.Errorf("Line 4 baru di-POST, tidak seharusnya ikut di-PATCH ulang")
	}
}

func TestExecutePOChangePipeline_CurrencyAndPriceChange(t *testing.T) {
	var calls []recordedCall
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "_PurchaseOrderItem") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{"PurchaseOrder": "470056012", "PurchaseOrderItem": "1", "IsCompletelyDelivered": false},
				},
			})
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "_PurOrdPricingElement") {
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"value": []map[string]interface{}{
					{
						"PurchaseOrder":           "470056012",
						"PurchaseOrderItem":       "00001",
						"PricingDocument":         "1000000099",
						"PricingDocumentItem":     "000001",
						"PricingProcedureStep":    "060",
						"PricingProcedureCounter": "001",
						"ConditionType":           "PPR0",
						"ConditionRateAmount":     150,
						"ConditionCurrency":       "USD",
					},
				},
			})
			return
		}

		var body map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&body)
		calls = append(calls, recordedCall{Method: r.Method, Path: r.URL.Path, Body: body})
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "470056012"})
	}))
	defer server.Close()

	sapClient := client.NewSAPClient(server.URL, "user", "pass")
	sync := &SyncService{SAPClient: sapClient}
	ep := &model.SAPEndpoint{
		ServiceCode:  "PO",
		BaseURL:      server.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
		ODataVersion: "v4",
	}

	doc := model.Document{
		DocType:    "PO_CHANGE",
		DocumentNo: "4700000056-12",
		RawPayload: json.RawMessage(`{"PONUM":"4700000056-12","STATUS":"APPR","REVISIONNUM":1,"CURRENCYCODE":"IDR"}`),
		SAPPayload: json.RawMessage(`{
			"PurchaseOrder": "470056012",
			"DocumentCurrency": "IDR",
			"_PurchaseOrderItem": [
				{
					"DocumentCurrency": "IDR",
					"Material": "92-00307",
					"Plant": "2000",
					"PurchaseOrderItem": "1",
					"TaxCode": "V0",
					"OrderQuantity": 1111,
					"NetPriceAmount": 20000,
					"OrderPriceUnit": "LS",
					"NetPriceQuantity": 1,
					"PurchaseOrderItemText": "HEART ATTAAAAAAAAAAACK, I NEED A HEART A",
					"PurchaseOrderQuantityUnit": "LS",
					"_PurOrdPricingElement": [{"PurchaseOrderItem": "1", "ConditionType": "DRG1", "ConditionRateAmount": 31, "ConditionRateRatioUnit": "%"}],
					"_PurchaseOrderItemNote": [{"PurchaseOrder": "470056012", "Language": "EN", "PurchaseOrderItem": "1", "PlainLongText": "HEART ATTAAAAAAAAAAACK", "TextObjectType": "F01"}],
					"_PurOrdAccountAssignment": [{"PurchaseOrder": "470056012", "PurchaseOrderItem": "1", "CostCenter": "10001", "AccountAssignmentNumber": "1"}]
				}
			]
		}`),
	}

	code, sapDoc, _, err := sync.executePOChangePipeline(context.Background(), ep, doc)
	if err != nil {
		t.Fatalf("executePOChangePipeline failed: %v", err)
	}
	if code != http.StatusOK || sapDoc != "470056012" {
		t.Fatalf("unexpected result code=%d sapDoc=%s", code, sapDoc)
	}

	var hitHeader, hitItem, hitPrice bool
	for _, c := range calls {
		if c.Method == http.MethodPatch && strings.HasSuffix(c.Path, "/PurchaseOrder('470056012')") {
			hitHeader = c.Body["DocumentCurrency"] == "IDR"
		}
		if c.Method == http.MethodPatch && strings.Contains(c.Path, "PurchaseOrderItem(PurchaseOrder='470056012',PurchaseOrderItem='1')") {
			infoRecVal, hasInfoRec := c.Body["PurchasingInfoRecordUpdateCode"]
			hitItem = c.Body["DocumentCurrency"] == "IDR" && c.Body["NetPriceAmount"] == float64(20000) && hasInfoRec && infoRecVal == ""
		}
		if c.Method == http.MethodPatch && strings.Contains(c.Path, "PurOrderItemPricingElement(PurchaseOrder='470056012',PurchaseOrderItem='00001'") {
			hitPrice = c.Body["ConditionCurrency"] == "IDR" && c.Body["ConditionRateAmount"] == float64(20000) && c.Body["ConditionQuantityUnit"] == "LS"
		}
	}
	if !hitHeader || !hitItem || !hitPrice {
		t.Fatalf("expected Header/Item/Price currency+amount+unit+inforec patches to succeed (header=%v item=%v price=%v), calls=%+v", hitHeader, hitItem, hitPrice, calls)
	}
}

func TestTransformPO_IncludesPurchasingInfoRecordUpdateCode(t *testing.T) {
	sync := &SyncService{}
	raw := json.RawMessage(`{
		"PONUM": "4100001371",
		"VENDOR": "VND-1000",
		"CURRENCYCODE": "IDR",
		"SITEID": "JKT",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"DESCRIPTION": "Barang Deskripsi",
				"ORDERQTY": 20,
				"UNITCOST": 1235678,
				"ORDERUNIT": "PC",
				"BPIBUDGETCODE": "51101101"
			}
		]
	}`)

	out, err := sync.TransformPO(context.Background(), raw)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	items, ok := parsed["_PurchaseOrderItem"].([]interface{})
	if !ok || len(items) != 1 {
		t.Fatalf("expected 1 _PurchaseOrderItem, got %+v", parsed["_PurchaseOrderItem"])
	}
	item0, ok := items[0].(map[string]interface{})
	if !ok {
		t.Fatalf("unexpected item type %T", items[0])
	}
	val, exists := item0["PurchasingInfoRecordUpdateCode"]
	if !exists || val != "" {
		t.Fatalf("expected PurchasingInfoRecordUpdateCode=\"\" in Post PO payload, got exists=%v val=%v", exists, val)
	}
}

func TestExecuteChangePOHeader_DownPaymentNumericJSON(t *testing.T) {
	var rawHeaderBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-csrf-token") == "fetch" {
			w.Header().Set("x-csrf-token", "dummy-csrf-token")
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/PurchaseOrder('470056012')") {
			var m map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&m)
			b, _ := json.Marshal(m)
			rawHeaderBody = string(b)
			if pct, ok := m["DownPaymentPercentageOfTotAmt"].(float64); !ok || pct != 20 {
				t.Errorf("expected DownPaymentPercentageOfTotAmt numeric 20, got %T (%v)", m["DownPaymentPercentageOfTotAmt"], m["DownPaymentPercentageOfTotAmt"])
			}
			if dpAmt, exists := m["DownPaymentAmount"]; !exists || dpAmt != float64(0) {
				t.Errorf("expected DownPaymentAmount numeric 0, got exists=%v val=%T (%v)", exists, dpAmt, dpAmt)
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "470056012"})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	sync := &SyncService{SAPClient: client.NewSAPClient(server.URL, "user", "pass")}
	ep := &model.SAPEndpoint{
		ServiceCode:  "PO",
		BaseURL:      server.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
		ODataVersion: "v4",
	}
	pct := 20.0
	report := &POChangeExecutionReport{}
	code, err := sync.executeChangePOHeader(ep, server.URL, "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001", ep.EndpointPath, "470056012", model.SAPGrowPOPayload{
		DocumentCurrency:              "IDR",
		DownPaymentType:               "V",
		DownPaymentPercentageOfTotAmt: &pct,
		DownPaymentDueDate:            "2026-12-30",
	}, report)
	if err != nil {
		t.Fatalf("executeChangePOHeader failed: %v", err)
	}
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d", code)
	}
	if strings.Contains(rawHeaderBody, `"20.00"`) || strings.Contains(rawHeaderBody, `"20"`) {
		t.Fatalf("DownPaymentPercentageOfTotAmt must not be JSON string: %s", rawHeaderBody)
	}
}

func TestExecuteChangePOHeader_ZeroOrNullDownPayment(t *testing.T) {
	zero := 0.0
	cases := []struct {
		name    string
		payload model.SAPGrowPOPayload
	}{
		{
			name: "dppercent_null",
			payload: model.SAPGrowPOPayload{
				DocumentCurrency: "IDR",
			},
		},
		{
			name: "dppercent_zero_with_stale_dp_fields",
			payload: model.SAPGrowPOPayload{
				DocumentCurrency:              "IDR",
				DownPaymentType:               "V",
				DownPaymentPercentageOfTotAmt: &zero,
				DownPaymentDueDate:            "2026-12-30",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var captured map[string]interface{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-csrf-token") == "fetch" {
					w.Header().Set("x-csrf-token", "dummy-csrf-token")
					w.WriteHeader(http.StatusOK)
					return
				}
				if r.Method == http.MethodPatch && strings.HasSuffix(r.URL.Path, "/PurchaseOrder('470056012')") {
					_ = json.NewDecoder(r.Body).Decode(&captured)
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "470056012"})
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer server.Close()

			sync := &SyncService{SAPClient: client.NewSAPClient(server.URL, "user", "pass")}
			ep := &model.SAPEndpoint{
				ServiceCode:  "PO",
				BaseURL:      server.URL,
				EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
				ODataVersion: "v4",
			}
			report := &POChangeExecutionReport{}
			code, err := sync.executeChangePOHeader(ep, server.URL, "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001", ep.EndpointPath, "470056012", tc.payload, report)
			if err != nil {
				t.Fatalf("executeChangePOHeader failed: %v", err)
			}
			if code != http.StatusOK {
				t.Fatalf("expected 200, got %d", code)
			}
			if captured["DocumentCurrency"] != "IDR" {
				t.Fatalf("expected DocumentCurrency IDR, got %+v", captured)
			}
			dpType, hasDPType := captured["DownPaymentType"]
			if !hasDPType || dpType != "" {
				t.Fatalf("expected DownPaymentType \"\", got exists=%v val=%v", hasDPType, dpType)
			}
			for _, forbidden := range []string{"DownPaymentPercentageOfTotAmt", "DownPaymentDueDate", "DownPaymentAmount"} {
				if _, exists := captured[forbidden]; exists {
					t.Fatalf("did not expect %s when dppercent is 0/NULL, got %+v", forbidden, captured)
				}
			}
		})
	}
}

func TestExecutePOChangePipeline_CloseAndRevCancelled_IsCompletelyDeliveredTrue(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status string
		rev    int
	}{
		{name: "CLOSE rev 0", status: "CLOSE", rev: 0},
		{name: "CAN rev 1", status: "CAN", rev: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawPO := json.RawMessage(`{
				"PONUM": "4500000602",
				"VENDOR": "VND-2785",
				"ORDERDATE": "2026-12-01",
				"CURRENCYCODE": "IDR",
				"STATUS": "` + tc.status + `",
				"REVISIONNUM": ` + string(rune('0'+tc.rev)) + `,
				"SITEID": "BTNG",
				"LINES": [
					{"POLINENUM": 1, "ITEMNUM": "92-00307", "ORDERUNIT": "LS", "QTY": 1, "UNITCOST": 1000, "BPIBUDGETCODE": "10001"}
				]
			}`)
			svc := &SyncService{}
			transformed, err := svc.TransformPO(withoutBudgetLock(context.Background()), rawPO)
			if err != nil {
				t.Fatalf("TransformPO failed: %v", err)
			}
			var poPayload model.SAPGrowPOPayload
			if err := json.Unmarshal(transformed, &poPayload); err != nil {
				t.Fatal(err)
			}
			if len(poPayload.PurchaseOrderItem) != 1 || !poPayload.PurchaseOrderItem[0].IsCompletelyDelivered {
				t.Fatalf("expected IsCompletelyDelivered=true for status %s, got %+v", tc.status, poPayload.PurchaseOrderItem)
			}

			hitClose := false
			hitOther := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-csrf-token") == "fetch" {
					w.Header().Set("x-csrf-token", "tok")
					w.WriteHeader(http.StatusOK)
					return
				}
				if r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "PurchaseOrderItem") {
					var body map[string]interface{}
					_ = json.NewDecoder(r.Body).Decode(&body)
					if delivered, ok := body["IsCompletelyDelivered"].(bool); ok && delivered {
						hitClose = true
					}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(map[string]interface{}{"PurchaseOrder": "4500000602"})
					return
				}
				hitOther = true
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			execSvc := &SyncService{SAPClient: client.NewSAPClient(srv.URL, "user", "pass")}
			ep := &model.SAPEndpoint{
				ServiceCode:  "PO",
				BaseURL:      srv.URL,
				EndpointPath: "/sap/opu/odata4/sap/api_purchaseorder_2/srvd_a2x/sap/purchaseorder/0001/PurchaseOrder",
				ODataVersion: "v4",
			}
			code, docNo, _, err := execSvc.executePOChangePipeline(context.Background(), ep, model.Document{
				DocType:    "PO_CHANGE",
				DocumentNo: "4500000602",
				RawPayload: rawPO,
				SAPPayload: transformed,
			})
			if err != nil || code != http.StatusOK || docNo != poPayload.PurchaseOrder {
				t.Fatalf("executePOChangePipeline failed: code=%d docNo=%q want=%q err=%v", code, docNo, poPayload.PurchaseOrder, err)
			}
			if !hitClose || hitOther {
				t.Fatalf("expected only PurchaseOrderItem IsCompletelyDelivered=true PATCH, hitClose=%v hitOther=%v", hitClose, hitOther)
			}
		})
	}
}

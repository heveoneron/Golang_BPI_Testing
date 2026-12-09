package service

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
)

func TestParseFixedAssets_ExtractsNestedAccountAssignment(t *testing.T) {
	body := []byte(`{
		"value": [{
			"CompanyCode": "1000",
			"MasterFixedAsset": "50000010",
			"FixedAsset": "0",
			"AssetClass": "Z0120",
			"_AccountAssignment": {
				"CostCenter": "99997",
				"ProfitCenter": "1000",
				"Plant": "1000"
			},
			"_General": {
				"FixedAssetDescription": "Pompa Pendingin",
				"AssetAdditionalDescription": "Unit A"
			}
		}]
	}`)
	assets, err := ParseFixedAssets(body)
	if err != nil || len(assets) != 1 {
		t.Fatalf("ParseFixedAssets err=%v len=%d", err, len(assets))
	}
	a := assets[0]
	if a.Description != "Pompa Pendingin" || a.AdditionalDesc != "Unit A" || a.CostCenter != "99997" || a.ProfitCenter != "1000" || a.Plant != "1000" {
		t.Fatalf("expected nested RICEF 9 fields, got %+v", a)
	}
}

func TestFixedAssetMasterUpload_TemplateAndSAPPost(t *testing.T) {
	tpl, err := FixedAssetMasterTemplateXLSX()
	if err != nil {
		t.Fatalf("template err: %v", err)
	}
	rows, errs, err := ParseFixedAssetMasterFile("Asset_Master_Data_RICEF9.xlsx", tpl)
	if err != nil || len(errs) != 0 || len(rows) != 3 {
		t.Fatalf("parse err=%v errs=%+v len=%d", err, errs, len(rows))
	}
	// Upload Excel RICEF 9 meskipun tanpa kolom Cost Center / Profit Center tetap memakai hardcode 99997 & 1000.
	csvNoCCPC := "Company Code;Asset Class;Asset Descriptions;Plant\r\n1000;Z0140;Pump Hardcode;2000\r\n"
	rowsHard, errsHard, errHard := ParseFixedAssetMasterFile("no_cc_pc.csv", []byte(csvNoCCPC))
	if errHard != nil || len(errsHard) != 0 || len(rowsHard) != 1 || rowsHard[0].CostCenter != "99997" || rowsHard[0].ProfitCenter != "1000" {
		t.Fatalf("expected hardcoded CostCenter=99997 ProfitCenter=1000, got rows=%+v errs=%+v err=%v", rowsHard, errsHard, errHard)
	}
	payload := BuildCreateMasterFixedAssetPayload(rows[0], time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
	if payload["CompanyCode"] != "1000" || payload["AssetClass"] != "Z0120" || payload["AssetIsForPostCapitalization"] != false {
		t.Fatalf("unexpected top-level payload: %+v", payload)
	}
	aa := payload["_AccountAssignment"].(map[string]interface{})
	gen := payload["_General"].(map[string]interface{})
	if aa["CostCenter"] != "99997" || aa["ProfitCenter"] != "1000" || aa["Plant"] != "1000" {
		t.Fatalf("unexpected _AccountAssignment: %+v", aa)
	}
	if gen["FixedAssetDescription"] != "TEST 1" || gen["AssetSerialNumber"] != "123" || gen["FixedAssetOrderDate"] != "2026-12-09" || gen["BaseUnitSAPCode"] != "ST" || gen["BaseUnitISOCode"] != "PCE" {
		t.Fatalf("unexpected _General: %+v", gen)
	}

	var postedPath string
	var postedBody map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.Header.Get("X-CSRF-Token") == "Fetch" {
			w.Header().Set("X-CSRF-Token", "tok-fa")
			w.WriteHeader(http.StatusOK)
			return
		}
		postedPath = r.URL.Path
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &postedBody)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"CompanyCode":"1000","MasterFixedAsset":"50000999","FixedAsset":"0"}`))
	}))
	defer srv.Close()

	ep := &model.SAPEndpoint{
		ServiceCode:  model.ServiceFixedAssetCreate,
		BaseURL:      srv.URL,
		EndpointPath: "/sap/opu/odata4/sap/api_fixedasset/srvd_a2x/sap/fixedasset/0001/FixedAsset/SAP__self.CreateMasterFixedAsset",
		CSRFPath:     "/sap/opu/odata4/sap/api_fixedasset/srvd_a2x/sap/fixedasset/0001/FixedAsset",
		IsActive:     true,
	}
	c := client.NewSAPClient(srv.URL, "u", "p")
	b, _ := json.Marshal(payload)
	_, _, respBody, postErr := c.ExecuteOData(ep, "POST", b)
	if postErr != nil {
		t.Fatalf("ExecuteOData err: %v", postErr)
	}
	if postedPath != ep.EndpointPath || postedBody["AssetClass"] != "Z0120" {
		t.Fatalf("unexpected POST path=%s body=%+v", postedPath, postedBody)
	}
	m, sub := extractCreatedFixedAssetNumbers(respBody, "")
	if m != "50000999" || sub != "0" {
		t.Fatalf("unexpected extracted asset number %s-%s", m, sub)
	}
	_ = context.Background()
}

func TestParseAssetAcquisitionFile_TemplateAndValidation(t *testing.T) {
	tpl, err := AssetAcquisitionTemplateXLSX()
	if err != nil {
		t.Fatalf("acq template err: %v", err)
	}
	reqs, errs, err := ParseAssetAcquisitionFile("Template_Parking_Asset_RICEF8.xlsx", tpl, "admin")
	if err != nil || len(errs) != 0 || len(reqs) != 1 {
		t.Fatalf("parse acq template err=%v errs=%+v len=%d", err, errs, len(reqs))
	}
	if reqs[0].Reference != "AQ-2026-0001" || reqs[0].MasterFixedAsset != "50000001" || reqs[0].Amount != 15000000 || reqs[0].ParkedBy != "admin" {
		t.Fatalf("unexpected acq req: %+v", reqs[0])
	}
}

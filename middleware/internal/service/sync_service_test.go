package service

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

func TestSyncService_TransformPO_Structure(t *testing.T) {
	svc := &SyncService{}

	maximoPOJSON := []byte(`{
		"PONUM": "PO-BPI-TEST-001",
		"VENDOR": "VEND-PLTU-TEST",
		"ORDERDATE": "2026-10-12",
		"CURRENCYCODE": "IDR",
		"STATUS": "APPR",
		"REVISIONNUM": 0,
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "BEARING-TURBINE-6204",
				"ORDERUNIT": "PCS",
				"QTY": 10,
				"UNITCOST": 250000,
				"BUDGETCODE": "",
				"DEPARTMENT": "PLTU-MAIN",
				"MAINACCOUNT": "513043"
			}
		]
	}`)

	sapPayloadBytes, err := svc.transformPO(context.Background(), maximoPOJSON)
	if err != nil {
		t.Fatalf("unexpected transformPO error: %v", err)
	}

	var sapPO model.SAPGrowPOPayload
	if err := json.Unmarshal(sapPayloadBytes, &sapPO); err != nil {
		t.Fatalf("failed to unmarshal transformed SAP PO: %v", err)
	}

	if sapPO.Supplier != "VEND-PLTU-TEST" {
		t.Errorf("expected supplier 'VEND-PLTU-TEST', got %q", sapPO.Supplier)
	}
	if sapPO.PurchaseOrderType != "ZBPI" && sapPO.PurchaseOrderType != "NB" {
		t.Errorf("expected PO Type 'ZBPI' or 'NB', got %q", sapPO.PurchaseOrderType)
	}
	if len(sapPO.PurchaseOrderItem) != 1 {
		t.Fatalf("expected 1 item in PurchaseOrderItem, got %d", len(sapPO.PurchaseOrderItem))
	}

	item := sapPO.PurchaseOrderItem[0]
	if item.PurchaseOrderItem != "1" {
		t.Errorf("expected item 1, got %q", item.PurchaseOrderItem)
	}
	if item.Material != "BEARING-TURBINE-6204" {
		t.Errorf("expected material BEARING-TURBINE-6204, got %q", item.Material)
	}
	if item.Plant != "1000" {
		t.Errorf("expected Plant '1000', got %q", item.Plant)
	}
	if item.NetPriceAmount != 250000 {
		t.Errorf("expected NetPriceAmount 250000, got %f", item.NetPriceAmount)
	}
	if item.TaxCode != "V0" {
		t.Errorf("expected TaxCode 'V0' for normal PO without tax, got %q", item.TaxCode)
	}
	if len(item.PurOrdPricingElement) != 1 {
		t.Fatalf("expected 1 PricingElement (DRG1 with rate 0) for normal PO without tax, got %d", len(item.PurOrdPricingElement))
	}
	if item.PurOrdPricingElement[0].ConditionType != "DRG1" || item.PurOrdPricingElement[0].ConditionRateAmount != 0 {
		t.Errorf("expected DRG1 with ConditionRateAmount 0 when taxcode is empty, got %+v", item.PurOrdPricingElement[0])
	}
}

func TestSyncService_TransformPO_Type1_Normal(t *testing.T) {
	svc := &SyncService{}
	raw := []byte(`{
		"PONUM": "4700012063",
		"VENDOR": "VND-001",
		"ORDERDATE": "2026-01-01",
		"CURRENCYCODE": "IDR",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"ORDERUNIT": "EA",
				"QTY": 10,
				"UNITCOST": 100000,
				"DESCRIPTION": "Normal PO item description"
			}
		]
	}`)

	bytes, err := svc.TransformPO(context.Background(), raw)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}

	var po model.SAPGrowPOPayload
	_ = json.Unmarshal(bytes, &po)

	if po.PurchaseOrderType != "ZBPI" {
		t.Errorf("expected PO Type ZBPI, got %s", po.PurchaseOrderType)
	}
	if po.CompanyCode != "1000" {
		t.Errorf("expected CompanyCode 1000, got %s", po.CompanyCode)
	}
	if po.PurchasingOrganization != "BPI" {
		t.Errorf("expected PurchasingOrganization BPI, got %s", po.PurchasingOrganization)
	}
	if po.DownPaymentType != "" {
		t.Errorf("expected empty DownPaymentType for normal PO, got %s", po.DownPaymentType)
	}

	item := po.PurchaseOrderItem[0]
	if item.TaxCode != "V0" {
		t.Errorf("expected TaxCode V0, got %s", item.TaxCode)
	}
	if len(item.PurOrdPricingElement) != 1 || item.PurOrdPricingElement[0].ConditionRateAmount != 0 {
		t.Errorf("expected 1 PurOrdPricingElement with rate 0, got %+v", item.PurOrdPricingElement)
	}
	if item.NetPriceAmount != 100000 {
		t.Errorf("expected NetPriceAmount 100000, got %f", item.NetPriceAmount)
	}
}

func TestSyncService_TransformPO_Type2_WithTax(t *testing.T) {
	svc := &SyncService{}
	raw := []byte(`{
		"PONUM": "4500001371",
		"VENDOR": "51300082",
		"ORDERDATE": "2026-01-01",
		"CURRENCYCODE": "IDR",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"ORDERUNIT": "PC",
				"QTY": 20.0,
				"UNITCOST": 1235678,
				"TAXCODE1": "PPN11",
				"DESCRIPTION": "Item with PPN 11"
			}
		]
	}`)

	bytes, err := svc.TransformPO(context.Background(), raw)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}

	var po model.SAPGrowPOPayload
	_ = json.Unmarshal(bytes, &po)

	if po.PurchaseOrderType != "ZBPI" {
		t.Errorf("expected PO Type ZBPI, got %s", po.PurchaseOrderType)
	}

	item := po.PurchaseOrderItem[0]
	if item.TaxCode != "V0" {
		t.Errorf("expected hardcoded TaxCode V0, got %s", item.TaxCode)
	}
	if len(item.PurOrdPricingElement) != 1 {
		t.Fatalf("expected 1 PurOrdPricingElement (only DRG1, PMP0 removed), got %d", len(item.PurOrdPricingElement))
	}

	drg1 := item.PurOrdPricingElement[0]
	if drg1.ConditionType != "DRG1" || drg1.ConditionRateAmount != 11 || drg1.ConditionRateRatioUnit != "%" {
		t.Errorf("DRG1 mismatch: %+v", drg1)
	}

	if item.NetPriceAmount != 1235678 {
		t.Errorf("expected NetPriceAmount 1235678 from UnitCost, got %f", item.NetPriceAmount)
	}
}

func TestSyncService_TransformPO_Type3_WithDP(t *testing.T) {
	svc := &SyncService{}
	raw := []byte(`{
		"PONUM": "4100000272",
		"VENDOR": "VND-001",
		"ORDERDATE": "2026-01-01",
		"CURRENCYCODE": "USD",
		"DOWNPAYMENTPERCENTAGE": 20.0,
		"DOWNPAYMENTDUEDATE": "2026-11-30",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"ORDERUNIT": "EA",
				"QTY": 10,
				"UNITCOST": 12346
			}
		]
	}`)

	bytes, err := svc.TransformPO(context.Background(), raw)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}

	var po model.SAPGrowPOPayload
	_ = json.Unmarshal(bytes, &po)

	if po.DownPaymentType != "V" {
		t.Errorf("expected DownPaymentType 'V', got %s", po.DownPaymentType)
	}
	if po.DownPaymentPercentageOfTotAmt == nil || *po.DownPaymentPercentageOfTotAmt != 20.0 {
		t.Errorf("expected DownPaymentPercentageOfTotAmt 20.0, got %v", po.DownPaymentPercentageOfTotAmt)
	}
	if po.DownPaymentDueDate != "2026-11-30" {
		t.Errorf("expected DownPaymentDueDate '2026-11-30', got %s", po.DownPaymentDueDate)
	}

	item := po.PurchaseOrderItem[0]
	if item.TaxCode != "V0" {
		t.Errorf("expected TaxCode V0, got %s", item.TaxCode)
	}
	if len(item.PurOrdPricingElement) != 1 || item.PurOrdPricingElement[0].ConditionRateAmount != 0 {
		t.Errorf("expected 1 PurOrdPricingElement with rate 0, got %+v", item.PurOrdPricingElement)
	}
}

func TestSyncService_TransformPO_Type4_Tax_And_DP(t *testing.T) {
	svc := &SyncService{}
	raw := []byte(`{
		"PONUM": "4100001372",
		"VENDOR": "51300082",
		"ORDERDATE": "2026-01-01",
		"CURRENCYCODE": "IDR",
		"DOWNPAYMENTPERCENTAGE": 20.0,
		"DOWNPAYMENTDUEDATE": "2026-11-30",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"ORDERUNIT": "PC",
				"QTY": 20.0,
				"UNITCOST": 1235678,
				"TAXCODE1": "PPN11",
				"DESCRIPTION": "Barang Deskripsi Lengkap Maximo"
			}
		]
	}`)

	bytes, err := svc.TransformPO(context.Background(), raw)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}

	var po model.SAPGrowPOPayload
	_ = json.Unmarshal(bytes, &po)

	// Verifikasi Header DP
	if po.DownPaymentType != "V" {
		t.Errorf("expected DownPaymentType 'V', got %s", po.DownPaymentType)
	}
	if po.DownPaymentPercentageOfTotAmt == nil || *po.DownPaymentPercentageOfTotAmt != 20.0 {
		t.Errorf("expected DownPaymentPercentageOfTotAmt 20.0, got %v", po.DownPaymentPercentageOfTotAmt)
	}
	if po.DownPaymentDueDate != "2026-11-30" {
		t.Errorf("expected DownPaymentDueDate '2026-11-30', got %s", po.DownPaymentDueDate)
	}

	// Verifikasi Item
	item := po.PurchaseOrderItem[0]
	if item.NetPriceAmount != 1235678 {
		t.Errorf("expected NetPriceAmount 1235678 from UnitCost, got %f", item.NetPriceAmount)
	}
	if item.TaxCode != "V0" {
		t.Errorf("expected hardcoded TaxCode V0, got %s", item.TaxCode)
	}

	// Verifikasi Item Tax Pricing Elements (PMP0 di take out)
	if len(item.PurOrdPricingElement) != 1 {
		t.Fatalf("expected 1 PurOrdPricingElement (only DRG1, PMP0 removed), got %d", len(item.PurOrdPricingElement))
	}
	if item.PurOrdPricingElement[0].ConditionType != "DRG1" || item.PurOrdPricingElement[0].ConditionRateAmount != 11 {
		t.Errorf("DRG1 mismatch: %+v", item.PurOrdPricingElement[0])
	}

	// Verifikasi Note & Account Assignment
	if len(item.PurchaseOrderItemNote) != 1 || item.PurchaseOrderItemNote[0].PlainLongText != "Barang Deskripsi Lengkap Maximo" {
		t.Errorf("Note mismatch: %+v", item.PurchaseOrderItemNote)
	}
	if len(item.PurOrdAccountAssignment) != 1 || item.PurOrdAccountAssignment[0].CostCenter != "51101101" {
		t.Errorf("AccountAssignment mismatch: %+v", item.PurOrdAccountAssignment)
	}
}

// TestSyncService_TransformPO_CatatanPO_Requirements menguji ke-8 butir catatan perubahan PO
func TestSyncService_TransformPO_CatatanPO_Requirements(t *testing.T) {
	svc := &SyncService{}
	longDesc := "CLUTCH; TYPE: SELF CONTAINED FREEWHEELS; PART NUMBER: FSO 600-35-GR; MANUFACTURE: STIEBER GERMANY"

	raw := []byte(`{
		"PONUM": "4500005678",
		"VENDOR": "51300082",
		"ORDERDATE": "2026-11-18",
		"CURRENCYCODE": "IDR",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"ORDERUNIT": "EA",
				"QTY": 10,
				"UNITCOST": 16000000,
				"SITEID": "JKT",
				"TAXCODE1": "PPN11",
				"pol_desc_ld": "` + longDesc + `",
				"BPIBUDGETCODE": "51101101"
			},
			{
				"POLINENUM": 2,
				"ITEMNUM": "SP007",
				"ORDERUNIT": "EA",
				"QTY": 5,
				"UNITCOST": 500000,
				"SITEID": "BTNG",
				"TAXCODE1": "",
				"DESCRIPTION": "Short item description only",
				"BUDGETCODE": "20002202"
			}
		]
	}`)

	bytes, err := svc.TransformPO(context.Background(), raw)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}

	jsonStr := string(bytes)

	var po model.SAPGrowPOPayload
	if err := json.Unmarshal(bytes, &po); err != nil {
		t.Fatalf("failed unmarshal PO: %v", err)
	}

	// 1. PurchaseOrderType itu hardcode ZBPI
	if po.PurchaseOrderType != "ZBPI" {
		t.Errorf("Req 1: expected PurchaseOrderType 'ZBPI', got %q", po.PurchaseOrderType)
	}

	// 2. CompanyCode hardcode 1000
	if po.CompanyCode != "1000" {
		t.Errorf("Req 2: expected CompanyCode '1000', got %q", po.CompanyCode)
	}

	// 3. PurchasingOrganization BPI
	if po.PurchasingOrganization != "BPI" {
		t.Errorf("Req 3: expected PurchasingOrganization 'BPI', got %q", po.PurchasingOrganization)
	}

	// 4. di header Language di take out
	var headerMap map[string]interface{}
	if err := json.Unmarshal(bytes, &headerMap); err != nil {
		t.Fatalf("failed unmarshal raw headerMap: %v", err)
	}
	if _, exists := headerMap["Language"]; exists {
		t.Errorf("Req 4: expected Language to be taken out from header, but found in JSON: %s", jsonStr)
	}

	if len(po.PurchaseOrderItem) != 2 {
		t.Fatalf("expected 2 items, got %d", len(po.PurchaseOrderItem))
	}

	item1 := po.PurchaseOrderItem[0]
	item2 := po.PurchaseOrderItem[1]

	// 5. _PurchaseOrderItem.Plant jika JKT 1000 jika BTNG 2000
	if item1.Plant != "1000" {
		t.Errorf("Req 5 (JKT): expected Plant '1000', got %q", item1.Plant)
	}
	if item2.Plant != "2000" {
		t.Errorf("Req 5 (BTNG): expected Plant '2000', got %q", item2.Plant)
	}

	// 6. _PurchaseOrderItem.PurchaseOrderItemText ambil dari pol_desc_ld (maks 40 char),
	// PlainLongText taruh full desc nya
	if len(item1.PurchaseOrderItemText) > 40 {
		t.Errorf("Req 6: PurchaseOrderItemText exceeded 40 chars: len=%d text=%q", len(item1.PurchaseOrderItemText), item1.PurchaseOrderItemText)
	}
	if item1.PurchaseOrderItemText != longDesc[:40] {
		t.Errorf("Req 6: expected truncated text %q, got %q", longDesc[:40], item1.PurchaseOrderItemText)
	}
	if len(item1.PurchaseOrderItemNote) == 0 || item1.PurchaseOrderItemNote[0].PlainLongText != longDesc {
		t.Errorf("Req 6: PlainLongText mismatch, expected %q, got %+v", longDesc, item1.PurchaseOrderItemNote)
	}

	// 7. _PurchaseOrderItem._PurOrdPricingElement di take out PMP0 (hanya DRG1)
	if len(item1.PurOrdPricingElement) != 1 {
		t.Fatalf("Req 7: expected 1 PurOrdPricingElement, got %d", len(item1.PurOrdPricingElement))
	}
	if item1.PurOrdPricingElement[0].ConditionType != "DRG1" || item1.PurOrdPricingElement[0].ConditionRateAmount != 11 {
		t.Errorf("Req 7: expected DRG1 rate 11, got %+v", item1.PurOrdPricingElement[0])
	}

	// 8. di _PurchaseOrderItem._PurOrdAccountAssignment.CostCenter ambil dari BPIBUDGETCODE
	if len(item1.PurOrdAccountAssignment) == 0 || item1.PurOrdAccountAssignment[0].CostCenter != "51101101" {
		t.Errorf("Req 8: expected CostCenter '51101101' from BPIBUDGETCODE, got %+v", item1.PurOrdAccountAssignment)
	}
	if len(item2.PurOrdAccountAssignment) == 0 || item2.PurOrdAccountAssignment[0].CostCenter != "20002202" {
		t.Errorf("Req 8 fallback: expected CostCenter '20002202' from BUDGETCODE, got %+v", item2.PurOrdAccountAssignment)
	}
}

func TestSyncService_TransformPO_TaxCode15PPN_And_Empty(t *testing.T) {
	svc := &SyncService{}
	raw := []byte(`{
		"PONUM": "4500015355",
		"VENDOR": "VND-2785",
		"ORDERDATE": "2026-02-25",
		"CURRENCYCODE": "IDR",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "92-00307",
				"ORDERUNIT": "LS",
				"QTY": 1.0,
				"UNITCOST": 16000000,
				"TAXCODE1": "",
				"DESCRIPTION": "Line 1 Without Tax"
			},
			{
				"POLINENUM": 2,
				"ITEMNUM": "92-00307",
				"ORDERUNIT": "LS",
				"QTY": 1.0,
				"UNITCOST": 16000000,
				"TAXCODE1": "15PPN",
				"DESCRIPTION": "Line 2 With 15PPN"
			},
			{
				"POLINENUM": 3,
				"ITEMNUM": "92-00307",
				"ORDERUNIT": "LS",
				"QTY": 1.0,
				"UNITCOST": 16000000,
				"TAXCODE1": "11PPN",
				"DESCRIPTION": "Line 3 With 11PPN"
			}
		]
	}`)

	bytes, err := svc.TransformPO(context.Background(), raw)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}

	var po model.SAPGrowPOPayload
	_ = json.Unmarshal(bytes, &po)

	if len(po.PurchaseOrderItem) != 3 {
		t.Fatalf("expected 3 items, got %d", len(po.PurchaseOrderItem))
	}

	// Line 1: TaxCode1 kosong -> ConditionRateAmount = 0, TaxCode = "V0"
	item1 := po.PurchaseOrderItem[0]
	if item1.TaxCode != "V0" {
		t.Errorf("expected TaxCode 'V0' for item 1, got %q", item1.TaxCode)
	}
	if len(item1.PurOrdPricingElement) != 1 || item1.PurOrdPricingElement[0].ConditionRateAmount != 0 {
		t.Errorf("expected item 1 ConditionRateAmount 0, got %+v", item1.PurOrdPricingElement)
	}

	// Line 2: TaxCode1 = "15PPN" -> ConditionRateAmount = 15, TaxCode = "V0"
	item2 := po.PurchaseOrderItem[1]
	if item2.TaxCode != "V0" {
		t.Errorf("expected TaxCode 'V0' for item 2, got %q", item2.TaxCode)
	}
	if len(item2.PurOrdPricingElement) != 1 || item2.PurOrdPricingElement[0].ConditionRateAmount != 15 {
		t.Errorf("expected item 2 ConditionRateAmount 15, got %+v", item2.PurOrdPricingElement)
	}

	// Line 3: TaxCode1 = "11PPN" -> ConditionRateAmount = 11, TaxCode = "V0"
	item3 := po.PurchaseOrderItem[2]
	if item3.TaxCode != "V0" {
		t.Errorf("expected TaxCode 'V0' for item 3, got %q", item3.TaxCode)
	}
	if len(item3.PurOrdPricingElement) != 1 || item3.PurOrdPricingElement[0].ConditionRateAmount != 11 {
		t.Errorf("expected item 3 ConditionRateAmount 11, got %+v", item3.PurOrdPricingElement)
	}
}

func TestSyncService_TransformPO_InvalidJSON(t *testing.T) {
	svc := &SyncService{}

	_, err := svc.transformPO(context.Background(), []byte(`{invalid-json`))
	if err == nil {
		t.Errorf("expected error for invalid json, got nil")
	}
}

func TestSyncService_TransformVendor_Structure(t *testing.T) {
	svc := &SyncService{}

	vendorJSON := []byte(`{
		"BPIVENDORGROUP": "01",
		"COMPANY": "VND-UATF",
		"CURRENCYCODE": "USD",
		"NAME": "Vendor UAT Final Testing (2)",
		"ORGID": "BPI"
	}`)

	sapPayloadBytes, err := svc.transformVendor(context.Background(), vendorJSON)
	if err != nil {
		t.Fatalf("unexpected transformVendor error: %v", err)
	}

	var sapBP model.SAPGrowBPPayload
	if err := json.Unmarshal(sapPayloadBytes, &sapBP); err != nil {
		t.Fatalf("failed to unmarshal transformed SAP BP: %v", err)
	}

	if sapBP.BusinessPartner != "VND-UATF" {
		t.Errorf("expected BusinessPartner 'VND-UATF', got %q", sapBP.BusinessPartner)
	}
	if sapBP.BusinessPartnerCategory != "2" {
		t.Errorf("expected BusinessPartnerCategory '2', got %q", sapBP.BusinessPartnerCategory)
	}
	if sapBP.BusinessPartnerGrouping != "Z001" {
		t.Errorf("expected BusinessPartnerGrouping 'Z001', got %q", sapBP.BusinessPartnerGrouping)
	}
	if sapBP.FormOfAddress != "0003" {
		t.Errorf("expected FormOfAddress '0003', got %q", sapBP.FormOfAddress)
	}
	if sapBP.OrganizationBPName1 != "Vendor UAT Final Testing (2)" {
		t.Errorf("expected OrganizationBPName1 'Vendor UAT Final Testing (2)', got %q", sapBP.OrganizationBPName1)
	}
	if sapBP.OrganizationBPName2 != "" {
		t.Errorf("expected OrganizationBPName2 '', got %q", sapBP.OrganizationBPName2)
	}
	if sapBP.BusinessPartnerIsBlocked != false {
		t.Errorf("expected BusinessPartnerIsBlocked false, got %v", sapBP.BusinessPartnerIsBlocked)
	}

	// Roles
	if len(sapBP.ToBusinessPartnerRole) != 2 {
		t.Fatalf("expected 2 roles, got %d", len(sapBP.ToBusinessPartnerRole))
	}
	if sapBP.ToBusinessPartnerRole[0].BusinessPartnerRole != "FLVN00" || sapBP.ToBusinessPartnerRole[1].BusinessPartnerRole != "FLVN01" {
		t.Errorf("expected roles FLVN00 and FLVN01, got %v", sapBP.ToBusinessPartnerRole)
	}

	// Address
	if len(sapBP.ToBusinessPartnerAddress) != 1 {
		t.Fatalf("expected 1 address, got %d", len(sapBP.ToBusinessPartnerAddress))
	}
	if sapBP.ToBusinessPartnerAddress[0].Country != "ID" || sapBP.ToBusinessPartnerAddress[0].Language != "EN" {
		t.Errorf("expected Country ID and Language EN, got %v", sapBP.ToBusinessPartnerAddress[0])
	}

	// Supplier
	if sapBP.ToSupplier == nil {
		t.Fatalf("expected to_Supplier not nil")
	}
	if len(sapBP.ToSupplier.ToSupplierCompany) != 1 {
		t.Fatalf("expected 1 company in to_SupplierCompany, got %d", len(sapBP.ToSupplier.ToSupplierCompany))
	}
	if sapBP.ToSupplier.ToSupplierCompany[0].CompanyCode != "1000" {
		t.Errorf("expected CompanyCode '1000', got %q", sapBP.ToSupplier.ToSupplierCompany[0].CompanyCode)
	}
	if sapBP.ToSupplier.ToSupplierCompany[0].ReconciliationAccount != "211001" {
		t.Errorf("expected ReconAccount '211001', got %q", sapBP.ToSupplier.ToSupplierCompany[0].ReconciliationAccount)
	}
	if sapBP.ToSupplier.ToSupplierCompany[0].PaymentTerms != "Z021" {
		t.Errorf("expected Company PaymentTerms 'Z021', got %q", sapBP.ToSupplier.ToSupplierCompany[0].PaymentTerms)
	}
	if strings.Contains(string(sapPayloadBytes), "to_SupplierWithHoldingTax") {
		t.Errorf("expected to_SupplierWithHoldingTax to be removed from vendor payload, got %s", sapPayloadBytes)
	}

	// Purchasing Org
	if len(sapBP.ToSupplier.ToSupplierPurchasingOrg) != 1 {
		t.Fatalf("expected 1 purchasing org, got %d", len(sapBP.ToSupplier.ToSupplierPurchasingOrg))
	}
	if sapBP.ToSupplier.ToSupplierPurchasingOrg[0].PurchasingOrganization != "BPI" {
		t.Errorf("expected PurchasingOrganization 'BPI', got %q", sapBP.ToSupplier.ToSupplierPurchasingOrg[0].PurchasingOrganization)
	}
	if sapBP.ToSupplier.ToSupplierPurchasingOrg[0].PurchaseOrderCurrency != "USD" {
		t.Errorf("expected PurchaseOrderCurrency 'USD', got %q", sapBP.ToSupplier.ToSupplierPurchasingOrg[0].PurchaseOrderCurrency)
	}
	if sapBP.ToSupplier.ToSupplierPurchasingOrg[0].PaymentTerms != "Z021" {
		t.Errorf("expected PurchasingOrg PaymentTerms 'Z021', got %q", sapBP.ToSupplier.ToSupplierPurchasingOrg[0].PaymentTerms)
	}
}

func TestSyncService_RefreshVendorPayloadOnPush(t *testing.T) {
	svc := &SyncService{}
	stale := json.RawMessage(`{"BusinessPartner":"VND-0035","to_Supplier":{"to_SupplierCompany":[{"CompanyCode":"1000","ReconciliationAccount":"21100000","PaymentTerms":"Z030","to_SupplierWithHoldingTax":[{"WithholdingTaxType":"15","IsWithholdingTaxSubject":true}]}],"to_SupplierPurchasingOrg":[{"PurchasingOrganization":"BPI","PurchaseOrderCurrency":"USD","PaymentTerms":"Z030"}]}}`)

	refreshed, changed := svc.refreshVendorPayloadOnPush(context.Background(), stale)
	if !changed {
		t.Fatal("expected stale vendor payload to be refreshed")
	}
	if strings.Contains(string(refreshed), "to_SupplierWithHoldingTax") {
		t.Fatalf("expected to_SupplierWithHoldingTax to be stripped, got %s", refreshed)
	}
	var bp model.SAPGrowBPPayload
	if err := json.Unmarshal(refreshed, &bp); err != nil {
		t.Fatal(err)
	}
	if bp.ToSupplier.ToSupplierCompany[0].PaymentTerms != "Z021" {
		t.Errorf("expected Company PaymentTerms 'Z021', got %q", bp.ToSupplier.ToSupplierCompany[0].PaymentTerms)
	}
	if bp.ToSupplier.ToSupplierPurchasingOrg[0].PaymentTerms != "Z021" {
		t.Errorf("expected PurchasingOrg PaymentTerms 'Z021', got %q", bp.ToSupplier.ToSupplierPurchasingOrg[0].PaymentTerms)
	}
}

func TestSyncService_TransformVendor_NameSplit(t *testing.T) {
	svc := &SyncService{}

	// Single long word of 90 characters
	longName := "1234567890123456789012345678901234567890ABCDEFGHIJ1234567890123456789012345678901234567890EXTRA"
	vendorJSON := []byte(`{
		"BPIVENDORGROUP": "01",
		"COMPANY": "VND-LONG",
		"CURRENCYCODE": "IDR",
		"NAME": "` + longName + `",
		"ORGID": "BPI"
	}`)

	sapPayloadBytes, err := svc.transformVendor(context.Background(), vendorJSON)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	var sapBP model.SAPGrowBPPayload
	_ = json.Unmarshal(sapPayloadBytes, &sapBP)

	if len([]rune(sapBP.OrganizationBPName1)) != 40 {
		t.Errorf("expected Name1 len 40, got %d (%q)", len([]rune(sapBP.OrganizationBPName1)), sapBP.OrganizationBPName1)
	}
	if len([]rune(sapBP.OrganizationBPName2)) != 40 {
		t.Errorf("expected Name2 len 40, got %d (%q)", len([]rune(sapBP.OrganizationBPName2)), sapBP.OrganizationBPName2)
	}
	if sapBP.OrganizationBPName3 != "1234567890EXTRA" {
		t.Errorf("expected Name3 '1234567890EXTRA', got %q", sapBP.OrganizationBPName3)
	}
	if sapBP.OrganizationBPName4 != "" {
		t.Errorf("expected Name4 '', got %q", sapBP.OrganizationBPName4)
	}
}

func TestSyncService_TransformVendor_WordWrap(t *testing.T) {
	name := "Vendor masi teesting Berhasil ga yakk tapi gw juga ga tau ini bakal sukses atp engga bro, jadinya gas dahhh testing-testing teros ampe berhasil semua"
	n1, n2, n3, n4 := splitBPName(name)

	for idx, part := range []string{n1, n2, n3, n4} {
		if len([]rune(part)) > 40 {
			t.Errorf("slot %d exceeds 40 chars: %d (%q)", idx+1, len([]rune(part)), part)
		}
	}

	// Verify words are kept whole
	if strings.HasSuffix(n1, "ta") || strings.HasPrefix(n2, "pi ") {
		t.Errorf("word 'tapi' was cut across lines: n1=%q, n2=%q", n1, n2)
	}
	if strings.HasSuffix(n2, "e") || strings.HasPrefix(n3, "ngga") {
		t.Errorf("word 'engga' was cut across lines: n2=%q, n3=%q", n2, n3)
	}
	if strings.HasSuffix(n3, "testing-test") || strings.HasPrefix(n4, "ing") {
		t.Errorf("word 'testing-testing' was cut across lines: n3=%q, n4=%q", n3, n4)
	}
}

func TestSyncService_TransformGRN_Receipt(t *testing.T) {
	svc := &SyncService{}

	receiptJSON := []byte(`{
		"BPIGRNUMBER": "2026/GRN-03581",
		"PACKINGSLIPNUM": "3215/TSL/09/26",
		"ISSUETYPE": "RECEIPT",
		"PONUM": "4500016528",
		"ACTUALDATE": "2026-10-29",
		"STATUS": "COMP",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"QTY": 5.0,
				"PONUM": "4100001372"
			}
		]
	}`)

	sapPayloadBytes, err := svc.transformGRN(context.Background(), receiptJSON)
	if err != nil {
		t.Fatalf("unexpected transformGRN error: %v", err)
	}

	var sapMatDoc model.SAPGrowMaterialDocumentPayload
	if err := json.Unmarshal(sapPayloadBytes, &sapMatDoc); err != nil {
		t.Fatalf("failed to unmarshal transformed SAP Material Document: %v", err)
	}

	if sapMatDoc.MaterialDocumentHeaderText != "2026/GRN-03581" {
		t.Errorf("expected MaterialDocumentHeaderText '2026/GRN-03581', got %q", sapMatDoc.MaterialDocumentHeaderText)
	}
	if sapMatDoc.ReferenceDocument != "3215/TSL/09/26" {
		t.Errorf("expected ReferenceDocument '3215/TSL/09/26', got %q", sapMatDoc.ReferenceDocument)
	}
	if sapMatDoc.GoodsMovementCode != "01" {
		t.Errorf("expected GoodsMovementCode '01', got %q", sapMatDoc.GoodsMovementCode)
	}
	if sapMatDoc.VersionForPrintingSlip != "3" {
		t.Errorf("expected VersionForPrintingSlip '3', got %q", sapMatDoc.VersionForPrintingSlip)
	}
	if len(sapMatDoc.ToMaterialDocumentItem) != 1 {
		t.Fatalf("expected 1 item, got %d", len(sapMatDoc.ToMaterialDocumentItem))
	}

	it := sapMatDoc.ToMaterialDocumentItem[0]
	if it.Material != "SP006" {
		t.Errorf("expected Material 'SP006', got %q", it.Material)
	}
	if it.Plant != "5110" {
		t.Errorf("expected Plant '5110', got %q", it.Plant)
	}
	if it.GoodsMovementType != "101" {
		t.Errorf("expected GoodsMovementType '101', got %q", it.GoodsMovementType)
	}
	if it.PurchaseOrder != "4100001372" {
		t.Errorf("expected PurchaseOrder '4100001372', got %q", it.PurchaseOrder)
	}
	if it.PurchaseOrderItem != "1" {
		t.Errorf("expected PurchaseOrderItem '1', got %q", it.PurchaseOrderItem)
	}
	if it.GoodsMovementRefDocType != "B" {
		t.Errorf("expected GoodsMovementRefDocType 'B', got %q", it.GoodsMovementRefDocType)
	}
	if it.QuantityInEntryUnit != "5" {
		t.Errorf("expected QuantityInEntryUnit '5', got %q", it.QuantityInEntryUnit)
	}
}

func TestSyncService_TransformGRN_Return(t *testing.T) {
	svc := &SyncService{}

	returnJSON := []byte(`{
		"BPIGRNUMBER": "2026/GRN-03102",
		"PACKINGSLIPNUM": "3215/TSL/09/26 BOH not recorded",
		"ISSUETYPE": "RETURN",
		"PONUM": "4100001372",
		"ACTUALDATE": "2026-10-29",
		"RECEIPTREF": "48045",
		"REF_BPIGRNUMBER": "2026/GRN-03102",
		"STATUS": "COMP",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"QTY": -1.0,
				"RECEIPTREF": "48045"
			}
		]
	}`)

	sapPayloadBytes, err := svc.transformGRN(context.Background(), returnJSON)
	if err != nil {
		t.Fatalf("unexpected transformGRN error: %v", err)
	}

	var sapMatDoc model.SAPGrowMaterialDocumentPayload
	if err := json.Unmarshal(sapPayloadBytes, &sapMatDoc); err != nil {
		t.Fatalf("failed to unmarshal transformed SAP Material Document: %v", err)
	}

	if sapMatDoc.GoodsMovementCode != "01" {
		t.Errorf("expected GoodsMovementCode '01', got %q", sapMatDoc.GoodsMovementCode)
	}
	if len(sapMatDoc.ToMaterialDocumentItem) != 1 {
		t.Fatalf("expected 1 item, got %d", len(sapMatDoc.ToMaterialDocumentItem))
	}

	it := sapMatDoc.ToMaterialDocumentItem[0]
	if it.GoodsMovementType != "122" {
		t.Errorf("expected GoodsMovementType '122', got %q", it.GoodsMovementType)
	}
	if it.GoodsMovementReasonCode != "1" {
		t.Errorf("expected GoodsMovementReasonCode '1', got %q", it.GoodsMovementReasonCode)
	}
	// Verify Qty is positive 1 despite -1 in Maximo
	if it.QuantityInEntryUnit != "1" {
		t.Errorf("expected QuantityInEntryUnit '1', got %q", it.QuantityInEntryUnit)
	}
	if it.MaterialDocumentItemText != "Goods Receipt from Maximo" {
		t.Errorf("expected MaterialDocumentItemText 'Goods Receipt from Maximo', got %q", it.MaterialDocumentItemText)
	}
}

func TestSyncService_TransformGRN_ServiceReceipt_Image7(t *testing.T) {
	svc := &SyncService{}

	// Sesuai data live axservicereceipt di Gambar 6 & Gambar 7
	serviceReceiptJSON := []byte(`{
		"BPIGRNUMBER": "3090/2024",
		"PACKINGSLIPNUM": "3090/2024",
		"ISSUETYPE": "RECEIPT",
		"PONUM": "4500009360",
		"ACTUALDATE": "2024-03-07",
		"STATUS": "COMP",
		"SITEID": "BTNG",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "92-00084",
				"QTY": 3900000.0,
				"RECEIPTREF": "3217",
				"MATRECTRANSID": 3302,
				"PONUM": "4500009360",
				"SITEID": "BTNG"
			}
		]
	}`)

	sapPayloadBytes, err := svc.transformGRN(context.Background(), serviceReceiptJSON)
	if err != nil {
		t.Fatalf("unexpected transformGRN error: %v", err)
	}

	var sapMatDoc model.SAPGrowMaterialDocumentPayload
	if err := json.Unmarshal(sapPayloadBytes, &sapMatDoc); err != nil {
		t.Fatalf("failed to unmarshal transformed SAP Material Document: %v", err)
	}

	if sapMatDoc.MaterialDocumentHeaderText != "3090/2024" {
		t.Errorf("expected MaterialDocumentHeaderText '3090/2024', got %q", sapMatDoc.MaterialDocumentHeaderText)
	}
	if sapMatDoc.ReferenceDocument != "3090/2024" {
		t.Errorf("expected ReferenceDocument '3090/2024' (samain sama grnnumber), got %q", sapMatDoc.ReferenceDocument)
	}
	if len(sapMatDoc.ToMaterialDocumentItem) != 1 {
		t.Fatalf("expected 1 line item, got %d", len(sapMatDoc.ToMaterialDocumentItem))
	}

	it := sapMatDoc.ToMaterialDocumentItem[0]
	if it.PurchaseOrder != "450009360" { // Konversi prefix 45: 4500009360 -> 450009360
		t.Errorf("expected PurchaseOrder '450009360', got %q", it.PurchaseOrder)
	}
	if it.PurchaseOrderItem != "1" {
		t.Errorf("expected PurchaseOrderItem '1', got %q", it.PurchaseOrderItem)
	}
	if it.Material != "92-00084" {
		t.Errorf("expected Material '92-00084', got %q", it.Material)
	}
	if it.GoodsMovementType != "101" {
		t.Errorf("expected GoodsMovementType '101', got %q", it.GoodsMovementType)
	}
	if it.QuantityInEntryUnit != "3900000" {
		t.Errorf("expected QuantityInEntryUnit '3900000', got %q", it.QuantityInEntryUnit)
	}
	if it.Plant != "2000" { // BTNG -> 2000
		t.Errorf("expected Plant '2000', got %q", it.Plant)
	}
}

func TestSyncService_TransformGRN_VoidReturn(t *testing.T) {
	svc := &SyncService{}

	voidJSON := []byte(`{
		"BPIGRNUMBER": "2026/GRN-03102",
		"ISSUETYPE": "VOIDRETURN",
		"ACTUALDATE": "2026-10-29",
		"RECEIPTREF": "48045",
		"REF_BPIGRNUMBER": "2026/GRN-03102"
	}`)

	sapPayloadBytes, err := svc.transformGRN(context.Background(), voidJSON)
	if err != nil {
		t.Fatalf("unexpected transformGRN error: %v", err)
	}

	var cancelParam model.SAPCancelMaterialDocPayload
	if err := json.Unmarshal(sapPayloadBytes, &cancelParam); err != nil {
		t.Fatalf("failed to unmarshal cancel payload: %v", err)
	}

	if cancelParam.MaterialDocumentYear != "2026" {
		t.Errorf("expected MaterialDocumentYear '2026', got %q", cancelParam.MaterialDocumentYear)
	}
}

func TestSyncService_TransformPO_DPPercentAndDPReqDate(t *testing.T) {
	svc := &SyncService{}
	poJSON := []byte(`{
		"PONUM": "4500012345",
		"VENDOR": "VND-1000",
		"CURRENCYCODE": "IDR",
		"SITEID": "JKT",
		"dppercent": 20.0,
		"dpreqdate": "2026-12-02 00:00:00.000",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"ORDERQTY": 2,
				"UNITCOST": 100000,
				"ORDERUNIT": "PC",
				"BPIBUDGETCODE": "51101101"
			}
		]
	}`)

	out, err := svc.TransformPO(context.Background(), poJSON)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}
	var parsed model.SAPGrowPOPayload
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if parsed.DownPaymentType != "V" {
		t.Errorf("expected DownPaymentType 'V', got %q", parsed.DownPaymentType)
	}
	if parsed.DownPaymentPercentageOfTotAmt == nil || *parsed.DownPaymentPercentageOfTotAmt != 20 {
		t.Errorf("expected DownPaymentPercentageOfTotAmt 20, got %v", parsed.DownPaymentPercentageOfTotAmt)
	}
	if parsed.DownPaymentDueDate != "2026-12-02" {
		t.Errorf("expected DownPaymentDueDate '2026-12-02', got %q", parsed.DownPaymentDueDate)
	}
}

func TestSyncService_TransformGRN_ReceiptRefNum_ReturnAndCancelStatuses(t *testing.T) {
	svc := &SyncService{}

	// 1. Status CANCEL GR / CANCEL / CAN / VOIDRECEIPT dengan RECEIPTREFNUM 10-digit SAP MatDoc
	for _, tc := range []struct {
		name      string
		issueType string
		status    string
	}{
		{name: "Status CANCEL GR", issueType: "RECEIPT", status: "CANCEL GR"},
		{name: "Status VOIDRECEIPT", issueType: "RECEIPT", status: "VOIDRECEIPT"},
		{name: "Status CANCEL", issueType: "RECEIPT", status: "CANCEL"},
		{name: "Status CAN", issueType: "RECEIPT", status: "CAN"},
		{name: "IssueType CANCEL GR", issueType: "CANCEL GR", status: "COMP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := []byte(`{
				"BPIGRNUMBER": "GRN-001",
				"ISSUETYPE": "` + tc.issueType + `",
				"STATUS": "` + tc.status + `",
				"ACTUALDATE": "2026-12-02",
				"receiptrefnum": "5000001234"
			}`)
			out, err := svc.transformGRN(context.Background(), raw)
			if err != nil {
				t.Fatalf("transformGRN failed: %v", err)
			}
			var cancel model.SAPCancelMaterialDocPayload
			if err := json.Unmarshal(out, &cancel); err != nil {
				t.Fatalf("unmarshal failed: %v", err)
			}
			if cancel.MaterialDocument != "5000001234" {
				t.Errorf("expected MaterialDocument '5000001234', got %q", cancel.MaterialDocument)
			}
			if cancel.MaterialDocumentYear != "2026" {
				t.Errorf("expected MaterialDocumentYear '2026', got %q", cancel.MaterialDocumentYear)
			}
		})
	}

	// 2. Status RETURN (walau ISSUETYPE RECEIPT) tetap menghasilkan Movement 122 dengan InvtryMgmtReferenceDocument dari receiptrefnum
	rawReturnByStatus := []byte(`{
		"BPIGRNUMBER": "GRN-RET-001",
		"ISSUETYPE": "RECEIPT",
		"STATUS": "RETURN",
		"PONUM": "4500016528",
		"ACTUALDATE": "2026-12-02",
		"RECEIPTREFNUM": "5000005678",
		"LINES": [{"POLINENUM": 1, "ITEMNUM": "SP006", "QTY": -2, "SITEID": "JKT"}]
	}`)
	outRet, err := svc.transformGRN(context.Background(), rawReturnByStatus)
	if err != nil {
		t.Fatalf("transformGRN return failed: %v", err)
	}
	var matDoc model.SAPGrowMaterialDocumentPayload
	if err := json.Unmarshal(outRet, &matDoc); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if len(matDoc.ToMaterialDocumentItem) != 1 {
		t.Fatalf("expected 1 item, got %d", len(matDoc.ToMaterialDocumentItem))
	}
	if matDoc.ToMaterialDocumentItem[0].GoodsMovementType != "122" {
		t.Errorf("expected GoodsMovementType '122', got %q", matDoc.ToMaterialDocumentItem[0].GoodsMovementType)
	}
	if matDoc.ToMaterialDocumentItem[0].InvtryMgmtReferenceDocument != "5000005678" {
		t.Errorf("expected InvtryMgmtReferenceDocument '5000005678', got %q", matDoc.ToMaterialDocumentItem[0].InvtryMgmtReferenceDocument)
	}
}

func TestSyncService_TransformItem(t *testing.T) {
	os.Setenv("SAP_PRODUCT_PLANTS", "1000,2000")
	defer os.Unsetenv("SAP_PRODUCT_PLANTS")

	svc := &SyncService{}

	itemJSON := []byte(`{
		"ITEMNUM": "DANDRUFFAH",
		"ITEMGROUPID": "IN-01",
		"ITEMTYPE": "ITEM",
		"STOCKTYPE": "STOCK",
		"ISSUEUNIT": "PC",
		"ORDERUNIT": "BAG",
		"DESCRIPTION": "DANDRUFFFFF"
	}`)

	sapBytes, err := svc.transformItem(context.Background(), itemJSON)
	if err != nil {
		t.Fatalf("unexpected transformItem error: %v", err)
	}

	var product model.SAPProductPayload
	if err := json.Unmarshal(sapBytes, &product); err != nil {
		t.Fatalf("failed to unmarshal SAP product payload: %v", err)
	}

	if product.Product != "DANDRUFFAH" {
		t.Errorf("expected Product 'DANDRUFFAH', got %q", product.Product)
	}
	if product.ProductType != "ZITM" {
		t.Errorf("expected ProductType 'ZITM', got %q", product.ProductType)
	}
	if product.ProductOldID != "3000" {
		t.Errorf("expected ProductOldID '3000', got %q", product.ProductOldID)
	}
	if product.ProductGroup != "STOCK" {
		t.Errorf("expected ProductGroup 'STOCK', got %q", product.ProductGroup)
	}
	if product.BaseUnit != "PC" {
		t.Errorf("expected BaseUnit 'PC', got %q", product.BaseUnit)
	}
	if product.PurchaseOrderQuantityUnit != "BAG" {
		t.Errorf("expected PurchaseOrderQuantityUnit 'BAG', got %q", product.PurchaseOrderQuantityUnit)
	}

	// Descriptions (Language hardcode EN)
	if len(product.ToDescription.Results) != 1 {
		t.Fatalf("expected 1 description, got %d", len(product.ToDescription.Results))
	}
	if product.ToDescription.Results[0].Language != "EN" {
		t.Errorf("expected Language 'EN', got %q", product.ToDescription.Results[0].Language)
	}
	if product.ToDescription.Results[0].ProductDescription != "DANDRUFFFFF" {
		t.Errorf("expected ProductDescription 'DANDRUFFFFF', got %q", product.ToDescription.Results[0].ProductDescription)
	}

	// Plants (configured 1000 and 2000, PurchasingGroup hardcode 001)
	if len(product.ToPlant.Results) != 2 {
		t.Fatalf("expected 2 plants, got %d", len(product.ToPlant.Results))
	}
	if product.ToPlant.Results[0].Plant != "1000" || product.ToPlant.Results[1].Plant != "2000" {
		t.Errorf("expected Plants 1000 and 2000, got %v and %v", product.ToPlant.Results[0].Plant, product.ToPlant.Results[1].Plant)
	}
	if product.ToPlant.Results[0].PurchasingGroup != "001" || product.ToPlant.Results[1].PurchasingGroup != "001" {
		t.Errorf("expected PurchasingGroup '001', got %v and %v", product.ToPlant.Results[0].PurchasingGroup, product.ToPlant.Results[1].PurchasingGroup)
	}

	// Valuation (configured 1000 and 2000 with Procedure V)
	if len(product.ToValuation.Results) != 2 {
		t.Fatalf("expected 2 valuations, got %d", len(product.ToValuation.Results))
	}
	if product.ToValuation.Results[0].ValuationArea != "1000" || product.ToValuation.Results[1].ValuationArea != "2000" {
		t.Errorf("expected ValuationAreas 1000 and 2000, got %v and %v", product.ToValuation.Results[0].ValuationArea, product.ToValuation.Results[1].ValuationArea)
	}
	if product.ToValuation.Results[0].InventoryValuationProcedure != "V" {
		t.Errorf("expected Procedure 'V', got %q", product.ToValuation.Results[0].InventoryValuationProcedure)
	}

	// Units of measure (when ORDERUNIT != ISSUEUNIT)
	if product.ToProductUnitsOfMeasure == nil || len(product.ToProductUnitsOfMeasure.Results) != 1 {
		t.Fatalf("expected 1 UOM, got %v", product.ToProductUnitsOfMeasure)
	}
	uom := product.ToProductUnitsOfMeasure.Results[0]
	if uom.AlternativeUnit != "BAG" || uom.BaseUnit != "PC" {
		t.Errorf("expected AlternativeUnit BAG and BaseUnit PC, got %s and %s", uom.AlternativeUnit, uom.BaseUnit)
	}
	if uom.QuantityNumerator != "1" || uom.QuantityDenominator != "1" {
		t.Errorf("expected 1:1 ratio, got %s:%s", uom.QuantityNumerator, uom.QuantityDenominator)
	}

	// Test case: when ORDERUNIT == ISSUEUNIT, to_ProductUnitsOfMeasure dikosongkan dan PurchaseOrderQuantityUnit = BLANK ("")
	sameUOMJSON := []byte(`{
		"ITEMNUM": "ITEM-SAME-UOM",
		"ISSUEUNIT": "PC",
		"ORDERUNIT": "PC"
	}`)
	sameBytes, err := svc.transformItem(context.Background(), sameUOMJSON)
	if err != nil {
		t.Fatalf("unexpected transformItem error: %v", err)
	}
	var sameProduct model.SAPProductPayload
	if err := json.Unmarshal(sameBytes, &sameProduct); err != nil {
		t.Fatalf("failed unmarshal: %v", err)
	}
	if sameProduct.ToProductUnitsOfMeasure != nil {
		t.Errorf("expected to_ProductUnitsOfMeasure to be nil when units match, got %+v", sameProduct.ToProductUnitsOfMeasure)
	}
	if sameProduct.PurchaseOrderQuantityUnit != "" {
		t.Errorf("expected empty PurchaseOrderQuantityUnit (BLANK) when units match, got %q", sameProduct.PurchaseOrderQuantityUnit)
	}
}

func TestSyncService_ValidatePOChange_Calculation(t *testing.T) {
	calc := func(items []model.SAPMatDocItemSummary) (bool, float64) {
		var sum101, sum102, sum122 float64
		for _, it := range items {
			switch strings.TrimSpace(it.GoodsMovementType) {
			case "101":
				sum101 += it.QuantityInEntryUnit
			case "102":
				sum102 += it.QuantityInEntryUnit
			case "122":
				sum122 += it.QuantityInEntryUnit
			}
		}
		hasil := sum101 - sum102 - sum122
		return hasil <= 0, hasil
	}

	// Case 1: Active GRN exists (101: 10 items) -> Cannot change (hasil = 10 > 0)
	case1 := []model.SAPMatDocItemSummary{
		{GoodsMovementType: "101", QuantityInEntryUnit: 10},
	}
	canChange, hasil := calc(case1)
	if canChange || hasil != 10 {
		t.Errorf("Case 1 expected canChange=false, hasil=10, got canChange=%v, hasil=%f", canChange, hasil)
	}

	// Case 2: GRN exists but canceled with 102 (101: 10, 102: 10) -> Can change (hasil = 0)
	case2 := []model.SAPMatDocItemSummary{
		{GoodsMovementType: "101", QuantityInEntryUnit: 10},
		{GoodsMovementType: "102", QuantityInEntryUnit: 10},
	}
	canChange, hasil = calc(case2)
	if !canChange || hasil != 0 {
		t.Errorf("Case 2 expected canChange=true, hasil=0, got canChange=%v, hasil=%f", canChange, hasil)
	}

	// Case 3: GRN exists but returned with 122 (101: 10, 122: 10) -> Can change (hasil = 0)
	case3 := []model.SAPMatDocItemSummary{
		{GoodsMovementType: "101", QuantityInEntryUnit: 10},
		{GoodsMovementType: "122", QuantityInEntryUnit: 10},
	}
	canChange, hasil = calc(case3)
	if !canChange || hasil != 0 {
		t.Errorf("Case 3 expected canChange=true, hasil=0, got canChange=%v, hasil=%f", canChange, hasil)
	}

	// Case 4: Partial return (101: 10, 122: 4) -> Cannot change (hasil = 6 > 0)
	case4 := []model.SAPMatDocItemSummary{
		{GoodsMovementType: "101", QuantityInEntryUnit: 10},
		{GoodsMovementType: "122", QuantityInEntryUnit: 4},
	}
	canChange, hasil = calc(case4)
	if canChange || hasil != 6 {
		t.Errorf("Case 4 expected canChange=false, hasil=6, got canChange=%v, hasil=%f", canChange, hasil)
	}
}

func TestSyncService_ConvertMaximoPOToSAP(t *testing.T) {
	testCases := []struct {
		input    string
		expected string
	}{
		{"4500005678", "450005678"},
		{"4500016528", "450016528"},
		{"4700000012-23", "470012023"},
		{"4700000123-1", "470123001"},
		{"4700000012", "470012"},
		{"4100001372", "4100001372"},
		{"4100001372-99", "4100001372-99"},
		{"", ""},
	}

	for _, tc := range testCases {
		got := ConvertMaximoPOToSAP(tc.input)
		if got != tc.expected {
			t.Errorf("ConvertMaximoPOToSAP(%q) = %q; expected %q", tc.input, got, tc.expected)
		}
	}
}

func TestSyncService_ItemMaster_AmpersandToN(t *testing.T) {
	svc := &SyncService{}
	raw := []byte(`{
		"ITEMNUM": "SP&001-TURBINE",
		"DESCRIPTION": "Turbine spare part & filter with extended technical description for testing length limit",
		"ITEMTYPE": "ITEM",
		"STOCKTYPE": "Stock",
		"ISSUEUNIT": "PCS",
		"ORDERUNIT": "BOX"
	}`)

	payloadBytes, err := svc.transformItem(context.Background(), raw)
	if err != nil {
		t.Fatalf("transformItem error: %v", err)
	}

	var prod model.SAPProductPayload
	if err := json.Unmarshal(payloadBytes, &prod); err != nil {
		t.Fatalf("failed to unmarshal SAPProductPayload: %v", err)
	}

	// Verify '&' converted to 'N'
	if prod.Product != "SPN001-TURBINE" {
		t.Errorf("expected Product 'SPN001-TURBINE', got %q", prod.Product)
	}
	if strings.Contains(prod.Product, "&") {
		t.Errorf("Product code must not contain '&', got %q", prod.Product)
	}

	// Verify PurchaseOrderQuantityUnit di Header ada dan bernilai "BOX"
	if prod.PurchaseOrderQuantityUnit != "BOX" {
		t.Errorf("expected PurchaseOrderQuantityUnit 'BOX', got %q", prod.PurchaseOrderQuantityUnit)
	}

	// Verify Description terpotong maksimal 40 karakter sesuai batasan SAP S/4HANA MAKTX
	if len(prod.ToDescription.Results) == 0 {
		t.Fatalf("expected description in to_Description.results")
	}
	descLen := len([]rune(prod.ToDescription.Results[0].ProductDescription))
	if descLen > 40 {
		t.Errorf("expected ProductDescription length <= 40, got %d (%q)", descLen, prod.ToDescription.Results[0].ProductDescription)
	}

	// Verify to_ProductUnitsOfMeasure (Alternative Unit)
	if prod.ToProductUnitsOfMeasure == nil || len(prod.ToProductUnitsOfMeasure.Results) != 1 {
		t.Fatalf("expected 1 AlternativeUnit entry in to_ProductUnitsOfMeasure, got %+v", prod.ToProductUnitsOfMeasure)
	}
	uom := prod.ToProductUnitsOfMeasure.Results[0]
	if uom.AlternativeUnit != "BOX" || uom.BaseUnit != "PCS" || uom.QuantityNumerator != "1" || uom.QuantityDenominator != "1" {
		t.Errorf("unexpected to_ProductUnitsOfMeasure content: %+v", uom)
	}

	// Verify Plants (Default 1000, 2000 & PurchasingGroup 001)
	if len(prod.ToPlant.Results) != 2 || prod.ToPlant.Results[0].Plant != "1000" || prod.ToPlant.Results[1].Plant != "2000" {
		t.Errorf("expected plants [1000, 2000], got %+v", prod.ToPlant.Results)
	}
	if prod.ToPlant.Results[0].PurchasingGroup != "001" || prod.ToPlant.Results[1].PurchasingGroup != "001" {
		t.Errorf("expected PurchasingGroup '001', got %+v", prod.ToPlant.Results)
	}

	// Verify Valuations (Default 1000, 2000)
	if len(prod.ToValuation.Results) != 2 || prod.ToValuation.Results[0].ValuationArea != "1000" || prod.ToValuation.Results[1].ValuationArea != "2000" {
		t.Errorf("expected valuation areas [1000, 2000], got %+v", prod.ToValuation.Results)
	}
}

func TestSyncService_ItemMaster_SameUnit_PurchaseOrderQuantityUnit(t *testing.T) {
	svc := &SyncService{}
	raw := []byte(`{
		"ITEMNUM": "SP003",
		"DESCRIPTION": "Standard Single Unit Item",
		"ISSUEUNIT": "EA",
		"ORDERUNIT": "EA"
	}`)

	payloadBytes, err := svc.transformItem(context.Background(), raw)
	if err != nil {
		t.Fatalf("transformItem error: %v", err)
	}

	var prod model.SAPProductPayload
	if err := json.Unmarshal(payloadBytes, &prod); err != nil {
		t.Fatalf("failed to unmarshal SAPProductPayload: %v", err)
	}

	// Header PurchaseOrderQuantityUnit wajib bernilai "" (BLANK) saat unit sama
	if prod.PurchaseOrderQuantityUnit != "" {
		t.Errorf("expected empty PurchaseOrderQuantityUnit (BLANK), got %q", prod.PurchaseOrderQuantityUnit)
	}

	// to_ProductUnitsOfMeasure dikosongkan (nil) saat unit sama untuk mencegah error M3/332
	if prod.ToProductUnitsOfMeasure != nil {
		t.Errorf("expected to_ProductUnitsOfMeasure to be nil when units match, got %+v", prod.ToProductUnitsOfMeasure)
	}

	// Verify Language tetap ada dan bernilai "EN"
	if len(prod.ToDescription.Results) == 0 || prod.ToDescription.Results[0].Language != "EN" {
		t.Errorf("expected Language 'EN', got %+v", prod.ToDescription.Results)
	}

	// JSON payload harus memuat "Language": "EN" dan "PurchaseOrderQuantityUnit": "" serta tidak memuat "to_ProductUnitsOfMeasure"
	jsonStr := string(payloadBytes)
	if !strings.Contains(jsonStr, `"Language":"EN"`) && !strings.Contains(jsonStr, `"Language": "EN"`) {
		t.Errorf("expected 'Language: EN' in payload, got: %s", jsonStr)
	}
	if !strings.Contains(jsonStr, `"PurchaseOrderQuantityUnit":""`) && !strings.Contains(jsonStr, `"PurchaseOrderQuantityUnit": ""`) {
		t.Errorf("expected 'PurchaseOrderQuantityUnit: \"\"' in payload, got: %s", jsonStr)
	}
	if strings.Contains(jsonStr, `"to_ProductUnitsOfMeasure"`) {
		t.Errorf("expected 'to_ProductUnitsOfMeasure' to be omitted when units match, got: %s", jsonStr)
	}

	// Verify A_ProductProcurement payload generation for matching units
	procPayload := model.SAPProductProcurementPayload{
		Product:                   prod.Product,
		PurchaseOrderQuantityUnit: prod.PurchaseOrderQuantityUnit, // ""
		VarblPurOrdUnitStatus:     "1",
	}
	procBytes, err := json.Marshal(procPayload)
	if err != nil {
		t.Fatalf("failed to marshal procurement payload: %v", err)
	}
	procStr := string(procBytes)
	if !strings.Contains(procStr, `"PurchaseOrderQuantityUnit":""`) && !strings.Contains(procStr, `"PurchaseOrderQuantityUnit": ""`) {
		t.Errorf("expected blank PurchaseOrderQuantityUnit in procurement payload, got: %s", procStr)
	}
	if !strings.Contains(procStr, `"VarblPurOrdUnitStatus":"1"`) && !strings.Contains(procStr, `"VarblPurOrdUnitStatus": "1"`) {
		t.Errorf("expected VarblPurOrdUnitStatus '1' in procurement payload, got: %s", procStr)
	}
}

func TestSyncService_ProductProcurement_DifferentUnits_Payload(t *testing.T) {
	procPayload := model.SAPProductProcurementPayload{
		Product:                   "SP003",
		PurchaseOrderQuantityUnit: "EA",
		VarblPurOrdUnitStatus:     "1",
	}
	procBytes, err := json.Marshal(procPayload)
	if err != nil {
		t.Fatalf("failed to marshal procurement payload: %v", err)
	}
	procStr := string(procBytes)
	if !strings.Contains(procStr, `"PurchaseOrderQuantityUnit":"EA"`) && !strings.Contains(procStr, `"PurchaseOrderQuantityUnit": "EA"`) {
		t.Errorf("expected 'PurchaseOrderQuantityUnit: EA' in procurement payload, got: %s", procStr)
	}
	if !strings.Contains(procStr, `"VarblPurOrdUnitStatus":"1"`) && !strings.Contains(procStr, `"VarblPurOrdUnitStatus": "1"`) {
		t.Errorf("expected VarblPurOrdUnitStatus '1' in procurement payload, got: %s", procStr)
	}
}

func TestSyncService_GRN_DatesAndSiteID(t *testing.T) {
	svc := &SyncService{}
	raw := []byte(`{
		"BPIGRNUMBER": "2026/GRN-09999",
		"PACKINGSLIPNUM": "DO-999",
		"ISSUETYPE": "RECEIPT",
		"PONUM": "4500005678",
		"ACTUALDATE": "2026-10-30",
		"SITEID": "JKT",
		"LINES": [
			{
				"POLINENUM": 1,
				"ITEMNUM": "SP006",
				"QTY": 5,
				"PONUM": "4500005678",
				"SITEID": "BTNG"
			}
		]
	}`)

	payloadBytes, err := svc.transformGRN(context.Background(), raw)
	if err != nil {
		t.Fatalf("transformGRN error: %v", err)
	}

	var grn model.SAPGrowMaterialDocumentPayload
	if err := json.Unmarshal(payloadBytes, &grn); err != nil {
		t.Fatalf("failed to unmarshal SAPGrowMaterialDocumentPayload: %v", err)
	}

	// Verify Dates format
	if !strings.HasPrefix(grn.DocumentDate, "/Date(") || !strings.HasSuffix(grn.DocumentDate, ")/") {
		t.Errorf("DocumentDate invalid format: %q", grn.DocumentDate)
	}
	if !strings.HasPrefix(grn.PostingDate, "/Date(") || !strings.HasSuffix(grn.PostingDate, ")/") {
		t.Errorf("PostingDate invalid format: %q", grn.PostingDate)
	}

	// Verify Line conversion
	if len(grn.ToMaterialDocumentItem) != 1 {
		t.Fatalf("expected 1 item, got %d", len(grn.ToMaterialDocumentItem))
	}
	item := grn.ToMaterialDocumentItem[0]

	// Line SiteID BTNG -> 2000
	if item.Plant != "2000" {
		t.Errorf("expected Plant '2000' from BTNG, got %q", item.Plant)
	}

	// PO converted from 4500005678 -> 450005678
	if item.PurchaseOrder != "450005678" {
		t.Errorf("expected PurchaseOrder '450005678', got %q", item.PurchaseOrder)
	}
}

func TestResolveSAPPONumberFromPayload_AvoidsLongMaximoNo(t *testing.T) {
	if got := resolveSAPPONumberFromPayload(json.RawMessage(`{"PurchaseOrder":"470030002"}`), "4700000030-2"); got != "470030002" {
		t.Fatalf("expected 470030002 from SAPPayload, got %q", got)
	}
	if got := resolveSAPPONumberFromPayload(json.RawMessage(`{}`), "4700000030-2"); got != "470030002" {
		t.Fatalf("expected ConvertMaximoPOToSAP fallback 470030002, got %q", got)
	}
}

func TestSyncService_TransformItem_STDSERVICEAndSafeFallback(t *testing.T) {
	os.Setenv("SAP_PRODUCT_PLANTS", "1000,2000")
	defer os.Unsetenv("SAP_PRODUCT_PLANTS")

	svc := &SyncService{PGRepo: &repository.PostgresRepository{}}

	cases := []struct {
		name             string
		raw              string
		expectedType     string
		expectedGroup    string
		expectedValClass string
	}{
		{
			name:             "STDSERVICE + Non Stock maps to ZSVC + ZNST",
			raw:              `{"ITEMNUM":"92-00183","ITEMGROUPID":"SO-095","ITEMTYPE":"STDSERVICE","STOCKTYPE":"Non Stock","ISSUEUNIT":"LS","ORDERUNIT":"LS","DESCRIPTION":"Jasa service"}`,
			expectedType:     "ZSVC",
			expectedGroup:    "ZNST",
			expectedValClass: "3000",
		},
		{
			name:             "SERVICE + empty stocktype maps to ZSVC + ZSTK",
			raw:              `{"ITEMNUM":"92-00307","ITEMGROUPID":"SO-095","ITEMTYPE":"SERVICE","STOCKTYPE":"","ISSUEUNIT":"LS","ORDERUNIT":"LS","DESCRIPTION":"Jasa service"}`,
			expectedType:     "ZSVC",
			expectedGroup:    "ZSTK",
			expectedValClass: "3000",
		},
		{
			name:             "TOOL + Non-stock maps to ZITM + ZNST",
			raw:              `{"ITEMNUM":"08-00001","ITEMGROUPID":"IN-01","ITEMTYPE":"TOOL","STOCKTYPE":"Non-stock","ISSUEUNIT":"PC","ORDERUNIT":"PC","DESCRIPTION":"Wrench"}`,
			expectedType:     "ZITM",
			expectedGroup:    "ZNST",
			expectedValClass: "3000",
		},
		{
			name:             "Unmapped ITEMTYPE does not leak raw value into ProductType",
			raw:              `{"ITEMNUM":"05-00005","ITEMGROUPID":"S-LAC","ITEMTYPE":"UNKNOWNTYPE","STOCKTYPE":"STOCK","ISSUEUNIT":"PC","ORDERUNIT":"PC","DESCRIPTION":"Item with unmapped group"}`,
			expectedType:     "ZITM",
			expectedGroup:    "STOCK",
			expectedValClass: "3000",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sapBytes, err := svc.transformItem(context.Background(), json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("transformItem failed: %v", err)
			}
			var prod model.SAPProductPayload
			if err := json.Unmarshal(sapBytes, &prod); err != nil {
				t.Fatalf("unmarshal failed: %v", err)
			}
			if prod.ProductType != tc.expectedType {
				t.Errorf("expected ProductType %q, got %q", tc.expectedType, prod.ProductType)
			}
			if prod.ProductGroup != tc.expectedGroup {
				t.Errorf("expected ProductGroup %q, got %q", tc.expectedGroup, prod.ProductGroup)
			}
			if len(prod.ToValuation.Results) == 0 || prod.ToValuation.Results[0].ValuationClass != tc.expectedValClass {
				t.Errorf("expected ValuationClass %q, got %+v", tc.expectedValClass, prod.ToValuation.Results)
			}
		})
	}
}

func TestSyncService_RefreshItemPayloadOnPush_HealsStaleSTDSERVICE(t *testing.T) {
	os.Setenv("SAP_PRODUCT_PLANTS", "1000,2000")
	defer os.Unsetenv("SAP_PRODUCT_PLANTS")

	svc := &SyncService{PGRepo: &repository.PostgresRepository{}}

	doc := model.Document{
		DocType:    "ITEM",
		DocumentNo: "ITEM-92-00183",
		RawPayload: json.RawMessage(`{"ITEMNUM":"92-00183","ITEMGROUPID":"S-LAC","ITEMTYPE":"STDSERVICE","STOCKTYPE":"NON-STOCK","ISSUEUNIT":"LS","ORDERUNIT":"LS","DESCRIPTION":"Pest control"}`),
		SAPPayload: json.RawMessage(`{"Product":"92-00183","ProductType":"STDSERVICE","BaseUnit":"LS","to_Valuation":{"results":[{"Product":"92-00183","ValuationArea":"1000","ValuationClass":"S-LAC"}]}}`),
	}

	refreshed, changed := svc.refreshItemPayloadOnPush(context.Background(), doc, doc.SAPPayload)
	if !changed {
		t.Fatalf("expected stale ProductType='STDSERVICE' to trigger payload refresh")
	}
	var prod model.SAPProductPayload
	if err := json.Unmarshal(refreshed, &prod); err != nil {
		t.Fatalf("unmarshal refreshed payload failed: %v", err)
	}
	if prod.ProductType != "ZSVC" {
		t.Fatalf("expected refreshed ProductType 'ZSVC', got %q", prod.ProductType)
	}
	if len(prod.ToValuation.Results) == 0 || prod.ToValuation.Results[0].ValuationClass != "3000" {
		t.Fatalf("expected refreshed ValuationClass '3000', got %+v", prod.ToValuation.Results)
	}

	// Valid manual 4-char ProductType must not be overwritten unnecessarily
	validDoc := model.Document{
		DocType:    "ITEM",
		DocumentNo: "ITEM-01-00001",
		RawPayload: json.RawMessage(`{"ITEMNUM":"01-00001","ITEMGROUPID":"IN-01","ITEMTYPE":"ITEM","STOCKTYPE":"STOCK","ISSUEUNIT":"PC","ORDERUNIT":"PC","DESCRIPTION":"Part"}`),
		SAPPayload: json.RawMessage(`{"Product":"01-00001","ProductType":"HAWA","ProductGroup":"ZSTK","BaseUnit":"PC","to_Valuation":{"results":[{"Product":"01-00001","ValuationArea":"1000","ValuationClass":"3000"}]}}`),
	}
	_, changedValid := svc.refreshItemPayloadOnPush(context.Background(), validDoc, validDoc.SAPPayload)
	if changedValid {
		t.Fatalf("did not expect valid custom 4-char ProductType 'HAWA' to be overwritten")
	}

	// Stale ProductGroup with space ("NON STOCK") must self-heal to "ZNST"
	nonStockDoc := model.Document{
		DocType:    "ITEM",
		DocumentNo: "ITEM-92-00999",
		RawPayload: json.RawMessage(`{"ITEMNUM":"92-00999","ITEMGROUPID":"SO-095","ITEMTYPE":"TOOL","STOCKTYPE":"Non Stock","ISSUEUNIT":"PC","ORDERUNIT":"PC","DESCRIPTION":"Tool"}`),
		SAPPayload: json.RawMessage(`{"Product":"92-00999","ProductType":"TOOL","ProductGroup":"NON STOCK","BaseUnit":"PC","to_Valuation":{"results":[{"Product":"92-00999","ValuationArea":"1000","ValuationClass":"3000"}]}}`),
	}
	refNonStock, changedNonStock := svc.refreshItemPayloadOnPush(context.Background(), nonStockDoc, nonStockDoc.SAPPayload)
	if !changedNonStock {
		t.Fatalf("expected stale ProductGroup 'NON STOCK' & ProductType 'TOOL' to refresh")
	}
	var prodNonStock model.SAPProductPayload
	if err := json.Unmarshal(refNonStock, &prodNonStock); err != nil {
		t.Fatalf("unmarshal nonStockDoc failed: %v", err)
	}
	if prodNonStock.ProductType != "ZITM" || prodNonStock.ProductGroup != "ZNST" {
		t.Fatalf("expected refreshed ProductType='ZITM' & ProductGroup='ZNST', got %q & %q", prodNonStock.ProductType, prodNonStock.ProductGroup)
	}
}

func TestSyncService_TransformPO_CorrespncInternalReference_Line1TaxCode(t *testing.T) {
	svc := &SyncService{}

	// Multi-line dengan PPN berbeda: CorrespncInternalReference harus ambil dari line item 1 saja
	rawMulti := []byte(`{
		"PONUM": "4500019991",
		"VENDOR": "VND-0035",
		"ORDERDATE": "2026-12-15",
		"CURRENCYCODE": "IDR",
		"LINES": [
			{"POLINENUM": 2, "ITEMNUM": "SP002", "ORDERUNIT": "PC", "QTY": 1, "UNITCOST": 2000, "TAXCODE1": "PPN12", "BPIBUDGETCODE": "10001"},
			{"POLINENUM": 1, "ITEMNUM": "SP001", "ORDERUNIT": "PC", "QTY": 1, "UNITCOST": 1000, "TAXCODE1": "PPN11", "BPIBUDGETCODE": "10001"}
		]
	}`)
	out, err := svc.TransformPO(context.Background(), rawMulti)
	if err != nil {
		t.Fatalf("TransformPO failed: %v", err)
	}
	var po model.SAPGrowPOPayload
	if err := json.Unmarshal(out, &po); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if po.CorrespncInternalReference != "PPN11" {
		t.Fatalf("expected CorrespncInternalReference 'PPN11' from line 1, got %q", po.CorrespncInternalReference)
	}

	// Jika line item 1 kosong, field tidak dikirim
	rawBlank := []byte(`{
		"PONUM": "4500019992",
		"VENDOR": "VND-0035",
		"ORDERDATE": "2026-12-15",
		"CURRENCYCODE": "IDR",
		"LINES": [
			{"POLINENUM": 1, "ITEMNUM": "SP001", "ORDERUNIT": "PC", "QTY": 1, "UNITCOST": 1000, "TAXCODE1": "", "BPIBUDGETCODE": "10001"},
			{"POLINENUM": 2, "ITEMNUM": "SP002", "ORDERUNIT": "PC", "QTY": 1, "UNITCOST": 2000, "TAXCODE1": "PPN11", "BPIBUDGETCODE": "10001"}
		]
	}`)
	outBlank, err := svc.TransformPO(context.Background(), rawBlank)
	if err != nil {
		t.Fatalf("TransformPO blank failed: %v", err)
	}
	if strings.Contains(string(outBlank), `"CorrespncInternalReference"`) {
		t.Fatalf("expected CorrespncInternalReference omitted when line 1 taxcode1 is empty, got %s", outBlank)
	}
}

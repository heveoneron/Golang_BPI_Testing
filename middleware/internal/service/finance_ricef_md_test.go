package service

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"
)

// Baris contoh dari "BPI - Mapping file bank MUFG.csv".
func TestBuildMUFGFile_MatchesSample(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"OrganizationBPName1": "PT. CAHAYA DEWATA NUSANTARA", "PayeeCityName": "JAKARTA",
		"PayeeBankAccount": "2886866868", "BankAccount": "510-0015546",
	})
	vendors := VendorBankLookupFromList([]model.EmployeeVendorMapping{
		{VendorCode: "261001", AccountHolder: "PT. BANK CENTRAL ASIA, TBK.", IsActive: true},
	})
	data, err := BuildMUFGFile([]model.PaymentProposal{{Supplier: "261001", Amount: 40090980, Currency: "IDR", Raw: raw}},
		time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), vendors)
	if err != nil {
		t.Fatal(err)
	}
	want := "3665IDRCUA5100015546;261001;PT. CAHAYA DEWATA NUSANTARA;Domestic;IDR;40090980.00;;;;;PT. BANK CENTRAL ASIA, TBK.;;2886866868;PT. CAHAYA DEWATA NUSANTARA/JAKARTA;;3;RRCR0142+;OUR\r\n"
	if string(data) != want {
		t.Fatalf("MUFG mismatch\n got: %s\nwant: %s", data, want)
	}
}

func TestBuildMUFGV2File_MatchesSample(t *testing.T) {
	raw1, _ := json.Marshal(map[string]any{
		"OrganizationBPName1": "PT. SAMUDRA KARYA MUSTIKA",
		"PayeeCityName":       "JAKARTA",
		"PayeeBankAccount":    "024501003307308",
	})
	raw2, _ := json.Marshal(map[string]any{
		"OrganizationBPName1": "SYSDATA SOLUSI DIGITAL, PT",
		"PayeeCityName":       "JAKARTA",
		"PayeeBankAccount":    "8831980583",
	})
	vendors := VendorBankLookupFromList([]model.EmployeeVendorMapping{
		{
			VendorCode:    "V100",
			AccountHolder: "PT.BRI (PERSERO) TBK.",
			IsActive:      true,
		},
		{
			VendorCode:    "V101",
			AccountHolder: "PT. BANK CENTRAL ASIA, TBK.",
			Email:         "finance@sysdata.co.id",
			IsActive:      true,
		},
	})
	data, err := BuildMUFGV2File([]model.PaymentProposal{
		{Supplier: "V100", Amount: 123170000, Currency: "IDR", Raw: raw1},
		{Supplier: "V101", Amount: 9793946.25, Currency: "IDR", Raw: raw2},
	}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), vendors)
	if err != nil {
		t.Fatal(err)
	}
	want := "\"3665IDRCUA5100015546\",\"261201\",\"PT. SAMUDRA KAR\",\"Domestic\",\"IDR\",\"123170000.00\",\"\",\"\",\"\",\"\",\"PT.BRI (PERSERO) TBK.\",\"\",\"024501003307308\",\"PT. SAMUDRA KARYA MUSTIKA/JAKARTA\",\"\",\"03\",\"RRCR0142+\",\"OUR\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\"\r\n" +
		"\"3665IDRCUA5100015546\",\"261201\",\"SYSDATA SOLUSI \",\"Domestic\",\"IDR\",\"9793946.25\",\"\",\"\",\"\",\"\",\"PT. BANK CENTRAL ASIA, TBK.\",\"\",\"8831980583\",\"SYSDATA SOLUSI DIGITAL, PT/JAKARTA\",\"\",\"03\",\"RRCR0142+\",\"OUR\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"finance@sysdata.co.id\",\"\"\r\n"
	if string(data) != want {
		t.Fatalf("MUFG_V2 mismatch\n got: %s\nwant: %s", data, want)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\r\n"), "\r\n")
	if cols := strings.Split(lines[0], ","); len(cols) != 30 {
		t.Fatalf("MUFG_V2 harus 30 kolom, dapat %d", len(cols))
	}
}

func TestBuildMUFG_UsesHouseAccountDomesticAndGolangBankTable(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{
		"OrganizationBPName1": "Achmad Totok Suryanto",
		"PayeeCityName":       "JAKARTA",
		"PayeeBankAccount":    "9000013181210",
		"PayeeBankName":       "MUFG Bank, Ltd., Jakarta Branch",
		"BankAccount":         "510-0015546",
	})
	vendors := VendorBankLookupFromList([]model.EmployeeVendorMapping{
		{
			VendorCode:    "VND-0004\"",
			AccountHolder: "PT. BANK MANDIRI",
			IsActive:      true,
			BankAccounts: []model.VendorBankAccount{
				{
					VendorCode:            "VND-0004\"",
					BankAccount:           "9000013181210",
					BankName:              "PT. BANK MANDIRI (PERSERO) TBK",
					BankControlKey:        "22",
					BankAccountHolderName: "PT. BANK MANDIRI",
					BankAccountName:       "Achmad Totok Suryanto",
					IsDefault:             true,
				},
			},
		},
		{
			VendorCode:    "VND-NULL-CTRL",
			AccountHolder: "PT. BANK MANDIRI",
			IsActive:      true,
			BankAccounts: []model.VendorBankAccount{
				{
					VendorCode:            "VND-NULL-CTRL",
					BankAccount:           "9000013181210",
					BankControlKey:        "null",
					BankAccountHolderName: "PT. BANK MANDIRI",
					IsDefault:             true,
				},
			},
		},
	})
	date := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	prop := []model.PaymentProposal{{Supplier: "VND-0004\"", Amount: 147165000, Currency: "IDR", Raw: raw}}

	v1, err := BuildMUFGFile(prop, date, vendors)
	if err != nil {
		t.Fatal(err)
	}
	wantV1 := "3665IDRCUA5100015546;261214;Achmad Totok Suryanto;Domestic;IDR;147165000.00;;;;;PT. BANK MANDIRI;;900001318121022;Achmad Totok Suryanto/JAKARTA;;3;RRCR0142+;OUR\r\n"
	if string(v1) != wantV1 {
		t.Fatalf("MUFG v1 mismatch\n got: %s\nwant: %s", v1, wantV1)
	}

	v2, err := BuildMUFGV2File(prop, date, vendors)
	if err != nil {
		t.Fatal(err)
	}
	wantV2 := "\"3665IDRCUA5100015546\",\"261214\",\"Achmad Totok Su\",\"Domestic\",\"IDR\",\"147165000.00\",\"\",\"\",\"\",\"\",\"PT. BANK MANDIRI\",\"\",\"900001318121022\",\"Achmad Totok Suryanto/JAKARTA\",\"\",\"03\",\"RRCR0142+\",\"OUR\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\",\"\"\r\n"
	if string(v2) != wantV2 {
		t.Fatalf("MUFG v2 mismatch\n got: %s\nwant: %s", v2, wantV2)
	}

	// Control key kosong/null tidak ikut digabung.
	vNull, err := BuildMUFGFile([]model.PaymentProposal{{Supplier: "VND-NULL-CTRL", Amount: 147165000, Currency: "IDR", Raw: raw}}, date, vendors)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(vNull), ";9000013181210;") {
		t.Fatalf("expected plain bank account when control key is null, got: %s", vNull)
	}
}

func TestBankFile_FieldNamesConfigurable(t *testing.T) {
	t.Setenv("FIN_BRI_DEBIT_ACCOUNT", "011101000305307")
	t.Setenv("FIN_PAYMENT_FIELD_PAYEE_NAME", "YY1_PayeeName_PAY")
	raw, _ := json.Marshal(map[string]any{"YY1_PayeeName_PAY": "PT. CONFIG", "OrganizationBPName1": "PT. DEFAULT"})
	data, err := BuildBRIFile([]model.PaymentProposal{{Amount: 1, Raw: raw}}, time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC), nil)
	if err != nil || !strings.Contains(string(data), "|PT. CONFIG|") {
		t.Fatalf("configured field name not used: %q %v", data, err)
	}
}

// Baris contoh dari "BPI - Mapping file bank BRI.csv" (LLG beda bank dan IFT sesama BRI).
func TestBuildBRIFile_MatchesSample(t *testing.T) {
	bankNow = func() time.Time { return time.Date(2026, 11, 12, 14, 30, 0, 0, time.Local) }
	defer func() { bankNow = time.Now }()
	raw := func(name, acc, swift string) json.RawMessage {
		b, _ := json.Marshal(map[string]any{"OrganizationBPName1": name, "PayeeBankAccount": acc, "PayeeSwiftCode": swift, "BankAccount": "156001000123456"})
		return b
	}
	vendors := VendorBankLookupFromList([]model.EmployeeVendorMapping{
		{VendorCode: "E001", Email: "ari.pambudi@ptbpi.co.id", IsActive: true},
		{VendorCode: "E002", Email: "Muchamat.Hasim@ptbpi.co.id", BankKey: "IGNORED", IsActive: true},
	})
	data, err := BuildBRIFile([]model.PaymentProposal{
		{Supplier: "E001", PaymentDocument: "5637331931", Amount: 1200000, Currency: "IDR", Raw: raw("ARI SULISTIYA PAMBUDI", "149126515", "BNINIDJA")},
		{Supplier: "E002", PaymentDocument: "5637331925", Amount: 1250000, Currency: "IDR", Raw: raw("MUCHAMAT HASIM S. SOS", "156001000999999", "BRINIDJA")},
	}, time.Date(2026, 11, 12, 0, 0, 0, 0, time.UTC), vendors)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\r\n"), "\r\n")
	want := "1|BRI5637331931|LLG|202611120800|156001000123456|PT BHIMASENA POWER INDONESIA|BNINIDJA|149126515|ARI SULISTIYA PAMBUDI|BATANG|1200000.00|IDR|ARI SULISTIYA PAMBUDI|ari.pambudi@ptbpi.co.id|OUR|ID||UJUNGNEGORO BATANG INDONESIA|081234567890|ID|ID|||||||||||||||"
	if len(lines) != 2 || lines[0] != want {
		t.Fatalf("BRI mismatch\n got: %q\nwant: %q", lines[0], want)
	}
	if n := len(strings.Split(lines[0], "|")); n != 36 {
		t.Fatalf("BRI harus 36 kolom, dapat %d", n)
	}
	if !strings.HasPrefix(lines[1], "2|BRI5637331925|IFT|") || !strings.Contains(lines[1], "|BRINIDJA|") {
		t.Fatalf("PayeeSwiftCode BRI harus IFT: %s", lines[1])
	}
}

func TestBankFile_RequiresDebitAccount(t *testing.T) {
	t.Setenv("FIN_BRI_DEBIT_ACCOUNT", "")
	if _, err := BuildBRIFile([]model.PaymentProposal{{Amount: 1}}, time.Time{}, nil); err == nil {
		t.Fatal("BRI harus error bila rekening BPI kosong")
	}
	if _, err := BuildMUFGFile([]model.PaymentProposal{{Amount: 1, Currency: "SGD"}}, time.Time{}, nil); err == nil {
		t.Fatal("MUFG harus menolak mata uang non-domestik")
	}
}

func TestGIInputFromStaging(t *testing.T) {
	t.Setenv("FIN_GI_ISSUETYPES", "")
	td := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	in, ok := GIInputFromStaging(repository.InventoryStagingRow{Source: "axinvissue", SourceID: 77, ItemNum: "SP001", Quantity: 3, TransDate: td, TransType: "ISSUE", RefWO: "WO123", InvUseNum: "IU-9", SiteID: "BTNG"})
	if !ok || in.Reference != "GI-77" || in.TransactionType != "GOODS_ISSUE" || in.TransDate != "2026-10-28" || in.Reference1 != "IU-9" {
		t.Fatalf("GI mapping salah: %+v ok=%v", in, ok)
	}
	if _, ok := GIInputFromStaging(repository.InventoryStagingRow{Source: "axinvissue", SourceID: 78, ItemNum: "SP001", Quantity: 3, TransType: "TRANSFER"}); ok {
		t.Fatal("issuetype di luar FIN_GI_ISSUETYPES tidak boleh diproses")
	}
	t.Setenv("FIN_ADJ_TRANSTYPES", "")
	adj, ok := GIInputFromStaging(repository.InventoryStagingRow{Source: "axinvtrans", SourceID: 5, ItemNum: "SP002", Quantity: -2, TransDate: td, TransType: "RECBALADJ"})
	if !ok || adj.Reference != "ADJ-5" || adj.TransactionType != "STOCK_ADJUSTMENT" {
		t.Fatalf("RECBALADJ mapping salah: %+v ok=%v", adj, ok)
	}
	avgAdj, ok := GIInputFromStaging(repository.InventoryStagingRow{Source: "axinvtrans", SourceID: 7, ItemNum: "SP002", Quantity: 0, LineCost: -500, TransDate: td, TransType: "AVGCSTADJ"})
	if !ok || avgAdj.Reference != "ADJ-7" || avgAdj.TransactionType != "STOCK_ADJUSTMENT" || avgAdj.TotalAmount != -500 {
		t.Fatalf("AVGCSTADJ mapping salah: %+v ok=%v", avgAdj, ok)
	}
	if _, ok := GIInputFromStaging(repository.InventoryStagingRow{Source: "axinvtrans", SourceID: 8, ItemNum: "SP002", Quantity: 2, LineCost: 500, TransDate: td, TransType: "CURBALADJ"}); ok {
		t.Fatal("transtype selain AVGCSTADJ/RECBALADJ tidak boleh diproses")
	}
	if _, ok := GIInputFromStaging(repository.InventoryStagingRow{Source: "axinvtrans", SourceID: 6, ItemNum: "SP002", Quantity: 0}); ok {
		t.Fatal("quantity nol tanpa AVGCSTADJ linecost harus dilewati")
	}
}

func TestDetermineJournalEntry_ReturnAndScope(t *testing.T) {
	t.Setenv("FIN_COMPANY_CODE", "")
	svc := &FinanceService{}
	req, err := svc.DetermineJournalEntryFromGIOrAdj(t.Context(), model.GIOrAdjustmentInput{Reference: "GI-9", TransactionType: "GOODS_RETURN", ItemNum: "X", ValuationClass: "S001", Quantity: 1, UnitCost: 5, TransDate: "2026-10-28"})
	if err != nil || req.CompanyCode != "1000" || req.HeaderText != "Goods Return" {
		t.Fatalf("return header wrong: %+v %v", req, err)
	}
	if req.Items[0].GLAccount != "114231" || req.Items[0].DebitCredit != "S" || req.Items[0].CostCenter != "" ||
		req.Items[1].GLAccount != "523001" || req.Items[1].DebitCredit != "H" || req.Items[1].CostCenter != "71098" {
		t.Fatalf("RETURN must reverse GI debit/credit: %+v", req.Items)
	}
	_, err = svc.DetermineJournalEntryFromGIOrAdj(t.Context(), model.GIOrAdjustmentInput{Reference: "GI-10", TransactionType: "GI", ItemNum: "X", ValuationClass: "3040", Quantity: 1, UnitCost: 5})
	if !errors.Is(err, ErrValuationClassOutOfScope) {
		t.Fatalf("3040 must be out of scope, got %v", err)
	}
	if in, ok := GIInputFromStaging(repository.InventoryStagingRow{Source: "axinvissue", SourceID: 11, ItemNum: "SP", Quantity: 2, TransType: "RETURN"}); !ok || in.TransactionType != "GOODS_RETURN" {
		t.Fatalf("RETURN staging row must be posted: %+v %v", in, ok)
	}
	// RETURN dengan condition code non-NEW wajib dilewati; actualdate -> DocumentDate, transdate -> PostingDate, linecost -> TotalAmount.
	if _, ok := GIInputFromStaging(repository.InventoryStagingRow{Source: "axinvissue", SourceID: 12, ItemNum: "SP", Quantity: 2, TransType: "RETURN", ConditionCode: "USED"}); ok {
		t.Fatal("RETURN with non-NEW conditioncode must be skipped")
	}
	ad := time.Date(2026, 10, 27, 8, 0, 0, 0, time.UTC)
	td2 := time.Date(2026, 10, 28, 9, 0, 0, 0, time.UTC)
	inNew, ok := GIInputFromStaging(repository.InventoryStagingRow{
		Source: "axinvissue", SourceID: 13, ItemNum: "SP", Quantity: 2, LineCost: -1250,
		CurrencyCode: "USD", ActualDate: ad, TransDate: td2, TransType: "RETURN", ConditionCode: "NEW",
	})
	if !ok || inNew.DocumentDate != "2026-10-27" || inNew.PostingDate != "2026-10-28" || inNew.TotalAmount != 1250 || inNew.Currency != "USD" {
		t.Fatalf("expected ActualDate->DocDate, TransDate->PostDate, LineCost->TotalAmount: %+v ok=%v", inNew, ok)
	}
}

func TestResolveReimbursementGL_CostCenterFromBudgetCode(t *testing.T) {
	rows := []model.SupplierInvoiceRow{
		{RowNumber: 2, InvoicingParty: "VND-0009", PolicyName: "Domestic", CIPFlag: "CIP"},
		{RowNumber: 3, InvoicingParty: "VND-0009", PolicyName: "Domestic", CIPFlag: "CIP", CostCenter: "51101101"},
	}
	gl := func(policy, flag string) (string, string, bool, error) { return "511018", "19031", true, nil }
	cip := func(string) (string, bool, error) { return "CIP", true, nil }
	errs, err := ResolveReimbursementGL(rows, gl, cip)
	if err != nil || len(errs) != 0 {
		t.Fatalf("%v %v", errs, err)
	}
	if rows[0].CostCenter != "19031" || rows[0].GLAccount != "511018" || rows[1].CostCenter != "51101101" {
		t.Fatalf("cost center wrong: %+v", rows)
	}
}

func TestNormalizeSAPBaseURL(t *testing.T) {
	ok := map[string]string{
		"https://my446174-api.s4hana.cloud.sap/": "https://my446174-api.s4hana.cloud.sap",
		"HTTPS://MY445160-API.S4HANA.CLOUD.SAP":  "https://my445160-api.s4hana.cloud.sap",
		"https://my448516-api.s4hana.cloud.sap":  "https://my448516-api.s4hana.cloud.sap",
		"mock":                                   "MOCK",
	}
	for in, want := range ok {
		if got, err := NormalizeSAPBaseURL(in); err != nil || got != want {
			t.Errorf("%s -> %s %v", in, got, err)
		}
	}
	for _, bad := range []string{"http://my446174-api.s4hana.cloud.sap", "https://evil.example.com", "https://my446174-api.s4hana.cloud.sap/sap/opu", "https://u:p@my446174-api.s4hana.cloud.sap"} {
		if _, err := NormalizeSAPBaseURL(bad); err == nil {
			t.Errorf("%s must be rejected", bad)
		}
	}
}

func TestNormalizeSAPBaseURL_WildcardAndEnvHost(t *testing.T) {
	t.Run("SAP_BASE_URL host auto-allowed", func(t *testing.T) {
		t.Setenv("FIN_SAP_ALLOWED_HOSTS", "my445160-api.s4hana.cloud.sap")
		t.Setenv("SAP_BASE_URL", "https://my888888-api.s4hana.cloud.sap/")
		got, err := NormalizeSAPBaseURL("https://my888888-api.s4hana.cloud.sap")
		if err != nil || got != "https://my888888-api.s4hana.cloud.sap" {
			t.Fatalf("expected SAP_BASE_URL host to be allowed, got %q err=%v", got, err)
		}
		if _, err := NormalizeSAPBaseURL("https://other.example.com"); err == nil {
			t.Fatal("host outside allowlist and SAP_BASE_URL must still be rejected")
		}
	})

	t.Run("wildcard allows any https host", func(t *testing.T) {
		t.Setenv("FIN_SAP_ALLOWED_HOSTS", "*")
		t.Setenv("SAP_BASE_URL", "MOCK")
		got, err := NormalizeSAPBaseURL("https://custom-sap.example.co.id/")
		if err != nil || got != "https://custom-sap.example.co.id" {
			t.Fatalf("expected wildcard to allow valid https host, got %q err=%v", got, err)
		}
		if _, err := NormalizeSAPBaseURL("http://custom-sap.example.co.id"); err == nil {
			t.Fatal("http must still be rejected even with wildcard")
		}
	})
}

func TestDetermineJournalEntry_NoFakeAmountOrCompany(t *testing.T) {
	t.Setenv("FIN_COMPANY_CODE", "5110")
	svc := &FinanceService{}
	_, err := svc.DetermineJournalEntryFromGIOrAdj(t.Context(), model.GIOrAdjustmentInput{Reference: "GI-1", TransactionType: "GI", ItemNum: "X", ValuationClass: "S001", Quantity: 0, UnitCost: 10})
	if err == nil {
		t.Fatal("nominal nol harus ditolak, bukan diganti 1000")
	}
	req, err := svc.DetermineJournalEntryFromGIOrAdj(t.Context(), model.GIOrAdjustmentInput{Reference: "GI-2", TransactionType: "GI", ItemNum: "X", ValuationClass: "S001", Quantity: 2, UnitCost: 10, TransDate: "2026-10-28"})
	if err != nil || req.CompanyCode != "5110" || req.Items[0].Amount != 20 {
		t.Fatalf("hasil salah: %+v err=%v", req, err)
	}
}

func TestParseProductValuation(t *testing.T) {
	body := `{"d":{"results":[{"ValuationClass":"S002","InventoryValuationProcedure":"V","StandardPrice":"0","MovingAveragePrice":"250.00","PriceUnitQty":"10","Currency":"idr"}]}}`
	v, err := client.ParseProductValuation([]byte(body), "SP001")
	if err != nil || v.Class != "S002" || v.UnitPrice != 25 || v.Currency != "IDR" {
		t.Fatalf("valuation=%+v err=%v", v, err)
	}
}

func TestFilterAndMapPaymentProposals(t *testing.T) {
	recs := []map[string]any{
		{"PaymentRunID": "FER02", "AccountingDocument": "5100000000", "FiscalYear": "2026", "PaymentRunIsProposal": false, "PaidAmountInPaytCurrency": "133200000.00"},
		{"PaymentRunID": "FER02", "AccountingDocument": "5100000000", "FiscalYear": "2026", "PaymentRunIsProposal": true, "PaidAmountInPaytCurrency": "133200000.00"},
		{"PaymentRunID": "FER01", "AccountingDocument": "1900000017", "FiscalYear": "2026", "PaymentRunIsProposal": false, "PaidAmountInPaytCurrency": "900000.00"},
		{"PaymentRunID": "FER01", "AccountingDocument": "1900000017", "FiscalYear": "2026", "PaymentRunIsProposal": true, "PaidAmountInPaytCurrency": "900000.00"},
		{"PaymentRunID": "0004", "AccountingDocument": "1900000019", "FiscalYear": "2026", "PaymentRunIsProposal": true, "PaidAmountInPaytCurrency": "127500.00"},
		{"PaymentRunID": "00003", "AccountingDocument": "1900000018", "FiscalYear": "2026", "PaymentRunIsProposal": false, "PaidAmountInPaytCurrency": "100000.00"},
		{"PaymentRunID": "00003", "AccountingDocument": "1900000018", "FiscalYear": "2026", "PaymentRunIsProposal": true, "PaidAmountInPaytCurrency": "100000.00"},
		{"PaymentRunID": "00001", "AccountingDocument": "", "FiscalYear": "0000", "PaymentRunIsProposal": false, "PaidAmountInPaytCurrency": "0"},
	}
	got := filterAndMapPaymentProposals(recs)
	if len(got) != 1 {
		t.Fatalf("expected exactly 1 proposal, got %d: %+v", len(got), got)
	}
	if got[0].PaymentDocument != "1900000019" || got[0].PaymentRunID != "0004" {
		t.Fatalf("unexpected proposal retained: %+v", got[0])
	}
}

func TestSyncService_TransformInventoryJournal_SOAPAndSkip(t *testing.T) {
	t.Setenv("FIN_JE_CREATED_BY_USER", "")
	fin := &FinanceService{}
	syncSvc := &SyncService{FinSvc: fin}

	rawGI, _ := json.Marshal(model.GIOrAdjustmentInput{
		Reference:       "GI-1006529",
		TransactionType: "GOODS_ISSUE",
		ItemNum:         "92-00307",
		ValuationClass:  "S001",
		Quantity:        1,
		TotalAmount:     100000,
		Currency:        "IDR",
		TransDate:       "2023-01-14",
		DocumentDate:    "2023-01-14",
		PostingDate:     "2023-01-14",
		Reference1:      "1029",
		Reference2:      "BTNG",
		ItemText:        "Issuing For 2022/WR-1445",
	})
	out, err := syncSvc.PreviewTransform(t.Context(), "JOURNAL_GI", rawGI)
	if err != nil {
		t.Fatalf("PreviewTransform JOURNAL_GI error: %v", err)
	}
	var env string
	if err := json.Unmarshal(out, &env); err != nil || !strings.Contains(env, "JournalEntryBulkCreateRequest") ||
		!strings.Contains(env, "<DocumentReferenceID></DocumentReferenceID>") ||
		strings.Contains(env, "GI-1006529") ||
		!strings.Contains(env, "<CreatedByUser>CC0000000002</CreatedByUser>") ||
		strings.Count(env, "<Material>92-00307</Material>") != 1 ||
		strings.Count(env, "<DocumentItemText>") != 1 ||
		!strings.Contains(env, "<DocumentItemText>1</DocumentItemText>") {
		t.Fatalf("unexpected SOAP payload: err=%v out=%s", err, string(out))
	}

	rawStagingIssue, _ := json.Marshal(repository.InventoryStagingRow{
		Source:    "axinvissue",
		SourceID:  1006529,
		TransID:   1006529,
		ItemNum:   "92-00307",
		Quantity:  1,
		LineCost:  100000,
		TransDate: time.Date(2023, 1, 14, 8, 35, 40, 0, time.UTC),
		TransType: "ISSUE",
		SiteID:    "BTNG",
		InvUseNum: "1029",
	})
	_, err = syncSvc.PreviewTransform(t.Context(), "JOURNAL_GI", rawStagingIssue)
	if err == nil || errors.Is(err, errInventoryStagingSkipped) {
		t.Fatalf("expected non-skip transform error when valuation/SAP unavailable for ISSUE, got %v", err)
	}

	draft := buildDraftJournalSOAPForError("JOURNAL_GI", "GI-6702", rawStagingIssue)
	if !hasValidSOAPEnvelopePayload(draft) || hasResolvedJournalSOAPEnvelope(draft) {
		t.Fatalf("draft SOAP must be valid XML for Tab 2 display yet marked unresolved for retry: %s", string(draft))
	}
	errResp := buildInventoryTransformErrorResponse(&client.SAPValuationLookupError{
		URL:        "https://sap.example/A_Product('92-00307')/to_Valuation",
		StatusCode: 200,
		Body:       []byte(`{"d":{"results":[]}}`),
		Err:        errors.New("ValuationClass not found for item '92-00307'"),
	})
	if !strings.Contains(string(errResp), `"stage":"VALUATION_LOOKUP"`) || !strings.Contains(string(errResp), `"results":[]`) {
		t.Fatalf("unexpected error response JSON for Tab 3: %s", string(errResp))
	}

	rawSkip, _ := json.Marshal(repository.InventoryStagingRow{
		Source:    "axinvissue",
		SourceID:  1006530,
		ItemNum:   "92-00307",
		Quantity:  2,
		TransType: "TRANSFER",
	})
	_, err = syncSvc.PreviewTransform(t.Context(), "JOURNAL_GI", rawSkip)
	if !errors.Is(err, errInventoryStagingSkipped) {
		t.Fatalf("expected errInventoryStagingSkipped for TRANSFER, got %v", err)
	}
}

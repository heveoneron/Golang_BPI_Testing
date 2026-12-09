package service

import (
	"encoding/json"
	"testing"

	"golang-bpi-testing/internal/model"
)

func TestBuildPaymentJournalForms_MappingV15(t *testing.T) {
	runDate := "2026-11-23"
	raw1 := json.RawMessage(`{
		"PaymentRunIsProposal": true,
		"PaymentRunDate": "/Date(1795392000000)/",
		"PaymentRunID": "00005",
		"PayingCompanyCode": "1000",
		"PostingDate": "2026-11-23",
		"PaymentDocument": "F110000001",
		"Supplier": "VND-0001",
		"OrganizationBPName1": "AB Jok Variasi",
		"AccountingDocument": "1900000014",
		"DocumentReferenceID": "AP-91-120-D105",
		"FinancialAccountType": "K",
		"DebitCreditCode": "H",
		"GLAccount": "0000211003",
		"ProfitCenter": "",
		"PaymentCurrency": "IDR",
		"NetAmountInTransacCurrency": "-5500000",
		"PaymentAmountInPaytCurrency": "-55500000",
		"HouseBank": "BRI01",
		"HouseBankAccount": "IDR02",
		"GLAccountBank": "0000111207",
		"BankName": "PT Bank Rakyat Indonesia (Persero) Tbk"
	}`)
	raw2 := json.RawMessage(`{
		"PaymentRunIsProposal": true,
		"PaymentRunDate": "/Date(1795392000000)/",
		"PaymentRunID": "00005",
		"PayingCompanyCode": "1000",
		"PostingDate": "2026-11-23",
		"PaymentDocument": "F110000001",
		"Supplier": "VND-0001",
		"OrganizationBPName1": "AB Jok Variasi",
		"AccountingDocument": "5100000006",
		"DocumentReferenceID": "TES",
		"FinancialAccountType": "K",
		"DebitCreditCode": "H",
		"GLAccount": "0000211003",
		"ProfitCenter": "",
		"PaymentCurrency": "IDR",
		"NetAmountInTransacCurrency": "-50000000",
		"PaymentAmountInPaytCurrency": "-55500000",
		"HouseBank": "BRI01",
		"HouseBankAccount": "IDR02",
		"GLAccountBank": "0000111207",
		"BankName": "PT Bank Rakyat Indonesia (Persero) Tbk"
	}`)

	forms := BuildPaymentJournalForms([]model.PaymentProposal{
		{RecordKey: "k1", PaymentRunID: "00005", PaymentRunDate: &runDate, CompanyCode: "1000", Supplier: "VND-0001", PaymentDocument: "F110000001", AccountingDocument: "1900000014", Currency: "IDR", Raw: raw1},
		{RecordKey: "k2", PaymentRunID: "00005", PaymentRunDate: &runDate, CompanyCode: "1000", Supplier: "VND-0001", PaymentDocument: "F110000001", AccountingDocument: "5100000006", Currency: "IDR", Raw: raw2},
	})
	if len(forms) != 1 {
		t.Fatalf("expected 1 form for single HouseBankAccount, got %d", len(forms))
	}
	f := forms[0]
	if f.DocumentNumber != "20261123-00005" || f.FormName != "Payment Journal" || f.CompanyText != "BPI-IFRIC" || f.Name != "Payment Posting" || f.Posted != "No" {
		t.Fatalf("unexpected header: %+v", f)
	}
	if len(f.Lines) != 3 {
		t.Fatalf("expected 2 vendor rows + 1 bank row = 3 lines, got %d", len(f.Lines))
	}
	if f.Lines[0].LedgerAccount != "211003---VND-0001" || f.Lines[0].Date != "23/11/2026" || f.Lines[0].Debit != 5500000 || f.Lines[0].Credit != 0 || f.Lines[0].Description != "AB Jok Variasi - AP-91-120-D105" {
		t.Fatalf("unexpected vendor row 0: %+v", f.Lines[0])
	}
	if f.Lines[2].Kind != "BANK" || f.Lines[2].LedgerAccount != "111207---" || f.Lines[2].AccountType != "Ledger" || f.Lines[2].Debit != 0 || f.Lines[2].Credit != 55500000 {
		t.Fatalf("unexpected bank row (dedup PaymentAmountInPaytCurrency): %+v", f.Lines[2])
	}
	if f.TotalDebit != 55500000 || f.TotalCredit != 55500000 {
		t.Fatalf("totals must balance at 55500000, got debit=%.2f credit=%.2f", f.TotalDebit, f.TotalCredit)
	}

	// Kasus multi HouseBankAccount dalam satu proposal -> 2 form, DocumentNumber diberi suffix -HouseBank-HouseBankAccount
	raw3 := json.RawMessage(`{
		"PaymentRunIsProposal": true,
		"PaymentRunDate": "2026-11-23",
		"PaymentRunID": "00005",
		"PayingCompanyCode": "1000",
		"PostingDate": "2026-11-23",
		"PaymentDocument": "F110000002",
		"Supplier": "VND-0002",
		"OrganizationBPName1": "PT Maju",
		"AccountingDocument": "1900000020",
		"DocumentReferenceID": "INV-2",
		"FinancialAccountType": "K",
		"DebitCreditCode": "H",
		"GLAccount": "0000211003",
		"PaymentCurrency": "IDR",
		"NetAmountInTransacCurrency": "-1000000",
		"PaymentAmountInPaytCurrency": "-1000000",
		"HouseBank": "MUFG1",
		"HouseBankAccount": "IDR01",
		"GLAccountBank": "0000111201",
		"BankName": "MUFG Bank"
	}`)
	forms2 := BuildPaymentJournalForms([]model.PaymentProposal{
		{RecordKey: "k1", PaymentRunID: "00005", PaymentRunDate: &runDate, CompanyCode: "1000", Supplier: "VND-0001", PaymentDocument: "F110000001", AccountingDocument: "1900000014", Currency: "IDR", Raw: raw1},
		{RecordKey: "k3", PaymentRunID: "00005", PaymentRunDate: &runDate, CompanyCode: "1000", Supplier: "VND-0002", PaymentDocument: "F110000002", AccountingDocument: "1900000020", Currency: "IDR", Raw: raw3},
	})
	if len(forms2) != 2 {
		t.Fatalf("expected 2 forms for 2 HouseBankAccounts, got %d", len(forms2))
	}
	if forms2[0].DocumentNumber != "20261123-00005-BRI01-IDR02" || forms2[1].DocumentNumber != "20261123-00005-MUFG1-IDR01" {
		t.Fatalf("expected suffixed document numbers, got %q and %q", forms2[0].DocumentNumber, forms2[1].DocumentNumber)
	}
}

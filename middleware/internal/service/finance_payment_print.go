package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"
)

// ===================== RICEF 5: Payment Journal Print Form (v.15 / FSD v.3) =====================

type PaymentJournalRow struct {
	Key            string  `json:"key"`
	Kind           string  `json:"kind"` // "VENDOR" | "BANK"
	CompanyAccount string  `json:"company_account"`
	Date           string  `json:"date"`
	LedgerAccount  string  `json:"ledger_account"`
	AccountType    string  `json:"account_type"`
	AccountName    string  `json:"account_name"`
	Currency       string  `json:"currency"`
	Debit          float64 `json:"debit"`
	Credit         float64 `json:"credit"`
	Description    string  `json:"description"`
}

type PaymentJournalForm struct {
	FormKey           string              `json:"form_key"`
	FormName          string              `json:"form_name"`
	CompanyText       string              `json:"company_text"`
	DocumentNumber    string              `json:"document_number"`
	Name              string              `json:"name"`
	Description       string              `json:"description"`
	ReportedAsReadyBy string              `json:"reported_as_ready_by"`
	RejectedBy        string              `json:"rejected_by"`
	ApprovedBy        string              `json:"approved_by"`
	Posted            string              `json:"posted"`
	PostedOn          string              `json:"posted_on"`
	HouseBank         string              `json:"house_bank"`
	HouseBankAccount  string              `json:"house_bank_account"`
	TotalDebit        float64             `json:"total_debit"`
	TotalCredit       float64             `json:"total_credit"`
	Lines             []PaymentJournalRow `json:"lines"`
}

func rawStr(raw map[string]interface{}, keys ...string) string {
	for _, k := range keys {
		if v, ok := raw[k]; ok && v != nil {
			s := strings.TrimSpace(fmt.Sprint(v))
			if s != "" && s != "<nil>" {
				return s
			}
		}
	}
	return ""
}

func rawFloat(raw map[string]interface{}, keys ...string) (float64, bool) {
	for _, k := range keys {
		v, ok := raw[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case float64:
			return t, true
		case int:
			return float64(t), true
		case int64:
			return float64(t), true
		case string:
			s := strings.TrimSpace(strings.ReplaceAll(t, ",", ""))
			if s == "" {
				continue
			}
			if f, err := strconv.ParseFloat(s, 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

func rawBool(raw map[string]interface{}, fallback bool, keys ...string) bool {
	for _, k := range keys {
		v, ok := raw[k]
		if !ok || v == nil {
			continue
		}
		switch t := v.(type) {
		case bool:
			return t
		case string:
			s := strings.ToLower(strings.TrimSpace(t))
			if s == "true" || s == "1" || s == "yes" {
				return true
			}
			if s == "false" || s == "0" || s == "no" {
				return false
			}
		}
	}
	return fallback
}

func formatDDMMYYYY(rawDate string) string {
	rawDate = strings.TrimSpace(rawDate)
	if rawDate == "" {
		return ""
	}
	if p := parseODataDate(rawDate); p != nil {
		rawDate = *p
	}
	if t, err := time.Parse("2006-01-02", rawDate); err == nil {
		return t.Format("02/01/2006")
	}
	return rawDate
}

func formatYYYYMMDD(rawDate string) string {
	rawDate = strings.TrimSpace(rawDate)
	if rawDate == "" {
		return ""
	}
	if p := parseODataDate(rawDate); p != nil {
		rawDate = *p
	}
	return strings.ReplaceAll(rawDate, "-", "")
}

func stripLeadingZeros(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	trimmed := strings.TrimLeft(s, "0")
	if trimmed == "" {
		return "0"
	}
	return trimmed
}

// BuildPaymentJournalForms mengelompokkan proposal pembayaran sesuai FSD v.3 & Mapping v.15:
// 1 form = (PaymentRunDate + PaymentRunID + PayingCompanyCode) per (HouseBank + HouseBankAccount).
// Jika >1 HouseBankAccount dalam satu proposal, DocumentNumber ditambah suffix -HouseBank-HouseBankAccount.
func BuildPaymentJournalForms(items []model.PaymentProposal) []PaymentJournalForm {
	if len(items) == 0 {
		return nil
	}
	type parsedItem struct {
		p               model.PaymentProposal
		raw             map[string]interface{}
		runDateISO      string
		runID           string
		payingCompany   string
		houseBank       string
		houseBankAcct   string
		proposalGroup   string
		formKey         string
	}

	parsed := make([]parsedItem, 0, len(items))
	bankSetByProposal := map[string]map[string]bool{}

	for _, it := range items {
		m := map[string]interface{}{}
		if len(it.Raw) > 0 {
			_ = json.Unmarshal(it.Raw, &m)
		}
		runDate := ""
		if it.PaymentRunDate != nil {
			runDate = *it.PaymentRunDate
		}
		if v := parseODataDate(m["PaymentRunDate"]); v != nil {
			runDate = *v
		}
		runID := firstNonEmpty(rawStr(m, "PaymentRunID"), it.PaymentRunID)
		payingCo := firstNonEmpty(rawStr(m, "PayingCompanyCode", "CompanyCode"), it.CompanyCode)
		hb := strings.TrimSpace(rawStr(m, "HouseBank", "HouseBankCompany"))
		hba := strings.TrimSpace(rawStr(m, "HouseBankAccount", "HouseBankAccountCompany"))

		propGroup := runDate + "|" + runID + "|" + payingCo
		bankKey := hb + "|" + hba
		if bankSetByProposal[propGroup] == nil {
			bankSetByProposal[propGroup] = map[string]bool{}
		}
		bankSetByProposal[propGroup][bankKey] = true

		parsed = append(parsed, parsedItem{
			p:             it,
			raw:           m,
			runDateISO:    runDate,
			runID:         runID,
			payingCompany: payingCo,
			houseBank:     hb,
			houseBankAcct: hba,
			proposalGroup: propGroup,
			formKey:       propGroup + "|" + bankKey,
		})
	}

	grouped := map[string][]parsedItem{}
	var order []string
	for _, pi := range parsed {
		if _, ok := grouped[pi.formKey]; !ok {
			order = append(order, pi.formKey)
		}
		grouped[pi.formKey] = append(grouped[pi.formKey], pi)
	}
	sort.Strings(order)

	forms := make([]PaymentJournalForm, 0, len(order))
	for _, fk := range order {
		grp := grouped[fk]
		first := grp[0]

		docNo := formatYYYYMMDD(first.runDateISO) + "-" + first.runID
		if len(bankSetByProposal[first.proposalGroup]) > 1 && (first.houseBank != "" || first.houseBankAcct != "") {
			docNo += "-" + first.houseBank + "-" + first.houseBankAcct
		}
		isProposal := rawBool(first.raw, true, "PaymentRunIsProposal", "IsProposal")
		posted := "Yes"
		if isProposal {
			posted = "No"
		}

		// Urutkan invoice vendor secara konsisten
		sort.SliceStable(grp, func(i, j int) bool {
			si, sj := grp[i].p.Supplier, grp[j].p.Supplier
			if si != sj {
				return si < sj
			}
			return grp[i].p.AccountingDocument < grp[j].p.AccountingDocument
		})

		var lines []PaymentJournalRow
		var totalDebit, totalCredit float64
		seenPayments := map[string]bool{}
		var bankTotal float64

		for idx, item := range grp {
			m := item.raw
			postingDateStr := formatDDMMYYYY(firstNonEmpty(rawStr(m, "PostingDate"), item.runDateISO))
			glAcct := stripLeadingZeros(rawStr(m, "GLAccount"))
			profitCenter := rawStr(m, "ProfitCenter")
			supplier := firstNonEmpty(rawStr(m, "Supplier"), item.p.Supplier)
			ledgerAcct := fmt.Sprintf("%s--%s-%s", glAcct, profitCenter, supplier)

			finAcctType := strings.ToUpper(rawStr(m, "FinancialAccountType"))
			acctType := finAcctType
			if finAcctType == "K" {
				acctType = "Vendor"
			} else if finAcctType == "" {
				acctType = "Vendor"
			}
			acctName := firstNonEmpty(rawStr(m, "OrganizationBPName1", "PayeeName", "SupplierName"), supplier)
			curr := firstNonEmpty(rawStr(m, "PaymentCurrency", "Currency"), item.p.Currency, "IDR")

			netAmt, okNet := rawFloat(m, "NetAmountInTransacCurrency", "AmountInTransactionCurrency")
			if !okNet {
				netAmt = item.p.Amount
			}
			netAbs := math.Abs(netAmt)
			dc := strings.ToUpper(rawStr(m, "DebitCreditCode"))
			if dc == "" {
				if netAmt < 0 {
					dc = "H"
				} else {
					dc = "S"
				}
			}
			var debit, credit float64
			if dc == "H" {
				debit = netAbs
			} else {
				credit = netAbs
			}
			totalDebit += debit
			totalCredit += credit

			docRef := firstNonEmpty(rawStr(m, "DocumentReferenceID", "AccountingDocExternalReference", "AccountingDocument"), item.p.AccountingDocument)
			desc := acctName
			if docRef != "" {
				desc = acctName + " - " + docRef
			}

			lines = append(lines, PaymentJournalRow{
				Key:            firstNonEmpty(item.p.RecordKey, fmt.Sprintf("%s#%d", fk, idx)),
				Kind:           "VENDOR",
				CompanyAccount: firstNonEmpty(rawStr(m, "PayingCompanyCode"), item.payingCompany),
				Date:           postingDateStr,
				LedgerAccount:  ledgerAcct,
				AccountType:    acctType,
				AccountName:    acctName,
				Currency:       curr,
				Debit:          debit,
				Credit:         credit,
				Description:    desc,
			})

			// Bank Credit: ambil 1x per payment unik (PaymentRunDate + PaymentRunID + Supplier + PaymentDocument)
			payDoc := firstNonEmpty(rawStr(m, "PaymentDocument"), item.p.PaymentDocument)
			uniquePayKey := item.runDateISO + "|" + item.runID + "|" + supplier + "|" + payDoc
			if !seenPayments[uniquePayKey] {
				seenPayments[uniquePayKey] = true
				payAmt, okPay := rawFloat(m, "PaymentAmountInPaytCurrency", "PaidAmountInPaytCurrency")
				if !okPay {
					payAmt = item.p.Amount
				}
				bankTotal += math.Abs(payAmt)
			}
		}

		// Baris Bank (1 baris paling akhir setelah semua baris Vendor)
		glBank := stripLeadingZeros(rawStr(first.raw, "GLAccountBank"))
		bankDate := formatDDMMYYYY(firstNonEmpty(rawStr(first.raw, "PostingDate"), first.runDateISO))
		bankCurr := firstNonEmpty(rawStr(first.raw, "PaymentCurrency", "Currency"), first.p.Currency, "IDR")
		bankName := firstNonEmpty(rawStr(first.raw, "BankName", "BankAccountDescription"), first.houseBank)
		bankLedger := ""
		if glBank != "" {
			bankLedger = glBank + "---"
		}
		totalCredit += bankTotal

		lines = append(lines, PaymentJournalRow{
			Key:            fk + "|BANK",
			Kind:           "BANK",
			CompanyAccount: first.payingCompany,
			Date:           bankDate,
			LedgerAccount:  bankLedger,
			AccountType:    "Ledger",
			AccountName:    bankName,
			Currency:       bankCurr,
			Debit:          0,
			Credit:         bankTotal,
			Description:    "", // Diisi oleh Description dari pop-up Golang
		})

		forms = append(forms, PaymentJournalForm{
			FormKey:          fk,
			FormName:         "Payment Journal",
			CompanyText:      "BPI-IFRIC",
			DocumentNumber:   docNo,
			Name:             "Payment Posting",
			Posted:           posted,
			HouseBank:        first.houseBank,
			HouseBankAccount: first.houseBankAcct,
			TotalDebit:       totalDebit,
			TotalCredit:      totalCredit,
			Lines:            lines,
		})
	}
	return forms
}

// GetPaymentJournalPrintData menyiapkan daftar Payment Journal Form berdasarkan keys terpilih atau filter pencarian q.
func (f *FinanceService) GetPaymentJournalPrintData(ctx context.Context, keys []string, search string) ([]PaymentJournalForm, error) {
	var items []model.PaymentProposal
	var err error
	if len(keys) > 0 {
		items, err = f.PGRepo.ListPaymentProposalsByKeys(ctx, keys)
	} else {
		items, err = f.PGRepo.ListPaymentProposals(ctx, search, 1000)
	}
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, newValidation("no payment proposal data found to print")
	}
	return BuildPaymentJournalForms(items), nil
}

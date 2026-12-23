package service

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/model"
)

// Nama field CDS YY1_PaymentProposal belum final ($metadata menyusul). Default ada di
// defaultSAPFieldKeys["PAYMENT"] (finance_fieldmap.go) dan bisa diganti lewat env FIN_PAYMENT_FIELD_<NAMA>.
func paymentFieldKeys(name string) []string {
	return sapFieldKeys("PAYMENT", name)
}

func rawString(raw json.RawMessage, keys []string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, k := range keys {
		if v, ok := m[k]; ok && v != nil {
			if s := strings.TrimSpace(fmt.Sprint(v)); s != "" {
				return s
			}
		}
	}
	return ""
}

func paymentField(p model.PaymentProposal, name string) string {
	return rawString(p.Raw, paymentFieldKeys(name))
}

// VendorBankLookup mengembalikan Vendor Master (employee_vendor_mappings) untuk kode supplier payload:
// email, nama bank (account_holder), bank key, rekening.
type VendorBankLookup func(supplier string) (model.EmployeeVendorMapping, bool)

func (l VendorBankLookup) get(supplier string) model.EmployeeVendorMapping {
	if l == nil || strings.TrimSpace(supplier) == "" {
		return model.EmployeeVendorMapping{}
	}
	v, _ := l(strings.TrimSpace(supplier))
	return v
}

// VendorBankLookupFromList membuat lookup dari daftar Vendor Master aktif.
func VendorBankLookupFromList(items []model.EmployeeVendorMapping) VendorBankLookup {
	m := make(map[string]model.EmployeeVendorMapping, len(items)*2)
	for _, v := range items {
		if !v.IsActive {
			continue
		}
		key := strings.ToUpper(strings.TrimSpace(v.VendorCode))
		if key == "" {
			continue
		}
		m[key] = v
		if trimmed := strings.TrimLeft(key, "0"); trimmed != "" && trimmed != key {
			if _, exists := m[trimmed]; !exists {
				m[trimmed] = v
			}
		}
	}
	return func(supplier string) (model.EmployeeVendorMapping, bool) {
		key := strings.ToUpper(strings.TrimSpace(supplier))
		if v, ok := m[key]; ok {
			return v, true
		}
		if trimmed := strings.TrimLeft(key, "0"); trimmed != "" {
			if v, ok := m[trimmed]; ok {
				return v, true
			}
		}
		return model.EmployeeVendorMapping{}, false
	}
}

// bankNow dapat diganti di test agar jam di file BRI deterministik.
var bankNow = time.Now

func bankValueDate(p model.PaymentProposal, override time.Time) time.Time {
	if !override.IsZero() {
		return override
	}
	if p.PaymentRunDate != nil {
		if s, ok := parseFlexibleDate(*p.PaymentRunDate); ok {
			if t, err := time.Parse("2006-01-02", s[:min(len(s), 10)]); err == nil {
				return t
			}
		}
	}
	return bankNow()
}

func quoteCSV(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

func bankAmount(v float64) string {
	if v < 0 {
		v = -v
	}
	return fmt.Sprintf("%.2f", v)
}

func intDefault(key string, def int) int {
	if n, err := strconv.Atoi(defaultValue(key)); err == nil && n > 0 {
		return n
	}
	return def
}

type mufgRowCommon struct {
	currency      string
	valueDateStr  string
	vendorName    string
	transferType  string
	amount        string
	bankName      string
	vendorAccount string
	beneficiary   string
	clearing      string
	instruction   string
	chargeBearer  string
	email         string
}

func cleanAccountNo(s string) string {
	return strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(s))
}

func normalizeVendorControlKey(raw string) string {
	c := strings.TrimSpace(raw)
	if c == "" || c == "-" || strings.EqualFold(c, "null") || strings.EqualFold(c, "<nil>") {
		return ""
	}
	return c
}

func resolveVendorBankAccountRow(v model.EmployeeVendorMapping, vendorAccount string) (model.VendorBankAccount, bool) {
	if len(v.BankAccounts) == 0 {
		return model.VendorBankAccount{}, false
	}
	cleanAcct := cleanAccountNo(vendorAccount)
	if cleanAcct != "" {
		for _, b := range v.BankAccounts {
			if bAcct := cleanAccountNo(b.BankAccount); bAcct != "" && strings.EqualFold(bAcct, cleanAcct) {
				return b, true
			}
		}
		return model.VendorBankAccount{}, false
	}
	for i := range v.BankAccounts {
		if v.BankAccounts[i].IsDefault {
			return v.BankAccounts[i], true
		}
	}
	return v.BankAccounts[0], true
}

func resolveVendorBankName(v model.EmployeeVendorMapping, vendorAccount string) string {
	bankLabel := func(b model.VendorBankAccount) string {
		// Kolom "Account Holder" di table vendor (vendor_bank_accounts.bank_account_holder_name /
		// employee_vendor_mappings.account_holder) dipakai sebagai nama bank tujuan di file MUFG.
		return firstNonEmpty(b.BankAccountHolderName, v.AccountHolder, b.BankName, b.BankNumber)
	}
	if b, ok := resolveVendorBankAccountRow(v, vendorAccount); ok {
		if name := bankLabel(b); name != "" {
			return name
		}
	} else if len(v.BankAccounts) > 0 {
		// Jika nomor rekening belum cocok persis, tetap fallback ke akun default/pertama untuk nama bank.
		var def *model.VendorBankAccount
		for i := range v.BankAccounts {
			if v.BankAccounts[i].IsDefault {
				def = &v.BankAccounts[i]
				break
			}
		}
		if def == nil {
			def = &v.BankAccounts[0]
		}
		if name := bankLabel(*def); name != "" {
			return name
		}
	}
	return firstNonEmpty(v.AccountHolder, v.BankKey)
}

func resolveMUFGVendorAccount(v model.EmployeeVendorMapping, vendorAccount string) string {
	acct := strings.TrimSpace(vendorAccount)
	if acct == "" {
		if b, ok := resolveVendorBankAccountRow(v, ""); ok {
			acct = strings.TrimSpace(b.BankAccount)
		}
	}
	if acct == "" {
		return ""
	}
	// Khusus file MUFG (v1 & V2): gabungkan PayeeBankAccount + BankControlKey jika control key terisi.
	if b, ok := resolveVendorBankAccountRow(v, acct); ok {
		if controlKey := normalizeVendorControlKey(b.BankControlKey); controlKey != "" {
			return acct + controlKey
		}
	}
	return acct
}

func resolveMUFGRowCommon(p model.PaymentProposal, idx int, valueDate time.Time, vendors VendorBankLookup) (mufgRowCommon, string) {
	cur := strings.ToUpper(firstNonEmpty(p.Currency, "IDR"))
	if cur != "IDR" && cur != "USD" {
		return mufgRowCommon{}, fmt.Sprintf("row %d: MUFG does not support currency %s", idx+1, cur)
	}
	v := vendors.get(p.Supplier)
	name := firstNonEmpty(paymentField(p, "PAYEE_NAME"), paymentField(p, "SHORT_NAME"), p.Supplier)
	rawVendorAccount := firstNonEmpty(paymentField(p, "ACCOUNT"), v.BankAccount)
	vendorAccount := resolveMUFGVendorAccount(v, rawVendorAccount)
	bankName := firstNonEmpty(resolveVendorBankName(v, rawVendorAccount), paymentField(p, "BANK_NAME"), paymentField(p, "PAYEE_BANK_KEY"))

	city := paymentField(p, "CITY")
	if city == "" {
		city = "JAKARTA"
	}
	vendorName := strings.TrimSpace(name)

	return mufgRowCommon{
		currency:      cur,
		valueDateStr:  bankValueDate(p, valueDate).Format("060102"),
		vendorName:    vendorName,
		transferType:  "Domestic",
		amount:        bankAmount(p.Amount),
		bankName:      strings.TrimSpace(bankName),
		vendorAccount: vendorAccount,
		beneficiary:   strings.Trim(vendorName+"/"+city, "/"),
		clearing:      firstNonEmpty(defaultValue("FIN_BTMU_CLEARING_CODE"), "3"),
		instruction:   firstNonEmpty(defaultValue("FIN_BTMU_INSTRUCTION"), "RRCR0142+"),
		chargeBearer:  firstNonEmpty(defaultValue("FIN_BTMU_CHARGE_BEARER"), "OUR"),
		email:         firstNonEmpty(v.Email, paymentField(p, "EMAIL")),
	}, ""
}

func padClearingCode2(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "03"
	}
	if len(s) == 1 && s[0] >= '0' && s[0] <= '9' {
		return "0" + s
	}
	return s
}

func mufgDebitAccount(p model.PaymentProposal, currency string) string {
	branch := strings.TrimSpace(defaultValue("FIN_BTMU_BRANCH"))
	if branch == "" || branch == "5100" {
		branch = "3665"
	}
	if currency == "USD" && branch == "3665" {
		branch = "3655"
	}
	houseAcct := strings.NewReplacer("-", "", " ", "").Replace(paymentField(p, "HOUSE_ACCOUNT"))
	account := firstNonEmpty(houseAcct, defaultValue("FIN_BTMU_ACCOUNT"), "5100015546")
	accountType := firstNonEmpty(defaultValue("FIN_BTMU_ACCOUNT_TYPE"), "CUA")
	return branch + currency + accountType + account
}

// BuildMUFGFile menghasilkan file MUFG sesuai file "BPI - Mapping file bank MUFG.csv":
// Pemisah titik koma ";" tanpa leading semicolon dan tanpa tanda kutip:
//   3665IDRCUA5100015546;261001;PT. CAHAYA DEWA;Domestic;IDR;40090980.00;;;;;PT. BANK CENTRAL ASIA, TBK.;;2886866868;PT. CAHAYA DEWATA NUSANTARA/JAKARTA;;3;RRCR0142+;OUR
func BuildMUFGFile(items []model.PaymentProposal, valueDate time.Time, vendors VendorBankLookup) ([]byte, error) {
	sep := defaultValue("FIN_BTMU_SEPARATOR")
	if sep == "" {
		sep = ";"
	}
	nameMax, _ := strconv.Atoi(defaultValue("FIN_BTMU_NAME_MAX_LEN")) // 0/kosong = tanpa batas

	var msgs []string
	var b strings.Builder
	for i, p := range items {
		row, errMsg := resolveMUFGRowCommon(p, i, valueDate, vendors)
		if errMsg != "" {
			msgs = append(msgs, errMsg)
			continue
		}

		vendorName := row.vendorName
		if nameMax > 0 {
			vendorName = truncate(vendorName, nameMax)
		}

		cols := []string{
			mufgDebitAccount(p, row.currency),
			row.valueDateStr,
			vendorName,
			row.transferType,
			row.currency,
			row.amount,
			"", "", "", "",
			row.bankName,
			"",
			row.vendorAccount,
			strings.Trim(vendorName+"/"+firstNonEmpty(paymentField(p, "CITY"), "JAKARTA"), "/"),
			"",
			row.clearing,
			row.instruction,
			row.chargeBearer,
		}

		b.WriteString(strings.Join(cols, sep) + "\r\n")
	}
	if len(msgs) > 0 {
		return nil, &ValidationError{Messages: msgs}
	}
	return []byte(b.String()), nil
}

// BuildMUFGV2File menghasilkan file text MUFG_V2 (30 kolom dikutip ganda dan dipisah koma)
// sesuai contoh AX-MUFG-Generate_Text_File (dan kolom 29 untuk email bila ada).
func BuildMUFGV2File(items []model.PaymentProposal, valueDate time.Time, vendors VendorBankLookup) ([]byte, error) {
	nameMax := intDefault("FIN_BTMU_V2_NAME_MAX_LEN", 15)
	bankNameMax := intDefault("FIN_BTMU_V2_BANK_NAME_MAX_LEN", 30)
	clearingOverride := defaultValue("FIN_BTMU_V2_CLEARING_CODE")

	var msgs []string
	var b strings.Builder
	for i, p := range items {
		row, errMsg := resolveMUFGRowCommon(p, i, valueDate, vendors)
		if errMsg != "" {
			msgs = append(msgs, errMsg)
			continue
		}

		cols := []string{
			mufgDebitAccount(p, row.currency),
			row.valueDateStr,
			truncate(row.vendorName, nameMax),
			row.transferType,
			row.currency,
			row.amount,
			"", "", "", "",
			truncate(row.bankName, bankNameMax),
			"",
			row.vendorAccount,
			row.beneficiary,
			"",
			padClearingCode2(firstNonEmpty(clearingOverride, row.clearing)),
			row.instruction,
			row.chargeBearer,
			"", "", "", "", "", "", "", "", "", "",
			row.email,
			"",
		}
		for idx, val := range cols {
			cols[idx] = quoteCSV(val)
		}
		b.WriteString(strings.Join(cols, ",") + "\r\n")
	}
	if len(msgs) > 0 {
		return nil, &ValidationError{Messages: msgs}
	}
	return []byte(b.String()), nil
}

// BuildBRIFile menghasilkan file BRI 36 kolom (pemisah FIN_BRI_SEPARATOR, default |) sesuai "BPI - Mapping file bank BRI" dan AX-BRI-Generate_Text_File:
//   - 1  nomor urut (1, 2, 3...)
//   - 2  FIN_BRI_REF_PREFIX + nomor referensi dokumen (contoh "BRI5637331931")
//   - 3  IFT bila sesama BRI (PayeeSwiftCode = BRINIDJA, bank BBRI, kode 002), selain itu LLG
//   - 4  PaymentRunDate + jam (yyyyMMddHHmm, contoh "202611050800")
//   - 5  BankAccount BPI (contoh "015601000478303")
//   - 6  Nama pemilik rekening BPI (PT BHIMASENA POWER INDONESIA)
//   - 7  SWIFT bank vendor (contoh "BNINIDJA", "BRINIDJA", "BMRIIDJA", "CENAIDJA")
//   - 8  Nomor rekening vendor (PayeeBankAccount)
//   - 9  Nama vendor (OrganizationBPName1)
//   - 10 Kota (BATANG)
//   - 11 Nilai invoice (PaymentAmountInPaytCurrency, contoh "1200000.00")
//   - 12 Currency (IDR)
//   - 13 Deskripsi (Nama vendor, atau Nama vendor - Reference)
//   - 14 Email vendor (dari employee_vendor_mappings bila ada, atau email payload)
//   - 15 Charge bearer (OUR)
//   - 16 Status residen (ID)
//   - 17 Kosong ("")
//   - 18 Alamat BPI (UJUNGNEGORO BATANG INDONESIA)
//   - 19 Telepon BPI (081234567890)
//   - 20 Negara (ID)
//   - 21 Warga negara (ID)
//   - 22-36 Kosong (15 kolom trailing kosong untuk total 36 kolom)
func BuildBRIFile(items []model.PaymentProposal, valueDate time.Time, vendors VendorBankLookup) ([]byte, error) {
	sep := defaultValue("FIN_BRI_SEPARATOR")
	if sep == "" {
		sep = "|"
	}
	clean := func(s string) string {
		return strings.NewReplacer(sep, " ", "\r", " ", "\n", " ").Replace(strings.TrimSpace(s))
	}
	sameSwift := strings.ToUpper(defaultValue("FIN_BRI_SAME_BANK_SWIFT"))
	sameCode := defaultValue("FIN_BRI_SAME_BANK_CODE")
	refDigits := intDefault("FIN_BRI_REF_DIGITS", 10)
	prefix := firstNonEmpty(defaultValue("FIN_BRI_REF_PREFIX"), "BRI")
	phone := firstNonEmpty(defaultValue("FIN_BRI_REMITTER_PHONE"), "081234567890")
	if !strings.HasPrefix(phone, "0") {
		phone = "0" + phone
	}

	var msgs []string
	var b strings.Builder
	for i, p := range items {
		debit := firstNonEmpty(paymentField(p, "HOUSE_ACCOUNT"), defaultValue("FIN_BRI_DEBIT_ACCOUNT"))
		if debit == "" {
			msgs = append(msgs, fmt.Sprintf("row %d: BPI account is empty (BankAccount payload field / FIN_BRI_DEBIT_ACCOUNT)", i+1))
			continue
		}
		v := vendors.get(p.Supplier)
		swift := strings.ToUpper(paymentField(p, "SWIFT_CODE"))
		bank := strings.ToUpper(paymentField(p, "BANK"))
		bankCode := paymentField(p, "BANK_CODE")

		transfer := defaultValue("FIN_BRI_TRANSFER_OTHER")
		if transfer == "" {
			transfer = "LLG"
		}
		if (sameSwift != "" && strings.HasPrefix(swift, sameSwift)) ||
			(sameCode != "" && bankCode == sameCode) ||
			bankCode == "002" || bankCode == "BBRI" ||
			strings.Contains(bank, "BRI") || strings.Contains(swift, "BRINIDJA") {
			sameTransfer := defaultValue("FIN_BRI_TRANSFER_SAME")
			if sameTransfer == "" {
				sameTransfer = "IFT"
			}
			transfer = sameTransfer
		}

		d := bankValueDate(p, valueDate)
		hour, min := d.Hour(), d.Minute()
		if hour == 0 && min == 0 {
			hour = 8
		}
		stamp := fmt.Sprintf("%04d%02d%02d%02d%02d", d.Year(), int(d.Month()), d.Day(), hour, min)

		refCol := p.PaymentDocument
		if refCol != "" {
			if !strings.HasPrefix(refCol, prefix) {
				refCol = prefix + refCol
			}
		} else {
			refCol = prefix + fmt.Sprintf("%0*d", refDigits, i+1)
		}

		name := firstNonEmpty(paymentField(p, "PAYEE_NAME"), p.Supplier)
		refDoc := firstNonEmpty(paymentField(p, "REFERENCE"), p.PaymentDocument)
		desc := name
		if refDoc != "" && refDoc != p.PaymentDocument {
			desc = name + " - " + refDoc
		}

		cols := []string{
			strconv.Itoa(i + 1),
			refCol,
			transfer,
			stamp,
			debit,
			firstNonEmpty(defaultValue("FIN_BRI_REMITTER_NAME"), "PT BHIMASENA POWER INDONESIA"),
			swift,
			firstNonEmpty(paymentField(p, "ACCOUNT"), v.BankAccount),
			name,
			firstNonEmpty(defaultValue("FIN_BRI_CITY"), "BATANG"),
			bankAmount(p.Amount),
			strings.ToUpper(firstNonEmpty(p.Currency, "IDR")),
			desc,
			firstNonEmpty(v.Email, paymentField(p, "EMAIL")),
			firstNonEmpty(defaultValue("FIN_BRI_CHARGE_BEARER"), "OUR"),
			firstNonEmpty(defaultValue("FIN_BRI_COL16"), "ID"),
			defaultValue("FIN_BRI_COL17"),
			firstNonEmpty(defaultValue("FIN_BRI_REMITTER_ADDRESS"), "UJUNGNEGORO BATANG INDONESIA"),
			phone,
			firstNonEmpty(defaultValue("FIN_BRI_COL20"), "ID"),
			firstNonEmpty(defaultValue("FIN_BRI_COL21"), "ID"),
		}
		for k := 0; k < 15; k++ {
			cols = append(cols, "")
		}

		for j := range cols {
			cols[j] = clean(cols[j])
		}
		b.WriteString(strings.Join(cols, sep) + "\r\n")
	}
	if len(msgs) > 0 {
		return nil, &ValidationError{Messages: msgs}
	}
	return []byte(b.String()), nil
}

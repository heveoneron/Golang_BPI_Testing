package model

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Doc types (dan service_code SAP) untuk RICEF finance yang dikirim Middleware -> SAP.
const (
	DocTypeBudget          = "BUDGET"           // RICEF 1
	DocTypeJournalGI       = "JOURNAL_GI"       // RICEF 2 (SOAP)
	DocTypeJournalStockAdj = "JOURNAL_ADJ"      // RICEF 2 variant (SOAP Stock Adjustment)
	DocTypeExchangeRate    = "EXCHANGE_RATE"    // RICEF 6
	DocTypeSupplierInvoice = "SUPPLIER_INVOICE" // RICEF 7
	DocTypeAssetAcq        = "ASSET_ACQ"        // RICEF 8
)

// Service code SAP untuk RICEF finance yang ditarik SAP -> Middleware.
const (
	ServiceGLLineItems      = "GL_ACCOUNT_LINE_ITEMS" // RICEF 3 & 4
	ServicePaymentProposal  = "PAYMENT_PROPOSAL"      // RICEF 5
	ServiceFixedAsset       = "FIXED_ASSET"           // RICEF 9 (Outbound GET)
	ServiceFixedAssetCreate = "FIXED_ASSET_CREATE"    // RICEF 9 (Inbound CreateMasterFixedAsset POST)
)

// ===================== RICEF 1: Budget =====================

// BudgetSupplementRequest menambah pagu satu kombinasi [MainAccount]-[BudgetCode].
type BudgetSupplementRequest struct {
	MainAccount string  `json:"main_account" example:"513043"`
	BudgetCode  string  `json:"budget_code" example:"10081"`
	CostCenter  string  `json:"cost_center,omitempty" example:"51101101"` // opsional, diteruskan ke SAP
	Year        int     `json:"year" example:"2026"`
	Amount      float64 `json:"amount" example:"50000000"`
	Reason      string  `json:"reason" example:"Tambahan pagu pemeliharaan turbin"`
	RequestedBy string  `json:"requested_by" example:"finance01"`
}

// BudgetTransferRequest memindahkan pagu dari satu kombinasi ke kombinasi lain.
type BudgetTransferRequest struct {
	FromMainAccount string  `json:"from_main_account" example:"513043"`
	FromBudgetCode  string  `json:"from_budget_code" example:"10081"`
	ToMainAccount   string  `json:"to_main_account" example:"513044"`
	ToBudgetCode    string  `json:"to_budget_code" example:"10082"`
	Year            int     `json:"year" example:"2026"`
	Amount          float64 `json:"amount" example:"10000000"`
	Reason          string  `json:"reason" example:"Realokasi pagu"`
	RequestedBy     string  `json:"requested_by" example:"finance01"`
}

// BudgetAdjustment adalah catatan supplement / transfer budget (tabel budget_adjustments).
type BudgetAdjustment struct {
	ID              int64     `json:"id"`
	DocumentNo      string    `json:"document_no"`
	AdjustmentType  string    `json:"adjustment_type"` // SUPPLEMENT, TRANSFER
	BudgetYear      int       `json:"budget_year"`
	FromCombination string    `json:"from_combination,omitempty"`
	ToCombination   string    `json:"to_combination"`
	Amount          float64   `json:"amount"`
	Reason          string    `json:"reason"`
	RequestedBy     string    `json:"requested_by"`
	Status          string    `json:"status"` // PENDING, APPLIED, FAILED
	ErrorMessage    string    `json:"error_message,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// SAPBudgetPayload adalah payload sementara RICEF 1 (endpoint SAP masih TBD).
type SAPBudgetPayload struct {
	AdjustmentType    string  `json:"AdjustmentType"`
	FiscalYear        string  `json:"FiscalYear"`
	BudgetCombination string  `json:"BudgetCombination"`
	MainAccount       string  `json:"MainAccount"`
	BudgetCode        string  `json:"BudgetCode"`
	CostCenter        string  `json:"CostCenter,omitempty"`
	SenderMainAccount string  `json:"SenderMainAccount,omitempty"`
	SenderBudgetCode  string  `json:"SenderBudgetCode,omitempty"`
	Amount            float64 `json:"Amount"`
	Reason            string  `json:"Reason,omitempty"`
	ExternalReference string  `json:"ExternalReference"`
}

// ===================== RICEF 2: Journal Entry GI =====================

type JournalEntryRequest struct {
	Reference    string             `json:"reference" example:"JE-BPI-2026-0001"`
	CompanyCode  string             `json:"company_code" example:"5110"`
	DocumentType string             `json:"document_type" example:"SA"`
	DocumentDate string             `json:"document_date" example:"2026-11-05"`
	PostingDate  string             `json:"posting_date" example:"2026-11-05"`
	Currency     string             `json:"currency" example:"IDR"`
	HeaderText   string             `json:"header_text" example:"Jurnal GI pemakaian material"`
	Reference1   string             `json:"reference1,omitempty" example:"GI-2026-0001"` // Reference1InDocumentHeader (maks 20), default = reference
	Reference2   string             `json:"reference2,omitempty" example:"WO12345"`      // Reference2InDocumentHeader (maks 10)
	Items        []JournalEntryItem `json:"items"`
}

type JournalEntryItem struct {
	GLAccount   string  `json:"gl_account" example:"513043"`
	Amount      float64 `json:"amount" example:"1500000"`
	DebitCredit string  `json:"debit_credit" example:"S"` // S = debit, H = kredit
	CostCenter  string  `json:"cost_center,omitempty" example:"51101101"`
	BudgetCode  string  `json:"budget_code,omitempty" example:"10081"`
	ItemText    string  `json:"item_text,omitempty" example:"Pemakaian bearing"`
	Material    string  `json:"material,omitempty" example:"01-00001"`
}

// ValuationClassGLMapping merepresentasikan matriks pemetaan Valuation Class ke Akun GL & Cost Center
// sesuai Enhancement Specification DJ-MM-ENH-ZME003
type ValuationClassGLMapping struct {
	ID                 int64     `json:"id"`
	ValuationClass     string    `json:"valuation_class"`
	InventoryPostingGL string    `json:"inventory_posting_gl"`
	GoodsIssueGL       string    `json:"goods_issue_gl"`
	StockAdjGL         string    `json:"stock_adj_gl"`
	CostCenter         string    `json:"cost_center"`
	Description        string    `json:"description,omitempty"`
	IsActive           bool      `json:"is_active"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// GIOrAdjustmentInput merepresentasikan payload input transaksi Goods Issue / Stock Adjustment dari Maximo
type GIOrAdjustmentInput struct {
	Reference       string  `json:"reference"`       // Contoh: GI-2026-0001 atau ADJ-2026-0001
	TransactionType string  `json:"transaction_type"` // "GOODS_ISSUE" / "GI" atau "STOCK_ADJUSTMENT" / "ADJ"
	ItemNum         string  `json:"item_num"`
	ValuationClass  string  `json:"valuation_class,omitempty"` // Opsional, jika kosong di-fetch via OData SAP
	Quantity        float64 `json:"quantity"`
	UnitCost        float64 `json:"unit_cost,omitempty"`       // Biaya per unit
	TotalAmount     float64 `json:"total_amount,omitempty"`    // Total nominal (jika 0, dihitung dari Quantity * UnitCost)
	Currency        string  `json:"currency,omitempty"`        // Default IDR / USD
	TransDate       string  `json:"trans_date"`                // YYYY-MM-DD
	DocumentDate    string  `json:"document_date,omitempty"`   // YYYY-MM-DD
	PostingDate     string  `json:"posting_date,omitempty"`    // YYYY-MM-DD
	CompanyCode     string  `json:"company_code,omitempty"`    // Default 1000
	Reference1      string  `json:"reference1,omitempty"`
	Reference2      string  `json:"reference2,omitempty"`
	ItemText        string  `json:"item_text,omitempty"`
}

// ===================== RICEF 3/4, 5, 9: data dari SAP =====================

type GLLineItem struct {
	Key                         string          `json:"gl_line_item_key"`
	CompanyCode                 string          `json:"company_code"`
	FiscalYear                  string          `json:"fiscal_year"`
	AccountingDocument          string          `json:"accounting_document"`
	LedgerGLLineItem            string          `json:"ledger_gl_line_item"`
	AccountingDocumentType      string          `json:"accounting_document_type"`
	PostingDate                 *string         `json:"posting_date"`
	DocumentDate                *string         `json:"document_date"`
	GLAccount                   string          `json:"gl_account"`
	CostCenter                  string          `json:"cost_center"`
	ProfitCenter                string          `json:"profit_center"`
	Supplier                    string          `json:"supplier"`
	DebitCreditCode             string          `json:"debit_credit_code"`
	AmountInCompanyCodeCurrency float64         `json:"amount_in_company_code_currency"`
	CompanyCodeCurrency         string          `json:"company_code_currency"`
	AmountInTransactionCurrency float64         `json:"amount_in_transaction_currency"`
	TransactionCurrency         string          `json:"transaction_currency"`
	DocumentItemText            string          `json:"document_item_text"`
	Raw                         json.RawMessage `json:"raw,omitempty" swaggertype:"object"`
	SyncedAt                    time.Time       `json:"synced_at"`
}

// GLDocumentHeader merepresentasikan ringkasan Header Dokumen Akuntansi (Gambar 3)
type GLDocumentHeader struct {
	CompanyCode                string    `json:"company_code"`
	FiscalYear                 string    `json:"fiscal_year"`
	AccountingDocument         string    `json:"accounting_document"`
	TransactionCurrency        string    `json:"transaction_currency"`
	FiscalPeriod               string    `json:"fiscal_period"`
	PostingDate                string    `json:"posting_date"`
	DocumentDate               string    `json:"document_date"`
	AccountingDocumentType     string    `json:"accounting_document_type"`
	AccountingDocumentHeaderText string  `json:"accounting_document_header_text"`
	Reference                  string    `json:"reference"`
	AccountingDocCreatedByUser string    `json:"accounting_doc_created_by_user"`
	CreationDateTime           string    `json:"creation_date_time"`
	SyncedAt                   time.Time `json:"synced_at"`
	FlaggingSendToMaximo       string    `json:"flagging_send_to_maximo"`
	TimeStampSendToMaximo      string    `json:"time_stamp_send_to_maximo"`
	ItemCount                  int       `json:"item_count"`
	TotalAmount                float64   `json:"total_amount"`
}

// GLDocumentLineItemDetail merepresentasikan 30 kolom Line Item Akuntansi (Gambar 4)
type GLDocumentLineItemDetail struct {
	CompanyCode                 string  `json:"company_code"`
	FiscalYear                  string  `json:"fiscal_year"`
	AccountingDocument          string  `json:"accounting_document"`
	AccountingDocumentItem      string  `json:"accounting_document_item"`
	CompanyCodeCurrency         string  `json:"company_code_currency"`
	GlobalCurrency              string  `json:"global_currency"`
	BaseUnit                    string  `json:"base_unit"`
	Quantity                    float64 `json:"quantity"`
	Product                     string  `json:"product"`
	GLAccount                   string  `json:"gl_account"`
	CostCenter                  string  `json:"cost_center"`
	ProfitCenter                string  `json:"profit_center"`
	FunctionalArea              string  `json:"functional_area"`
	AmountInTransactionCurrency float64 `json:"amount_in_transaction_currency"`
	AmountInCompanyCodeCurrency float64 `json:"amount_in_company_code_currency"`
	AmountInGlobalCurrency      float64 `json:"amount_in_global_currency"`
	DebitCreditCode             string  `json:"debit_credit_code"`
	AssignmentReference         string  `json:"assignment_reference"`
	ReversalReferenceDocument   string  `json:"reversal_reference_document"`
	ReversalReferenceDocumentItem string `json:"reversal_reference_document_item"`
	DocumentItemText            string  `json:"document_item_text"`
	Supplier                    string  `json:"supplier"`
	Customer                    string  `json:"customer"`
	FinancialAccountType        string  `json:"financial_account_type"`
	SpecialGLCode               string  `json:"special_gl_code"`
	HouseBank                   string  `json:"house_bank"`
	HouseBankAccount            string  `json:"house_bank_account"`
	MasterFixedAsset            string  `json:"master_fixed_asset"`
	FixedAsset                  string  `json:"fixed_asset"`
	WithholdingTaxCode          string  `json:"withholding_tax_code"`
}

type PaymentProposal struct {
	RecordKey          string          `json:"record_key"`
	PaymentRunID       string          `json:"payment_run_id"`
	PaymentRunDate     *string         `json:"payment_run_date"`
	CompanyCode        string          `json:"company_code"`
	Supplier           string          `json:"supplier"`
	PaymentDocument    string          `json:"payment_document"`
	AccountingDocument string          `json:"accounting_document"`
	Amount             float64         `json:"amount"`
	Currency           string          `json:"currency"`
	IsGeneratedBTMU    bool            `json:"is_generated_btmu"`
	GeneratedBTMUAt    *time.Time      `json:"generated_btmu_at,omitempty"`
	IsGeneratedBTMUV2  bool            `json:"is_generated_btmu_v2"`
	GeneratedBTMUV2At  *time.Time      `json:"generated_btmu_v2_at,omitempty"`
	IsGeneratedBRI     bool            `json:"is_generated_bri"`
	GeneratedBRIAt     *time.Time      `json:"generated_bri_at,omitempty"`
	Raw                json.RawMessage `json:"raw,omitempty" swaggertype:"object"`
	SyncedAt           time.Time       `json:"synced_at"`
}

type FixedAsset struct {
	CompanyCode        string          `json:"company_code"`
	MasterFixedAsset   string          `json:"master_fixed_asset"`
	FixedAsset         string          `json:"fixed_asset"`
	Description        string          `json:"description"`
	AdditionalDesc     string          `json:"additional_description"`
	AssetClass         string          `json:"asset_class"`
	CostCenter         string          `json:"cost_center"`
	ProfitCenter       string          `json:"profit_center"`
	Plant              string          `json:"plant"`
	CapitalizationDate *string         `json:"capitalization_date"`
	Raw                json.RawMessage `json:"raw,omitempty" swaggertype:"object"`
	SyncedAt           time.Time       `json:"synced_at"`
}

// SyncResult adalah ringkasan satu siklus penarikan data dari SAP.
type SyncResult struct {
	Target   string `json:"target"`
	Fetched  int    `json:"fetched"`
	Upserted int    `json:"upserted"`
	Pages    int    `json:"pages"`
	Error    string `json:"error,omitempty"`
}

// ===================== RICEF 6: Exchange Rate =====================

type SAPExchangeRatePayload struct {
	ExchangeRateEffectiveDate     string  `json:"ExchangeRateEffectiveDate"`
	ExchangeRateTypeForEdit       string  `json:"ExchangeRateTypeForEdit"`
	SourceCurrencyForEdit         string  `json:"SourceCurrencyForEdit"`
	TargetCurrencyForEdit         string  `json:"TargetCurrencyForEdit"`
	ExchangeRateEffectiveDateFoEd string  `json:"ExchangeRateEffectiveDateFoEd"`
	ExchangeRateQuotation         string  `json:"ExchangeRateQuotation"`
	AbsoluteExchangeRate          float64 `json:"AbsoluteExchangeRate"`
}

type SAPExchangeRateBatchRequest struct {
	Requests []SAPExchangeRateSubRequest `json:"requests"`
}

type SAPExchangeRateSubRequest struct {
	ID        string                 `json:"id"`
	DependsOn []string               `json:"dependsOn,omitempty"`
	Method    string                 `json:"method"`
	URL       string                 `json:"url"`
	Headers   map[string]string      `json:"headers"`
	Body      SAPExchangeRatePayload `json:"body"`
}

// AllowedExchangeRateCurrency mengatur daftar mata uang KMK yang diizinkan masuk ke SAP beserta skala & quotation.
type AllowedExchangeRateCurrency struct {
	ID           int64     `json:"id"`
	CurrencyCode string    `json:"currency_code"`
	CurrencyName string    `json:"currency_name"`
	Quotation    string    `json:"quotation"`     // D (Direct) atau I (Indirect)
	ScaleDivisor float64   `json:"scale_divisor"` // Pembagi rate agar sesuai rasio SAP TCURF & batas DEC(9,5) (misal 1000 atau 1)
	IsActive     bool      `json:"is_active"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// NormalizeExchangeRateCurrencyCode menormalkan kode mata uang KMK (misal "euro" -> "EUR").
func NormalizeExchangeRateCurrencyCode(code string) string {
	c := strings.ToUpper(strings.TrimSpace(code))
	if c == "EURO" {
		return "EUR"
	}
	return c
}

// ===================== RICEF 7: Supplier Invoice (Excel) =====================

// SupplierInvoiceRow adalah satu baris Excel/CSV upload reimbursement & business trip.
type SupplierInvoiceRow struct {
	RowNumber      int     `json:"row"`
	InvoiceRef     string  `json:"InvoiceRef"`
	CompanyCode    string  `json:"CompanyCode"`
	DocumentDate   string  `json:"DocumentDate"`
	PostingDate    string  `json:"PostingDate"`
	InvoicingParty string  `json:"InvoicingParty"`
	Currency       string  `json:"Currency"`
	GrossAmount    float64 `json:"GrossAmount"`
	HeaderText     string  `json:"HeaderText,omitempty"`
	DocType        string  `json:"DocType"`
	GLAccount      string  `json:"GLAccount"`
	CostCenter     string  `json:"CostCenter,omitempty"`
	Amount         float64 `json:"Amount"`
	TaxCode        string  `json:"TaxCode,omitempty"`
	ItemText       string  `json:"ItemText,omitempty"`
	AssignmentRef  string  `json:"AssignmentRef,omitempty"`
	PaymentTerms   string  `json:"PaymentTerms,omitempty"`
	PolicyName     string  `json:"PolicyName,omitempty"` // nama kebijakan reimbursement (penentu GL)
	CIPFlag        string  `json:"CIP,omitempty"`        // override CIP / NON_CIP; kosong = dari mapping vendor karyawan
	BudgetCode     string  `json:"BudgetCode,omitempty"` // hasil mapping kebijakan
	DocCategory    string  `json:"DocCategory,omitempty"` // REIMBURSEMENT atau BUSINESS_TRIP
	EmployeeID     string  `json:"EmployeeID,omitempty"`
	EmployeeName   string  `json:"EmployeeName,omitempty"`
	BenefitOrDest  string  `json:"BenefitOrDest,omitempty"`
}

// ReimbursementRequest merepresentasikan data staging pengajuan Reimbursement & Business Trip di PostgreSQL.
type ReimbursementRequest struct {
	ID                   int64     `json:"id"`
	BatchID              *int64    `json:"batch_id,omitempty"`
	DocType              string    `json:"doc_type"` // REIMBURSEMENT / BUSINESS_TRIP
	TransactionID        string    `json:"transaction_id"` // Transaction Id / Trip ID
	EmployeeID           string    `json:"employee_id"`
	EmployeeName         string    `json:"employee_name"`
	PolicyOrTripType     string    `json:"policy_or_trip_type"`
	BenefitOrDestination string    `json:"benefit_or_destination"`
	DescriptionOrNotes   string    `json:"description_or_notes"`
	EffectiveDate        string    `json:"effective_date"`
	PostingDate          string    `json:"posting_date"`
	Currency             string    `json:"currency"`
	GrossAmount          float64   `json:"gross_amount"`
	PaidAmount           float64   `json:"paid_amount"`
	CIPFlag              string    `json:"cip_flag"`
	GLAccount            string    `json:"gl_account"`
	CostCenter           string    `json:"cost_center"`
	Status               string    `json:"status"`
	SAPDocumentNo        *string   `json:"sap_document_no,omitempty"`
	ErrorMessage         *string   `json:"error_message,omitempty"`
	RawData              string    `json:"raw_data,omitempty"`
	FileName             string    `json:"file_name,omitempty"`
	IsInTracking         bool      `json:"is_in_tracking"`
	TrackingStatus       string    `json:"tracking_status,omitempty"`
	CreatedAt            time.Time `json:"created_at"`
	UpdatedAt            time.Time `json:"updated_at"`
}

// SAPSupplierInvoicePayload mengikuti template "BPI - Payload API BT & Reimbursement.txt"
// (A_SupplierInvoice deep insert: to_SuplrInvcItemPurOrdRef + to_SupplierInvoiceItemGLAcct).
type SAPSupplierInvoicePayload struct {
	CompanyCode                   string                            `json:"CompanyCode"`
	DocumentDate                  string                            `json:"DocumentDate"`
	PostingDate                   string                            `json:"PostingDate"`
	TaxDeterminationDate          string                            `json:"TaxDeterminationDate"`
	SupplierInvoiceIDByInvcgParty string                            `json:"SupplierInvoiceIDByInvcgParty"`
	InvoicingParty                string                            `json:"InvoicingParty"`
	DocumentCurrency              string                            `json:"DocumentCurrency"`
	InvoiceGrossAmount            string                            `json:"InvoiceGrossAmount"`
	DocumentHeaderText            string                            `json:"DocumentHeaderText,omitempty"`
	SupplierInvoiceStatus         string                            `json:"SupplierInvoiceStatus,omitempty"`
	AccountingDocumentType        string                            `json:"AccountingDocumentType,omitempty"`
	TaxIsCalculatedAutomatically  bool                              `json:"TaxIsCalculatedAutomatically"`
	PaymentTerms                  string                            `json:"PaymentTerms,omitempty"`
	DueCalculationBaseDate        string                            `json:"DueCalculationBaseDate"`
	AssignmentReference           string                            `json:"AssignmentReference"`
	SupplierPostingLineItemText   string                            `json:"SupplierPostingLineItemText"`
	ToSuplrInvcItemPurOrdRef      []SAPSupplierInvoicePurOrdRefItem `json:"to_SuplrInvcItemPurOrdRef"`
	ToSupplierInvoiceItemGLAcct   []SAPSupplierInvoiceGLAcctItem    `json:"to_SupplierInvoiceItemGLAcct"`
}

type SAPSupplierInvoicePurOrdRefItem struct {
	SupplierInvoiceItem         string `json:"SupplierInvoiceItem"`
	PurchaseOrder               string `json:"PurchaseOrder"`
	PurchaseOrderItem           string `json:"PurchaseOrderItem"`
	DocumentCurrency            string `json:"DocumentCurrency"`
	SupplierInvoiceItemAmount   string `json:"SupplierInvoiceItemAmount"`
	QuantityInPurchaseOrderUnit string `json:"QuantityInPurchaseOrderUnit"`
	PurchaseOrderQuantityUnit   string `json:"PurchaseOrderQuantityUnit"`
	TaxCode                     string `json:"TaxCode"`
	SupplierInvoiceItemText     string `json:"SupplierInvoiceItemText"`
}

type SAPSupplierInvoiceGLAcctItem struct {
	SupplierInvoiceItem       string `json:"SupplierInvoiceItem"`
	DocumentCurrency          string `json:"DocumentCurrency"`
	SupplierInvoiceItemAmount string `json:"SupplierInvoiceItemAmount"`
	DebitCreditCode           string `json:"DebitCreditCode"`
	GLAccount                 string `json:"GLAccount"`
	CostCenter                string `json:"CostCenter,omitempty"`
	TaxCode                   string `json:"TaxCode,omitempty"`
	SupplierInvoiceItemText   string `json:"SupplierInvoiceItemText,omitempty"`
	AssignmentReference       string `json:"AssignmentReference,omitempty"`
}

// UploadRowError menjelaskan kesalahan validasi satu baris upload.
type UploadRowError struct {
	Row     int    `json:"row"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

type ExcelUploadBatch struct {
	ID            int64            `json:"id"`
	FileName      string           `json:"file_name"`
	UploadedBy    string           `json:"uploaded_by"`
	TotalRows     int              `json:"total_rows"`
	TotalInvoices int              `json:"total_invoices"`
	Status        string           `json:"status"` // QUEUED, REJECTED
	Errors        []UploadRowError `json:"errors,omitempty"`
	CreatedAt     time.Time        `json:"created_at"`
}

// ReimbursementGLMapping memetakan kebijakan reimbursement + status CIP ke GL account & budget code.
type ReimbursementGLMapping struct {
	ID         int       `json:"id"`
	PolicyName string    `json:"policy_name" example:"Medical Claim - Outpatient"`
	CIPFlag    string    `json:"cip_flag" example:"CIP"` // CIP / NON_CIP
	GLAccount  string    `json:"gl_account" example:"511006"`
	BudgetCode string    `json:"budget_code" example:"10081"`
	IsActive   bool      `json:"is_active"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// VendorBankAccount merepresentasikan rekening bank vendor (11 field dari OData SAP to_BusinessPartnerBank)
type VendorBankAccount struct {
	ID                       int64     `json:"id,omitempty"`
	VendorCode               string    `json:"vendor_code"`
	BankIdentification       string    `json:"bank_identification"`                   // 4. <d:BankIdentification>
	BankCountryKey           string    `json:"bank_country_key,omitempty"`            // 5. <d:BankCountryKey>
	BankNumber               string    `json:"bank_number,omitempty"`                 // 1. d:BankNumber (Bank Key)
	BankAccount              string    `json:"bank_account"`                          // 2. d:BankAccount (Bank Account)
	SWIFTCode                string    `json:"swift_code,omitempty"`                  // 6. <d:SWIFTCode>
	BankName                 string    `json:"bank_name,omitempty"`                   // 7. <d:BankName>
	BankControlKey           string    `json:"bank_control_key,omitempty"`            // 8. <d:BankControlKey>
	IBAN                     string    `json:"iban,omitempty"`                        // 9. <d:IBAN>
	BankAccountReferenceText string    `json:"bank_account_reference_text,omitempty"` // 10. <d:BankAccountReferenceText>
	BankAccountHolderName    string    `json:"bank_account_holder_name,omitempty"`    // 3. d:BankAccountHolderName
	BankAccountName          string    `json:"bank_account_name,omitempty"`           // 11. <d:BankAccountName>
	IsDefault                bool      `json:"is_default"`
	CreatedAt                time.Time `json:"created_at,omitempty"`
	UpdatedAt                time.Time `json:"updated_at,omitempty"`
}

// EmployeeVendorMapping menyatakan vendor karyawan termasuk CIP atau Non CIP & data rekening bank.
type EmployeeVendorMapping struct {
	VendorCode    string              `json:"vendor_code" example:"VND-5072"`
	CIPFlag       string              `json:"cip_flag" example:"NON_CIP"`
	Email         string              `json:"email,omitempty" example:"vendor@company.com"`
	BankKey       string              `json:"bank_key,omitempty" example:"Mandiri"`
	BankAccount   string              `json:"bank_account,omitempty" example:"1010101"`
	AccountHolder string              `json:"account_holder,omitempty" example:"PT Vendor"`
	Description   string              `json:"description,omitempty"`
	IsActive      bool                `json:"is_active"`
	UpdatedAt     time.Time           `json:"updated_at"`
	BankAccounts  []VendorBankAccount `json:"bank_accounts,omitempty"`
}

// NormalizePolicyName menyamakan penulisan nama kebijakan: huruf kecil, semua jenis tanda pisah
// (-, –, —, karakter rusak) menjadi "-", dan spasi berlebih dirapikan.
func NormalizePolicyName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch r {
		case '–', '—', '‒', '−', '�':
			b.WriteRune('-')
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	out = strings.ReplaceAll(out, " - ", "-")
	out = strings.ReplaceAll(out, "- ", "-")
	return strings.ReplaceAll(out, " -", "-")
}

// NormalizeCIPFlag menerima "CIP", "Non CIP", "NON-CIP", "non_cip", dst. ok=false bila tidak dikenali.
func NormalizeCIPFlag(s string) (string, bool) {
	k := strings.ToUpper(strings.NewReplacer(" ", "", "-", "", "_", "").Replace(strings.TrimSpace(s)))
	switch k {
	case "CIP":
		return "CIP", true
	case "NONCIP":
		return "NON_CIP", true
	}
	return "", false
}

// ===================== SAP -> Maximo (tabel dbo.mxinvoice) =====================

// MxInvoiceRow adalah satu baris tabel interface Maximo dbo.mxinvoice (satu baris = satu line invoice).
// Dokumen mapping: "BPI_MAPPING_API_MAXIMO_to_SAP (FinanceModule)", sheet Invoice & GJ.
type MxInvoiceRow struct {
	CurrencyCode   string     `json:"currencycode"`
	InvoiceDesc    string     `json:"invoicedesc"`
	InvoiceType    string     `json:"invoicetype"` // INVOICE / JOURNAL
	DueDate        *time.Time `json:"duedate"`
	GLPostDate     *time.Time `json:"glpostdate"`
	InvoiceDate    *time.Time `json:"invoicedate"`
	InvoiceNum     string     `json:"invoicenum"`
	Paid           float64    `json:"paid"`
	PaidDate       *time.Time `json:"paiddate"`
	SiteID         string     `json:"siteid"`
	Status         string     `json:"status"`
	Vendor         string     `json:"vendor"`
	BudgetCode     string     `json:"budgetcode"`
	BudgetNum      string     `json:"budgetnum"`
	BPIChargeCode  string     `json:"bpichargecode"`
	BPIChargeValue float64    `json:"bpichargevalue"`
	ItemDesc       string     `json:"itemdesc"`
	BPIGRNNumber   string     `json:"bpigrnnumber"`
	InvoiceLineNum int        `json:"invoicelinenum"`
	InvoiceQty     float64    `json:"invoiceqty"`
	ItemNum        string     `json:"itemnum"`
	LineCost       float64    `json:"linecost"`
	LineType       string     `json:"linetype"`
	POLineNum      *int       `json:"polinenum"`
	PONum          string     `json:"ponum"`
	POSiteID       string     `json:"positeid"`
	TaxCode1       string     `json:"taxcode1"`
	TaxCode2       string     `json:"taxcode2"`
	UnitCost       float64    `json:"unitcost"`
	CostLineNum    string     `json:"costlinenum"` // nomor dokumen SAP (ALN di dokumen mapping)
	GLDebitAcct    string     `json:"gldebitacct"`
	TransID        int64      `json:"transid"`
	TransSeq       int        `json:"transseq"`
}

// MaximoExportMessage adalah satu dokumen SAP (invoice / jurnal) yang akan ditulis ke mxinvoice.
type MaximoExportMessage struct {
	SourceType string         `json:"source_type"` // INVOICE / JOURNAL
	SourceKey  string         `json:"source_key"`  // SupplierInvoice/FiscalYear atau CompanyCode/FiscalYear/AccountingDocument
	Rows       []MxInvoiceRow `json:"rows"`
	Warnings   []string       `json:"warnings,omitempty"`
}

// MaximoExport adalah riwayat penulisan satu dokumen ke Maximo.
type MaximoExport struct {
	SourceType string    `json:"source_type"`
	SourceKey  string    `json:"source_key"`
	Status     string    `json:"status"` // EXPORTED / FAILED
	LineCount  int       `json:"line_count"`
	TransIDs   string    `json:"trans_ids"`
	Error      string    `json:"error,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// ===================== RICEF 8: Asset Acquisition =====================

type AssetAcquisitionRequest struct {
	DocumentNumber     string  `json:"document_number,omitempty" example:"PA-202612-000001"`
	Reference          string  `json:"reference" example:"AQ-2026-0001"`
	CompanyCode        string  `json:"company_code" example:"5110"`
	MasterFixedAsset   string  `json:"master_fixed_asset" example:"50000000"`
	FixedAsset         string  `json:"fixed_asset" example:"0"`
	AssetDescription   string  `json:"asset_description,omitempty"`
	ProfitCenter       string  `json:"profit_center,omitempty"`
	CostCenter         string  `json:"cost_center,omitempty"`
	DocumentDate       string  `json:"document_date" example:"2026-11-05"`
	PostingDate        string  `json:"posting_date" example:"2026-11-05"`
	AssetValueDate     string  `json:"asset_value_date" example:"2026-11-05"`
	ExchangeRateDate   string  `json:"exchange_rate_date" example:"2026-11-25"`
	Amount             float64 `json:"amount" example:"250000000"`
	Currency           string  `json:"currency" example:"IDR"`
	OffsettingAccount  string  `json:"offsetting_account" example:"121112"`
	ItemText           string  `json:"item_text" example:"Pengakuan aset pompa"`
	DocumentHeaderText string  `json:"document_header_text" example:"Pengakuan aset proyek"`
	ParkedBy           string  `json:"parked_by" example:"finance01"`
}

type AssetAcquisition struct {
	ID                 uuid.UUID  `json:"id"`
	DocumentNumber     string     `json:"document_number"`
	Reference          string     `json:"reference"`
	CompanyCode        string     `json:"company_code"`
	MasterFixedAsset   string     `json:"master_fixed_asset"`
	FixedAsset         string     `json:"fixed_asset"`
	AssetDescription   string     `json:"asset_description"`
	ProfitCenter       string     `json:"profit_center"`
	CostCenter         string     `json:"cost_center"`
	DocumentDate       string     `json:"document_date"`
	PostingDate        string     `json:"posting_date"`
	AssetValueDate     string     `json:"asset_value_date"`
	ExchangeRateDate   string     `json:"exchange_rate_date"`
	Amount             float64    `json:"amount"`
	Currency           string     `json:"currency"`
	OffsettingAccount  string     `json:"offsetting_account"`
	ItemText           string     `json:"item_text"`
	DocumentHeaderText string     `json:"document_header_text"`
	Status             string     `json:"status"` // PARKED, APPROVED, POSTED, FAILED, REJECTED
	ParkedBy           string     `json:"parked_by"`
	ApprovedBy         string     `json:"approved_by,omitempty"`
	ApprovedAt         *time.Time `json:"approved_at,omitempty"`
	RejectedBy         string     `json:"rejected_by,omitempty"`
	RejectReason       string     `json:"reject_reason,omitempty"`
	SAPDocumentNo      string     `json:"sap_document_no,omitempty"`
	ErrorMessage       string     `json:"error_message,omitempty"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	PrintedAt          *time.Time `json:"printed_at,omitempty"` // terakhir Print Form dicetak; syarat Approve/Reject
}

// SAPAssetAcquisitionPayload mengikuti spesifikasi mapping dokumen Ricef 8 Mapping Post SAP.xlsx (OData v2/v4 deep insert).
type SAPAssetAcquisitionPayload struct {
	ReferenceDocumentItem        string              `json:"ReferenceDocumentItem"`
	BusinessTransactionType      string              `json:"BusinessTransactionType"`
	CompanyCode                  string              `json:"CompanyCode"`
	MasterFixedAsset             string              `json:"MasterFixedAsset"`
	FixedAsset                   string              `json:"FixedAsset"`
	DocumentDate                 string              `json:"DocumentDate"`
	PostingDate                  string              `json:"PostingDate"`
	AssetValueDate               string              `json:"AssetValueDate"`
	ExchangeRateDate             string              `json:"ExchangeRateDate"`
	DebitCreditCode              string              `json:"DebitCreditCode"`
	FixedAssetYearOfAcqnCode     string              `json:"FixedAssetYearOfAcqnCode"`
	DocumentReferenceID          string              `json:"DocumentReferenceID"`
	AccountingDocumentHeaderText string              `json:"AccountingDocumentHeaderText"`
	TransactionCurrency          string              `json:"TransactionCurrency"`
	AcqnAmtInTransactionCurrency float64             `json:"AcqnAmtInTransactionCurrency"`
	QuantityInBaseUnit           int                 `json:"QuantityInBaseUnit"`
	BaseUnitSAPCode              string              `json:"BaseUnitSAPCode"`
	BaseUnitISOCode              string              `json:"BaseUnitISOCode"`
	AccountingDocumentType       string              `json:"AccountingDocumentType"`
	TradingPartner               string              `json:"TradingPartner"`
	AssignmentReference          string              `json:"AssignmentReference"`
	DocumentItemText             string              `json:"DocumentItemText"`
	OffsettingAccount            string              `json:"OffsettingAccount"`
	PartnerCompanyCode           string              `json:"PartnerCompanyCode"`
	PartnerMasterFixedAsset      string              `json:"PartnerMasterFixedAsset"`
	PartnerFixedAsset            string              `json:"PartnerFixedAsset"`
	Ledger                       []SAPAssetAcqLedger `json:"_Ledger"`
}

type SAPAssetAcqLedger struct {
	Ledger    string                 `json:"Ledger"`
	Valuation []SAPAssetAcqValuation `json:"_Valuation"`
}

type SAPAssetAcqValuation struct {
	AssetDepreciationArea string `json:"AssetDepreciationArea"`
}

type MasterOffsettingAccount struct {
	AccountNo   string    `json:"account_no"`
	Description string    `json:"description"`
	IsActive    bool      `json:"is_active"`
	CreatedAt   time.Time `json:"created_at"`
}

// ApprovalRequest dipakai untuk approve / reject parking aset.
type ApprovalRequest struct {
	By     string `json:"by" example:"manager01"`
	Reason string `json:"reason,omitempty" example:"Nilai tidak sesuai BAST"`
}

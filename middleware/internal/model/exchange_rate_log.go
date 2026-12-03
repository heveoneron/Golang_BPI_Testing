package model

import "time"

// Status satu baris rate di exchange_rate_logs (RICEF 6 Kurs KMK).
const (
	ExRateLogReceived   = "RECEIVED"   // baru diterima, belum diantre ke SAP
	ExRateLogQueued     = "QUEUED"     // sudah masuk dokumen antrean (documents)
	ExRateLogSent       = "SENT"       // SAP mengonfirmasi; ada baris di exchange_rate_transactions
	ExRateLogFailed     = "FAILED"     // SAP menolak (error_data)
	ExRateLogSkipped    = "SKIPPED"    // tidak dikirim (mata uang tidak aktif di whitelist / rate tidak valid)
	ExRateLogSuperseded = "SUPERSEDED" // digantikan kiriman yang lebih baru untuk KMK + mata uang + valid_from yang sama
	ExRateLogDuplicate  = "DUPLICATE"  // kiriman identik dengan kiriman aktif sebelumnya; tidak diantre ulang
)

// ExchangeRateReceipt adalah hasil pencatatan satu kiriman webhook / upload panel ke tabel log.
type ExchangeRateReceipt struct {
	HeaderID      int64   `json:"header_id"`
	ReceiptNo     string  `json:"receipt_no"`
	KMKNumber     string  `json:"kmk_number"`
	LogIDs        []int64 `json:"log_ids"`
	Duplicate     bool    `json:"duplicate"`
	DuplicateOf   string  `json:"duplicate_of,omitempty"`
	SupersededLog int     `json:"superseded_logs"`
}

// ExchangeRateLog adalah satu baris rate di exchange_rate_logs beserta data header kirimannya.
type ExchangeRateLog struct {
	ID              int64      `json:"id"`
	HeaderID        int64      `json:"header_id"`
	ReceiptNo       string     `json:"receipt_no"`
	Event           string     `json:"event"`
	Source          string     `json:"source"`
	ReceivedVia     string     `json:"received_via"`
	ReceivedBy      string     `json:"received_by"`
	ReceivedAt      time.Time  `json:"received_at"`
	KMKNumber       string     `json:"kmk_number"`
	ValidFrom       string     `json:"valid_from"`
	ValidTo         string     `json:"valid_to"`
	DocumentURL     string     `json:"document_url"`
	CurrencyCode    string     `json:"currency_code"`
	CurrencyName    string     `json:"currency_name"`
	Rate            float64    `json:"rate"`
	Unit            int        `json:"unit"`
	RatePerUnit     float64    `json:"rate_per_unit"`
	Change          *float64   `json:"change"`
	Status          string     `json:"status"`
	DocumentNo      string     `json:"document_no"`
	DocumentStatus  string     `json:"document_status"`
	Attempts        int        `json:"attempts"`
	ErrorMessage    string     `json:"error_message"`
	TransactionIDs  []int64    `json:"transaction_ids"`
	SAPDocumentNo   string     `json:"sap_document_no"`
	UpdatedAt       time.Time  `json:"updated_at"`
	LastPostedAt    *time.Time `json:"last_posted_at,omitempty"`
}

// ExchangeRateTransaction adalah kurs yang sudah dikonfirmasi SAP. LogID menunjuk baris rate asal di exchange_rate_logs.
type ExchangeRateTransaction struct {
	ID               int64     `json:"id"`
	LogID            int64     `json:"log_id"`
	HeaderID         int64     `json:"header_id"`
	ReceiptNo        string    `json:"receipt_no"`
	ReceivedAt       time.Time `json:"received_at"`
	KMKNumber        string    `json:"kmk_number"`
	ValidFrom        string    `json:"valid_from"`
	ValidTo          string    `json:"valid_to"`
	CurrencyCode     string    `json:"currency_code"`
	SourceCurrency   string    `json:"source_currency"`
	TargetCurrency   string    `json:"target_currency"`
	ExchangeRateType string    `json:"exchange_rate_type"`
	Quotation        string    `json:"quotation"`
	EffectiveDate    string    `json:"effective_date"`
	KMKRate          float64   `json:"kmk_rate"`
	KMKUnit          int       `json:"kmk_unit"`
	KMKRatePerUnit   float64   `json:"kmk_rate_per_unit"`
	SAPRate          float64   `json:"sap_rate"`
	IsReverse        bool      `json:"is_reverse"`
	DocumentNo       string    `json:"document_no"`
	SAPDocumentNo    string    `json:"sap_document_no"`
	PostedAt         time.Time `json:"posted_at"`
}

// ExchangeRateBatchItem memetakan satu sub-request $batch ke baris rate log asalnya.
// Disimpan di documents.raw_payload ("items") agar hook setelah push bisa mengisi exchange_rate_transactions.
type ExchangeRateBatchItem struct {
	RequestID        string  `json:"request_id"`
	LogID            int64   `json:"log_id"`
	IsReverse        bool    `json:"is_reverse"`
	CurrencyCode     string  `json:"currency_code"`
	SourceCurrency   string  `json:"source_currency"`
	TargetCurrency   string  `json:"target_currency"`
	ExchangeRateType string  `json:"exchange_rate_type"`
	Quotation        string  `json:"quotation"`
	EffectiveDate    string  `json:"effective_date"`
	SAPRate          float64 `json:"sap_rate"`
}

package models

import (
	"strconv"
	"strings"
	"time"
)

// Tabel kurs KMK dimiliki & dimigrasi oleh Engine (exchange_rate_log_headers, exchange_rate_logs,
// exchange_rate_transactions). Panel hanya membaca lewat query join; struct ini bukan model AutoMigrate.

// ExchangeRateLog adalah satu baris rate di exchange_rate_logs beserta data kiriman (header)-nya.
type ExchangeRateLog struct {
	ID             int64      `gorm:"column:id" json:"id"`
	HeaderID       int64      `gorm:"column:header_id" json:"header_id"`
	ReceiptNo      string     `gorm:"column:receipt_no" json:"receipt_no"`
	Source         string     `gorm:"column:source" json:"source"`
	ReceivedVia    string     `gorm:"column:received_via" json:"received_via"`
	ReceivedBy     string     `gorm:"column:received_by" json:"received_by"`
	ReceivedAt     time.Time  `gorm:"column:received_at" json:"received_at"`
	KMKNumber      string     `gorm:"column:kmk_number" json:"kmk_number"`
	ValidFrom      *time.Time `gorm:"column:valid_from" json:"valid_from"`
	ValidTo        *time.Time `gorm:"column:valid_to" json:"valid_to"`
	DocumentURL    string     `gorm:"column:document_url" json:"document_url"`
	CurrencyCode   string     `gorm:"column:currency_code" json:"currency_code"`
	CurrencyName   string     `gorm:"column:currency_name" json:"currency_name"`
	Rate           float64    `gorm:"column:rate" json:"rate"`
	Unit           int        `gorm:"column:unit" json:"unit"`
	RatePerUnit    *float64   `gorm:"column:rate_per_unit" json:"rate_per_unit"`
	Change         *float64   `gorm:"column:change" json:"change"`
	Status         string     `gorm:"column:status" json:"status"`
	DocumentNo     string     `gorm:"column:document_no" json:"document_no"`
	DocumentStatus string     `gorm:"column:document_status" json:"document_status"`
	Attempts       int        `gorm:"column:attempts" json:"attempts"`
	ErrorMessage   string     `gorm:"column:error_message" json:"error_message"`
	TransactionIDs string     `gorm:"column:transaction_ids" json:"transaction_ids"` // daftar id transaksi dipisah koma
	UpdatedAt      time.Time  `gorm:"column:updated_at" json:"updated_at"`
}

func (e ExchangeRateLog) HasChange() bool { return e.Change != nil }

func (e ExchangeRateLog) ChangeVal() float64 {
	if e.Change == nil {
		return 0
	}
	return *e.Change
}

func (e ExchangeRateLog) RatePerUnitVal() float64 {
	if e.RatePerUnit == nil {
		return e.Rate
	}
	return *e.RatePerUnit
}

// TransactionIDList mengembalikan id transaksi SAP yang berasal dari baris log ini.
func (e ExchangeRateLog) TransactionIDList() []int64 {
	var out []int64
	for _, p := range strings.Split(e.TransactionIDs, ",") {
		if id, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil {
			out = append(out, id)
		}
	}
	return out
}

// ExchangeRateTransaction adalah kurs yang sudah dikonfirmasi SAP; LogID menunjuk baris rate asal.
type ExchangeRateTransaction struct {
	ID               int64      `gorm:"column:id" json:"id"`
	LogID            int64      `gorm:"column:log_id" json:"log_id"`
	HeaderID         int64      `gorm:"column:header_id" json:"header_id"`
	ReceiptNo        string     `gorm:"column:receipt_no" json:"receipt_no"`
	ReceivedVia      string     `gorm:"column:received_via" json:"received_via"`
	KMKNumber        string     `gorm:"column:kmk_number" json:"kmk_number"`
	ValidFrom        *time.Time `gorm:"column:valid_from" json:"valid_from"`
	ValidTo          *time.Time `gorm:"column:valid_to" json:"valid_to"`
	CurrencyCode     string     `gorm:"column:currency_code" json:"currency_code"`
	SourceCurrency   string     `gorm:"column:source_currency" json:"source_currency"`
	TargetCurrency   string     `gorm:"column:target_currency" json:"target_currency"`
	ExchangeRateType string     `gorm:"column:exchange_rate_type" json:"exchange_rate_type"`
	Quotation        string     `gorm:"column:quotation" json:"quotation"`
	EffectiveDate    *time.Time `gorm:"column:effective_date" json:"effective_date"`
	KMKRate          float64    `gorm:"column:kmk_rate" json:"kmk_rate"`
	KMKUnit          int        `gorm:"column:kmk_unit" json:"kmk_unit"`
	SAPRate          float64    `gorm:"column:sap_rate" json:"sap_rate"`
	IsReverse        bool       `gorm:"column:is_reverse" json:"is_reverse"`
	DocumentNo       string     `gorm:"column:document_no" json:"document_no"`
	SAPDocumentNo    string     `gorm:"column:sap_document_no" json:"sap_document_no"`
	PostedAt         time.Time  `gorm:"column:posted_at" json:"posted_at"`
}

// ExchangeRateSummary merangkum kartu statistik halaman Kurs.
type ExchangeRateSummary struct {
	TotalLogs         int64
	TotalTransactions int64
	TotalCurrencies   int64
	PendingCount      int64
	FailedCount       int64
	LatestKMK         string
	LastReceived      time.Time
	HasData           bool
}

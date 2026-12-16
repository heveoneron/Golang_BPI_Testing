package service

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// ValidationError menandai kesalahan input (dipetakan ke HTTP 400 / 422 oleh controller).
type ValidationError struct {
	Messages []string
}

func (e *ValidationError) Error() string {
	return strings.Join(e.Messages, "; ")
}

func newValidation(msgs ...string) error {
	return &ValidationError{Messages: msgs}
}

// FinanceService menangani RICEF 1-9 (finance integration).
type FinanceService struct {
	PGRepo    *repository.PostgresRepository
	SAPClient *client.SAPClient
	SyncSvc   *SyncService
	// MaximoWriter menulis ke dbo.mxinvoice (nil bila SQL Server Maximo tidak dikonfigurasi).
	MaximoWriter MaximoInvoiceWriter
	// InventoryReader membaca staging Maximo [axinvissue]/[axinvtrans] untuk RICEF 2.
	InventoryReader InventoryStagingReader
	// outOfScopeInventory mengingat referensi GI/ADJ dengan valuation class di luar cakupan
	// agar tidak dicek ulang ke SAP setiap siklus (hilang saat restart).
	outOfScopeInventory sync.Map
}

func NewFinanceService(pgRepo *repository.PostgresRepository, sapClient *client.SAPClient) *FinanceService {
	setDefaultsSource(pgRepo)
	return &FinanceService{PGRepo: pgRepo, SAPClient: sapClient}
}

// defaultsSource dipakai fungsi validasi murni (tanpa receiver) untuk membaca menu Default Value.
var (
	defaultsMu     sync.RWMutex
	defaultsSource *repository.PostgresRepository
)

func setDefaultsSource(r *repository.PostgresRepository) {
	if r == nil {
		return
	}
	defaultsMu.Lock()
	defaultsSource = r
	defaultsMu.Unlock()
}

// defaultValue membaca nilai menu Default Value (sap_default_values); tanpa database = nilai awal.
func defaultValue(key string) string {
	defaultsMu.RLock()
	r := defaultsSource
	defaultsMu.RUnlock()
	return r.Default(context.Background(), key)
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

// DefaultCompanyCode adalah company code modul finance: menu Default Value key FIN_COMPANY_CODE
// (seed awal dari env FIN_COMPANY_CODE, default 1000).
func DefaultCompanyCode() string {
	return defaultValue("FIN_COMPANY_CODE")
}

// ErrValuationClassOutOfScope menandai item dengan valuation class di luar daftar yang diposting (bukan error data).
var ErrValuationClassOutOfScope = errors.New("valuation class di luar cakupan jurnal GI/Stock Adj")

// ValuationClassInScope: hanya valuation class pada FIN_GI_VALUATION_CLASSES (default S001–S011) yang dijurnal.
func ValuationClassInScope(vc string) bool {
	return envSet("FIN_GI_VALUATION_CLASSES", "S001,S002,S003,S004,S005,S006,S007,S008,S009,S010,S011")[strings.ToUpper(strings.TrimSpace(vc))]
}

func validDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// truncateRunes memotong string tanpa merusak karakter UTF-8.
func truncateRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func shortID() string {
	return strings.ToUpper(strings.ReplaceAll(uuid.New().String(), "-", "")[:10])
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// ===================== RICEF 1: Budget =====================

// BudgetCombination membentuk kunci pagu [MainAccount]-[BudgetCode], contoh 513043-28011
// (dokumen BPI_MAPPING_API_MAXIMO_to_SAP FinanceModule, sheet Budget).
func BudgetCombination(mainAccount, budgetCode string) string {
	return fmt.Sprintf("%s-%s", strings.TrimSpace(mainAccount), strings.TrimSpace(budgetCode))
}

// SupplementBudget mencatat penambahan pagu dan mengantrekan pengiriman ke SAP.
func (f *FinanceService) SupplementBudget(ctx context.Context, req model.BudgetSupplementRequest) (*model.BudgetAdjustment, error) {
	var errs []string
	if strings.TrimSpace(req.MainAccount) == "" {
		errs = append(errs, "main_account is required")
	}
	if strings.TrimSpace(req.BudgetCode) == "" {
		errs = append(errs, "budget_code is required")
	}
	if req.Amount <= 0 {
		errs = append(errs, "amount must be greater than 0")
	}
	if len(errs) > 0 {
		return nil, newValidation(errs...)
	}
	if req.Year == 0 {
		req.Year = time.Now().Year()
	}
	adj := &model.BudgetAdjustment{
		DocumentNo:     "BDG-SUP-" + shortID(),
		AdjustmentType: "SUPPLEMENT",
		BudgetYear:     req.Year,
		ToCombination:  BudgetCombination(req.MainAccount, req.BudgetCode),
		Amount:         round2(req.Amount),
		Reason:         req.Reason,
		RequestedBy:    req.RequestedBy,
	}
	payload := model.SAPBudgetPayload{
		AdjustmentType:    "SUPPLEMENT",
		FiscalYear:        fmt.Sprintf("%d", req.Year),
		BudgetCombination: adj.ToCombination,
		MainAccount:       strings.TrimSpace(req.MainAccount),
		BudgetCode:        strings.TrimSpace(req.BudgetCode),
		CostCenter:        strings.TrimSpace(req.CostCenter),
		Amount:            adj.Amount,
		Reason:            req.Reason,
		ExternalReference: adj.DocumentNo,
	}
	return f.saveBudgetAdjustment(ctx, adj, req, payload)
}

// TransferBudget mencatat pemindahan pagu; pagu asal langsung ditahan sampai SAP mengonfirmasi.
func (f *FinanceService) TransferBudget(ctx context.Context, req model.BudgetTransferRequest) (*model.BudgetAdjustment, error) {
	var errs []string
	if strings.TrimSpace(req.FromMainAccount) == "" || strings.TrimSpace(req.FromBudgetCode) == "" {
		errs = append(errs, "from_main_account and from_budget_code are required")
	}
	if strings.TrimSpace(req.ToMainAccount) == "" || strings.TrimSpace(req.ToBudgetCode) == "" {
		errs = append(errs, "to_main_account and to_budget_code are required")
	}
	if req.Amount <= 0 {
		errs = append(errs, "amount must be greater than 0")
	}
	from := BudgetCombination(req.FromMainAccount, req.FromBudgetCode)
	to := BudgetCombination(req.ToMainAccount, req.ToBudgetCode)
	if from == to {
		errs = append(errs, "source and target must differ")
	}
	if len(errs) > 0 {
		return nil, newValidation(errs...)
	}
	if req.Year == 0 {
		req.Year = time.Now().Year()
	}
	adj := &model.BudgetAdjustment{
		DocumentNo:      "BDG-TRF-" + shortID(),
		AdjustmentType:  "TRANSFER",
		BudgetYear:      req.Year,
		FromCombination: from,
		ToCombination:   to,
		Amount:          round2(req.Amount),
		Reason:          req.Reason,
		RequestedBy:     req.RequestedBy,
	}
	payload := model.SAPBudgetPayload{
		AdjustmentType:    "TRANSFER",
		FiscalYear:        fmt.Sprintf("%d", req.Year),
		BudgetCombination: to,
		MainAccount:       strings.TrimSpace(req.ToMainAccount),
		BudgetCode:        strings.TrimSpace(req.ToBudgetCode),
		SenderMainAccount: strings.TrimSpace(req.FromMainAccount),
		SenderBudgetCode:  strings.TrimSpace(req.FromBudgetCode),
		Amount:            adj.Amount,
		Reason:            req.Reason,
		ExternalReference: adj.DocumentNo,
	}
	return f.saveBudgetAdjustment(ctx, adj, req, payload)
}

func (f *FinanceService) saveBudgetAdjustment(ctx context.Context, adj *model.BudgetAdjustment, raw interface{}, payload model.SAPBudgetPayload) (*model.BudgetAdjustment, error) {
	if err := f.PGRepo.CreateBudgetAdjustment(ctx, adj); err != nil {
		if strings.Contains(err.Error(), "pagu asal") {
			return nil, newValidation(err.Error())
		}
		return nil, err
	}
	rawBytes, _ := json.Marshal(raw)
	sapBytes, _ := json.Marshal(payload)
	if err := f.PGRepo.QueueDocument(ctx, model.Document{
		DocType: model.DocTypeBudget, DocumentNo: adj.DocumentNo, RawPayload: rawBytes, SAPPayload: sapBytes,
	}); err != nil {
		_ = f.PGRepo.FailBudgetAdjustment(ctx, adj.DocumentNo, "could not queue document: "+err.Error())
		return nil, err
	}
	_ = f.PGRepo.InsertIntegrationLog(ctx, "GRP-BUDGET-"+adj.DocumentNo, "MIDDLEWARE", "MIDDLEWARE", model.DocTypeBudget, adj.DocumentNo, "RECEIVED", "",
		fmt.Sprintf("Budget %s %.2f queued (%s -> %s)", adj.AdjustmentType, adj.Amount, adj.FromCombination, adj.ToCombination))
	return adj, nil
}

// ===================== RICEF 2: Journal Entry GI =====================

// ValidateJournalEntry memeriksa kelengkapan dan keseimbangan jurnal, serta mengisi default.
func ValidateJournalEntry(req *model.JournalEntryRequest) error {
	var errs []string
	req.Reference = strings.TrimSpace(req.Reference)
	if req.Reference == "" {
		errs = append(errs, "reference is required")
	} else if len(req.Reference) > 40 {
		errs = append(errs, "reference is limited to 40 characters")
	} else if strings.Contains(req.Reference, "|") {
		errs = append(errs, "reference cannot contain '|'")
	}
	if req.CompanyCode == "" {
		req.CompanyCode = DefaultCompanyCode()
	}
	if req.DocumentType == "" {
		req.DocumentType = defaultValue("JE_DEFAULT_DOC_TYPE")
	}
	if req.Currency == "" {
		req.Currency = defaultValue("JE_DEFAULT_CURRENCY")
	}
	req.Reference1 = strings.TrimSpace(req.Reference1)
	if req.Reference1 == "" {
		req.Reference1 = truncateRunes(req.Reference, 20)
	} else if len(req.Reference1) > 20 {
		errs = append(errs, "reference1 is limited to 20 characters")
	}
	if len(strings.TrimSpace(req.Reference2)) > 10 {
		errs = append(errs, "reference2 is limited to 10 characters")
	}
	if !validDate(req.DocumentDate) {
		errs = append(errs, "document_date must be YYYY-MM-DD")
	}
	if !validDate(req.PostingDate) {
		errs = append(errs, "posting_date must be YYYY-MM-DD")
	}
	if len(req.Items) < 2 {
		errs = append(errs, "a journal needs at least 2 lines (debit and credit)")
	}
	var debit, credit float64
	for i := range req.Items {
		it := &req.Items[i]
		n := i + 1
		it.DebitCredit = strings.ToUpper(strings.TrimSpace(it.DebitCredit))
		if strings.TrimSpace(it.GLAccount) == "" {
			errs = append(errs, fmt.Sprintf("line %d: gl_account is required", n))
		}
		if it.Amount <= 0 {
			errs = append(errs, fmt.Sprintf("line %d: amount must be greater than 0", n))
		}
		switch it.DebitCredit {
		case "S":
			debit += it.Amount
		case "H":
			credit += it.Amount
		default:
			errs = append(errs, fmt.Sprintf("line %d: debit_credit must be S (debit) or H (credit)", n))
		}
	}
	if round2(debit) != round2(credit) {
		errs = append(errs, fmt.Sprintf("journal does not balance: debit %.2f, credit %.2f", debit, credit))
	}
	if len(errs) > 0 {
		return newValidation(errs...)
	}
	return nil
}

type soapAmount struct {
	Currency string `xml:"currencyCode,attr"`
	Value    string `xml:",chardata"`
}

type soapAccountAssignment struct {
	CostCenter string `xml:"CostCenter"`
}

type soapJEItem struct {
	ReferenceDocumentItem       int                    `xml:"ReferenceDocumentItem"`
	GLAccount                   string                 `xml:"GLAccount"`
	AmountInTransactionCurrency soapAmount             `xml:"AmountInTransactionCurrency"`
	DebitCreditCode             string                 `xml:"DebitCreditCode"`
	DocumentItemText            string                 `xml:"DocumentItemText,omitempty"`
	Material                    string                 `xml:"Material,omitempty"`
	AccountAssignment           *soapAccountAssignment `xml:"AccountAssignment,omitempty"`
}

type soapMessageHeader struct {
	ID               string `xml:"ID"`
	CreationDateTime string `xml:"CreationDateTime"`
}

// soapJournalEntry mengikuti urutan elemen template "BPI - Payload API Journal Entry BPI.txt".
type soapJournalEntry struct {
	OriginalReferenceDocumentType          string       `xml:"OriginalReferenceDocumentType"`
	OriginalReferenceDocument              string       `xml:"OriginalReferenceDocument"`
	OriginalReferenceDocumentLogicalSystem string       `xml:"OriginalReferenceDocumentLogicalSystem"`
	BusinessTransactionType                string       `xml:"BusinessTransactionType"`
	AccountingDocumentType                 string       `xml:"AccountingDocumentType"`
	DocumentReferenceID                    string       `xml:"DocumentReferenceID"`
	DocumentHeaderText                     string       `xml:"DocumentHeaderText,omitempty"`
	CreatedByUser                          string       `xml:"CreatedByUser,omitempty"`
	CompanyCode                            string       `xml:"CompanyCode"`
	DocumentDate                           string       `xml:"DocumentDate"`
	PostingDate                            string       `xml:"PostingDate"`
	Reference1InDocumentHeader             string       `xml:"Reference1InDocumentHeader,omitempty"`
	Reference2InDocumentHeader             string       `xml:"Reference2InDocumentHeader,omitempty"`
	Item                                   []soapJEItem `xml:"Item"`
}

type soapJECreateRequest struct {
	MessageHeader soapMessageHeader `xml:"MessageHeader"`
	JournalEntry  soapJournalEntry  `xml:"JournalEntry"`
}

type soapJEBulk struct {
	MessageHeader             soapMessageHeader     `xml:"MessageHeader"`
	JournalEntryCreateRequest []soapJECreateRequest `xml:"JournalEntryCreateRequest"`
}

type soapEnvelope struct {
	XMLName xml.Name `xml:"soapenv:Envelope"`
	SoapNS  string   `xml:"xmlns:soapenv,attr"`
	SfinNS  string   `xml:"xmlns:sfin,attr"`
	Header  struct{} `xml:"soapenv:Header"`
	Body    struct {
		Request soapJEBulk `xml:"sfin:JournalEntryBulkCreateRequest"`
	} `xml:"soapenv:Body"`
}

// BuildJournalEntrySOAP membangun envelope JournalEntryBulkCreateRequest (SAP_COM_0002).
// Struktur harus dicocokkan dengan template "BPI - Payload API Journal Entry BPI.txt" sebelum UAT.
func BuildJournalEntrySOAP(req model.JournalEntryRequest, now time.Time) (string, error) {
	created := now.UTC().Format("2006-01-02T15:04:05Z")
	msgID := func() string { return "MW" + strings.ReplaceAll(uuid.New().String(), "-", "") }

	items := make([]soapJEItem, 0, len(req.Items))
	for i, it := range req.Items {
		amount := round2(it.Amount)
		if it.DebitCredit == "H" {
			amount = -amount
		}
		item := soapJEItem{
			ReferenceDocumentItem:       i + 1,
			GLAccount:                   strings.TrimSpace(it.GLAccount),
			AmountInTransactionCurrency: soapAmount{Currency: req.Currency, Value: fmt.Sprintf("%.2f", amount)},
			DebitCreditCode:             it.DebitCredit,
			DocumentItemText:            truncateRunes(it.ItemText, 50),
			Material:                    strings.TrimSpace(it.Material),
		}
		if cc := strings.TrimSpace(it.CostCenter); cc != "" {
			item.AccountAssignment = &soapAccountAssignment{CostCenter: cc}
		}
		items = append(items, item)
	}

	docRefID := truncateRunes(req.Reference, 16)
	if strings.EqualFold(req.DocumentType, "WL") || strings.EqualFold(req.DocumentType, "WA") {
		// Sesuai FSD GI & Stock Adjustment: DocumentReferenceID dikosongkan (tidak diisi matusetransid/invtransid).
		docRefID = ""
	}

	var env soapEnvelope
	env.SoapNS = "http://schemas.xmlsoap.org/soap/envelope/"
	env.SfinNS = "http://sap.com/xi/SAPSCORE/SFIN"
	env.Body.Request = soapJEBulk{
		MessageHeader: soapMessageHeader{ID: msgID(), CreationDateTime: created},
		JournalEntryCreateRequest: []soapJECreateRequest{{
			MessageHeader: soapMessageHeader{ID: msgID(), CreationDateTime: created},
			JournalEntry: soapJournalEntry{
				// Template BPI mengosongkan OriginalReferenceDocument & LogicalSystem (diisi SAP).
				OriginalReferenceDocumentType:          "BKPFF",
				OriginalReferenceDocument:              "",
				OriginalReferenceDocumentLogicalSystem: os.Getenv("FIN_LOGICAL_SYSTEM"),
				BusinessTransactionType:                "RFBU",
				AccountingDocumentType:                 req.DocumentType,
				DocumentReferenceID:                    docRefID,
				DocumentHeaderText:                     truncateRunes(req.HeaderText, 25),
				CreatedByUser:                          envOr("FIN_JE_CREATED_BY_USER", "CC0000000002"),
				CompanyCode:                            req.CompanyCode,
				DocumentDate:                           req.DocumentDate,
				PostingDate:                            req.PostingDate,
				Reference1InDocumentHeader:             truncateRunes(req.Reference1, 20),
				Reference2InDocumentHeader:             truncateRunes(req.Reference2, 10),
				Item:                                   items,
			},
		}},
	}
	out, err := xml.MarshalIndent(env, "", "  ")
	if err != nil {
		return "", err
	}
	return xml.Header + string(out), nil
}

// journalBudgetLines menjumlahkan baris debit per kombinasi [GL account]-[budget code].
func journalBudgetLines(req model.JournalEntryRequest) map[string]float64 {
	out := map[string]float64{}
	for _, it := range req.Items {
		if it.DebitCredit != "S" || strings.TrimSpace(it.GLAccount) == "" || strings.TrimSpace(it.BudgetCode) == "" {
			continue
		}
		out[BudgetCombination(it.GLAccount, it.BudgetCode)] += it.Amount
	}
	return out
}

// CreateJournalEntry memvalidasi jurnal, menahan pagu, lalu mengantrekan pengiriman SOAP.
func (f *FinanceService) CreateJournalEntry(ctx context.Context, req model.JournalEntryRequest) (string, error) {
	if err := ValidateJournalEntry(&req); err != nil {
		return "", err
	}
	isInventoryDoc := strings.EqualFold(req.DocumentType, "WL") || strings.EqualFold(req.DocumentType, "WA")
	if !isInventoryDoc {
		if status, found, err := f.PGRepo.GetDocumentStatus(ctx, model.DocTypeJournalGI, req.Reference); err != nil {
			return "", err
		} else if found && status == "success" {
			return "", repository.ErrAlreadyPosted
		} else if found && (status == "processing") {
			return "", newValidation("a journal with the same reference is being sent to SAP")
		}
	}

	year := time.Now().Year()
	if t, err := time.Parse("2006-01-02", req.PostingDate); err == nil {
		year = t.Year()
	}
	for combo, amount := range journalBudgetLines(req) {
		ok, err := f.PGRepo.CheckAndLockBudget(ctx, combo, year, model.DocTypeJournalGI, req.Reference+"|"+combo, round2(amount))
		if !ok || err != nil {
			_ = f.PGRepo.ReleaseBudgetLocks(ctx, model.DocTypeJournalGI, req.Reference)
			if err == nil {
				err = fmt.Errorf("budget lock rejected")
			}
			return "", newValidation(fmt.Sprintf("pagu %s: %v", combo, err))
		}
	}

	envelope, err := BuildJournalEntrySOAP(req, time.Now())
	if err != nil {
		_ = f.PGRepo.ReleaseBudgetLocks(ctx, model.DocTypeJournalGI, req.Reference)
		return "", err
	}
	rawBytes, _ := json.Marshal(req)
	sapBytes, _ := json.Marshal(envelope)
	doc := model.Document{
		DocType: model.DocTypeJournalGI, DocumentNo: req.Reference, FlowType: "forward",
		GroupID: "GRP-JOURNAL_GI-" + req.Reference, RawPayload: rawBytes, SAPPayload: sapBytes, Status: "pending", SyncBackStatus: "pending",
	}
	var queueErr error
	if isInventoryDoc {
		queueErr = f.PGRepo.UpsertCoreDocument(ctx, doc)
	} else {
		queueErr = f.PGRepo.QueueDocument(ctx, doc)
	}
	if queueErr != nil {
		_ = f.PGRepo.ReleaseBudgetLocks(ctx, model.DocTypeJournalGI, req.Reference)
		return "", queueErr
	}
	_ = f.PGRepo.InsertIntegrationLog(ctx, "GRP-JOURNAL_GI-"+req.Reference, "SOURCE", "MIDDLEWARE", model.DocTypeJournalGI, req.Reference, "RECEIVED", "",
		fmt.Sprintf("GI journal entry with %d line(s) queued for SOAP", len(req.Items)))
	return req.Reference, nil
}

func formatJournalQuantity(qty float64) string {
	return strconv.FormatFloat(qty, 'f', -1, 64)
}

// DetermineJournalEntryFromGIOrAdj membangun JournalEntryRequest untuk Goods Issue atau Stock Adjustment
// sesuai Enhancement Specification DJ-MM-ENH-ZME003:
// 1. Get Valuation Class dari input atau query OData SAP A_Product/to_Valuation
// 2. Lookup Akun GL & Cost Center dari tabel matriks valuation_class_gl_mappings
// 3. Tentukan Debit/Credit dan Cost Center:
//    - Goods Issue: DocType WL, Inventory H (tanpa CC), Goods Issue S (dengan CC)
//    - Stock Adjustment Positif: DocType WA, Inventory S (tanpa CC), Stock Adj H (dengan CC)
//    - Stock Adjustment Negatif: DocType WA, Inventory H (tanpa CC), Stock Adj S (dengan CC)
func (f *FinanceService) DetermineJournalEntryFromGIOrAdj(ctx context.Context, input model.GIOrAdjustmentInput) (model.JournalEntryRequest, error) {
	ref := strings.TrimSpace(input.Reference)
	if ref == "" {
		return model.JournalEntryRequest{}, fmt.Errorf("transaction reference is required")
	}

	itemNum := strings.TrimSpace(input.ItemNum)
	if itemNum == "" {
		return model.JournalEntryRequest{}, fmt.Errorf("item_num is required")
	}

	// 1. Dapatkan Valuation Class
	valClass := strings.ToUpper(strings.TrimSpace(input.ValuationClass))
	unitCost := input.UnitCost
	priceCurrency := ""
	needPrice := input.TotalAmount == 0 && unitCost <= 0
	if valClass == "" || needPrice {
		if f.SAPClient == nil || f.PGRepo == nil {
			return model.JournalEntryRequest{}, fmt.Errorf("valuation class or price for item %s is unavailable and the SAP client is not configured", itemNum)
		}
		ep, err := f.PGRepo.GetSAPEndpointByCode(ctx, envOr("FIN_PRODUCT_ENDPOINT_CODE", "PRODUCT"))
		if err != nil || ep == nil {
			return model.JournalEntryRequest{}, fmt.Errorf("SAP PRODUCT endpoint not found for valuation lookup of item %s", itemNum)
		}
		val, err := f.SAPClient.GetProductValuation(ep, itemNum)
		if err != nil {
			return model.JournalEntryRequest{}, fmt.Errorf("valuation lookup for item %s failed: %w", itemNum, err)
		}
		if valClass == "" {
			valClass = strings.ToUpper(val.Class)
		}
		if needPrice {
			unitCost = val.UnitPrice
			priceCurrency = val.Currency
		}
	}

	if !ValuationClassInScope(valClass) {
		return model.JournalEntryRequest{}, fmt.Errorf("%w: %s (item %s)", ErrValuationClassOutOfScope, valClass, itemNum)
	}

	// 2. Lookup matriks pemetaan Valuation Class -> GL & Cost Center (Material Config, lalu tabel FSD)
	mapping, err := f.PGRepo.GetValuationClassGLMapping(ctx, valClass)
	if err != nil {
		return model.JournalEntryRequest{}, fmt.Errorf("no GL mapping for valuation class %s: %w", valClass, err)
	}

	// 3. Tentukan nominal transaksi
	amount := math.Abs(input.TotalAmount)
	if amount == 0 && unitCost > 0 {
		amount = math.Abs(input.Quantity) * unitCost
	}
	amount = round2(amount)
	if amount <= 0 {
		return model.JournalEntryRequest{}, fmt.Errorf("transaction %s amount is zero: quantity or valuation price of item %s is empty", ref, itemNum)
	}

	// Tanggal transaksi
	transDate := strings.TrimSpace(input.TransDate)
	if transDate == "" {
		transDate = time.Now().Format("2006-01-02")
	}
	docDate := input.DocumentDate
	if docDate == "" {
		docDate = transDate
	}
	postingDate := input.PostingDate
	if postingDate == "" {
		postingDate = transDate
	}

	companyCode := strings.TrimSpace(input.CompanyCode)
	if companyCode == "" {
		companyCode = DefaultCompanyCode()
	}

	ccy := strings.ToUpper(strings.TrimSpace(input.Currency))
	if ccy == "" {
		// Nominal dari harga valuasi SAP harus memakai mata uang harga itu sendiri.
		ccy = firstNonEmpty(priceCurrency, envOr("FIN_GI_CURRENCY", "USD"))
	}

	// 4. Determinasi Akun, Debit/Credit, DocType, dan Header Text
	txType := strings.ToUpper(strings.TrimSpace(input.TransactionType))
	isReturn := txType == "GOODS_RETURN" || txType == "RETURN"
	isGI := isReturn || txType == "GOODS_ISSUE" || txType == "GI" || txType == "WL"

	var docType string
	var headerText string
	var items []model.JournalEntryItem
	qtyText := formatJournalQuantity(input.Quantity)

	if isGI {
		// Goods Issue: AccountingDocumentType = "WL". Pengembalian (RETURN) membalik debit/kredit.
		docType = "WL"
		headerText = "Goods Issue"
		invDC, giDC := "H", "S"
		if isReturn {
			headerText = "Goods Return"
			invDC, giDC = "S", "H"
		}

		// Baris 1: Inventory Posting, TANPA Cost Center; DocumentItemText=qty & Material=itemnum hanya di akun inventory
		items = append(items, model.JournalEntryItem{
			GLAccount:   mapping.InventoryPostingGL,
			Amount:      amount,
			DebitCredit: invDC,
			CostCenter:  "", // Larangan: Inventory Posting tidak ditempel Cost Center
			ItemText:    qtyText,
			Material:    itemNum,
		})

		// Baris 2: Goods Issue Expense, DENGAN Cost Center (DocumentItemText dikosongkan agar tidak tercetak di SAP)
		items = append(items, model.JournalEntryItem{
			GLAccount:   mapping.GoodsIssueGL,
			Amount:      amount,
			DebitCredit: giDC,
			CostCenter:  mapping.CostCenter,
			ItemText:    "",
		})
	} else {
		// Stock Adjustment: AccountingDocumentType = "WA"
		docType = "WA"
		headerText = "Stock Adjustment"

		isNegativeAdj := input.Quantity < 0 || (input.Quantity == 0 && input.TotalAmount < 0)
		if !isNegativeAdj {
			// Positif (Surplus): Inventory Posting Debit (S) tanpa CC, Stock Adj Kredit (H) dengan CC
			items = append(items, model.JournalEntryItem{
				GLAccount:   mapping.InventoryPostingGL,
				Amount:      amount,
				DebitCredit: "S",
				CostCenter:  "", // Tanpa Cost Center
				ItemText:    qtyText,
				Material:    itemNum,
			})
			items = append(items, model.JournalEntryItem{
				GLAccount:   mapping.StockAdjGL,
				Amount:      amount,
				DebitCredit: "H",
				CostCenter:  mapping.CostCenter,
				ItemText:    "",
			})
		} else {
			// Negatif (Defisit): Inventory Posting Kredit (H) tanpa CC, Stock Adj Debit (S) dengan CC
			items = append(items, model.JournalEntryItem{
				GLAccount:   mapping.InventoryPostingGL,
				Amount:      amount,
				DebitCredit: "H",
				CostCenter:  "", // Tanpa Cost Center
				ItemText:    qtyText,
				Material:    itemNum,
			})
			items = append(items, model.JournalEntryItem{
				GLAccount:   mapping.StockAdjGL,
				Amount:      amount,
				DebitCredit: "S",
				CostCenter:  mapping.CostCenter,
				ItemText:    "",
			})
		}
	}

	req := model.JournalEntryRequest{
		Reference:    ref,
		CompanyCode:  companyCode,
		DocumentType: docType,
		DocumentDate: docDate,
		PostingDate:  postingDate,
		Currency:     ccy,
		HeaderText:   headerText,
		Reference1:   input.Reference1,
		Reference2:   input.Reference2,
		Items:        items,
	}

	return req, nil
}

// ProcessGoodsIssueOrAdjustment menerima transaksi GI / Stock Adj dari Maximo, menjalankan determinasi GL,
// memvalidasi, menahan pagu, dan mengantrekan dokumen SOAP ke SAP.
func (f *FinanceService) ProcessGoodsIssueOrAdjustment(ctx context.Context, input model.GIOrAdjustmentInput) (string, error) {
	req, err := f.DetermineJournalEntryFromGIOrAdj(ctx, input)
	if err != nil {
		return "", err
	}
	return f.CreateJournalEntry(ctx, req)
}

// ===================== RICEF 6: Exchange Rate =====================

type ExchangeRateItemResult struct {
	DocNo   string
	Payload model.SAPExchangeRatePayload
}

// BuildExchangeRatePayloadsWithRule membentuk payload CurrencyExchangeRate dengan aturan skala/quotation opsional
// agar sesuai rasio SAP TCURF dan batas DEC(9,5) tanpa Overflow.
func BuildExchangeRatePayloadsWithRule(rec model.ExchangeRateRecord, rule *model.AllowedExchangeRateCurrency, includeUSDReverse bool) ([]ExchangeRateItemResult, error) {
	ccy := model.NormalizeExchangeRateCurrencyCode(rec.CurrencyCode)
	if ccy == "" {
		return nil, fmt.Errorf("currency_code is empty")
	}
	validFrom := strings.TrimSpace(rec.ValidFrom)
	if validFrom == "" {
		validFrom = rec.CreatedAt.Format("2006-01-02")
	}
	rate := rec.RatePerUnit
	if rate <= 0 {
		unit := rec.Unit
		if unit <= 0 {
			unit = 1
		}
		rate = rec.Rate / float64(unit)
	}
	if rate <= 0 {
		return nil, fmt.Errorf("invalid rate for %s: %.4f", ccy, rate)
	}
	// Rounding up (ceiling) ke atas sesuai arahan bisnis, lalu skalakan sesuai divisor (mis. /1000 untuk rasio 1:1000 SAP).
	ceiled := math.Ceil(rate)

	targetCcy := envOr("FIN_EXRATE_TARGET_CURRENCY", "IDR")
	exType := envOr("FIN_EXRATE_TYPE", "M")
	quotation := envOr("FIN_EXRATE_QUOTATION", "D")
	divisor := 1.0
	if rule != nil {
		if q := strings.ToUpper(strings.TrimSpace(rule.Quotation)); q == "D" || q == "I" {
			quotation = q
		}
		if rule.ScaleDivisor > 0 {
			divisor = rule.ScaleDivisor
		}
	}

	effectiveRate := ceiled / divisor
	if quotation == "I" && effectiveRate > 0 {
		effectiveRate = 1.0 / effectiveRate
	}
	// SAP TCURR-UKURS maksimal 5 digit desimal DEC(9,5)
	finalRate := math.Round(effectiveRate*1e5) / 1e5

	res := []ExchangeRateItemResult{
		{
			DocNo: fmt.Sprintf("EXR-%s-%s", validFrom, ccy),
			Payload: model.SAPExchangeRatePayload{
				ExchangeRateEffectiveDate:     validFrom,
				ExchangeRateTypeForEdit:       exType,
				SourceCurrencyForEdit:         ccy,
				TargetCurrencyForEdit:         targetCcy,
				ExchangeRateEffectiveDateFoEd: validFrom,
				ExchangeRateQuotation:         quotation,
				AbsoluteExchangeRate:          finalRate,
			},
		},
	}

	// Aturan khusus: jika ccy == USD dan target IDR (serta IDR aktif di whitelist), tambahkan 1 baris balikan IDR -> USD dengan Quotation "I"
	if includeUSDReverse && ccy == "USD" && targetCcy == "IDR" {
		res = append(res, ExchangeRateItemResult{
			DocNo: fmt.Sprintf("EXR-%s-IDR-USD", validFrom),
			Payload: model.SAPExchangeRatePayload{
				ExchangeRateEffectiveDate:     validFrom,
				ExchangeRateTypeForEdit:       exType,
				SourceCurrencyForEdit:         "IDR",
				TargetCurrencyForEdit:         "USD",
				ExchangeRateEffectiveDateFoEd: validFrom,
				ExchangeRateQuotation:         "I",
				AbsoluteExchangeRate:          finalRate,
			},
		})
	}

	return res, nil
}

// BuildExchangeRatePayloads membentuk payload CurrencyExchangeRate (kompatibilitas tanpa rule tabel).
func BuildExchangeRatePayloads(rec model.ExchangeRateRecord) ([]ExchangeRateItemResult, error) {
	return BuildExchangeRatePayloadsWithRule(rec, nil, true)
}

// BuildExchangeRatePayload kompatibilitas single payload.
func BuildExchangeRatePayload(rec model.ExchangeRateRecord) (string, model.SAPExchangeRatePayload, error) {
	items, err := BuildExchangeRatePayloads(rec)
	if err != nil {
		return "", model.SAPExchangeRatePayload{}, err
	}
	return items[0].DocNo, items[0].Payload, nil
}

// BuildExchangeRateBatchPayloadWithRules membentuk OData v4 Batch JSON memakai rule per mata uang.
func BuildExchangeRateBatchPayloadWithRules(recs []model.ExchangeRateRecord, ruleMap map[string]model.AllowedExchangeRateCurrency, includeUSDReverse bool) (*model.SAPExchangeRateBatchRequest, error) {
	batch, _, _, err := BuildExchangeRateBatchWithItems(recs, ruleMap, includeUSDReverse)
	return batch, err
}

// ExchangeRateInvalid adalah rate log yang tidak bisa dibentuk payload-nya.
type ExchangeRateInvalid struct {
	LogID  int64
	Reason string
}

// BuildExchangeRateBatchWithItems membentuk OData v4 Batch JSON sekaligus peta sub-request → rate log asal
// (dipakai hook setelah push untuk mengisi exchange_rate_transactions). Rate yang tidak valid dikembalikan terpisah.
func BuildExchangeRateBatchWithItems(recs []model.ExchangeRateRecord, ruleMap map[string]model.AllowedExchangeRateCurrency, includeUSDReverse bool) (*model.SAPExchangeRateBatchRequest, []model.ExchangeRateBatchItem, []ExchangeRateInvalid, error) {
	var subReqs []model.SAPExchangeRateSubRequest
	var items []model.ExchangeRateBatchItem
	var invalid []ExchangeRateInvalid
	idx := 1
	for _, rec := range recs {
		var rulePtr *model.AllowedExchangeRateCurrency
		if ruleMap != nil {
			if rule, ok := ruleMap[model.NormalizeExchangeRateCurrencyCode(rec.CurrencyCode)]; ok {
				rCopy := rule
				rulePtr = &rCopy
			}
		}
		built, err := BuildExchangeRatePayloadsWithRule(rec, rulePtr, includeUSDReverse)
		if err != nil {
			invalid = append(invalid, ExchangeRateInvalid{LogID: rec.ID, Reason: err.Error()})
			continue
		}
		for k, it := range built {
			reqID := fmt.Sprintf("%d", idx)
			var dependsOn []string
			if idx > 1 {
				dependsOn = []string{fmt.Sprintf("%d", idx-1)}
			}
			subReqs = append(subReqs, model.SAPExchangeRateSubRequest{
				ID:        reqID,
				DependsOn: dependsOn,
				Method:    "POST",
				URL:       "CurrencyExchangeRate",
				Headers: map[string]string{
					"content-type": "application/json",
					"accept":       "application/json",
				},
				Body: it.Payload,
			})
			items = append(items, model.ExchangeRateBatchItem{
				RequestID:        reqID,
				LogID:            rec.ID,
				IsReverse:        k > 0,
				CurrencyCode:     model.NormalizeExchangeRateCurrencyCode(rec.CurrencyCode),
				SourceCurrency:   it.Payload.SourceCurrencyForEdit,
				TargetCurrency:   it.Payload.TargetCurrencyForEdit,
				ExchangeRateType: it.Payload.ExchangeRateTypeForEdit,
				Quotation:        it.Payload.ExchangeRateQuotation,
				EffectiveDate:    it.Payload.ExchangeRateEffectiveDate,
				SAPRate:          it.Payload.AbsoluteExchangeRate,
			})
			idx++
		}
	}
	if len(subReqs) == 0 {
		return nil, nil, invalid, fmt.Errorf("no valid rates to build a batch")
	}
	return &model.SAPExchangeRateBatchRequest{Requests: subReqs}, items, invalid, nil
}

// BuildExchangeRateBatchPayload membentuk format OData v4 Batch JSON dengan dependsOn sekuensial.
func BuildExchangeRateBatchPayload(recs []model.ExchangeRateRecord) (*model.SAPExchangeRateBatchRequest, error) {
	return BuildExchangeRateBatchPayloadWithRules(recs, nil, true)
}

// ExchangeRateQueueResult meringkas hasil antre kurs.
type ExchangeRateQueueResult struct {
	KMKNumber          string   `json:"kmk_number"`
	BatchDocNo         string   `json:"batch_doc_no,omitempty"`
	TotalItems         int      `json:"total_items,omitempty"`
	FilteredCurrencies []string `json:"filtered_currencies,omitempty"`
	SkippedCurrencies  []string `json:"skipped_currencies,omitempty"`
	LogIDs             []int64  `json:"log_ids,omitempty"`
	Queued             []string `json:"queued"`
	Skipped            []string `json:"skipped"`
	Errors             []string `json:"errors,omitempty"`
}

// exchangeRateBatchPlan adalah hasil penyaringan whitelist + pembentukan batch untuk sekumpulan rate log.
type exchangeRateBatchPlan struct {
	batch      *model.SAPExchangeRateBatchRequest
	items      []model.ExchangeRateBatchItem
	included   []model.ExchangeRateRecord
	notAllowed []model.ExchangeRateRecord
	invalid    []ExchangeRateInvalid
}

// planExchangeRateBatch menyaring rate log dengan whitelist mata uang aktif lalu membentuk batch $batch.
func (f *FinanceService) planExchangeRateBatch(ctx context.Context, recs []model.ExchangeRateRecord) (*exchangeRateBatchPlan, error) {
	allowed, _ := f.PGRepo.ListAllowedCurrencies(ctx)
	plan := &exchangeRateBatchPlan{}
	var ruleMap map[string]model.AllowedExchangeRateCurrency
	includeReverse := true
	candidates := recs
	if len(allowed) > 0 {
		ruleMap = make(map[string]model.AllowedExchangeRateCurrency)
		for _, a := range allowed {
			if a.IsActive {
				ruleMap[model.NormalizeExchangeRateCurrencyCode(a.CurrencyCode)] = a
			}
		}
		if _, ok := ruleMap["IDR"]; !ok {
			includeReverse = false
		}
		candidates = make([]model.ExchangeRateRecord, 0, len(recs))
		for _, r := range recs {
			if _, ok := ruleMap[model.NormalizeExchangeRateCurrencyCode(r.CurrencyCode)]; ok {
				candidates = append(candidates, r)
			} else {
				plan.notAllowed = append(plan.notAllowed, r)
			}
		}
		if len(candidates) == 0 {
			return plan, newValidation("no rate in this KMK is in the active currency list")
		}
	}
	batch, items, invalid, err := BuildExchangeRateBatchWithItems(candidates, ruleMap, includeReverse)
	plan.invalid = invalid
	if err != nil {
		return plan, newValidation(err.Error())
	}
	bad := map[int64]bool{}
	for _, iv := range invalid {
		bad[iv.LogID] = true
	}
	for _, r := range candidates {
		if !bad[r.ID] {
			plan.included = append(plan.included, r)
		}
	}
	plan.batch, plan.items = batch, items
	return plan, nil
}

// markPlanSkipped menandai rate yang tidak ikut dikirim (tidak aktif di whitelist / tidak valid) sebagai SKIPPED.
func (f *FinanceService) markPlanSkipped(ctx context.Context, plan *exchangeRateBatchPlan, res *ExchangeRateQueueResult) {
	var ids []int64
	for _, r := range plan.notAllowed {
		ids = append(ids, r.ID)
		res.SkippedCurrencies = append(res.SkippedCurrencies, model.NormalizeExchangeRateCurrencyCode(r.CurrencyCode))
	}
	if err := f.PGRepo.MarkExchangeRateLogsSkipped(ctx, ids, "currency is not active for SAP"); err != nil {
		res.Errors = append(res.Errors, err.Error())
	}
	for _, iv := range plan.invalid {
		if err := f.PGRepo.MarkExchangeRateLogsSkipped(ctx, []int64{iv.LogID}, iv.Reason); err != nil {
			res.Errors = append(res.Errors, err.Error())
		}
	}
}

// PreviewExchangeRateBatch menghasilkan preview $batch sesuai whitelist mata uang dan skala rate yang aktif.
// Yang dipreview adalah rate yang belum terkirim; bila semua sudah terkirim, rate efektif terakhir KMK itu.
func (f *FinanceService) PreviewExchangeRateBatch(ctx context.Context, kmk string) (string, *model.SAPExchangeRateBatchRequest, []string, error) {
	recs, err := f.PGRepo.GetExchangeRatesForKMK(ctx, kmk, true)
	if errors.Is(err, repository.ErrNotFound) {
		recs, err = f.PGRepo.GetExchangeRatesForKMK(ctx, kmk, false)
	}
	if errors.Is(err, repository.ErrNotFound) {
		return "", nil, nil, newValidation("no rates found for that KMK")
	}
	if err != nil {
		return "", nil, nil, err
	}
	plan, err := f.planExchangeRateBatch(ctx, recs)
	if err != nil {
		return "", nil, nil, err
	}
	codes := make([]string, 0, len(plan.included))
	for _, r := range plan.included {
		codes = append(codes, model.NormalizeExchangeRateCurrencyCode(r.CurrencyCode))
	}
	return strings.TrimSpace(recs[0].KMKNumber), plan.batch, codes, nil
}

// buildKMKBulkDocNo membentuk document_no deterministik <= 50 karakter untuk batch 1 KMK.
func buildKMKBulkDocNo(kmkNumber, validFrom string) string {
	clean := strings.TrimSpace(kmkNumber)
	if clean == "" {
		clean = strings.TrimSpace(validFrom)
	}
	if clean == "" {
		clean = time.Now().Format("2006-01-02")
	}
	docNo := "KMK-" + clean
	if len(docNo) <= 50 {
		return docNo
	}
	sum := sha1.Sum([]byte(docNo))
	return docNo[:41] + "-" + hex.EncodeToString(sum[:])[:8]
}

// queueExchangeRateRecords mengantrekan rate log terpilih sebagai SATU dokumen batch OData v4 ($batch) ke SAP
// dan menautkan setiap rate log ke dokumen itu (status QUEUED).
func (f *FinanceService) queueExchangeRateRecords(ctx context.Context, recs []model.ExchangeRateRecord, docNo string) (*ExchangeRateQueueResult, error) {
	kmkNo := strings.TrimSpace(recs[0].KMKNumber)
	res := &ExchangeRateQueueResult{KMKNumber: kmkNo, BatchDocNo: docNo, Queued: []string{}, Skipped: []string{}}

	plan, err := f.planExchangeRateBatch(ctx, recs)
	f.markPlanSkipped(ctx, plan, res)
	if err != nil {
		return res, err
	}

	type bulkRateSummary struct {
		LogID        int64   `json:"log_id"`
		CurrencyCode string  `json:"currency_code"`
		CurrencyName string  `json:"currency_name,omitempty"`
		Rate         float64 `json:"rate"`
		Unit         int     `json:"unit"`
		RatePerUnit  float64 `json:"rate_per_unit"`
	}
	summaries := make([]bulkRateSummary, 0, len(plan.included))
	codes := make([]string, 0, len(plan.included))
	logIDs := make([]int64, 0, len(plan.included))
	for _, r := range plan.included {
		rpu := r.RatePerUnit
		if rpu <= 0 && r.Unit > 0 {
			rpu = r.Rate / float64(r.Unit)
		}
		norm := model.NormalizeExchangeRateCurrencyCode(r.CurrencyCode)
		codes = append(codes, norm)
		logIDs = append(logIDs, r.ID)
		summaries = append(summaries, bulkRateSummary{LogID: r.ID, CurrencyCode: norm, CurrencyName: r.CurrencyName, Rate: r.Rate, Unit: r.Unit, RatePerUnit: rpu})
	}
	res.TotalItems = len(plan.batch.Requests)
	res.FilteredCurrencies = codes
	res.LogIDs = logIDs

	rawSummary := map[string]interface{}{
		"mode":             "ODATA_V4_BATCH",
		"kmk_number":       kmkNo,
		"valid_from":       strings.TrimSpace(plan.included[0].ValidFrom),
		"valid_to":         strings.TrimSpace(plan.included[0].ValidTo),
		"total_currencies": len(plan.included),
		"total_requests":   len(plan.batch.Requests),
		"currencies":       codes,
		"rates":            summaries,
		"items":            plan.items,
	}
	rawBytes, _ := json.Marshal(rawSummary)
	sapBytes, err := json.Marshal(plan.batch)
	if err != nil {
		return res, err
	}

	err = f.PGRepo.QueueExchangeRateLogsDocument(ctx, model.Document{
		DocType:    model.DocTypeExchangeRate,
		DocumentNo: docNo,
		GroupID:    fmt.Sprintf("GRP-KMK-%s", docNo),
		RawPayload: rawBytes,
		SAPPayload: sapBytes,
	}, logIDs)
	switch {
	case errors.Is(err, repository.ErrAlreadyPosted):
		res.Skipped = append(res.Skipped, docNo)
	case err != nil:
		res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", docNo, err))
	default:
		res.Queued = append(res.Queued, docNo)
	}
	return res, nil
}

// QueueExchangeRateReceipt mengantrekan rate satu kiriman (webhook / upload panel) yang masih RECEIVED.
func (f *FinanceService) QueueExchangeRateReceipt(ctx context.Context, headerID int64) (*ExchangeRateQueueResult, error) {
	recs, err := f.PGRepo.GetReceiptExchangeRateLogs(ctx, headerID)
	if errors.Is(err, repository.ErrNotFound) {
		return &ExchangeRateQueueResult{Queued: []string{}, Skipped: []string{}}, nil
	}
	if err != nil {
		return nil, err
	}
	docNo := buildKMKBulkDocNo(fmt.Sprintf("%s-R%d", strings.TrimSpace(recs[0].KMKNumber), headerID), recs[0].ValidFrom)
	return f.queueExchangeRateRecords(ctx, recs, docNo)
}

// QueueExchangeRates mengantrekan ulang rate efektif satu KMK yang belum terkirim (RECEIVED / FAILED / SKIPPED)
// sebagai SATU dokumen batch. Rate yang sudah SENT atau sedang QUEUED tidak ikut.
func (f *FinanceService) QueueExchangeRates(ctx context.Context, kmk string) (*ExchangeRateQueueResult, error) {
	recs, err := f.PGRepo.GetExchangeRatesForKMK(ctx, kmk, true)
	if errors.Is(err, repository.ErrNotFound) {
		if _, aerr := f.PGRepo.GetExchangeRatesForKMK(ctx, kmk, false); aerr == nil {
			label := strings.TrimSpace(kmk)
			if label == "" {
				label = "KMK terbaru"
			}
			return &ExchangeRateQueueResult{KMKNumber: strings.TrimSpace(kmk), Queued: []string{},
				Skipped: []string{label + ": all rates already sent or queued"}}, nil
		}
		return nil, newValidation("no rates found for that KMK")
	}
	if err != nil {
		return nil, err
	}
	var maxID int64
	for _, r := range recs {
		if r.ID > maxID {
			maxID = r.ID
		}
	}
	docNo := buildKMKBulkDocNo(fmt.Sprintf("%s-L%d", strings.TrimSpace(recs[0].KMKNumber), maxID), recs[0].ValidFrom)
	return f.queueExchangeRateRecords(ctx, recs, docNo)
}

// ===================== RICEF 8: Asset Acquisition =====================

// ValidateAssetAcquisition memeriksa input parking aset dan mengisi default.
func ValidateAssetAcquisition(req *model.AssetAcquisitionRequest) error {
	var errs []string
	req.Reference = strings.TrimSpace(req.Reference)
	req.MasterFixedAsset = strings.TrimSpace(req.MasterFixedAsset)
	req.FixedAsset = strings.TrimSpace(req.FixedAsset)
	req.ParkedBy = strings.TrimSpace(req.ParkedBy)
	req.DocumentHeaderText = strings.TrimSpace(req.DocumentHeaderText)
	req.ItemText = strings.TrimSpace(req.ItemText)
	if req.Reference == "" {
		errs = append(errs, "reference is required")
	} else if len(req.Reference) > 18 {
		errs = append(errs, "reference is limited to 18 characters")
	}
	if len(req.ItemText) > 50 {
		errs = append(errs, "item_text is limited to 50 characters")
	}
	if len(req.DocumentHeaderText) > 100 {
		errs = append(errs, "document_header_text is limited to 100 characters")
	}
	if req.CompanyCode == "" {
		req.CompanyCode = DefaultCompanyCode()
	}
	if req.FixedAsset == "" {
		req.FixedAsset = "0"
	}
	if req.Currency == "" {
		req.Currency = defaultValue("ASSET_DEFAULT_CURRENCY")
	}
	if req.MasterFixedAsset == "" {
		errs = append(errs, "master_fixed_asset is required")
	}
	if req.AssetValueDate == "" {
		req.AssetValueDate = req.PostingDate
	}
	if req.ExchangeRateDate == "" {
		req.ExchangeRateDate = req.PostingDate
	}
	for name, v := range map[string]string{
		"document_date":      req.DocumentDate,
		"posting_date":       req.PostingDate,
		"asset_value_date":   req.AssetValueDate,
		"exchange_rate_date": req.ExchangeRateDate,
	} {
		if !validDate(v) {
			errs = append(errs, name+" must be YYYY-MM-DD")
		}
	}
	if req.Amount <= 0 {
		errs = append(errs, "amount must be greater than 0")
	}
	if strings.TrimSpace(req.OffsettingAccount) == "" {
		errs = append(errs, "offsetting_account is required")
	}
	if req.ParkedBy == "" {
		errs = append(errs, "parked_by is required")
	}
	if len(errs) > 0 {
		return newValidation(errs...)
	}
	return nil
}

// BuildAssetAcquisitionPayload membentuk parameter action FixedAssetAcquisition/SAP__self.Post (OData V4)
// dengan struktur deep ledger 100% sesuai mapping dokumen Ricef 8 Mapping Post SAP.xlsx.
func BuildAssetAcquisitionPayload(a model.AssetAcquisition) model.SAPAssetAcquisitionPayload {
	hdrText := strings.TrimSpace(a.DocumentHeaderText)
	if hdrText == "" {
		hdrText = truncateRunes(a.ItemText, 25)
	}
	return model.SAPAssetAcquisitionPayload{
		ReferenceDocumentItem:        "1",
		BusinessTransactionType:      "RA10",
		CompanyCode:                  a.CompanyCode,
		MasterFixedAsset:             a.MasterFixedAsset,
		FixedAsset:                   a.FixedAsset,
		DocumentDate:                 a.DocumentDate,
		PostingDate:                  a.PostingDate,
		AssetValueDate:               a.AssetValueDate,
		ExchangeRateDate:             firstNonEmpty(a.ExchangeRateDate, a.PostingDate),
		DebitCreditCode:              "S",
		FixedAssetYearOfAcqnCode:     "2",
		DocumentReferenceID:          "",
		AccountingDocumentHeaderText: hdrText,
		TransactionCurrency:          a.Currency,
		AcqnAmtInTransactionCurrency: round2(a.Amount),
		QuantityInBaseUnit:           1,
		BaseUnitSAPCode:              "ST",
		BaseUnitISOCode:              "PCE",
		AccountingDocumentType:       "AA",
		TradingPartner:               "",
		AssignmentReference:          truncateRunes(a.Reference, 18),
		DocumentItemText:             truncateRunes(a.ItemText, 50),
		OffsettingAccount:            a.OffsettingAccount,
		PartnerCompanyCode:           "",
		PartnerMasterFixedAsset:      "",
		PartnerFixedAsset:            "",
		Ledger: []model.SAPAssetAcqLedger{
			{
				Ledger: "0L",
				Valuation: []model.SAPAssetAcqValuation{
					{AssetDepreciationArea: "01"},
					{AssetDepreciationArea: "15"},
				},
			},
			{
				Ledger: "2L",
				Valuation: []model.SAPAssetAcqValuation{
					{AssetDepreciationArea: "32"},
				},
			},
		},
	}
}

// ParkAssetAcquisition menyimpan jurnal pengakuan aset berstatus PARKED.
func (f *FinanceService) ParkAssetAcquisition(ctx context.Context, req model.AssetAcquisitionRequest) (*model.AssetAcquisition, error) {
	if err := ValidateAssetAcquisition(&req); err != nil {
		return nil, err
	}
	asset, exists, err := f.PGRepo.GetFixedAsset(ctx, req.CompanyCode, req.MasterFixedAsset, req.FixedAsset)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, newValidation(fmt.Sprintf("asset %s/%s/%s is not synced yet; run the Fixed assets pull (RICEF 9) first",
			req.CompanyCode, req.MasterFixedAsset, req.FixedAsset))
	}
	enrichAssetReqFromMaster(&req, asset)
	a, err := f.PGRepo.CreateAssetAcquisition(ctx, req)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, newValidation("reference " + req.Reference + " is already used")
		}
		return nil, err
	}
	return a, nil
}

func enrichAssetReqFromMaster(req *model.AssetAcquisitionRequest, asset *model.FixedAsset) {
	if asset == nil {
		return
	}
	if strings.TrimSpace(req.AssetDescription) == "" {
		req.AssetDescription = asset.Description
	}
	if strings.TrimSpace(req.ProfitCenter) == "" {
		req.ProfitCenter = asset.ProfitCenter
	}
	if strings.TrimSpace(req.CostCenter) == "" {
		req.CostCenter = asset.CostCenter
	}
}

// ApproveAssetAcquisition menyetujui parking (maker-checker) dan mengantrekan posting ke SAP.
func (f *FinanceService) ApproveAssetAcquisition(ctx context.Context, id uuid.UUID, by string) (*model.AssetAcquisition, error) {
	by = strings.TrimSpace(by)
	if by == "" {
		return nil, newValidation("approver (by) is required")
	}
	return f.PGRepo.TransitionAssetAcquisition(ctx, id,
		func(a *model.AssetAcquisition) error {
			if a.Status != "PARKED" && a.Status != "FAILED" {
				return newValidation(fmt.Sprintf("status %s cannot be approved (only PARKED or FAILED)", a.Status))
			}
			if strings.EqualFold(a.ParkedBy, by) {
				return newValidation("approver must differ from the user who parked it (maker-checker)")
			}
			if a.PrintedAt == nil {
				return newValidation("Print the form before approving")
			}
			return nil
		},
		func(ctx context.Context, tx pgx.Tx, a *model.AssetAcquisition) error {
			if _, err := tx.Exec(ctx, `
				UPDATE asset_acquisitions SET status = 'APPROVED', approved_by = $2, approved_at = NOW(),
					error_message = NULL, updated_at = NOW()
				WHERE id = $1`, a.ID, by); err != nil {
				return err
			}
			docKey := strings.TrimSpace(a.DocumentNumber)
			if docKey == "" {
				docKey = a.Reference
			}
			rawBytes, _ := json.Marshal(a)
			sapBytes, _ := json.Marshal(BuildAssetAcquisitionPayload(*a))
			return repository.QueueDocumentTx(ctx, tx, model.Document{
				DocType: model.DocTypeAssetAcq, DocumentNo: docKey, RawPayload: rawBytes, SAPPayload: sapBytes,
			})
		})
}

// EditAssetAcquisition mengubah data parking berstatus PARKED/FAILED (tombol "Edit").
// Field document_number tetap terkunci/immutable, sedangkan reference dapat diubah.
func (f *FinanceService) EditAssetAcquisition(ctx context.Context, id uuid.UUID, req model.AssetAcquisitionRequest, by string) (*model.AssetAcquisition, error) {
	if by = strings.TrimSpace(by); by == "" {
		return nil, newValidation("by is required")
	}
	updated, err := f.PGRepo.TransitionAssetAcquisition(ctx, id,
		func(a *model.AssetAcquisition) error {
			if a.Status != "PARKED" && a.Status != "FAILED" {
				return newValidation(fmt.Sprintf("status %s cannot be edited (only PARKED or FAILED)", a.Status))
			}
			// document_number immutable; Reference bisa diedit (bila kosong, pertahankan yang lama)
			req.DocumentNumber = a.DocumentNumber
			if strings.TrimSpace(req.Reference) == "" {
				req.Reference = a.Reference
			}
			req.ParkedBy = by
			if err := ValidateAssetAcquisition(&req); err != nil {
				return err
			}
			asset, exists, err := f.PGRepo.GetFixedAsset(ctx, req.CompanyCode, req.MasterFixedAsset, req.FixedAsset)
			if err != nil {
				return err
			}
			if !exists {
				return newValidation(fmt.Sprintf("asset %s/%s/%s is not synced yet; run the Fixed assets pull (RICEF 9) first",
					req.CompanyCode, req.MasterFixedAsset, req.FixedAsset))
			}
			enrichAssetReqFromMaster(&req, asset)
			return nil
		},
		func(ctx context.Context, tx pgx.Tx, a *model.AssetAcquisition) error {
			if _, err := tx.Exec(ctx, `
				UPDATE asset_acquisitions SET reference_no = $2, company_code = $3, master_fixed_asset = $4, fixed_asset = $5,
					asset_description = $6, profit_center = $7, cost_center = $8, document_date = $9,
					posting_date = $10, asset_value_date = $11, exchange_rate_date = $12, amount = $13, currency = $14, offsetting_account = $15, item_text = $16, document_header_text = $17,
					status = 'PARKED', parked_by = $18, error_message = NULL, rejected_by = NULL, reject_reason = NULL, updated_at = NOW()
				WHERE id = $1`, a.ID, req.Reference, req.CompanyCode, req.MasterFixedAsset, req.FixedAsset,
				req.AssetDescription, req.ProfitCenter, req.CostCenter, req.DocumentDate, req.PostingDate,
				req.AssetValueDate, req.ExchangeRateDate, req.Amount, req.Currency, req.OffsettingAccount, req.ItemText, req.DocumentHeaderText, by); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `DELETE FROM asset_acquisition_prints WHERE acquisition_id = $1`, a.ID)
			return err
		})
	if err != nil && isUniqueViolation(err) {
		return nil, newValidation("reference " + req.Reference + " is already used by another document")
	}
	return updated, err
}

// ExportAssetAcquisitionsExcel mengekspor seluruh tabel staging parking aset beserta Document Number dan Reference ke file Excel (.xlsx).
func (f *FinanceService) ExportAssetAcquisitionsExcel(ctx context.Context) ([]byte, string, error) {
	items, err := f.PGRepo.ListAssetAcquisitions(ctx, "", 1000)
	if err != nil {
		return nil, "", err
	}
	headers := []string{
		"Document Number", "Reference", "Header Text", "Company Code",
		"Master Fixed Asset", "Sub Number", "Asset Description", "Profit Center", "Cost Center",
		"Document Date", "Posting Date",
		"Asset Value Date", "Exchange Rate Date", "Currency", "Amount", "Offsetting Account",
		"Item Text", "Status", "SAP Document No", "Parked By", "Approved By",
		"Error / Reject Reason", "Created At",
	}
	rows := make([][]interface{}, 0, len(items))
	for _, a := range items {
		reason := a.ErrorMessage
		if reason == "" {
			reason = a.RejectReason
		}
		rows = append(rows, []interface{}{
			a.DocumentNumber, a.Reference, a.DocumentHeaderText, a.CompanyCode,
			a.MasterFixedAsset, a.FixedAsset, a.AssetDescription, a.ProfitCenter, a.CostCenter,
			a.DocumentDate, a.PostingDate,
			a.AssetValueDate, a.ExchangeRateDate, a.Currency, a.Amount, a.OffsettingAccount,
			a.ItemText, a.Status, a.SAPDocumentNo, a.ParkedBy, a.ApprovedBy,
			reason, a.CreatedAt.Format("2006-01-02 15:04:05"),
		})
	}
	data, err := buildMinimalXLSX("Parking Aset", headers, rows)
	if err != nil {
		return nil, "", err
	}
	filename := fmt.Sprintf("Parking_Aset_%s.xlsx", time.Now().Format("20060102_150405"))
	return data, filename, nil
}

func xlsxColName(idx int) string {
	name := ""
	for n := idx + 1; n > 0; {
		n--
		name = string(rune('A'+(n%26))) + name
		n /= 26
	}
	return name
}

func xmlEscStr(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func buildMinimalXLSX(sheetName string, headers []string, rows [][]interface{}) ([]byte, error) {
	var sheet strings.Builder
	sheet.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sheet.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)

	writeRow := func(rIdx int, vals []interface{}) {
		fmt.Fprintf(&sheet, `<row r="%d">`, rIdx)
		for cIdx, v := range vals {
			ref := fmt.Sprintf("%s%d", xlsxColName(cIdx), rIdx)
			switch n := v.(type) {
			case float64:
				fmt.Fprintf(&sheet, `<c r="%s"><v>%v</v></c>`, ref, n)
			case int:
				fmt.Fprintf(&sheet, `<c r="%s"><v>%d</v></c>`, ref, n)
			default:
				fmt.Fprintf(&sheet, `<c r="%s" t="inlineStr"><is><t>%s</t></is></c>`, ref, xmlEscStr(fmt.Sprint(v)))
			}
		}
		sheet.WriteString(`</row>`)
	}

	hdrVals := make([]interface{}, len(headers))
	for i, h := range headers {
		hdrVals[i] = h
	}
	writeRow(1, hdrVals)
	for i, r := range rows {
		writeRow(i+2, r)
	}
	sheet.WriteString(`</sheetData></worksheet>`)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(name, content string) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return err
	}
	files := [][2]string{
		{"[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`},
		{"_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`},
		{"xl/workbook.xml", fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="%s" sheetId="1" r:id="rId1"/></sheets></workbook>`, xmlEscStr(sheetName))},
		{"xl/_rels/workbook.xml.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`},
		{"xl/worksheets/sheet1.xml", sheet.String()},
	}
	for _, f := range files {
		if err := writeEntry(f[0], f[1]); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// PrintAssetAcquisition mencatat pencetakan Print Form; setelah itu tombol Approve/Reject tersedia.
func (f *FinanceService) PrintAssetAcquisition(ctx context.Context, id uuid.UUID, by string) (*model.AssetAcquisition, error) {
	if by = strings.TrimSpace(by); by == "" {
		return nil, newValidation("by is required")
	}
	return f.PGRepo.MarkAssetAcquisitionPrinted(ctx, id, by)
}

// RejectAssetAcquisition menolak parking berstatus PARKED.
func (f *FinanceService) RejectAssetAcquisition(ctx context.Context, id uuid.UUID, by, reason string) (*model.AssetAcquisition, error) {
	by, reason = strings.TrimSpace(by), strings.TrimSpace(reason)
	if by == "" || reason == "" {
		return nil, newValidation("by and reason are required")
	}
	return f.PGRepo.TransitionAssetAcquisition(ctx, id,
		func(a *model.AssetAcquisition) error {
			if a.Status != "PARKED" {
				return newValidation(fmt.Sprintf("status %s cannot be rejected (only PARKED)", a.Status))
			}
			if a.PrintedAt == nil {
				return newValidation("Print the form before rejecting")
			}
			return nil
		},
		func(ctx context.Context, tx pgx.Tx, a *model.AssetAcquisition) error {
			_, err := tx.Exec(ctx, `
				UPDATE asset_acquisitions SET status = 'REJECTED', rejected_by = $2, reject_reason = $3, updated_at = NOW()
				WHERE id = $1`, a.ID, by, reason)
			return err
		})
}

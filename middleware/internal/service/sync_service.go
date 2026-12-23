package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang-bpi-testing/internal/client"
	"golang-bpi-testing/internal/model"
	"golang-bpi-testing/internal/repository"

	"github.com/google/uuid"
)

type SyncService struct {
	SQLRepo       *repository.SQLServerRepository
	PGRepo        *repository.PostgresRepository
	SAPClient     *client.SAPClient
	FinSvc        *FinanceService
	OnDocFinished func(docType string)
}

// dv membaca nilai dari menu Default Value (tabel sap_default_values, lihat repository.DefaultValueSpecs).
func (s *SyncService) dv(ctx context.Context, key string) string {
	return s.PGRepo.Default(ctx, key)
}

func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func NewSyncService(sqlRepo *repository.SQLServerRepository, pgRepo *repository.PostgresRepository, sapClient *client.SAPClient) *SyncService {
	return &SyncService{
		SQLRepo:   sqlRepo,
		PGRepo:    pgRepo,
		SAPClient: sapClient,
	}
}

// 1. EXTRACT & LOAD DARI SQL SERVER KE STAGING_DOCUMENTS (Tier 1)
func (s *SyncService) PullDataFromSQLServer(ctx context.Context, limit int) (int, int) {
	return s.PullDataFromSQLServerWithTransIDs(ctx, limit, nil)
}

// PullDataFromSQLServerWithTransIDs menarik data Maximo (status ax = 0/NULL) dengan filter opsional transid tertentu.
func (s *SyncService) PullDataFromSQLServerWithTransIDs(ctx context.Context, limit int, transIDs []int64) (int, int) {
	pulled, transformed, _ := s.PullDataFromSQLServerWithTransIDsResult(ctx, limit, transIDs)
	return pulled, transformed
}

func isTransientSQLNetErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "wsarecv") ||
		strings.Contains(msg, "wsasend") ||
		strings.Contains(msg, "connection reset") ||
		strings.Contains(msg, "broken pipe") ||
		strings.Contains(msg, "unexpected eof")
}

// PullDataFromSQLServerWithTransIDsResult sama dengan PullDataFromSQLServerWithTransIDs tetapi mengembalikan error
// agar UI scheduler dan endpoint trigger dapat menampilkan kegagalan koneksi/query SQL Server secara akurat.
func (s *SyncService) PullDataFromSQLServerWithTransIDsResult(ctx context.Context, limit int, transIDs []int64) (int, int, error) {
	if limit <= 0 {
		limit = 1
	}

	records, err := s.SQLRepo.ExtractDataWithTransIDs(ctx, limit, transIDs)
	if err != nil && isTransientSQLNetErr(err) && ctx.Err() == nil {
		log.Printf("[WARN] Pull SQL Server transient network error (%v), retrying once...", err)
		records, err = s.SQLRepo.ExtractDataWithTransIDs(ctx, limit, transIDs)
	}
	if err != nil {
		log.Printf("[ERROR] Pull SQL Server error: %v", err)
		return 0, 0, err
	}

	insertedCount := 0
	for _, rec := range records {
		doc := model.StagingDocument{
			ID:         uuid.New(),
			DocType:    rec.DocType,
			DocumentNo: rec.DocumentNo,
			FlowType:   "forward",
			RawPayload: rec.PayloadJSON,
			Status:     "PENDING",
		}
		if err := s.PGRepo.UpsertStagingDocument(ctx, doc); err == nil {
			insertedCount++
			log.Printf("[WORKER-PULL] Staged %s %s (TransID: %s, Table: %s)", rec.DocType, rec.DocumentNo, rec.TransID, rec.IfaceTbName)
			_ = s.PGRepo.InsertIntegrationLog(ctx, fmt.Sprintf("GRP-%s-%s", rec.DocType, rec.DocumentNo), "MAXIMO", "MIDDLEWARE", rec.DocType, rec.DocumentNo, "RECEIVED", "", fmt.Sprintf("Data pulled from SQL Server (TransID: %s, Table: %s)", rec.TransID, rec.IfaceTbName))
			queueTable := rec.QueueIfaceTbName
			if queueTable == "" {
				queueTable = rec.IfaceTbName
			}
			if rec.TransID != "" && s.SQLRepo != nil {
				markIDs := make([]string, 0, 1+len(rec.AssociatedTransIDs))
				markIDs = append(markIDs, rec.TransID)
				for _, aid := range rec.AssociatedTransIDs {
					if aid > 0 {
						markIDs = append(markIDs, fmt.Sprintf("%d", aid))
					}
				}
				if mErr := s.SQLRepo.MarkProcessedBatch(ctx, markIDs, queueTable); mErr != nil {
					log.Printf("[WARN] Gagal update ax=1 di mxout_inter_trans untuk %s %s (table=%s, transids=%v): %v", rec.DocType, rec.DocumentNo, queueTable, markIDs, mErr)
				}
			}
		} else {
			log.Printf("[ERROR] Upsert staging gagal untuk %s %s: %v", rec.DocType, rec.DocumentNo, err)
		}
	}

	transformedCount := 0
	if insertedCount > 0 {
		transformedCount = s.TransformStagingToCore(ctx)
	}

	return insertedCount, transformedCount, nil
}

// 2. TRANSFORM DARI STAGING_DOCUMENTS KE DOCUMENTS (Tier 2 - ShoeTown Pattern)
func (s *SyncService) TransformStagingToCore(ctx context.Context) int {
	stagedDocs, err := s.PGRepo.GetPendingStagingDocuments(ctx, 50)
	if err != nil {
		log.Printf("[ERROR] GetPendingStagingDocuments gagal: %v", err)
		return 0
	}
	if len(stagedDocs) == 0 {
		return 0
	}

	transformedCount := 0
	for _, stage := range stagedDocs {
		var sapPayloadBytes []byte
		var transformErr error
		docNo := stage.DocumentNo

		// Kiriman ulang Maximo untuk dokumen non-jurnal (PO/GRN) yang sudah sukses di SAP: jangan transform / post ulang.
		// Untuk sending jurnal GI/Stock Adj ke SAP, tanpa validasi duplikat agar tetap dapat dikirim ke SAP.
		if !isInventoryJournalDocType(stage.DocType) {
			if posted, err := s.PGRepo.IsAlreadyPosted(ctx, stage.DocType, docNo, stage.FlowType, stage.RawPayload); err == nil && posted {
				log.Printf("[SKIP] %s %s sudah sukses di SAP dengan data identik; kiriman ulang Maximo diabaikan", stage.DocType, docNo)
				_ = s.PGRepo.MarkStagingProcessed(ctx, stage.ID, "DUPLICATE", "Already in SAP with identical data")
				_ = s.PGRepo.InsertIntegrationLog(ctx, fmt.Sprintf("GRP-%s-%s", stage.DocType, docNo), "MIDDLEWARE", "MIDDLEWARE", stage.DocType, docNo, "DUPLICATE", "", "Kiriman ulang Maximo diabaikan: dokumen sudah sukses di SAP")
				continue
			}
		}

		sapPayloadBytes, transformErr = s.transformByDocType(ctx, stage.DocType, stage.RawPayload)

		if transformErr != nil {
			if errors.Is(transformErr, errInventoryStagingSkipped) {
				log.Printf("[SKIP] %s %s dilewati: %v", stage.DocType, stage.DocumentNo, transformErr)
				_ = s.PGRepo.MarkStagingProcessed(ctx, stage.ID, "SKIPPED", transformErr.Error())
				_ = s.PGRepo.InsertIntegrationLog(ctx, fmt.Sprintf("GRP-%s-%s", stage.DocType, stage.DocumentNo), "MIDDLEWARE", "MIDDLEWARE", stage.DocType, docNo, "SKIPPED", transformErr.Error(), transformErr.Error())
				continue
			}
			log.Printf("[ERROR] Transform gagal untuk %s %s: %v", stage.DocType, stage.DocumentNo, transformErr)
			_ = s.PGRepo.MarkStagingProcessed(ctx, stage.ID, "FAILED", transformErr.Error())
			if isInventoryJournalDocType(stage.DocType) {
				errStr := transformErr.Error()
				draftPayload := buildDraftJournalSOAPForError(stage.DocType, docNo, stage.RawPayload)
				errResp := buildInventoryTransformErrorResponse(transformErr)
				errDoc := model.Document{
					ID:             uuid.New(),
					DocType:        stage.DocType,
					DocumentNo:     docNo,
					FlowType:       stage.FlowType,
					GroupID:        fmt.Sprintf("GRP-%s-%s", stage.DocType, docNo),
					RawPayload:     stage.RawPayload,
					SAPPayload:     draftPayload,
					SAPResponse:    errResp,
					Status:         "error_data",
					ErrorMessage:   &errStr,
					SyncBackStatus: "pending",
				}
				_ = s.PGRepo.UpsertCoreDocument(ctx, errDoc)
				_ = s.PGRepo.InsertIntegrationLog(ctx, errDoc.GroupID, "MIDDLEWARE", "MIDDLEWARE", errDoc.DocType, errDoc.DocumentNo, "FAILED", errStr, errStr)
			}
			continue
		}

		coreDoc := model.Document{
			ID:             uuid.New(),
			DocType:        stage.DocType,
			DocumentNo:     docNo,
			FlowType:       stage.FlowType,
			GroupID:        fmt.Sprintf("GRP-%s-%s", stage.DocType, docNo),
			RawPayload:     stage.RawPayload,
			SAPPayload:     json.RawMessage(sapPayloadBytes),
			Status:         "pending",
			SyncBackStatus: "pending",
		}

		if err := s.PGRepo.UpsertCoreDocument(ctx, coreDoc); err == nil {
			_ = s.PGRepo.MarkStagingProcessed(ctx, stage.ID, "PROCESSED", "-")
			_ = s.PGRepo.InsertIntegrationLog(ctx, coreDoc.GroupID, "MIDDLEWARE", "MIDDLEWARE", coreDoc.DocType, coreDoc.DocumentNo, "TRANSFORMED", "", "Staging payload converted to SAP OData format")
			transformedCount++
		} else {
			log.Printf("[ERROR] UpsertCoreDocument gagal untuk %s %s: %v", stage.DocType, stage.DocumentNo, err)
			_ = s.PGRepo.MarkStagingProcessed(ctx, stage.ID, "FAILED", err.Error())
		}
	}
	return transformedCount
}

// transformByDocType memilih mapping engine Maximo/AX -> SAP OData sesuai tipe dokumen.
func (s *SyncService) transformByDocType(ctx context.Context, docType string, raw json.RawMessage) ([]byte, error) {
	switch strings.ToUpper(docType) {
	case "PO", "AXMXPO", "PO_CHANGE":
		return s.transformPO(ctx, raw)
	case "AXVENDOR", "VENDOR", "COMPANIES", "BP":
		return s.transformVendor(ctx, raw)
	case "GRN", "AXRECEIPT", "MATRECTRANS", "RECEIPT", "AXSERVICERECEIPT", "SERVICERECEIPT":
		return s.transformGRNWithDocType(ctx, docType, raw)
	case "ITEM", "AXITEM", "PRODUCT":
		return s.transformItem(ctx, raw)
	case "JOURNAL_GI", "JOURNAL_ADJ", "AXINVISSUE", "AXINVTRANS":
		return s.transformInventoryJournal(ctx, docType, raw)
	default:
		// Generic pass-through
		return raw, nil
	}
}

var errInventoryStagingSkipped = errors.New("inventory staging skipped")

func isInventoryJournalDocType(docType string) bool {
	switch strings.ToUpper(strings.TrimSpace(docType)) {
	case model.DocTypeJournalGI, model.DocTypeJournalStockAdj, "AXINVISSUE", "AXINVTRANS":
		return true
	default:
		return false
	}
}

func hasValidSOAPEnvelopePayload(payload json.RawMessage) bool {
	if len(payload) == 0 {
		return false
	}
	var env string
	return json.Unmarshal(payload, &env) == nil && strings.TrimSpace(env) != ""
}

func hasResolvedJournalSOAPEnvelope(payload json.RawMessage) bool {
	if !hasValidSOAPEnvelopePayload(payload) {
		return false
	}
	var env string
	_ = json.Unmarshal(payload, &env)
	return !strings.Contains(env, "&lt;UNRESOLVED&gt;") &&
		!strings.Contains(env, "<GLAccount><UNRESOLVED></GLAccount>") &&
		!strings.Contains(env, "<GLAccount></GLAccount>")
}

func parseInventoryJournalInput(docType string, raw json.RawMessage) (model.GIOrAdjustmentInput, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return model.GIOrAdjustmentInput{}, fmt.Errorf("empty inventory journal payload")
	}

	var row repository.InventoryStagingRow
	_ = json.Unmarshal(raw, &row)

	var giInput model.GIOrAdjustmentInput
	_ = json.Unmarshal(raw, &giInput)
	isDirectGIInput := strings.TrimSpace(row.Source) == "" && row.SourceID == 0 &&
		(strings.TrimSpace(giInput.TransactionType) != "" || strings.TrimSpace(giInput.Reference) != "")

	if !isDirectGIInput && (strings.TrimSpace(row.Source) != "" || row.SourceID > 0 || strings.TrimSpace(row.ItemNum) != "") {
		if strings.TrimSpace(row.Source) == "" {
			if strings.EqualFold(docType, model.DocTypeJournalStockAdj) || strings.EqualFold(docType, "AXINVTRANS") {
				row.Source = "axinvtrans"
			} else {
				row.Source = "axinvissue"
			}
		}
		mapped, skipReason := mapInventoryStagingInput(row)
		if skipReason != "" {
			return model.GIOrAdjustmentInput{}, fmt.Errorf("%w: %s", errInventoryStagingSkipped, skipReason)
		}
		return mapped, nil
	}
	if strings.TrimSpace(giInput.ItemNum) == "" {
		return model.GIOrAdjustmentInput{}, fmt.Errorf("%w: item_num is empty", errInventoryStagingSkipped)
	}
	return giInput, nil
}

func buildDraftJournalSOAPForError(docType, docNo string, raw json.RawMessage) json.RawMessage {
	giInput, err := parseInventoryJournalInput(docType, raw)
	if err != nil {
		return nil
	}
	ref := firstNonEmpty(strings.TrimSpace(giInput.Reference), strings.TrimSpace(docNo))
	if ref == "" {
		return nil
	}
	transDate := firstNonEmpty(strings.TrimSpace(giInput.TransDate), time.Now().Format("2006-01-02"))
	docDate := firstNonEmpty(strings.TrimSpace(giInput.DocumentDate), transDate)
	postingDate := firstNonEmpty(strings.TrimSpace(giInput.PostingDate), transDate)
	ccy := firstNonEmpty(strings.ToUpper(strings.TrimSpace(giInput.Currency)), envOr("FIN_GI_CURRENCY", "USD"))
	companyCode := firstNonEmpty(strings.TrimSpace(giInput.CompanyCode), DefaultCompanyCode())
	amount := round2(math.Abs(giInput.TotalAmount))
	if amount == 0 && giInput.UnitCost > 0 {
		amount = round2(math.Abs(giInput.Quantity) * giInput.UnitCost)
	}

	txType := strings.ToUpper(strings.TrimSpace(giInput.TransactionType))
	isReturn := txType == "GOODS_RETURN" || txType == "RETURN"
	isGI := isReturn || txType == "GOODS_ISSUE" || txType == "GI" || txType == "WL" || strings.EqualFold(docType, model.DocTypeJournalGI)
	accDocType, headerText, dc1, dc2 := "WA", "Stock Adjustment", "S", "H"
	if isGI {
		accDocType, headerText, dc1, dc2 = "WL", "Goods Issue", "H", "S"
		if isReturn {
			headerText, dc1, dc2 = "Goods Return", "S", "H"
		}
	} else if giInput.Quantity < 0 {
		dc1, dc2 = "H", "S"
	}

	req := model.JournalEntryRequest{
		Reference:    ref,
		CompanyCode:  companyCode,
		DocumentType: accDocType,
		DocumentDate: docDate,
		PostingDate:  postingDate,
		Currency:     ccy,
		HeaderText:   headerText,
		Reference1:   giInput.Reference1,
		Reference2:   giInput.Reference2,
		Items: []model.JournalEntryItem{
			{
				GLAccount:   "<UNRESOLVED>",
				Amount:      amount,
				DebitCredit: dc1,
				ItemText:    formatJournalQuantity(giInput.Quantity),
				Material:    strings.TrimSpace(giInput.ItemNum),
			},
			{GLAccount: "<UNRESOLVED>", Amount: amount, DebitCredit: dc2, CostCenter: "<UNRESOLVED>", ItemText: ""},
		},
	}
	env, err := BuildJournalEntrySOAP(req, time.Now())
	if err != nil {
		return nil
	}
	b, _ := json.Marshal(env)
	return json.RawMessage(b)
}

func buildInventoryTransformErrorResponse(err error) json.RawMessage {
	if err == nil {
		return nil
	}
	payload := map[string]interface{}{
		"stage": "TRANSFORM",
		"error": err.Error(),
	}
	var valErr *client.SAPValuationLookupError
	if errors.As(err, &valErr) {
		payload["stage"] = "VALUATION_LOOKUP"
		if valErr.URL != "" {
			payload["target_url"] = valErr.URL
		}
		if valErr.StatusCode > 0 {
			payload["http_status"] = valErr.StatusCode
		}
		if len(bytes.TrimSpace(valErr.Body)) > 0 {
			if json.Valid(valErr.Body) {
				payload["sap_response"] = json.RawMessage(valErr.Body)
			} else {
				payload["sap_response"] = string(valErr.Body)
			}
		}
	}
	b, _ := json.Marshal(payload)
	return json.RawMessage(b)
}

func (s *SyncService) transformInventoryJournal(ctx context.Context, docType string, raw json.RawMessage) ([]byte, error) {
	giInput, err := parseInventoryJournalInput(docType, raw)
	if err != nil {
		return nil, err
	}

	fin := s.FinSvc
	if fin == nil {
		fin = NewFinanceService(s.PGRepo, s.SAPClient)
	}
	req, err := fin.DetermineJournalEntryFromGIOrAdj(ctx, giInput)
	if err != nil {
		if errors.Is(err, ErrValuationClassOutOfScope) {
			return nil, fmt.Errorf("%w: %v", errInventoryStagingSkipped, err)
		}
		return nil, err
	}
	if err := ValidateJournalEntry(&req); err != nil {
		return nil, err
	}

	refType := budgetRefType(docType)
	if !skipBudgetLock(ctx) && s.PGRepo != nil && s.PGRepo.Pool != nil {
		year := time.Now().Year()
		if t, parseErr := time.Parse("2006-01-02", req.PostingDate); parseErr == nil {
			year = t.Year()
		}
		_ = s.PGRepo.ReleaseBudgetLocks(ctx, refType, req.Reference)
		for combo, amount := range journalBudgetLines(req) {
			ok, lockErr := s.PGRepo.CheckAndLockBudget(ctx, combo, year, refType, req.Reference+"|"+combo, round2(amount))
			if !ok || lockErr != nil {
				_ = s.PGRepo.ReleaseBudgetLocks(ctx, refType, req.Reference)
				if lockErr == nil {
					lockErr = fmt.Errorf("budget lock rejected")
				}
				return nil, fmt.Errorf("pagu %s: %v", combo, lockErr)
			}
		}
	}

	envelope, err := BuildJournalEntrySOAP(req, time.Now())
	if err != nil {
		if !skipBudgetLock(ctx) && s.PGRepo != nil && s.PGRepo.Pool != nil {
			_ = s.PGRepo.ReleaseBudgetLocks(ctx, refType, req.Reference)
		}
		return nil, err
	}
	return json.Marshal(envelope)
}

type skipBudgetLockKey struct{}

// withoutBudgetLock: transform tanpa cek/lock pagu (preview & migrasi PO historis).
func withoutBudgetLock(ctx context.Context) context.Context {
	return context.WithValue(ctx, skipBudgetLockKey{}, true)
}

func skipBudgetLock(ctx context.Context) bool {
	v, _ := ctx.Value(skipBudgetLockKey{}).(bool)
	return v
}

// PreviewTransform menjalankan ulang mapping engine untuk payload staging hasil inline edit Panel (Tab 1),
// tanpa menyimpan apa pun dan tanpa lock budget. Hasilnya ditampilkan di Tab 2 sebelum Save.
func (s *SyncService) PreviewTransform(ctx context.Context, docType string, raw json.RawMessage) ([]byte, error) {
	return s.transformByDocType(withoutBudgetLock(ctx), docType, raw)
}

// TransformPO mengekspor fungsi transformasi PO untuk testing dan controller
func (s *SyncService) TransformPO(ctx context.Context, raw json.RawMessage) ([]byte, error) {
	return s.transformPO(ctx, raw)
}

// Transformasi khusus PO Maximo -> SAP Grow OData v4 Purchase Order (Deep Insert)
func (s *SyncService) transformPO(ctx context.Context, raw json.RawMessage) ([]byte, error) {
	var maxPO model.MaximoPOHeader
	if err := json.Unmarshal(raw, &maxPO); err != nil {
		return nil, fmt.Errorf("invalid json maximo po: %w", err)
	}

	// Fallback jika LINES kosong, coba periksa apakah format generic map
	if len(maxPO.Lines) == 0 {
		var genericMap map[string]interface{}
		if gErr := json.Unmarshal(raw, &genericMap); gErr == nil {
			if po, ok := genericMap["PONUM"].(string); ok && po != "" {
				maxPO.PONum = po
			}
			if v, ok := genericMap["VENDOR"].(string); ok && v != "" {
				maxPO.Vendor = v
			}
			if d, ok := genericMap["ORDERDATE"].(string); ok && d != "" {
				maxPO.OrderDate = d
			}
			if c, ok := genericMap["CURRENCYCODE"].(string); ok && c != "" {
				maxPO.CurrencyCode = c
			}
			if dpType, ok := genericMap["DOWNPAYMENTTYPE"].(string); ok && dpType != "" {
				maxPO.DownPaymentType = dpType
			}
			if dpDue, ok := genericMap["DOWNPAYMENTDUEDATE"].(string); ok && dpDue != "" {
				maxPO.DownPaymentDueDate = dpDue
			}
			if dpPct, ok := genericMap["DOWNPAYMENTPERCENTAGE"].(float64); ok {
				maxPO.DownPaymentPercentageOfTotAmt = dpPct
			}
		}
	}

	// 1. Tentukan PurchaseOrderType: hardcode ZBPI
	cleanPO := strings.TrimSpace(maxPO.PONum)
	sapPONum := ConvertMaximoPOToSAP(cleanPO)
	poType := "ZBPI"
	if custom := s.dv(ctx, "PO_TYPE_DEFAULT"); custom != "" && custom != "ZPRC" && custom != "ZCTR" {
		poType = custom
	}

	// 2. Nomor PO asli Maximo selalu ditaruh di field SupplierRespSalesPersonName
	salesPerson := cleanPO

	docCurrency := strings.TrimSpace(maxPO.CurrencyCode)
	if docCurrency == "" {
		docCurrency = s.dv(ctx, "PO_DEFAULT_CURRENCY")
	}
	defMaterial, defUOM, defPlant, defCostCenter := s.dv(ctx, "PO_DEFAULT_MATERIAL"), s.dv(ctx, "PO_DEFAULT_UOM"), s.dv(ctx, "PO_DEFAULT_PLANT"), s.dv(ctx, "PO_DEFAULT_COST_CENTER")
	acctCat, noTaxCode, taxCond := s.dv(ctx, "PO_ACCOUNT_ASSIGNMENT_CATEGORY"), s.dv(ctx, "PO_NO_TAX_CODE"), s.dv(ctx, "PO_TAX_CONDITION_TYPE")
	noteType, noteLang := s.dv(ctx, "PO_ITEM_NOTE_TEXT_TYPE"), s.dv(ctx, "PO_LANGUAGE")
	if noteType == "" {
		noteType = "F01"
	}
	if noteLang == "" {
		noteLang = "EN"
	}

	orderDate := strings.TrimSpace(maxPO.OrderDate)
	if orderDate == "" {
		orderDate = time.Now().Format("2006-01-02")
	}

	// 3. Down Payment (DP) fields di Header (Tipe 3 & 4)
	// Mendukung field baru Maximo: dppercent & dpreqdate, serta DOWNPAYMENTPERCENTAGE / DOWNPAYMENTDUEDATE.
	extractPODownPayment(raw, &maxPO)
	var dpType string
	var dpPct *float64
	var dpDueDate string

	if maxPO.DownPaymentPercentageOfTotAmt > 0 || maxPO.DownPaymentDueDate != "" || strings.EqualFold(maxPO.DownPaymentType, "V") {
		dpType = "V"
		val := maxPO.DownPaymentPercentageOfTotAmt
		dpPct = &val
		dpDueDate = maxPO.DownPaymentDueDate
	}

	// 4. Hitung total nilai PO untuk verifikasi Budget Lock & bangun items
	// Pagu ditahan per kombinasi [MAINACCOUNT]-[BUDGETCODE] dan tahun budget baris PO.
	type budgetKey struct {
		combo string
		year  int
	}
	budgetLines := map[budgetKey]float64{}
	var sapItems []model.SAPGrowPOItem

	for idx, line := range maxPO.Lines {
		bCode := strings.TrimSpace(line.BPIBudgetCode)
		if bCode == "" {
			bCode = strings.TrimSpace(line.BudgetCode)
		}
		if strings.TrimSpace(line.MainAccount) != "" && bCode != "" {
			year := time.Now().Year()
			if y, err := strconv.Atoi(strings.TrimSpace(line.BudgetYear)); err == nil && y > 2000 {
				year = y
			}
			budgetLines[budgetKey{BudgetCombination(line.MainAccount, bCode), year}] += line.OrderQty * line.UnitCost
		}

		itemNum := strings.TrimSpace(line.ItemNum)
		if itemNum == "" {
			itemNum = defMaterial
		}
		if itemNum == "" {
			return nil, fmt.Errorf("PO line %d: ITEMNUM is empty and PO_DEFAULT_MATERIAL is not set", idx+1)
		}

		// Line Number: gunakan POLINENUM jika ada, jika tidak urutkan idx+1
		lineNumStr := fmt.Sprintf("%d", line.POLineNum)
		if line.POLineNum <= 0 {
			lineNumStr = fmt.Sprintf("%d", idx+1)
		}

		// 6. Deskripsi Item:
		// Prioritaskan pol_desc_ld (line.POLDescLD). Fallback ke line.Description, lalu itemNum.
		// PurchaseOrderItemText maksimal 40 karakter (dipotong middleware).
		// _PurchaseOrderItem._PurchaseOrderItemNote.PlainLongText diisi deskripsi lengkap (full desc).
		fullDesc := strings.TrimSpace(line.POLDescLD)
		if fullDesc == "" {
			fullDesc = strings.TrimSpace(line.Description)
		}
		if fullDesc == "" {
			fullDesc = itemNum
		}

		// Untuk PurchaseOrderItemText (CHAR 40 SAP): ganti newline/tab jadi spasi tunggal lalu potong 40 karakter
		singleLineDesc := strings.Join(strings.Fields(fullDesc), " ")
		itemText := truncateRunes(singleLineDesc, 40)

		// UOM conversion
		orderUnit := strings.TrimSpace(line.OrderUnit)
		if orderUnit == "" {
			orderUnit = defUOM
		}
		if s.PGRepo != nil {
			if u, err := s.PGRepo.GetSAPUOM(ctx, orderUnit); err == nil && u != "" {
				orderUnit = u
			}
		}

		// 5. Plant: jika JKT 1000 jika BTNG 2000
		rawPlant := strings.TrimSpace(line.SiteID)
		if rawPlant == "" {
			rawPlant = strings.TrimSpace(maxPO.SiteID)
		}
		var plant string
		switch strings.ToUpper(rawPlant) {
		case "JKT":
			plant = "1000"
		case "BTNG":
			plant = "2000"
		case "1000":
			plant = "1000"
		case "2000":
			plant = "2000"
		default:
			if rawPlant != "" {
				plant = convertSiteIDToPlant(rawPlant, defPlant)
			} else {
				if defPlant != "" && defPlant != "5110" {
					plant = defPlant
				} else {
					plant = "1000"
				}
			}
		}

		// 8. Cost center untuk AccountAssignment: ambil dari BPIBUDGETCODE
		lineCostCenter := strings.TrimSpace(line.BPIBudgetCode)
		if lineCostCenter == "" {
			lineCostCenter = strings.TrimSpace(line.BudgetCode)
		}
		if lineCostCenter == "" {
			lineCostCenter = strings.TrimSpace(line.CostCenter)
		}
		if lineCostCenter == "" {
			lineCostCenter = defCostCenter
		}
		if lineCostCenter == "" {
			return nil, fmt.Errorf("PO line %s: BPIBUDGETCODE / COSTCENTER is empty and PO_DEFAULT_COST_CENTER is not set", lineNumStr)
		}
		itemObj := model.SAPGrowPOItem{
			PurchaseOrderItem:              lineNumStr,
			Material:                       itemNum,
			Plant:                          plant,
			AccountAssignmentCategory:      acctCat,
			PurchaseOrderItemText:          itemText,
			PurchaseOrderQuantityUnit:      orderUnit,
			OrderPriceUnit:                 orderUnit,
			PurchasingInfoRecordUpdateCode: "",
			NetPriceAmount:                 line.UnitCost,
			DocumentCurrency:               docCurrency,
			OrderQuantity:                  line.OrderQty,
			NetPriceQuantity:               1,
			InvoiceIsGoodsReceiptBased:     true,
			IsCompletelyDelivered:          isPOClosedOrCancelled(maxPO.Status),
			PurOrdAccountAssignment: []model.SAPGrowPurOrdAccountAssignment{
				{
					PurchaseOrder:           sapPONum,
					PurchaseOrderItem:       lineNumStr,
					AccountAssignmentNumber: "1",
					CostCenter:              lineCostCenter,
				},
			},
			PurchaseOrderItemNote: []model.SAPGrowPurchaseOrderItemNote{
				{
					PurchaseOrder:     sapPONum,
					PurchaseOrderItem: lineNumStr,
					TextObjectType:    noteType,
					Language:          noteLang,
					PlainLongText:     fullDesc,
				},
			},
		}

		// 7. Logika Pajak (_PurOrdPricingElement & TaxCode V0)
		// Ketentuan:
		// - /PurchaseOrder/{PurchaseOrder}/_PurchaseOrderItem.TaxCode SELALU Hardcode = "V0"
		// - _PurOrdPricingElement berisi ConditionType DRG1 dan ConditionRateRatioUnit %
		// - ConditionRateAmount diisi dari nilai angka TaxCode1 (misal 15PPN -> 15, 11PPN -> 11).
		//   Jika TaxCode kosong / null dari database, maka ConditionRateAmount = 0.
		// - Catatan: PMP0 di-take out dari _PurOrdPricingElement.
		itemObj.TaxCode = "V0"
		if noTaxCode != "" {
			itemObj.TaxCode = noTaxCode
		}

		tax1 := strings.TrimSpace(line.TaxCodePPN)
		taxRate := parseTaxRate(tax1) // Jika kosong / null -> 0.0; jika "15PPN" -> 15.0; jika "11PPN" -> 11.0

		itemObj.PurOrdPricingElement = []model.SAPGrowPurOrdPricingElement{
			{
				PurchaseOrderItem:      lineNumStr,
				ConditionType:          taxCond,
				ConditionRateAmount:    taxRate,
				ConditionRateRatioUnit: "%",
			},
		}

		sapItems = append(sapItems, itemObj)
	}

	// Validasi & Lock Budget: lock lama PO ini dilepas dulu agar revisi baris tidak meninggalkan lock basi.
	// Preview (inline edit Panel) dan migrasi PO historis < 2025 tidak menyentuh pagu.
	if len(budgetLines) > 0 && s.PGRepo != nil && s.PGRepo.Pool != nil && !skipBudgetLock(ctx) {
		_ = s.PGRepo.ReleaseBudgetLocks(ctx, "PO", cleanPO)
		for k, amount := range budgetLines {
			ok, err := s.PGRepo.CheckAndLockBudget(ctx, k.combo, k.year, "PO", cleanPO+"|"+k.combo, math.Round(amount*100)/100)
			if !ok || err != nil {
				_ = s.PGRepo.ReleaseBudgetLocks(ctx, "PO", cleanPO)
				return nil, fmt.Errorf("transaction lock budget rejected (%s): %v", k.combo, err)
			}
		}
	}

	// 2. CompanyCode hardcode 1000
	companyCode := s.dv(ctx, "PO_COMPANY_CODE")
	if companyCode == "" || companyCode == "5110" {
		companyCode = "1000"
	}

	// 3. PurchasingOrganization BPI
	purchasingOrg := s.dv(ctx, "PO_PURCHASING_ORG")
	if purchasingOrg == "" || purchasingOrg == "5110" {
		purchasingOrg = "BPI"
	}

	// Bentuk struktur OData v4 SAP Grow
	// 4. Header: Language di-take out (tidak diisi, omitempty di struct)
	sapPO := model.SAPGrowPOPayload{
		PurchaseOrder:                 sapPONum,
		PurchaseOrderType:             poType,
		PurchaseOrderDate:             orderDate,
		CompanyCode:                   companyCode,
		PurchasingOrganization:        purchasingOrg,
		PurchasingGroup:               s.dv(ctx, "PO_PURCHASING_GROUP"),
		Supplier:                      strings.TrimSpace(maxPO.Vendor),
		SupplierRespSalesPersonName:   salesPerson,
		CorrespncInternalReference:    truncateRunes(firstPOItemTaxCode(maxPO.Lines), 12),
		DocumentCurrency:              docCurrency,
		DownPaymentType:               dpType,
		DownPaymentPercentageOfTotAmt: dpPct,
		DownPaymentDueDate:            dpDueDate,
		PurchaseOrderItem:             sapItems,
	}

	actualPOField := strings.TrimSpace(s.dv(ctx, "PO_ACTUAL_DATE_SAP_FIELD"))
	if actualPOField == "" {
		actualPOField = "CorrespncExternalReference"
	}
	actualPODate := normalizePODateOnly(maxPO.ActualDatePO)
	if actualPODate != "" && actualPOField == "CorrespncExternalReference" {
		sapPO.CorrespncExternalReference = actualPODate
	}

	outBytes, err := json.Marshal(sapPO)
	if err != nil {
		return nil, err
	}
	if actualPOField != "" && actualPOField != "CorrespncExternalReference" && actualPODate != "" {
		var rawOut map[string]interface{}
		if uErr := json.Unmarshal(outBytes, &rawOut); uErr == nil {
			rawOut[actualPOField] = actualPODate
			if patched, mErr := json.Marshal(rawOut); mErr == nil {
				return patched, nil
			}
		}
	}
	return outBytes, nil
}

var reTaxRate = regexp.MustCompile(`[0-9]+(\.[0-9]+)?`)

func firstPOItemTaxCode(lines []model.MaximoPOLine) string {
	if len(lines) == 0 {
		return ""
	}
	for _, l := range lines {
		if l.POLineNum == 1 {
			return strings.TrimSpace(l.TaxCodePPN)
		}
	}
	return strings.TrimSpace(lines[0].TaxCodePPN)
}

func normalizePODateOnly(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if len(s) >= 10 {
		if _, err := time.Parse("2006-01-02", s[:10]); err == nil {
			return s[:10]
		}
	}
	return s
}

// extractPODownPayment membaca field DP PO (dppercent, dpreqdate, atau DOWNPAYMENT*) secara case-insensitive.
func extractPODownPayment(raw json.RawMessage, maxPO *model.MaximoPOHeader) {
	if maxPO.DPPercent > 0 && maxPO.DownPaymentPercentageOfTotAmt <= 0 {
		maxPO.DownPaymentPercentageOfTotAmt = maxPO.DPPercent
	}
	if maxPO.DPReqDate != "" && maxPO.DownPaymentDueDate == "" {
		maxPO.DownPaymentDueDate = maxPO.DPReqDate
	}

	var genericMap map[string]interface{}
	if json.Unmarshal(raw, &genericMap) == nil {
		for k, v := range genericMap {
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "dppercent", "dp_percent", "downpaymentpercentage", "downpaymentpercentageoftotamt":
				if maxPO.DownPaymentPercentageOfTotAmt <= 0 {
					switch n := v.(type) {
					case float64:
						maxPO.DownPaymentPercentageOfTotAmt = n
					case string:
						if parsed, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
							maxPO.DownPaymentPercentageOfTotAmt = parsed
						}
					}
				}
			case "dpreqdate", "dp_req_date", "downpaymentduedate":
				if maxPO.DownPaymentDueDate == "" {
					if s, ok := v.(string); ok {
						maxPO.DownPaymentDueDate = s
					}
				}
			case "downpaymenttype":
				if maxPO.DownPaymentType == "" {
					if s, ok := v.(string); ok {
						maxPO.DownPaymentType = s
					}
				}
			}
		}
	}

	maxPO.DownPaymentDueDate = normalizePODateOnly(maxPO.DownPaymentDueDate)
}

func parseTaxRate(taxCode string) float64 {
	trimmed := strings.TrimSpace(taxCode)
	if trimmed == "" {
		return 0.0
	}
	m := reTaxRate.FindString(trimmed)
	if m != "" {
		if val, err := strconv.ParseFloat(m, 64); err == nil {
			return val
		}
	}
	return 0.0
}

// parseTaxRateOr membaca tarif dari kode pajak Maximo (15PPN, 11PPN, PPN11, V11, 11%); def bila tidak berisi angka.
func parseTaxRateOr(taxCode string, def float64) float64 {
	trimmed := strings.TrimSpace(taxCode)
	if trimmed == "" {
		return def
	}
	m := reTaxRate.FindString(trimmed)
	if m != "" {
		if val, err := strconv.ParseFloat(m, 64); err == nil {
			return val
		}
	}
	return def
}

// ConvertMaximoPOToSAP mengonversi nomor PO Maximo ke format PurchaseOrder SAP Grow sesuai aturan:
// - Prefix 45: Hapus 1 digit angka 0 setelah "45" (cth: 4500005678 -> 450005678)
// - Prefix 47: Hapus 4 digit angka 0 setelah "47", ubah "-" jadi "0", jika digit setelah "-" hanya 1 digit, tambahkan 0 di depannya (cth: 4700000012-23 -> 470012023, 4700000123-1 -> 470123001)
// - Fallback prefix lain: gunakan nomor asli yang di-trim
func ConvertMaximoPOToSAP(maximoPONum string) string {
	cleanPO := strings.TrimSpace(maximoPONum)
	if cleanPO == "" {
		return ""
	}

	// 1. Prefix 45: Hapus 1 digit '0' setelah "45"
	if strings.HasPrefix(cleanPO, "45") {
		rest := cleanPO[2:]
		if strings.HasPrefix(rest, "0") {
			return "45" + rest[1:]
		}
		return cleanPO
	}

	// 2. Prefix 47: Hapus 4 digit '0' setelah "47", '-' ubah jadi '0', padding digit setelah '-'
	if strings.HasPrefix(cleanPO, "47") {
		parts := strings.SplitN(cleanPO, "-", 2)
		mainPart := parts[0]
		subPart := ""
		if len(parts) > 1 {
			subPart = strings.TrimSpace(parts[1])
		}

		// Hapus maksimal 4 angka '0' setelah "47"
		rest := mainPart[2:]
		zerosRemoved := 0
		for zerosRemoved < 4 && strings.HasPrefix(rest, "0") {
			rest = rest[1:]
			zerosRemoved++
		}
		convertedMain := "47" + rest

		if subPart != "" {
			if len(subPart) == 1 {
				subPart = "0" + subPart
			}
			return convertedMain + "0" + subPart
		}
		return convertedMain
	}

	return cleanPO
}

// defaultPlantMap adalah pemetaan lama SITEID -> Plant (dipakai bila menu Default Value tidak tersedia).
const defaultPlantMap = "JKT=1000,1000=1000,BTNG=2000,2000=2000"

func convertSiteIDToPlant(siteID string, defaultPlant string) string {
	return convertSiteIDToPlantMap(siteID, defaultPlant, defaultPlantMap)
}

// convertSiteIDToPlantMap memetakan SITEID Maximo ke Plant SAP sesuai GRN_PLANT_MAP ("SITE=PLANT,...").
// SITEID yang tidak terdaftar dikirim apa adanya; SITEID kosong memakai defaultPlant.
func convertSiteIDToPlantMap(siteID, defaultPlant, plantMap string) string {
	clean := strings.ToUpper(strings.TrimSpace(siteID))
	if clean == "" {
		return defaultPlant
	}
	for _, pair := range splitList(plantMap) {
		if k, v, ok := strings.Cut(pair, "="); ok && strings.EqualFold(strings.TrimSpace(k), clean) {
			return strings.TrimSpace(v)
		}
	}
	return clean
}

// ValidatePOChange memeriksa apakah PO dapat diubah/direvisi berdasarkan dokumen material SAP.
// Aturan:
// - if no matdoc found = PO bisa di change (true)
// - if matdoc found = hitung 101 - 102 - 122
// - If Hasil > 0 = PO do not change (false)
// - if hasil <= 0 = PO monggo di change (true)
func (s *SyncService) ValidatePOChange(ctx context.Context, poNum string) (bool, string, error) {
	if s.SAPClient == nil {
		return true, "", nil
	}

	ep, err := s.PGRepo.GetSAPEndpointByCode(ctx, "GR_WITH_PO")
	if err != nil || ep == nil {
		ep, err = s.PGRepo.GetSAPEndpointByCode(ctx, "GRN")
	}
	if err != nil || ep == nil {
		return true, "", nil
	}

	items, err := s.SAPClient.GetMaterialDocumentItemsByPO(ep, poNum)
	if err != nil {
		return false, "", fmt.Errorf("could not query material documents for PO %s: %w", poNum, err)
	}

	if len(items) == 0 {
		return true, "No material document found, PO can be changed", nil
	}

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
	if hasil > 0 {
		return false, fmt.Sprintf("PO cannot be changed: active goods receipts exist (101: %.2f - 102: %.2f - 122: %.2f = %.2f > 0)",
			sum101, sum102, sum122, hasil), nil
	}

	return true, fmt.Sprintf("PO can be changed: material document net qty is %.2f", hasil), nil
}

func resolveSAPPONumberFromPayload(payload []byte, fallbackDocNo string) string {
	var m struct {
		PurchaseOrder string `json:"PurchaseOrder"`
	}
	if err := json.Unmarshal(payload, &m); err == nil && strings.TrimSpace(m.PurchaseOrder) != "" {
		return strings.TrimSpace(m.PurchaseOrder)
	}
	return ConvertMaximoPOToSAP(fallbackDocNo)
}

// TransformVendor mengekspor transformasi vendor Maximo ke SAP Business Partner untuk testing / controller
func (s *SyncService) TransformVendor(ctx context.Context, raw json.RawMessage) ([]byte, error) {
	return s.transformVendor(ctx, raw)
}

// Transformasi data Vendor Maximo -> SAP Grow OData v2 Business Partner (A_BusinessPartner Deep Entity)
func (s *SyncService) transformVendor(ctx context.Context, raw json.RawMessage) ([]byte, error) {
	var company, bpiVendorGroup, currencyCode, name, orgID string

	// 1. Coba unmarshal sebagai MaximoVendorRecord langsung
	var vRec model.MaximoVendorRecord
	if err := json.Unmarshal(raw, &vRec); err == nil && vRec.Company != "" {
		company = vRec.Company
		bpiVendorGroup = vRec.BPIVendorGroup
		currencyCode = vRec.CurrencyCode
		name = vRec.Name
		orgID = vRec.OrgID
	} else {
		// 2. Coba parse map dinamis (misal dari extractGeneric atau format lain)
		var m map[string]interface{}
		if err := json.Unmarshal(raw, &m); err == nil {
			getString := func(keys ...string) string {
				for _, k := range keys {
					if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
						return strings.TrimSpace(v)
					}
				}
				return ""
			}
			company = getString("COMPANY", "company", "Company", "BusinessPartner")
			bpiVendorGroup = getString("BPIVENDORGROUP", "bpivendorgroup", "VendorGroup", "vendor_group")
			currencyCode = getString("CURRENCYCODE", "currencycode", "CurrencyCode", "currency")
			name = getString("NAME", "name", "Name", "OrganizationBPName1")
			orgID = getString("ORGID", "orgid", "OrgID")

			// Jika data terbungkus di dalam array "DATA"
			if company == "" {
				if dataArr, ok := m["DATA"].([]interface{}); ok && len(dataArr) > 0 {
					if firstRow, ok := dataArr[0].(map[string]interface{}); ok {
						for k, v := range firstRow {
							valStr := fmt.Sprintf("%v", v)
							switch strings.ToLower(k) {
							case "company":
								company = valStr
							case "bpivendorgroup":
								bpiVendorGroup = valStr
							case "currencycode":
								currencyCode = valStr
							case "name":
								name = valStr
							case "orgid":
								orgID = valStr
							}
						}
					}
				}
			}
		}
	}

	company = strings.TrimSpace(company)
	if company == "" {
		return nil, fmt.Errorf("field company / BusinessPartner is required")
	}

	// 3. Mapping BusinessPartnerGrouping
	bpGrouping := s.dv(ctx, "BP_DEFAULT_GROUPING")
	bpCompany := s.dv(ctx, "BP_COMPANY_CODE")
	if bpCompany == "" || bpCompany == "5110" {
		bpCompany = "1000"
	}
	if s.PGRepo != nil {
		if g, err := s.PGRepo.GetBPGrouping(ctx, bpiVendorGroup); err == nil && g != "" {
			bpGrouping = g
		}
	}

	// 4. Split name ke OrganizationBPName 1..4 (maksimal 40 karakter per field)
	name1, name2, name3, name4 := splitBPName(name)

	// 5. Mapping Reconciliation Account
	reconAccount := s.dv(ctx, "BP_DEFAULT_RECON_ACCOUNT")
	if s.PGRepo != nil {
		if acc, err := s.PGRepo.GetReconAccount(ctx, bpiVendorGroup, bpCompany); err == nil && acc != "" {
			reconAccount = acc
		}
	}

	// 6. Currency, Roles & PurchasingOrg
	docCurrency := strings.TrimSpace(currencyCode)
	if docCurrency == "" {
		docCurrency = s.dv(ctx, "BP_DEFAULT_CURRENCY")
	}
	var roles []model.SAPBPRole
	for _, role := range splitList(s.dv(ctx, "BP_ROLES")) {
		roles = append(roles, model.SAPBPRole{BusinessPartnerRole: role})
	}
	if len(roles) == 0 {
		roles = []model.SAPBPRole{
			{BusinessPartnerRole: "FLVN00"},
			{BusinessPartnerRole: "FLVN01"},
		}
	}
	bpPurchasingOrg := s.dv(ctx, "BP_PURCHASING_ORG")
	if bpPurchasingOrg == "" || bpPurchasingOrg == "5110" {
		bpPurchasingOrg = "BPI"
	}
	paymentTerms := s.resolveVendorPaymentTerms(ctx)
	bpCategory := strings.TrimSpace(s.dv(ctx, "BP_CATEGORY"))
	if bpCategory == "" {
		bpCategory = "2"
	}
	formOfAddress := strings.TrimSpace(s.dv(ctx, "BP_FORM_OF_ADDRESS"))
	if formOfAddress == "" {
		formOfAddress = "0003"
	}
	bpCountry := strings.TrimSpace(s.dv(ctx, "BP_COUNTRY"))
	if bpCountry == "" {
		bpCountry = "ID"
	}
	bpLanguage := strings.TrimSpace(s.dv(ctx, "BP_LANGUAGE"))
	if bpLanguage == "" {
		bpLanguage = "EN"
	}

	_ = orgID // Bisa dipakai di masa depan jika ada mapping org

	// 7. Bentuk payload target SAP Grow OData v2 Business Partner
	sapBP := model.SAPGrowBPPayload{
		BusinessPartner:          company,
		BusinessPartnerCategory:  bpCategory,
		BusinessPartnerGrouping:  bpGrouping,
		OrganizationBPName1:      name1,
		OrganizationBPName2:      name2,
		OrganizationBPName3:      name3,
		OrganizationBPName4:      name4,
		SearchTerm1:              "",
		FormOfAddress:            formOfAddress,
		BusinessPartnerIsBlocked: false,
		ToBusinessPartnerRole:    roles,
		ToBusinessPartnerAddress: []model.SAPBPAddress{
			{Country: bpCountry, Language: bpLanguage},
		},
		ToSupplier: &model.SAPBPSupplier{
			ToSupplierCompany: []model.SAPSupplierCompany{
				{
					CompanyCode:           bpCompany,
					ReconciliationAccount: reconAccount,
					PaymentTerms:          paymentTerms,
				},
			},
			ToSupplierPurchasingOrg: []model.SAPSupplierPurchasingOrg{
				{
					PurchasingOrganization: bpPurchasingOrg,
					PurchaseOrderCurrency:  docCurrency,
					PaymentTerms:           paymentTerms,
				},
			},
		},
	}

	return json.Marshal(sapBP)
}

func (s *SyncService) resolveVendorPaymentTerms(ctx context.Context) string {
	paymentTerms := strings.TrimSpace(s.dv(ctx, "BP_PAYMENT_TERMS"))
	if paymentTerms == "" || strings.EqualFold(paymentTerms, "Z030") {
		return "Z021"
	}
	return paymentTerms
}

// splitBPName memecah nama vendor menjadi 4 slot (max 40 karakter per slot) berbasis kata (word-wrap)
// agar kata tidak terpotong di tengah-tengah.
func splitBPName(name string) (string, string, string, string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", "", "", ""
	}

	words := strings.Fields(name)
	chunks := make([]string, 0, 4)
	var current strings.Builder

	pushChunk := func() {
		if current.Len() > 0 {
			chunks = append(chunks, current.String())
			current.Reset()
		}
	}

	for _, word := range words {
		if len(chunks) == 3 {
			// Sudah di slot terakhir (OrganizationBPName4)
			wordRunes := []rune(word)
			currLen := len([]rune(current.String()))
			if currLen == 0 {
				if len(wordRunes) > 40 {
					current.WriteString(string(wordRunes[:40]))
				} else {
					current.WriteString(word)
				}
			} else if currLen+1+len(wordRunes) <= 40 {
				current.WriteByte(' ')
				current.WriteString(word)
			}
			continue
		}

		wordRunes := []rune(word)
		// Jika ada kata tunggal tanpa spasi yang melebihi 40 karakter
		for len(wordRunes) > 40 {
			pushChunk()
			if len(chunks) >= 4 {
				break
			}
			chunks = append(chunks, string(wordRunes[:40]))
			wordRunes = wordRunes[40:]
		}
		if len(chunks) >= 4 {
			break
		}
		if len(wordRunes) == 0 {
			continue
		}
		word = string(wordRunes)

		currLen := len([]rune(current.String()))
		if currLen == 0 {
			current.WriteString(word)
		} else if currLen+1+len([]rune(word)) <= 40 {
			current.WriteByte(' ')
			current.WriteString(word)
		} else {
			pushChunk()
			if len(chunks) >= 4 {
				break
			}
			current.WriteString(word)
		}
	}
	pushChunk()

	var res [4]string
	for i := 0; i < len(chunks) && i < 4; i++ {
		res[i] = strings.TrimSpace(chunks[i])
	}
	return res[0], res[1], res[2], res[3]
}

// TransformItem mengekspor transformasi Item/Material Maximo ke SAP Product OData v2 untuk testing / controller
func (s *SyncService) TransformItem(ctx context.Context, raw json.RawMessage) ([]byte, error) {
	return s.transformItem(ctx, raw)
}

// isServiceItemType returns true for Maximo service ITEMTYPE variants (SERVICE / STDSERVICE).
func isServiceItemType(itemType string) bool {
	switch strings.ToUpper(strings.TrimSpace(itemType)) {
	case "SERVICE", "STDSERVICE":
		return true
	default:
		return false
	}
}

func isNonStockType(stockType string) bool {
	norm := strings.NewReplacer("-", "", " ", "", "_", "").Replace(strings.ToUpper(strings.TrimSpace(stockType)))
	return norm == "NONSTOCK"
}

type parsedMaximoItem struct {
	itemNum, itemGroupID, itemType, stockType, issueUnit, orderUnit, description string
}

func parseMaximoItemFields(raw json.RawMessage) parsedMaximoItem {
	var res parsedMaximoItem

	// 1. Coba unmarshal sebagai model.MaximoItemPayload
	var p model.MaximoItemPayload
	if err := json.Unmarshal(raw, &p); err == nil && p.ItemNum != "" {
		res.itemNum = p.ItemNum
		res.itemGroupID = p.ItemGroupID
		res.itemType = p.ItemType
		res.stockType = p.StockType
		res.issueUnit = p.IssueUnit
		res.orderUnit = p.OrderUnit
		res.description = p.Description
		return res
	}

	// 2. Fallback parsing generic map
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err == nil {
		getString := func(keys ...string) string {
			for _, k := range keys {
				if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
					return strings.TrimSpace(v)
				}
			}
			return ""
		}
		res.itemNum = getString("ITEMNUM", "itemnum", "ItemNum", "Product", "product")
		res.itemGroupID = getString("ITEMGROUPID", "itemgroupid", "bpiitemgroupid", "BPIITEMGROUPID", "ProductGroup", "ItemGroupID")
		res.itemType = getString("ITEMTYPE", "itemtype", "ItemType", "ProductType")
		res.stockType = getString("STOCKTYPE", "stocktype", "Stocktype", "StockType")
		res.issueUnit = getString("ISSUEUNIT", "issueunit", "BaseUnit", "baseunit", "IssueUnit")
		res.orderUnit = getString("ORDERUNIT", "orderunit", "PurchaseOrderQuantityUnit", "OrderUnit")
		res.description = getString("DESCRIPTION", "description", "Description", "ProductDescription")

		// Cek jika terbungkus di dalam array DATA (ekstraksi generic)
		if res.itemNum == "" {
			if dataArr, ok := m["DATA"].([]interface{}); ok && len(dataArr) > 0 {
				if firstRow, ok := dataArr[0].(map[string]interface{}); ok {
					for k, v := range firstRow {
						valStr := fmt.Sprintf("%v", v)
						switch strings.ToLower(k) {
						case "itemnum", "product":
							res.itemNum = valStr
						case "itemgroupid", "bpiitemgroupid", "productgroup":
							res.itemGroupID = valStr
						case "itemtype", "producttype":
							res.itemType = valStr
						case "stocktype":
							res.stockType = valStr
						case "issueunit", "baseunit":
							res.issueUnit = valStr
						case "orderunit", "purchaseorderquantityunit":
							res.orderUnit = valStr
						case "description", "productdescription":
							res.description = valStr
						}
					}
				}
			}
		}
	}
	return res
}

// transformItem mentransformasi data Item Maximo ke skema OData v2 A_Product Deep Insert
func (s *SyncService) transformItem(ctx context.Context, raw json.RawMessage) ([]byte, error) {
	fields := parseMaximoItemFields(raw)
	itemNum := fields.itemNum
	itemGroupID := fields.itemGroupID
	itemType := fields.itemType
	stockType := fields.stockType
	issueUnit := fields.issueUnit
	orderUnit := fields.orderUnit
	description := fields.description

	itemNum = strings.ToUpper(strings.TrimSpace(itemNum))
	itemNum = strings.ReplaceAll(itemNum, "&", "N")
	if itemNum == "" {
		return nil, fmt.Errorf("field ITEMNUM / Product is required")
	}

	// 2. Mapping ProductType (Maximo ITEMTYPE -> SAP ProductType)
	// Default: ZITM
	productType := s.dv(ctx, "PRODUCT_DEFAULT_TYPE")
	serviceType := s.dv(ctx, "PRODUCT_SERVICE_TYPE")
	if s.PGRepo != nil && itemType != "" {
		if pt, err := s.PGRepo.GetMaterialConfigSAPValue(ctx, "ITEM_TYPE", itemType); err == nil && pt != "" {
			productType = pt
		} else if isServiceItemType(itemType) {
			productType = serviceType
		} else if strings.EqualFold(strings.TrimSpace(itemType), "ROH") {
			productType = "ROH"
		}
	} else if isServiceItemType(itemType) {
		productType = serviceType
	}

	// 3. Mapping ProductGroup (Kini dari Maximo StockType -> SAP ProductGroup / Material Group)
	// Default: PRODUCT_DEFAULT_GROUP (ZSTK) atau fallback ke nilai stockType
	productGroup := s.dv(ctx, "PRODUCT_DEFAULT_GROUP")
	fallbackStockGroup := func(rawStock string) string {
		if isNonStockType(rawStock) {
			return "ZNST"
		}
		if strings.EqualFold(strings.TrimSpace(rawStock), "SERVICE") {
			return serviceType
		}
		return strings.ToUpper(strings.TrimSpace(rawStock))
	}
	if s.PGRepo != nil && stockType != "" {
		if pg, err := s.PGRepo.GetMaterialConfigSAPValue(ctx, "STOCK_TYPE", stockType); err == nil && pg != "" {
			productGroup = pg
		} else {
			productGroup = fallbackStockGroup(stockType)
		}
	} else if stockType != "" {
		productGroup = fallbackStockGroup(stockType)
	}

	// 4. Mapping BaseUnit & PurchaseOrderQuantityUnit via uom_mappings
	baseUnit := s.dv(ctx, "PRODUCT_DEFAULT_BASE_UNIT")
	if s.PGRepo != nil && issueUnit != "" {
		if u, err := s.PGRepo.GetSAPUOM(ctx, issueUnit); err == nil && u != "" {
			baseUnit = u
		} else {
			baseUnit = strings.ToUpper(strings.TrimSpace(issueUnit))
		}
	} else if issueUnit != "" {
		baseUnit = strings.ToUpper(strings.TrimSpace(issueUnit))
	}

	poUnit := baseUnit
	if s.PGRepo != nil && orderUnit != "" {
		if u, err := s.PGRepo.GetSAPUOM(ctx, orderUnit); err == nil && u != "" {
			poUnit = u
		} else {
			poUnit = strings.ToUpper(strings.TrimSpace(orderUnit))
		}
	} else if orderUnit != "" {
		poUnit = strings.ToUpper(strings.TrimSpace(orderUnit))
	}

	// 5. Mapping ValuationClass (Kini dari Maximo ITEMGROUPID -> SAP ValuationClass)
	// Default: "3000" (Standard SAP Material Valuation Class)
	valuationClass := s.dv(ctx, "PRODUCT_DEFAULT_VALUATION_CLASS")
	if s.PGRepo != nil && itemGroupID != "" {
		if vc, err := s.PGRepo.GetMaterialConfigSAPValue(ctx, "ITEM_GROUP", itemGroupID); err == nil && vc != "" {
			valuationClass = vc
		}
	}

	// 6. Truncate Description to 40 chars (sesuai batasan field SAP S/4HANA MAKTX / ProductDescription max 40 karakter)
	desc := truncateRunes(description, 40)

	// 7. Plant & Valuation Areas: menu Default Value PRODUCT_PLANTS (seed awal dari SAP_PRODUCT_PLANTS bila diisi)
	plants := splitList(s.dv(ctx, "PRODUCT_PLANTS"))
	if len(plants) == 0 {
		return nil, fmt.Errorf("PRODUCT_PLANTS in Default Value is empty")
	}
	valProc := s.dv(ctx, "PRODUCT_VALUATION_PROCEDURE")
	purchGroup := s.dv(ctx, "PRODUCT_PURCHASING_GROUP")
	if purchGroup == "" {
		purchGroup = "001"
	}

	var plantItems []model.SAPProductPlant
	var valuationItems []model.SAPProductValuation
	for _, pl := range plants {
		plantItems = append(plantItems, model.SAPProductPlant{
			Product:         itemNum,
			Plant:           pl,
			PurchasingGroup: purchGroup,
		})
		valuationItems = append(valuationItems, model.SAPProductValuation{
			Product:                     itemNum,
			ValuationArea:               pl,
			ValuationClass:              valuationClass,
			InventoryValuationProcedure: valProc,
		})
	}

	// 8. PurchaseOrderQuantityUnit & to_ProductUnitsOfMeasure:
	// Sesuai aturan pemetaan SAP OData v2 A_Product:
	// - Jika IssueUnit == OrderUnit (satuan sama):
	//     PurchaseOrderQuantityUnit = "" (BLANK)
	//     to_ProductUnitsOfMeasure = nil (dikosongkan untuk mencegah SAP error M3/332 "The alternative unit of measure is the same as the base unit of measure")
	// - Jika IssueUnit != OrderUnit (satuan berbeda):
	//     PurchaseOrderQuantityUnit = poUnit (dari ORDERUNIT)
	//     to_ProductUnitsOfMeasure = 1 entri konversi 1:1 (AlternativeUnit = poUnit, BaseUnit = baseUnit)
	poUnitHeader := ""
	var uomWrapper *model.SAPProductUOMWrapper

	if poUnit != "" && !strings.EqualFold(poUnit, baseUnit) {
		poUnitHeader = poUnit
		uomWrapper = &model.SAPProductUOMWrapper{
			Results: []model.SAPProductUOM{
				{
					Product:             itemNum,
					AlternativeUnit:     poUnit,
					BaseUnit:            baseUnit,
					QuantityNumerator:   "1",
					QuantityDenominator: "1",
				},
			},
		}
	}

	// 9. Bangun struktur Deep Insert OData v2 A_Product
	sapProduct := model.SAPProductPayload{
		Product:                   itemNum,
		ProductType:               productType,
		CrossPlantStatus:          "",
		CrossPlantStatusValidity:  nil,
		ProductOldID:              valuationClass,
		IsMarkedForDeletion:       false,
		PurchaseOrderQuantityUnit: poUnitHeader,
		ProductGroup:              productGroup,
		BaseUnit:                  baseUnit,
		ToDescription: model.SAPProductDescriptionWrapper{
			Results: []model.SAPProductDescription{
				{
					Product:            itemNum,
					Language:           s.dv(ctx, "PRODUCT_LANGUAGE"),
					ProductDescription: desc,
				},
			},
		},
		ToPlant: model.SAPProductPlantWrapper{
			Results: plantItems,
		},
		ToProductUnitsOfMeasure: uomWrapper,
		ToValuation: model.SAPProductValuationWrapper{
			Results: valuationItems,
		},
	}

	return json.Marshal(sapProduct)
}

func isVendorDocType(s string) bool {
	switch strings.ToUpper(strings.TrimSpace(s)) {
	case "AXVENDOR", "VENDOR", "COMPANIES", "BP", "BUSINESS_PARTNER":
		return true
	default:
		return false
	}
}

// refreshVendorPayloadOnPush cleans legacy to_SupplierWithHoldingTax and Z030 PaymentTerms
// from pending/failed Business Partner payloads so retries immediately send the updated SAP payload.
func (s *SyncService) refreshVendorPayloadOnPush(ctx context.Context, current json.RawMessage) (json.RawMessage, bool) {
	if len(current) == 0 {
		return current, false
	}
	var cur model.SAPGrowBPPayload
	if json.Unmarshal(current, &cur) != nil {
		return current, false
	}
	changed := strings.Contains(string(current), `"to_SupplierWithHoldingTax"`)
	paymentTerms := s.resolveVendorPaymentTerms(ctx)
	if cur.ToSupplier != nil {
		for i := range cur.ToSupplier.ToSupplierCompany {
			pt := strings.TrimSpace(cur.ToSupplier.ToSupplierCompany[i].PaymentTerms)
			if pt == "" || strings.EqualFold(pt, "Z030") {
				cur.ToSupplier.ToSupplierCompany[i].PaymentTerms = paymentTerms
				changed = true
			}
		}
		for i := range cur.ToSupplier.ToSupplierPurchasingOrg {
			pt := strings.TrimSpace(cur.ToSupplier.ToSupplierPurchasingOrg[i].PaymentTerms)
			if pt == "" || strings.EqualFold(pt, "Z030") {
				cur.ToSupplier.ToSupplierPurchasingOrg[i].PaymentTerms = paymentTerms
				changed = true
			}
		}
	}
	if !changed {
		return current, false
	}
	updated, err := json.Marshal(cur)
	if err != nil {
		return current, false
	}
	return json.RawMessage(updated), true
}

// isSAPMatDoc: nomor Material Document SAP = 10 digit angka. Nomor palsu (SAP-<code>-...) tidak lolos.
// refreshItemPayloadOnPush re-runs transformItem when an existing ITEM SAP payload contains an invalid
// or unmapped raw Maximo value (for example ProductType='STDSERVICE' or unmapped ValuationClass),
// so retries after updating Material Config immediately send the valid SAP payload.
func (s *SyncService) refreshItemPayloadOnPush(ctx context.Context, doc model.Document, current json.RawMessage) (json.RawMessage, bool) {
	if s == nil || len(doc.RawPayload) == 0 {
		return current, false
	}
	rebuiltBytes, err := s.transformItem(ctx, doc.RawPayload)
	if err != nil {
		return current, false
	}
	var rebuilt model.SAPProductPayload
	if err := json.Unmarshal(rebuiltBytes, &rebuilt); err != nil {
		return current, false
	}
	var cur model.SAPProductPayload
	if len(current) == 0 || json.Unmarshal(current, &cur) != nil {
		return json.RawMessage(rebuiltBytes), true
	}

	rawFields := parseMaximoItemFields(doc.RawPayload)
	curPT := strings.TrimSpace(cur.ProductType)
	needsRefresh := curPT == "" || len(curPT) > 4 ||
		(rawFields.itemType != "" && strings.EqualFold(curPT, strings.TrimSpace(rawFields.itemType)) && !strings.EqualFold(curPT, rebuilt.ProductType))

	curPG := strings.TrimSpace(cur.ProductGroup)
	if !needsRefresh && curPG != "" && (strings.Contains(curPG, " ") ||
		(rawFields.stockType != "" && strings.EqualFold(curPG, strings.TrimSpace(rawFields.stockType)) && !strings.EqualFold(curPG, rebuilt.ProductGroup))) {
		needsRefresh = true
	}

	if !needsRefresh {
		rebuiltVC := ""
		if len(rebuilt.ToValuation.Results) > 0 {
			rebuiltVC = strings.TrimSpace(rebuilt.ToValuation.Results[0].ValuationClass)
		}
		for _, v := range cur.ToValuation.Results {
			vc := strings.TrimSpace(v.ValuationClass)
			if vc == "" || len(vc) > 4 || strings.Contains(vc, "-") ||
				(rawFields.itemGroupID != "" && strings.EqualFold(vc, strings.TrimSpace(rawFields.itemGroupID)) && !strings.EqualFold(vc, rebuiltVC)) {
				needsRefresh = true
				break
			}
		}
	}

	if !needsRefresh {
		return current, false
	}
	log.Printf("[INFO] Refreshing stale ITEM SAP payload for %s (%s): ProductType %q -> %q", doc.DocumentNo, doc.DocType, cur.ProductType, rebuilt.ProductType)
	return json.RawMessage(rebuiltBytes), true
}

func isSAPMatDoc(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) != 10 {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func isYear(s string) bool {
	y, err := strconv.Atoi(strings.TrimSpace(s))
	return err == nil && y >= 1900 && y <= 9999
}

// matDocYearFromResponse membaca MaterialDocumentYear dari respons SAP GR asli (OData v2 "d" atau root).
func matDocYearFromResponse(resp json.RawMessage) string {
	var m map[string]interface{}
	if len(resp) == 0 || json.Unmarshal(resp, &m) != nil {
		return ""
	}
	if d, ok := m["d"].(map[string]interface{}); ok {
		m = d
	}
	if y, ok := m["MaterialDocumentYear"].(string); ok && len(y) == 4 {
		return y
	}
	return ""
}

func formatQuantity(qty float64) string {
	return strconv.FormatFloat(qty, 'f', -1, 64)
}

// classifyGRNOperation menentukan apakah dokumen GRN (axreceipt / axservicereceipt)
// merupakan pembatalan (Cancel GR: VOIDRECEIPT / VOIDRETURN / CANCEL GR / CANCEL / CAN)
// atau pengembalian barang ke vendor (Return 122: RETURN).
func classifyGRNOperation(issueType, status string) (isCancel bool, isReturn bool) {
	checkCancel := func(val string) bool {
		switch strings.ToUpper(strings.TrimSpace(val)) {
		case "VOIDRETURN", "VOIDRECEIPT", "CANCEL GR", "CANCELGR", "CANCEL", "CAN":
			return true
		}
		return false
	}
	checkReturn := func(val string) bool {
		return strings.EqualFold(strings.TrimSpace(val), "RETURN")
	}

	if checkCancel(issueType) || checkCancel(status) {
		return true, false
	}
	if checkReturn(issueType) || checkReturn(status) {
		return false, true
	}
	return false, false
}

// resolveGRNReferenceMatDoc mencari nomor Material Document SAP (dan tahunnya) dari referensi Maximo,
// dengan prioritas field receiptrefnum, lalu REF_BPIGRNUMBER, BPIGRNUMBER, RECEIPTREF, dan fallback PONUM 500*.
func (s *SyncService) resolveGRNReferenceMatDoc(ctx context.Context, maxReceipt model.MaximoReceiptHeader) (string, string) {
	candidates := []string{
		strings.TrimSpace(maxReceipt.ReceiptRefNum),
	}
	for _, ln := range maxReceipt.Lines {
		if r := strings.TrimSpace(ln.ReceiptRefNum); r != "" {
			candidates = append(candidates, r)
		}
	}
	candidates = append(candidates,
		strings.TrimSpace(maxReceipt.RefBPIGRNNumber),
		strings.TrimSpace(maxReceipt.BPIGRNNumber),
		strings.TrimSpace(maxReceipt.ReceiptRef),
	)

	seen := make(map[string]bool)
	var unique []string
	for _, c := range candidates {
		if c == "" || c == "-" || seen[c] {
			continue
		}
		seen[c] = true
		unique = append(unique, c)
	}

	// 1. Jika salah satu kandidat sudah langsung berupa 10-digit nomor Material Document SAP (atau tersimpan sebagai sap_document_no)
	for _, cand := range unique {
		if isSAPMatDoc(cand) && strings.HasPrefix(cand, "500") {
			docYear := ""
			if s.PGRepo != nil {
				if existingDoc, err := s.PGRepo.GetDocumentByTypeAndNo(ctx, "GRN", cand); err == nil && existingDoc != nil {
					docYear = matDocYearFromResponse(existingDoc.SAPResponse)
				}
			}
			return cand, docYear
		}
		if s.PGRepo != nil {
			if existingDoc, err := s.PGRepo.GetDocumentByTypeAndNo(ctx, "GRN", cand); err == nil && existingDoc != nil && existingDoc.SAPDocumentNo != nil && isSAPMatDoc(*existingDoc.SAPDocumentNo) {
				return *existingDoc.SAPDocumentNo, matDocYearFromResponse(existingDoc.SAPResponse)
			}
		}
	}

	// 2. Lookup langsung ke SAP OData API_MATERIAL_DOCUMENT_SRV (MaterialDocumentHeaderText / ReferenceDocument)
	if s.SAPClient != nil && s.PGRepo != nil {
		if ep, epErr := s.PGRepo.GetSAPEndpointByCode(ctx, "GRN"); epErr == nil && ep != nil {
			for _, cand := range unique {
				if matDoc, docYear, err := s.SAPClient.GetMaterialDocumentByMaximoDocNo(ep, cand); err == nil && matDoc != "" {
					return matDoc, docYear
				}
			}
		}
	}

	// 3. Fallback: Jika pengguna menaruh nomor SAP Material Document (500*) di field PONUM atau receiptrefnum non-500* 10 digit
	for _, cand := range unique {
		if isSAPMatDoc(cand) {
			return cand, ""
		}
	}
	trimmedPO := strings.TrimSpace(maxReceipt.PONum)
	if isSAPMatDoc(trimmedPO) && strings.HasPrefix(trimmedPO, "500") {
		return trimmedPO, ""
	}
	if trimmedPO != "" && trimmedPO != "-" && s.PGRepo != nil {
		if existingDoc, err := s.PGRepo.GetDocumentByTypeAndNo(ctx, "GRN", trimmedPO); err == nil && existingDoc != nil && existingDoc.SAPDocumentNo != nil && isSAPMatDoc(*existingDoc.SAPDocumentNo) {
			return *existingDoc.SAPDocumentNo, matDocYearFromResponse(existingDoc.SAPResponse)
		}
	}

	return "", ""
}

// parseMaximoReceiptHeader meng-unmarshal payload GRN dan menjaga fallback key lowercase (mis. receiptrefnum, ifacetbname).
func parseMaximoReceiptHeader(raw json.RawMessage) (model.MaximoReceiptHeader, error) {
	var maxReceipt model.MaximoReceiptHeader
	if err := json.Unmarshal(raw, &maxReceipt); err != nil {
		return maxReceipt, err
	}
	if strings.TrimSpace(maxReceipt.ReceiptRefNum) == "" || strings.TrimSpace(maxReceipt.IfaceTbName) == "" || strings.TrimSpace(maxReceipt.SourceTable) == "" {
		var rawMap map[string]interface{}
		if json.Unmarshal(raw, &rawMap) == nil {
			for k, v := range rawMap {
				sv, ok := v.(string)
				if !ok {
					continue
				}
				switch strings.ToLower(strings.TrimSpace(k)) {
				case "receiptrefnum":
					if strings.TrimSpace(maxReceipt.ReceiptRefNum) == "" {
						maxReceipt.ReceiptRefNum = strings.TrimSpace(sv)
					}
				case "ifacetbname":
					if strings.TrimSpace(maxReceipt.IfaceTbName) == "" {
						maxReceipt.IfaceTbName = strings.TrimSpace(sv)
					}
				case "source_table":
					if strings.TrimSpace(maxReceipt.SourceTable) == "" {
						maxReceipt.SourceTable = strings.TrimSpace(sv)
					}
				}
			}
		}
	}
	return maxReceipt, nil
}

// isServiceReceiptSource bernilai true hanya untuk dokumen yang berasal dari AXServiceReceipt (bukan AXReceipt).
func isServiceReceiptSource(docType string, hdr model.MaximoReceiptHeader) bool {
	for _, candidate := range []string{docType, hdr.IfaceTbName, hdr.SourceTable} {
		switch strings.ToUpper(strings.TrimSpace(candidate)) {
		case "AXSERVICERECEIPT", "SERVICERECEIPT":
			return true
		}
	}
	return false
}

// Transformasi khusus Penerimaan Barang Maximo (RECEIPT / RETURN / VOIDRECEIPT / CANCEL GR) -> SAP Grow OData Material Document
func (s *SyncService) transformGRN(ctx context.Context, raw json.RawMessage) ([]byte, error) {
	return s.transformGRNWithDocType(ctx, "", raw)
}

func (s *SyncService) transformGRNWithDocType(ctx context.Context, docType string, raw json.RawMessage) ([]byte, error) {
	maxReceipt, err := parseMaximoReceiptHeader(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid json maximo receipt: %w", err)
	}

	isCancel, isReturn := classifyGRNOperation(maxReceipt.IssueType, maxReceipt.Status)

	// 1. Kasus VOIDRETURN / VOIDRECEIPT / CANCEL GR / CANCEL / CAN (Cancel GR)
	if isCancel {
		targetMatDoc, targetDocYear := s.resolveGRNReferenceMatDoc(ctx, maxReceipt)

		// Fallback tahun jika tidak diketahui dari SAP: tahun ActualDate atau tahun sekarang
		if targetDocYear == "" {
			if len(maxReceipt.ActualDate) >= 4 {
				targetDocYear = maxReceipt.ActualDate[:4]
			} else {
				targetDocYear = fmt.Sprintf("%d", time.Now().Year())
			}
		}

		cancelPayload := model.SAPCancelMaterialDocPayload{
			MaterialDocumentYear: targetDocYear,
			MaterialDocument:     targetMatDoc,
		}
		return json.Marshal(cancelPayload)
	}

	headerSiteID := strings.TrimSpace(maxReceipt.SiteID)
	// DocumentDate = ActualDate, PostingDate = TransDate; aturan Close Period hanya diterapkan untuk AXServiceReceipt (bukan AXReceipt).
	docDateStr, postingDateStr := s.grnDatesWithClosePeriod(ctx, isServiceReceiptSource(docType, maxReceipt), maxReceipt.ActualDate, maxReceipt.TransDate)
	grnPlant, grnPlantMap := s.dv(ctx, "GRN_DEFAULT_PLANT"), s.dv(ctx, "GRN_PLANT_MAP")
	grnMoveCode, grnPrintVer := s.dv(ctx, "GRN_GOODS_MOVEMENT_CODE"), s.dv(ctx, "GRN_PRINT_VERSION")

	// 2. Kasus RETURN (Return to Vendor - Movement 122)
	if isReturn {
		refMatDoc, _ := s.resolveGRNReferenceMatDoc(ctx, maxReceipt)

		var items []model.SAPMaterialDocumentItem
		for _, line := range maxReceipt.Lines {
			poNum := line.PONum
			if poNum == "" {
				poNum = maxReceipt.PONum
			}
			lineSite := line.SiteID
			if lineSite == "" {
				lineSite = headerSiteID
			}
			plant := convertSiteIDToPlantMap(lineSite, grnPlant, grnPlantMap)
			sapPONum := ConvertMaximoPOToSAP(poNum)

			// Kuantitas return di Maximo negatif (-1.00), harus positif di SAP
			qtyAbs := math.Abs(line.Qty)
			qtyStr := formatQuantity(qtyAbs)

			items = append(items, model.SAPMaterialDocumentItem{
				Material:                    line.ItemNum,
				Plant:                       plant,
				GoodsMovementType:           s.dv(ctx, "GRN_MOVEMENT_RETURN"),
				PurchaseOrder:               sapPONum,
				PurchaseOrderItem:           fmt.Sprintf("%d", line.POLineNum),
				GoodsMovementReasonCode:     s.dv(ctx, "GRN_RETURN_REASON_CODE"),
				GoodsMovementRefDocType:     "B",
				QuantityInEntryUnit:         qtyStr,
				InvtryMgmtReferenceDocument: refMatDoc,
				MaterialDocumentItemText:    s.dv(ctx, "GRN_RETURN_ITEM_TEXT"),
			})
		}

		refDoc := strings.TrimSpace(maxReceipt.PackingSlipNum)
		if refDoc == "" {
			refDoc = strings.TrimSpace(maxReceipt.BPIGRNNumber)
		}

		sapPayload := model.SAPGrowMaterialDocumentPayload{
			MaterialDocumentHeaderText: maxReceipt.BPIGRNNumber,
			ReferenceDocument:          refDoc,
			GoodsMovementCode:          grnMoveCode,
			VersionForPrintingSlip:     grnPrintVer,
			DocumentDate:               docDateStr,
			PostingDate:                postingDateStr,
			ToMaterialDocumentItem:     items,
		}
		return json.Marshal(sapPayload)
	}

	// 3. Kasus Standard RECEIPT (GRN - Movement 101)
	var items []model.SAPMaterialDocumentItem
	for _, line := range maxReceipt.Lines {
		poNum := line.PONum
		if poNum == "" {
			poNum = maxReceipt.PONum
		}
		lineSite := line.SiteID
		if lineSite == "" {
			lineSite = headerSiteID
		}
		plant := convertSiteIDToPlantMap(lineSite, grnPlant, grnPlantMap)
		sapPONum := ConvertMaximoPOToSAP(poNum)

		qtyAbs := math.Abs(line.Qty)
		qtyStr := formatQuantity(qtyAbs)

		items = append(items, model.SAPMaterialDocumentItem{
			Material:                line.ItemNum,
			Plant:                   plant,
			GoodsMovementType:       s.dv(ctx, "GRN_MOVEMENT_RECEIPT"),
			PurchaseOrder:           sapPONum,
			PurchaseOrderItem:       fmt.Sprintf("%d", line.POLineNum),
			GoodsMovementRefDocType: "B",
			QuantityInEntryUnit:     qtyStr,
		})
	}

	refDoc := strings.TrimSpace(maxReceipt.PackingSlipNum)
	if refDoc == "" {
		refDoc = strings.TrimSpace(maxReceipt.BPIGRNNumber)
	}

	sapPayload := model.SAPGrowMaterialDocumentPayload{
		MaterialDocumentHeaderText: maxReceipt.BPIGRNNumber,
		ReferenceDocument:          refDoc,
		GoodsMovementCode:          grnMoveCode,
		VersionForPrintingSlip:     grnPrintVer,
		DocumentDate:               docDateStr,
		PostingDate:                postingDateStr,
		ToMaterialDocumentItem:     items,
	}
	return json.Marshal(sapPayload)
}

func (s *SyncService) PushDocumentsToSAP(ctx context.Context) int {
	return s.PushDocumentsToSAPFiltered(ctx, nil, nil)
}

func appendUniqueTrimmed(dst []string, seen map[string]bool, vals ...string) []string {
	for _, v := range vals {
		c := strings.TrimSpace(v)
		if c == "" {
			continue
		}
		k := strings.ToUpper(c)
		if seen[k] {
			continue
		}
		seen[k] = true
		dst = append(dst, c)
	}
	return dst
}

// checkPushDependency memastikan urutan kirim SAP terjaga (Vendor & Item -> PO -> GRN -> GI / Stock Adj)
// ketika dokumen dependensi masih berstatus pending/processing/error_conn di antrean PostgreSQL.
func (s *SyncService) checkPushDependency(ctx context.Context, doc model.Document) string {
	if s == nil || s.PGRepo == nil || s.PGRepo.Pool == nil {
		return ""
	}
	dtUpper := strings.ToUpper(strings.TrimSpace(doc.DocType))

	switch {
	case dtUpper == "PO" || dtUpper == "AXMXPO" || strings.HasPrefix(dtUpper, "PO_CHANGE"):
		var po struct {
			Vendor string `json:"VENDOR"`
			Lines  []struct {
				ItemNum string `json:"ITEMNUM"`
			} `json:"LINES"`
		}
		_ = json.Unmarshal(doc.RawPayload, &po)
		if v := strings.TrimSpace(po.Vendor); v != "" {
			if bt, bn, bs, err := s.PGRepo.FindActivePendingDependency(ctx, []string{"AXVENDOR", "VENDOR", "COMPANIES", "BP"}, []string{v}); err == nil && bt != "" {
				return fmt.Sprintf("waiting for %s %s (status: %s)", bt, bn, bs)
			}
		}
		itemKeys := make([]string, 0, len(po.Lines)*2)
		seenItem := make(map[string]bool)
		for _, ln := range po.Lines {
			if itm := strings.TrimSpace(ln.ItemNum); itm != "" {
				itemKeys = appendUniqueTrimmed(itemKeys, seenItem, "ITEM-"+itm, itm)
			}
		}
		if len(itemKeys) > 0 {
			if bt, bn, bs, err := s.PGRepo.FindActivePendingDependency(ctx, []string{"ITEM", "AXITEM", "PRODUCT"}, itemKeys); err == nil && bt != "" {
				return fmt.Sprintf("waiting for %s %s (status: %s)", bt, bn, bs)
			}
		}
		if strings.HasPrefix(dtUpper, "PO_CHANGE") && strings.TrimSpace(doc.DocumentNo) != "" {
			if bt, bn, bs, err := s.PGRepo.FindActivePendingDependency(ctx, []string{"PO", "AXMXPO"}, []string{doc.DocumentNo}); err == nil && bt != "" {
				return fmt.Sprintf("waiting for %s %s (status: %s)", bt, bn, bs)
			}
		}

	case dtUpper == "GRN" || dtUpper == "AXRECEIPT" || dtUpper == "MATRECTRANS" || dtUpper == "RECEIPT" || dtUpper == "AXSERVICERECEIPT" || dtUpper == "SERVICERECEIPT":
		rec, err := parseMaximoReceiptHeader(doc.RawPayload)
		if err != nil {
			return ""
		}
		poKeys := make([]string, 0, 1+len(rec.Lines))
		seenPO := make(map[string]bool)
		poKeys = appendUniqueTrimmed(poKeys, seenPO, rec.PONum)
		for _, ln := range rec.Lines {
			poKeys = appendUniqueTrimmed(poKeys, seenPO, ln.PONum)
		}
		if len(poKeys) > 0 {
			if bt, bn, bs, err := s.PGRepo.FindActivePendingDependency(ctx, []string{"PO", "AXMXPO", "PO_CHANGE", "PO_CHANGE_SEQUENTIAL"}, poKeys); err == nil && bt != "" {
				return fmt.Sprintf("waiting for %s %s (status: %s)", bt, bn, bs)
			}
		}
		isCancel, isReturn := classifyGRNOperation(rec.IssueType, rec.Status)
		if isCancel || isReturn {
			refKeys := make([]string, 0, 3)
			seenRef := make(map[string]bool)
			refKeys = appendUniqueTrimmed(refKeys, seenRef, rec.RefBPIGRNNumber, rec.ReceiptRefNum)
			if len(refKeys) > 0 {
				if bt, bn, bs, err := s.PGRepo.FindActivePendingDependency(ctx, []string{"GRN", "AXRECEIPT", "MATRECTRANS", "RECEIPT", "AXSERVICERECEIPT", "SERVICERECEIPT"}, refKeys); err == nil && bt != "" {
					return fmt.Sprintf("waiting for %s %s (status: %s)", bt, bn, bs)
				}
			}
		}

	case isInventoryJournalDocType(dtUpper):
		giInput, err := parseInventoryJournalInput(doc.DocType, doc.RawPayload)
		if err != nil {
			return ""
		}
		itm := strings.TrimSpace(giInput.ItemNum)
		if itm == "" {
			return ""
		}
		if bt, bn, bs, err := s.PGRepo.FindActivePendingDependency(ctx, []string{"ITEM", "AXITEM", "PRODUCT"}, []string{"ITEM-" + itm, itm}); err == nil && bt != "" {
			return fmt.Sprintf("waiting for %s %s (status: %s)", bt, bn, bs)
		}
		if grnNo, gs, err := s.PGRepo.FindBlockingGRNForItem(ctx, itm); err == nil && grnNo != "" {
			return fmt.Sprintf("waiting for GRN %s for item %s (status: %s)", grnNo, itm, gs)
		}
	}
	return ""
}

func (s *SyncService) notifyDocFinished(docType string) {
	if s != nil && s.OnDocFinished != nil {
		s.OnDocFinished(docType)
	}
}

// PushDocumentsToSAPFiltered mengirim dokumen antrean yang tipenya ada di onlyTypes (nil = semua)
// dan tidak ada di excludeTypes. Dipakai scheduler per modul (mode AUTO/MANUAL per tipe dokumen).
func (s *SyncService) PushDocumentsToSAPFiltered(ctx context.Context, onlyTypes, excludeTypes []string) int {
	docs, err := s.PGRepo.FetchAndLockPendingDocumentsFiltered(ctx, 20, onlyTypes, excludeTypes)
	if err != nil || len(docs) == 0 {
		return 0
	}

	pushedCount := 0
	for _, doc := range docs {
		// 1. Ambil pemetaan target service SAP secara dinamis dari tabel `table_api_mappings`
		targetService := doc.DocType
		mapping, mapErr := s.PGRepo.GetTableAPIMapping(ctx, doc.DocType)
		if mapErr == nil && mapping != nil {
			// Cek apakah relasi tabel sumber -> API SAP ini berstatus aktif di Web Panel
			if !mapping.IsActive {
				reason := fmt.Sprintf("Table mapping '%s' to SAP is INACTIVE in Table-to-API Mapping", mapping.SourceTable)
				log.Printf("[SKIP] Dokumen %s (%s) dilewati: %s", doc.DocumentNo, doc.DocType, reason)
				_ = s.PGRepo.MarkDocumentSkipped(ctx, doc.ID, reason)
				continue
			}
			if mapping.TargetServiceCode != "" {
				targetService = mapping.TargetServiceCode
			}
		}

		// 2. Ambil konfigurasi endpoint & kredensial spesifik berdasarkan targetService dari `sap_endpoints`
		ep, err := s.PGRepo.GetSAPEndpointByCode(ctx, targetService)
		if (err != nil || ep == nil) && (strings.HasPrefix(strings.ToUpper(targetService), "PO_CHANGE") || strings.EqualFold(targetService, "PO_CHANGE")) {
			ep, err = s.PGRepo.GetSAPEndpointByCode(ctx, "PO")
		}
		if (err != nil || ep == nil) && strings.EqualFold(targetService, model.DocTypeJournalStockAdj) {
			ep, err = s.PGRepo.GetSAPEndpointByCode(ctx, model.DocTypeJournalGI)
		}
		if err != nil || ep == nil {
			log.Printf("[WARN] Tidak ditemukan endpoint SAP untuk target service '%s' (dokumen %s, tipe %s). Pastikan layanan terdaftar di SAP Integration Endpoints.", targetService, doc.DocumentNo, doc.DocType)
			_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, "error_data", fmt.Sprintf("SAP endpoint for service '%s' not found", targetService), nil)
			continue
		}

		if !ep.IsActive {
			reason := fmt.Sprintf("SAP service '%s' is INACTIVE", ep.ServiceCode)
			log.Printf("[SKIP] Dokumen %s (%s) dilewati: %s", doc.DocumentNo, doc.DocType, reason)
			_ = s.PGRepo.MarkDocumentSkipped(ctx, doc.ID, reason)
			continue
		}

		// 2.5. Dependency gate: jaga urutan eksekusi SAP (Vendor & Item -> PO -> GRN -> GI / Stock Adj)
		if waitReason := s.checkPushDependency(ctx, doc); waitReason != "" {
			log.Printf("[DEFER] Dokumen %s (%s) ditahan sementara: %s", doc.DocumentNo, doc.DocType, waitReason)
			_ = s.PGRepo.DeferPendingDocument(ctx, doc.ID, waitReason)
			continue
		}

		// 3. Eksekusi request ke SAP Grow OData dengan auth & token handshake terisolasi
		epToSend := ep
		payloadToSend := doc.SAPPayload

		if isInventoryJournalDocType(doc.DocType) && !hasResolvedJournalSOAPEnvelope(payloadToSend) {
			rebuilt, tErr := s.transformInventoryJournal(ctx, doc.DocType, doc.RawPayload)
			if tErr != nil {
				if errors.Is(tErr, errInventoryStagingSkipped) {
					_ = s.PGRepo.MarkDocumentSkipped(ctx, doc.ID, tErr.Error())
					_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "MIDDLEWARE", doc.DocType, doc.DocumentNo, "SKIPPED", tErr.Error(), tErr.Error())
				} else {
					if draft := buildDraftJournalSOAPForError(doc.DocType, doc.DocumentNo, doc.RawPayload); len(draft) > 0 {
						_ = s.PGRepo.UpdateDocumentSAPPayload(ctx, doc.ID, draft)
					}
					_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, "error_data", tErr.Error(), buildInventoryTransformErrorResponse(tErr))
					_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "MIDDLEWARE", doc.DocType, doc.DocumentNo, "FAILED", tErr.Error(), tErr.Error())
				}
				continue
			}
			payloadToSend = json.RawMessage(rebuilt)
			_ = s.PGRepo.UpdateDocumentSAPPayload(ctx, doc.ID, payloadToSend)
		}

		// Perlakuan khusus jika GRN adalah VOIDRETURN / VOIDRECEIPT / CANCEL GR / CANCEL / CAN (Cancel function import)
		if strings.EqualFold(doc.DocType, "GRN") {
			isCancelDoc := false
			rawReceipt, rErr := parseMaximoReceiptHeader(doc.RawPayload)
			if rErr == nil {
				isCancelDoc, _ = classifyGRNOperation(rawReceipt.IssueType, rawReceipt.Status)
			}

			// Juga cek apakah payloadnya adalah SAPCancelMaterialDocPayload (memiliki MaterialDocument dan tanpa to_MaterialDocumentItem)
			if !isCancelDoc && bytes.Contains(doc.SAPPayload, []byte(`"MaterialDocument"`)) && !bytes.Contains(doc.SAPPayload, []byte(`"to_MaterialDocumentItem"`)) {
				isCancelDoc = true
			}

			if isCancelDoc {
				var cancelParam model.SAPCancelMaterialDocPayload
				_ = json.Unmarshal(doc.SAPPayload, &cancelParam)
				targetMatDoc := strings.TrimSpace(cancelParam.MaterialDocument)
				targetDocYear := strings.TrimSpace(cancelParam.MaterialDocumentYear)

				// Fallback/re-resolve jika MaterialDocument di SAPPayload masih kosong, validasi ulang via receiptrefnum / DB / SAP.
				if !isSAPMatDoc(targetMatDoc) {
					resolvedDoc, resolvedYear := s.resolveGRNReferenceMatDoc(ctx, rawReceipt)
					if isSAPMatDoc(resolvedDoc) {
						targetMatDoc = resolvedDoc
						if targetDocYear == "" && resolvedYear != "" {
							targetDocYear = resolvedYear
						}
					}
				}
				if targetDocYear == "" {
					targetDocYear = fmt.Sprintf("%d", time.Now().Year())
				}

				// Tanpa nomor Material Document SAP yang valid, Cancel tidak dikirim (sebelumnya payload cancel
				// ter-POST ke A_MaterialDocumentHeader dan pasti ditolak SAP).
				if !isSAPMatDoc(targetMatDoc) || !isYear(targetDocYear) {
					reason := fmt.Sprintf("Cancel GRN %s: SAP material document number missing or invalid (doc=%q, year=%q)", doc.DocumentNo, targetMatDoc, targetDocYear)
					log.Printf("[WARN] %s", reason)
					_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, "error_data", reason, nil)
					_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "SAP GROW", doc.DocType, doc.DocumentNo, "FAILED", reason, reason)
					continue
				}
				{
					// Root layanan Material Document diambil dari endpoint_path endpoint GRN.
					cancelEP := *ep
					cancelPath, pErr := client.ServicePath(ep, fmt.Sprintf("Cancel?MaterialDocumentYear='%s'&MaterialDocument='%s'", targetDocYear, targetMatDoc))
					csrfPath, cErr := client.ServicePath(ep, "A_MaterialDocumentHeader")
					if pErr != nil || cErr != nil {
						_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, "error_data", fmt.Sprintf("Cannot build Cancel GRN path: %v", firstErr(pErr, cErr)), nil)
						continue
					}
					cancelEP.EndpointPath = cancelPath
					cancelEP.CSRFPath = csrfPath
					epToSend = &cancelEP
					payloadToSend = nil
				}
			}
		}

		// Cek apakah dokumen ini adalah PO Change / Cancellation (RevisionNum > 0 atau Status = CAN)
		isPOChangeDoc := strings.EqualFold(doc.DocType, "PO_CHANGE") || strings.HasPrefix(strings.ToUpper(doc.DocType), "PO_CHANGE")
		if !isPOChangeDoc && (strings.EqualFold(doc.DocType, "PO") || strings.EqualFold(targetService, "PO")) {
			var rawMap map[string]interface{}
			_ = json.Unmarshal(doc.RawPayload, &rawMap)
			rev := 0
			if r, ok := rawMap["REVISIONNUM"].(float64); ok {
				rev = int(r)
			}
			st, _ := rawMap["STATUS"].(string)
			if rev > 0 || isPOClosedOrCancelled(st) {
				isPOChangeDoc = true
			}
		}

		if isPOChangeDoc {
			statusCode, sapDocNo, respBody, sapErr := s.executePOChangePipeline(ctx, epToSend, doc)
			targetURL := fmt.Sprintf("%s%s", strings.TrimRight(epToSend.BaseURL, "/"), epToSend.EndpointPath)
			if sapErr != nil {
				log.Printf("[WARN] Push to SAP Failed for %s (%s) [Target API: %s]: %v", doc.DocumentNo, doc.DocType, targetURL, sapErr)
				statusType := "error_data"
				if statusCode == 0 {
					statusType = "error_conn"
				}
				_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, statusType, sapErr.Error(), toJSONResponse(respBody))
				_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "SAP GROW", doc.DocType, doc.DocumentNo, "FAILED", sapErr.Error(), sapErr.Error())
				if statusType == "error_data" || doc.RetryCount+1 >= 5 {
					s.notifyDocFinished(doc.DocType)
				}
				continue
			}

			successMsg := fmt.Sprintf("PO change (%s) posted to SAP (doc %s)", doc.DocumentNo, sapDocNo)
			log.Printf("[SUCCESS] %s", successMsg)
			_ = s.PGRepo.UpdateSAPSuccess(ctx, doc.ID, sapDocNo, toJSONResponse(respBody))
			_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "SAP GROW", doc.DocType, doc.DocumentNo, "SUCCESS", "", successMsg)
			s.notifyDocFinished(doc.DocType)
			pushedCount++
			continue
		}

		// Validasi perubahan PO legacy jika masih ada dokumen PATCH PO satuan
		if strings.HasPrefix(strings.ToUpper(targetService), "PO_CHANGE") || strings.HasPrefix(strings.ToUpper(doc.DocType), "PO_CHANGE") {
			sapPONum := resolveSAPPONumberFromPayload(payloadToSend, doc.DocumentNo)
			canChange, reason, vErr := s.ValidatePOChange(ctx, sapPONum)
			if vErr != nil {
				statusType := "error_conn"
				if strings.Contains(vErr.Error(), "HTTP 4") {
					statusType = "error_data"
				}
				log.Printf("[WARN] Validasi PO Change gagal untuk %s (SAP PO %s): %v", doc.DocumentNo, sapPONum, vErr)
				_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, statusType, fmt.Sprintf("Could not validate material document status in SAP: %v", vErr), nil)
				continue
			}
			if !canChange {
				log.Printf("[BLOCK] Perubahan PO %s dibatalkan: %s", doc.DocumentNo, reason)
				_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, "error_data", fmt.Sprintf("PO change rejected: %s", reason), nil)
				errMsg := fmt.Sprintf("PO change rejected by the middleware: %s", reason)
				_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "SAP GROW", doc.DocType, doc.DocumentNo, "BLOCKED", reason, errMsg)
				continue
			}
		}

		httpMethod := "POST"
		if strings.Contains(strings.ToUpper(epToSend.ServiceName), "PATCH") || strings.Contains(strings.ToUpper(epToSend.ServiceCode), "CHANGE") {
			httpMethod = "PATCH"
			// PATCH OData v4 harus ke entity ber-key, bukan ke koleksi (.../PurchaseOrder -> 405/400).
			suffix, kErr := client.PatchKeySuffix(epToSend.EndpointPath, payloadToSend)
			if kErr != nil {
				_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, "error_data", kErr.Error(), nil)
				_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "SAP GROW", doc.DocType, doc.DocumentNo, "FAILED", kErr.Error(), kErr.Error())
				continue
			}
			if suffix != "" {
				patchEP := *epToSend
				patchEP.EndpointPath = strings.TrimRight(patchEP.EndpointPath, "/") + suffix
				if patchEP.CSRFPath == "" {
					patchEP.CSRFPath = epToSend.EndpointPath
				}
				epToSend = &patchEP
			}
		}

		if strings.EqualFold(targetService, "PRODUCT") || strings.EqualFold(doc.DocType, "ITEM") || strings.EqualFold(doc.DocType, "PRODUCT") {
			if refreshed, changed := s.refreshItemPayloadOnPush(ctx, doc, payloadToSend); changed {
				payloadToSend = refreshed
				doc.SAPPayload = refreshed
				if s.PGRepo != nil && doc.ID != uuid.Nil {
					_ = s.PGRepo.UpdateDocumentSAPPayload(ctx, doc.ID, payloadToSend)
				}
			}
		} else if isVendorDocType(targetService) || isVendorDocType(doc.DocType) {
			if refreshed, changed := s.refreshVendorPayloadOnPush(ctx, payloadToSend); changed {
				payloadToSend = refreshed
				doc.SAPPayload = refreshed
				if s.PGRepo != nil && doc.ID != uuid.Nil {
					_ = s.PGRepo.UpdateDocumentSAPPayload(ctx, doc.ID, payloadToSend)
				}
			}
		}

		var statusCode int
		var sapDocNo, respBody string
		var sapErr error
		if strings.EqualFold(epToSend.ODataVersion, "soap") {
			statusCode, sapDocNo, respBody, sapErr = s.executeSOAPDocument(epToSend, payloadToSend)
		} else if strings.EqualFold(doc.DocType, model.DocTypeExchangeRate) || strings.EqualFold(targetService, model.DocTypeExchangeRate) {
			statusCode, sapDocNo, respBody, sapErr = s.executeExchangeRateBatchDocument(epToSend, doc.DocumentNo, payloadToSend)
			if batchPath, bErr := client.ServicePath(epToSend, "$batch"); bErr == nil {
				epCopy := *epToSend
				epCopy.EndpointPath = batchPath
				epToSend = &epCopy
			}
		} else {
			statusCode, sapDocNo, respBody, sapErr = s.SAPClient.ExecuteOData(epToSend, httpMethod, payloadToSend)
		}
		targetURL := fmt.Sprintf("%s%s", strings.TrimRight(epToSend.BaseURL, "/"), epToSend.EndpointPath)

		if sapErr != nil {
			log.Printf("[WARN] Push to SAP Failed for %s (%s) [Target API: %s]: %v", doc.DocumentNo, doc.DocType, targetURL, sapErr)
			statusType := "error_data"
			if statusCode == 0 {
				statusType = "error_conn"
			}
			_ = s.PGRepo.UpdateSAPError(ctx, doc.ID, statusType, sapErr.Error(), toJSONResponse(respBody))
			errMsg := fmt.Sprintf("Failed sending to SAP Grow via %s [Target API: %s]: %s", ep.ServiceCode, targetURL, sapErr.Error())
			_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "SAP GROW", doc.DocType, doc.DocumentNo, "FAILED", sapErr.Error(), errMsg)
			if statusType == "error_data" {
				s.afterPushRejected(ctx, doc, sapErr.Error())
				s.notifyDocFinished(doc.DocType)
			} else if doc.RetryCount+1 >= 5 {
				s.notifyDocFinished(doc.DocType)
			}
		} else {
			_ = s.PGRepo.UpdateSAPSuccess(ctx, doc.ID, sapDocNo, toJSONResponse(respBody))
			s.afterPushSuccess(ctx, doc, sapDocNo)
			s.notifyDocFinished(doc.DocType)
			successMsg := fmt.Sprintf("Successfully posted to SAP Grow via %s [Target API: %s] (SAP Doc: %s)", ep.ServiceCode, targetURL, sapDocNo)
			_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "SAP GROW", doc.DocType, doc.DocumentNo, "SUCCESS", "", successMsg)
			pushedCount++
			log.Printf("[INFO] Push to SAP Success: %s -> %s [Target API: %s]", doc.DocumentNo, sapDocNo, targetURL)

			// Second Post: Khusus Item Master (A_Product), selalu trigger A_ProductProcurement untuk Variable PO Unit ("1")
			if strings.EqualFold(targetService, "PRODUCT") || strings.EqualFold(doc.DocType, "ITEM") || strings.EqualFold(doc.DocType, "PRODUCT") {
				var prodMap map[string]interface{}
				if err := json.Unmarshal(doc.SAPPayload, &prodMap); err == nil {
					poUnit, _ := prodMap["PurchaseOrderQuantityUnit"].(string)
					prodID, _ := prodMap["Product"].(string)
					if prodID == "" {
						prodID = sapDocNo
					}
					procPath, pErr := client.ServicePath(ep, "A_ProductProcurement")
					csrfPath, cErr := client.ServicePath(ep, "A_Product")
					if pErr != nil || cErr != nil {
						log.Printf("[WARN] Sub-request A_ProductProcurement dilewati untuk Product %s: %v", prodID, firstErr(pErr, cErr))
					} else if prodID != "" {
						// Root layanan Product diambil dari endpoint_path endpoint PRODUCT.
						procEP := *ep
						procEP.EndpointPath = procPath
						procEP.CSRFPath = csrfPath
						procPayload := model.SAPProductProcurementPayload{
							Product:                   prodID,
							PurchaseOrderQuantityUnit: poUnit, // Blank ("") jika satuan sama, atau nilai PO unit jika berbeda
							VarblPurOrdUnitStatus:     "1",    // Wajib bernilai "1" di SAP
						}
						if procBytes, procJsonErr := json.Marshal(procPayload); procJsonErr == nil {
							_, _, procRespBody, procErr := s.SAPClient.ExecuteOData(&procEP, "POST", procBytes)
							if procErr != nil {
								log.Printf("[WARN] Sub-request A_ProductProcurement gagal untuk Product %s: %v (Response: %s)", prodID, procErr, procRespBody)
							} else {
								unitLabel := poUnit
								if unitLabel == "" {
									unitLabel = "BLANK"
								}
								log.Printf("[INFO] Variable PO unit successfully configured for Product %s: Unit %s", prodID, unitLabel)
								_ = s.PGRepo.InsertIntegrationLog(ctx, doc.GroupID, "MIDDLEWARE", "SAP GROW", "PRODUCT_PROCUREMENT", doc.DocumentNo, "SUCCESS", "", fmt.Sprintf("Variable PO Unit '%s' activated via A_ProductProcurement", unitLabel))
							}
						}
					}
				}
			}
		}
	}
	return pushedCount
}

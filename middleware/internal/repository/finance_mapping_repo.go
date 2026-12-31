package repository

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"golang-bpi-testing/internal/model"

	"github.com/jackc/pgx/v5"
)

// DefaultReimbursementMappings berasal dari dokumen "MainAccount Mapping Rmb & BT new V1.1.xlsx"
// (sheet New GL: Reimbursement & Business Trip x CIP/Non CIP -> MainAccountId / GL account & BudgetCode)
// serta mempertahankan policy tambahan yang sudah ada sebelumnya.
var DefaultReimbursementMappings = []model.ReimbursementGLMapping{
	{PolicyName: "Medical Claim - Outpatient", CIPFlag: "CIP", GLAccount: "515018", BudgetCode: "10081"},
	{PolicyName: "Medical Claim - Outpatient", CIPFlag: "NON_CIP", GLAccount: "615018", BudgetCode: "10081"},
	{PolicyName: "Medical Claim - Inpatient", CIPFlag: "CIP", GLAccount: "515018", BudgetCode: "10081"},
	{PolicyName: "Medical Claim - Inpatient", CIPFlag: "NON_CIP", GLAccount: "615018", BudgetCode: "10081"},
	{PolicyName: "Maternity", CIPFlag: "CIP", GLAccount: "515018", BudgetCode: "10081"},
	{PolicyName: "Maternity", CIPFlag: "NON_CIP", GLAccount: "615018", BudgetCode: "10081"},
	{PolicyName: "Glasses – Frame & Lense", CIPFlag: "CIP", GLAccount: "515018", BudgetCode: "10081"},
	{PolicyName: "Glasses – Frame & Lense", CIPFlag: "NON_CIP", GLAccount: "615018", BudgetCode: "10081"},
	{PolicyName: "Club Membership", CIPFlag: "CIP", GLAccount: "515019", BudgetCode: "10131"},
	{PolicyName: "Club Membership", CIPFlag: "NON_CIP", GLAccount: "615019", BudgetCode: "10131"},
	{PolicyName: "Club Membership - Register", CIPFlag: "CIP", GLAccount: "515019", BudgetCode: "10131"},
	{PolicyName: "Club Membership - Register", CIPFlag: "NON_CIP", GLAccount: "615019", BudgetCode: "10131"},
	{PolicyName: "Glasess – Lense", CIPFlag: "CIP", GLAccount: "515018", BudgetCode: "10081"},
	{PolicyName: "Glasess – Lense", CIPFlag: "NON_CIP", GLAccount: "615018", BudgetCode: "10081"},
	{PolicyName: "Bantuan Menikah", CIPFlag: "CIP", GLAccount: "615019", BudgetCode: "10131"},
	{PolicyName: "Bantuan Menikah", CIPFlag: "NON_CIP", GLAccount: "615019", BudgetCode: "10131"},
	{PolicyName: "Bantuan Dukacita", CIPFlag: "CIP", GLAccount: "615019", BudgetCode: "10131"},
	{PolicyName: "Bantuan Dukacita", CIPFlag: "NON_CIP", GLAccount: "615019", BudgetCode: "10131"},
	{PolicyName: "Domestic", CIPFlag: "CIP", GLAccount: "515027", BudgetCode: "19102"},
	{PolicyName: "Domestic", CIPFlag: "NON_CIP", GLAccount: "615027", BudgetCode: "19202"},
	{PolicyName: "International", CIPFlag: "CIP", GLAccount: "515027", BudgetCode: "19102"},
	{PolicyName: "International", CIPFlag: "NON_CIP", GLAccount: "615027", BudgetCode: "19202"},
}

// seedReimbursementMappings mengisi / memperbarui mapping ke versi V1.1 hanya SEKALI (ditandai di seed_history),
// sehingga baris yang dihapus atau diedit dari Web Panel tidak akan muncul kembali saat server di-restart.
func (r *PostgresRepository) seedReimbursementMappings(ctx context.Context) error {
	const seedKey = "reimbursement_gl_mappings_v1_1_new"
	var applied bool
	if err := r.Pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM seed_history WHERE seed_key = $1)`, seedKey).Scan(&applied); err == nil && applied {
		return nil
	}
	batch := &pgx.Batch{}
	for _, m := range DefaultReimbursementMappings {
		batch.Queue(`
			INSERT INTO reimbursement_gl_mappings (policy_name, policy_key, cip_flag, gl_account, budget_code, is_active, updated_at)
			VALUES ($1, $2, $3, $4, $5, TRUE, NOW())
			ON CONFLICT (policy_key, cip_flag) DO UPDATE SET
				policy_name = EXCLUDED.policy_name,
				gl_account  = EXCLUDED.gl_account,
				budget_code = EXCLUDED.budget_code,
				updated_at  = NOW()
		`, m.PolicyName, model.NormalizePolicyName(m.PolicyName), m.CIPFlag, m.GLAccount, m.BudgetCode)
	}
	if _, err := execBatch(ctx, r, batch, len(DefaultReimbursementMappings)); err != nil {
		return err
	}
	_, err := r.Pool.Exec(ctx, `INSERT INTO seed_history (seed_key) VALUES ($1) ON CONFLICT (seed_key) DO NOTHING`, seedKey)
	return err
}

// ===================== Reimbursement GL mapping =====================

func (r *PostgresRepository) ListReimbursementMappings(ctx context.Context) ([]model.ReimbursementGLMapping, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT id, policy_name, cip_flag, gl_account, budget_code, is_active, updated_at
		FROM reimbursement_gl_mappings ORDER BY policy_name, cip_flag`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.ReimbursementGLMapping
	for rows.Next() {
		var m model.ReimbursementGLMapping
		if err := rows.Scan(&m.ID, &m.PolicyName, &m.CIPFlag, &m.GLAccount, &m.BudgetCode, &m.IsActive, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// SaveReimbursementMapping menyimpan (insert / update berdasarkan nama kebijakan + CIP) satu mapping.
func (r *PostgresRepository) SaveReimbursementMapping(ctx context.Context, m model.ReimbursementGLMapping) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	_, err := r.Pool.Exec(ctx, `
		INSERT INTO reimbursement_gl_mappings (policy_name, policy_key, cip_flag, gl_account, budget_code, is_active, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, NOW())
		ON CONFLICT (policy_key, cip_flag) DO UPDATE SET
			policy_name = EXCLUDED.policy_name, gl_account = EXCLUDED.gl_account,
			budget_code = EXCLUDED.budget_code, is_active = EXCLUDED.is_active, updated_at = NOW()
	`, strings.TrimSpace(m.PolicyName), model.NormalizePolicyName(m.PolicyName), m.CIPFlag, m.GLAccount, m.BudgetCode, m.IsActive)
	return err
}

// UpdateReimbursementMapping memperbarui mapping kebijakan reimbursement berdasarkan ID.
func (r *PostgresRepository) UpdateReimbursementMapping(ctx context.Context, id int, m model.ReimbursementGLMapping) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	tag, err := r.Pool.Exec(ctx, `
		UPDATE reimbursement_gl_mappings
		SET policy_name = $1, policy_key = $2, cip_flag = $3, gl_account = $4, budget_code = $5, is_active = $6, updated_at = NOW()
		WHERE id = $7
	`, strings.TrimSpace(m.PolicyName), model.NormalizePolicyName(m.PolicyName), m.CIPFlag, m.GLAccount, m.BudgetCode, m.IsActive, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (r *PostgresRepository) DeleteReimbursementMapping(ctx context.Context, id int) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	if err := r.reimbursementMappingUsage(ctx, id); err != nil {
		return err
	}
	tag, err := r.Pool.Exec(ctx, `DELETE FROM reimbursement_gl_mappings WHERE id = $1`, id)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// LookupReimbursementGL mencari GL account & budget code untuk kebijakan + CIP. found=false bila tidak ada.
func (r *PostgresRepository) LookupReimbursementGL(ctx context.Context, policyName, cipFlag string) (string, string, bool, error) {
	if r.Pool == nil {
		return "", "", false, fmt.Errorf("postgres pool not available")
	}
	var gl, bc string
	err := r.Pool.QueryRow(ctx, `
		SELECT gl_account, budget_code FROM reimbursement_gl_mappings
		WHERE policy_key = $1 AND cip_flag = $2 AND is_active = true
	`, model.NormalizePolicyName(policyName), cipFlag).Scan(&gl, &bc)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return gl, bc, true, nil
}

// ===================== Employee vendor (CIP / Non CIP) =====================

func (r *PostgresRepository) ListEmployeeVendors(ctx context.Context, search string, limit int) ([]model.EmployeeVendorMapping, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	if limit <= 0 || limit > 5000 {
		limit = 1000
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT vendor_code, cip_flag, COALESCE(email, ''), COALESCE(bank_key, ''), COALESCE(bank_account, ''), COALESCE(account_holder, ''), COALESCE(description, ''), is_active, updated_at
		FROM employee_vendor_mappings
		WHERE ($1 = '' OR vendor_code ILIKE '%' || $1 || '%' OR description ILIKE '%' || $1 || '%')
		ORDER BY vendor_code LIMIT $2`, search, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.EmployeeVendorMapping
	for rows.Next() {
		var m model.EmployeeVendorMapping
		if err := rows.Scan(&m.VendorCode, &m.CIPFlag, &m.Email, &m.BankKey, &m.BankAccount, &m.AccountHolder, &m.Description, &m.IsActive, &m.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, m)
	}

	// Ambil seluruh rekening bank vendor (1-to-N) jika tabel vendor_bank_accounts tersedia
	bankRows, err := r.Pool.Query(ctx, `
		SELECT vendor_code, bank_identification, COALESCE(bank_country_key, ''), COALESCE(bank_number, ''),
		       bank_account, COALESCE(swift_code, ''), COALESCE(bank_name, ''), COALESCE(bank_control_key, ''),
		       COALESCE(iban, ''), COALESCE(bank_account_reference_text, ''), COALESCE(bank_account_holder_name, ''),
		       COALESCE(bank_account_name, ''), is_default
		FROM vendor_bank_accounts
		ORDER BY vendor_code, bank_identification ASC
	`)
	if err == nil {
		defer bankRows.Close()
		bankMap := make(map[string][]model.VendorBankAccount)
		for bankRows.Next() {
			var b model.VendorBankAccount
			if err := bankRows.Scan(&b.VendorCode, &b.BankIdentification, &b.BankCountryKey, &b.BankNumber,
				&b.BankAccount, &b.SWIFTCode, &b.BankName, &b.BankControlKey, &b.IBAN,
				&b.BankAccountReferenceText, &b.BankAccountHolderName, &b.BankAccountName, &b.IsDefault); err == nil {
				bankMap[b.VendorCode] = append(bankMap[b.VendorCode], b)
			}
		}
		for i := range out {
			if banks, ok := bankMap[out[i].VendorCode]; ok {
				out[i].BankAccounts = banks
			}
		}
	}

	return out, rows.Err()
}

// UpsertEmployeeVendors menyimpan banyak vendor karyawan sekaligus (dipakai form dan import file).
func (r *PostgresRepository) UpsertEmployeeVendors(ctx context.Context, items []model.EmployeeVendorMapping) (int, error) {
	if r.Pool == nil {
		return 0, fmt.Errorf("postgres pool not available")
	}
	if len(items) == 0 {
		return 0, nil
	}
	batch := &pgx.Batch{}
	for _, m := range items {
		batch.Queue(`
			INSERT INTO employee_vendor_mappings (vendor_code, cip_flag, email, bank_key, bank_account, account_holder, description, is_active, updated_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, NOW())
			ON CONFLICT (vendor_code) DO UPDATE SET
				cip_flag = EXCLUDED.cip_flag, email = EXCLUDED.email, bank_key = EXCLUDED.bank_key, bank_account = EXCLUDED.bank_account, account_holder = EXCLUDED.account_holder, description = EXCLUDED.description, is_active = EXCLUDED.is_active, updated_at = NOW()
		`, strings.TrimSpace(m.VendorCode), m.CIPFlag, m.Email, m.BankKey, m.BankAccount, m.AccountHolder, m.Description, m.IsActive)

		for _, b := range m.BankAccounts {
			batch.Queue(`
				INSERT INTO vendor_bank_accounts (
					vendor_code, bank_identification, bank_country_key, bank_number, bank_account,
					swift_code, bank_name, bank_control_key, iban, bank_account_reference_text,
					bank_account_holder_name, bank_account_name, is_default, created_at, updated_at
				) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, NOW(), NOW())
				ON CONFLICT (vendor_code, bank_identification) DO UPDATE SET
					bank_country_key = EXCLUDED.bank_country_key,
					bank_number = EXCLUDED.bank_number,
					bank_account = EXCLUDED.bank_account,
					swift_code = EXCLUDED.swift_code,
					bank_name = EXCLUDED.bank_name,
					bank_control_key = EXCLUDED.bank_control_key,
					iban = EXCLUDED.iban,
					bank_account_reference_text = EXCLUDED.bank_account_reference_text,
					bank_account_holder_name = EXCLUDED.bank_account_holder_name,
					bank_account_name = EXCLUDED.bank_account_name,
					is_default = EXCLUDED.is_default,
					updated_at = NOW()
			`, strings.TrimSpace(m.VendorCode), strings.TrimSpace(b.BankIdentification), b.BankCountryKey,
				b.BankNumber, strings.TrimSpace(b.BankAccount), b.SWIFTCode, b.BankName, b.BankControlKey,
				b.IBAN, b.BankAccountReferenceText, b.BankAccountHolderName, b.BankAccountName, b.IsDefault)
		}
	}
	return execBatch(ctx, r, batch, len(items))
}

func (r *PostgresRepository) DeleteEmployeeVendor(ctx context.Context, vendorCode string) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	if err := r.employeeVendorUsage(ctx, vendorCode); err != nil {
		return err
	}
	tag, err := r.Pool.Exec(ctx, `DELETE FROM employee_vendor_mappings WHERE vendor_code = $1`, vendorCode)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

// LookupEmployeeVendorCIP mengembalikan status CIP vendor karyawan. found=false bila belum terdaftar.
func (r *PostgresRepository) LookupEmployeeVendorCIP(ctx context.Context, vendorCode string) (string, bool, error) {
	if r.Pool == nil {
		return "", false, fmt.Errorf("postgres pool not available")
	}
	code := strings.TrimSpace(vendorCode)
	cleanCode := strings.TrimPrefix(code, "VND-")
	var flag string
	err := r.Pool.QueryRow(ctx, `
		SELECT cip_flag FROM employee_vendor_mappings 
		WHERE (vendor_code = $1 OR vendor_code = $2 OR vendor_code = 'VND-' || $2) AND is_active = true
		LIMIT 1
	`, code, cleanCode).Scan(&flag)
	if errors.Is(err, pgx.ErrNoRows) {
		// Fallback ke default NON_CIP agar vendor baru / belum tercatat tidak memblokir upload
		def := os.Getenv("FIN_DEFAULT_VENDOR_CIP")
		if def == "" {
			def = "NON_CIP"
		}
		return def, true, nil
	}
	if err != nil {
		return "", false, err
	}
	return flag, true, nil
}


// ===================== DJ-MM-ENH-ZME003: Valuation Class GL Mappings =====================

// defaultValuationClassGLMappings berasal dari Enhancement Specification DJ-MM-ENH-ZME003:
// Pemetaan Valuation Class ke Akun Inventory Posting, Goods Issue, Stock Adj, dan Cost Center.
var defaultValuationClassGLMappings = []model.ValuationClassGLMapping{
	{ValuationClass: "S001", InventoryPostingGL: "114231", GoodsIssueGL: "523001", StockAdjGL: "523001", CostCenter: "71098", Description: "Mechanical Spare Parts", IsActive: true},
	{ValuationClass: "S002", InventoryPostingGL: "114242", GoodsIssueGL: "524002", StockAdjGL: "524002", CostCenter: "71099", Description: "Electrical Spare Parts", IsActive: true},
	{ValuationClass: "S003", InventoryPostingGL: "114241", GoodsIssueGL: "524001", StockAdjGL: "524001", CostCenter: "71099", Description: "Instrumentation", IsActive: true},
	{ValuationClass: "S004", InventoryPostingGL: "114243", GoodsIssueGL: "524003", StockAdjGL: "524003", CostCenter: "71099", Description: "Chemical & Oil", IsActive: true},
	{ValuationClass: "S006", InventoryPostingGL: "114245", GoodsIssueGL: "524005", StockAdjGL: "524005", CostCenter: "71099", Description: "Consumable", IsActive: true},
	{ValuationClass: "S007", InventoryPostingGL: "114211", GoodsIssueGL: "521001", StockAdjGL: "521001", CostCenter: "71099", Description: "Material S007", IsActive: true},
	{ValuationClass: "S008", InventoryPostingGL: "114221", GoodsIssueGL: "522001", StockAdjGL: "522001", CostCenter: "71099", Description: "Material S008", IsActive: true},
	{ValuationClass: "S011", InventoryPostingGL: "114244", GoodsIssueGL: "524004", StockAdjGL: "524004", CostCenter: "71099", Description: "General / Others", IsActive: true},
}

// seedValuationClassGLMappings mengisi mapping default 8 Valuation Class serta memigrasi nilai seed lama tanpa menimpa edit manual di Panel.
func (r *PostgresRepository) seedValuationClassGLMappings(ctx context.Context) error {
	batch := &pgx.Batch{}
	for _, m := range defaultValuationClassGLMappings {
		batch.Queue(`
			INSERT INTO valuation_class_gl_mappings (valuation_class, inventory_posting_gl, goods_issue_gl, stock_adj_gl, cost_center, description, is_active)
			VALUES ($1, $2, $3, $4, $5, $6, $7)
			ON CONFLICT (valuation_class) DO UPDATE SET
				inventory_posting_gl = EXCLUDED.inventory_posting_gl,
				goods_issue_gl = EXCLUDED.goods_issue_gl,
				stock_adj_gl = EXCLUDED.stock_adj_gl,
				cost_center = EXCLUDED.cost_center,
				updated_at = NOW()
			WHERE valuation_class_gl_mappings.inventory_posting_gl IN ('114001','114004','114009','114012','114006','114016')
		`, m.ValuationClass, m.InventoryPostingGL, m.GoodsIssueGL, m.StockAdjGL, m.CostCenter, m.Description, m.IsActive)
	}
	_, err := execBatch(ctx, r, batch, len(defaultValuationClassGLMappings))
	return err
}

// GetValuationClassGLMapping mencari mapping berdasarkan valuation class dengan fallback in-memory matrix.
func (r *PostgresRepository) GetValuationClassGLMapping(ctx context.Context, valClass string) (*model.ValuationClassGLMapping, error) {
	clean := strings.ToUpper(strings.TrimSpace(valClass))
	if clean == "" {
		return nil, fmt.Errorf("valuation class is empty")
	}

	if r != nil && r.Pool != nil {
		// Sumber utama: master data Material Config (ITEM_GROUP, sap_value = valuation class) yang diedit di Panel.
		var mc model.ValuationClassGLMapping
		err := r.Pool.QueryRow(ctx, `
			SELECT sap_value, inventory_posting_gl, goods_issue_gl, stock_adj_gl, cost_center, COALESCE(description, '')
			FROM material_config_mappings
			WHERE config_type = 'ITEM_GROUP' AND UPPER(TRIM(sap_value)) = $1 AND is_active = true
			  AND COALESCE(inventory_posting_gl, '') <> '' AND COALESCE(goods_issue_gl, '') <> ''
			  AND COALESCE(stock_adj_gl, '') <> '' AND COALESCE(cost_center, '') <> ''
			ORDER BY updated_at DESC
			LIMIT 1
		`, clean).Scan(&mc.ValuationClass, &mc.InventoryPostingGL, &mc.GoodsIssueGL, &mc.StockAdjGL, &mc.CostCenter, &mc.Description)
		if err == nil {
			mc.IsActive = true
			return &mc, nil
		}

		var m model.ValuationClassGLMapping
		err = r.Pool.QueryRow(ctx, `
			SELECT id, valuation_class, inventory_posting_gl, goods_issue_gl, stock_adj_gl, cost_center, description, is_active, created_at, updated_at
			FROM valuation_class_gl_mappings
			WHERE UPPER(TRIM(valuation_class)) = $1 AND is_active = true
			LIMIT 1
		`, clean).Scan(&m.ID, &m.ValuationClass, &m.InventoryPostingGL, &m.GoodsIssueGL, &m.StockAdjGL, &m.CostCenter, &m.Description, &m.IsActive, &m.CreatedAt, &m.UpdatedAt)
		if err == nil {
			return &m, nil
		}
	}

	// In-memory fallback untuk memastikan sistem tetap jalan walaupun DB belum terhubung / belum di-seed
	for _, def := range defaultValuationClassGLMappings {
		if strings.EqualFold(def.ValuationClass, clean) {
			copyDef := def
			return &copyDef, nil
		}
	}

	return nil, fmt.Errorf("no mapping for valuation class '%s'", clean)
}

// GetAllValuationClassGLMappings mengambil semua mapping untuk tampilan Web Panel.
func (r *PostgresRepository) GetAllValuationClassGLMappings(ctx context.Context) ([]model.ValuationClassGLMapping, error) {
	if r == nil || r.Pool == nil {
		return defaultValuationClassGLMappings, nil
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT id, valuation_class, inventory_posting_gl, goods_issue_gl, stock_adj_gl, cost_center, COALESCE(description, ''), is_active, created_at, updated_at
		FROM valuation_class_gl_mappings
		ORDER BY valuation_class ASC
	`)
	if err != nil {
		return defaultValuationClassGLMappings, nil
	}
	defer rows.Close()

	var list []model.ValuationClassGLMapping
	for rows.Next() {
		var m model.ValuationClassGLMapping
		if err := rows.Scan(&m.ID, &m.ValuationClass, &m.InventoryPostingGL, &m.GoodsIssueGL, &m.StockAdjGL, &m.CostCenter, &m.Description, &m.IsActive, &m.CreatedAt, &m.UpdatedAt); err == nil {
			list = append(list, m)
		}
	}
	if len(list) == 0 {
		return defaultValuationClassGLMappings, nil
	}
	return list, nil
}

// UpsertValuationClassGLMapping menyimpan atau memperbarui pemetaan valuation class dari Web Panel.
func (r *PostgresRepository) UpsertValuationClassGLMapping(ctx context.Context, m model.ValuationClassGLMapping) error {
	if r == nil || r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	cleanVC := strings.ToUpper(strings.TrimSpace(m.ValuationClass))
	if cleanVC == "" {
		return fmt.Errorf("valuation class is required")
	}
	_, err := r.Pool.Exec(ctx, `
		INSERT INTO valuation_class_gl_mappings (valuation_class, inventory_posting_gl, goods_issue_gl, stock_adj_gl, cost_center, description, is_active, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NOW())
		ON CONFLICT (valuation_class) DO UPDATE SET
			inventory_posting_gl = EXCLUDED.inventory_posting_gl,
			goods_issue_gl = EXCLUDED.goods_issue_gl,
			stock_adj_gl = EXCLUDED.stock_adj_gl,
			cost_center = EXCLUDED.cost_center,
			description = EXCLUDED.description,
			is_active = EXCLUDED.is_active,
			updated_at = NOW()
	`, cleanVC, strings.TrimSpace(m.InventoryPostingGL), strings.TrimSpace(m.GoodsIssueGL), strings.TrimSpace(m.StockAdjGL), strings.TrimSpace(m.CostCenter), m.Description, m.IsActive)
	return err
}

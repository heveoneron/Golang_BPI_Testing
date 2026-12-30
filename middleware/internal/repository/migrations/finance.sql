-- ============================================================================
-- MIGRASI RICEF 1-9 (FINANCE INTEGRATION)
-- Dijalankan otomatis oleh Engine saat start (idempotent).
-- ============================================================================

-- RICEF 1: catatan supplement / transfer budget
CREATE TABLE IF NOT EXISTS budget_adjustments (
    id BIGSERIAL PRIMARY KEY,
    document_no VARCHAR(50) NOT NULL UNIQUE,
    adjustment_type VARCHAR(20) NOT NULL,          -- SUPPLEMENT, TRANSFER
    budget_year INT NOT NULL,
    from_combination VARCHAR(50),
    to_combination VARCHAR(50) NOT NULL,
    amount NUMERIC(18, 2) NOT NULL,
    reason TEXT,
    requested_by VARCHAR(100),
    status VARCHAR(20) NOT NULL DEFAULT 'PENDING', -- PENDING, APPLIED, FAILED
    error_message TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- Lock jurnal per kombinasi memakai reference "<referensi>|<costcenter-budgetcode>"
ALTER TABLE budget_transaction_locks ALTER COLUMN reference_doc_no TYPE VARCHAR(120);

-- RICEF 3 & 4: GL Account Line Item dari SAP
CREATE TABLE IF NOT EXISTS sap_gl_line_items (
    gl_line_item_key VARCHAR(200) PRIMARY KEY,
    company_code VARCHAR(10),
    fiscal_year VARCHAR(4),
    accounting_document VARCHAR(20),
    ledger_gl_line_item VARCHAR(10),
    accounting_document_type VARCHAR(5),
    posting_date DATE,
    document_date DATE,
    gl_account VARCHAR(20),
    cost_center VARCHAR(20),
    profit_center VARCHAR(20),
    supplier VARCHAR(20),
    debit_credit_code VARCHAR(1),
    amount_in_company_code_currency NUMERIC(23, 2),
    company_code_currency VARCHAR(5),
    amount_in_transaction_currency NUMERIC(23, 2),
    transaction_currency VARCHAR(5),
    document_item_text TEXT,
    raw JSONB NOT NULL,
    synced_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_gl_items_doc ON sap_gl_line_items(company_code, fiscal_year, accounting_document);
CREATE INDEX IF NOT EXISTS idx_gl_items_type_date ON sap_gl_line_items(accounting_document_type, posting_date);

-- RICEF 5: Payment Proposal dari SAP (CDS custom)
CREATE TABLE IF NOT EXISTS sap_payment_proposals (
    record_key VARCHAR(400) PRIMARY KEY,
    payment_run_id VARCHAR(20),
    payment_run_date DATE,
    company_code VARCHAR(10),
    supplier VARCHAR(20),
    payment_document VARCHAR(20),
    amount NUMERIC(23, 2),
    currency VARCHAR(5),
    raw JSONB NOT NULL,
    synced_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    is_generated_btmu BOOLEAN NOT NULL DEFAULT FALSE,
    generated_btmu_at TIMESTAMP WITH TIME ZONE,
    is_generated_btmu_v2 BOOLEAN NOT NULL DEFAULT FALSE,
    generated_btmu_v2_at TIMESTAMP WITH TIME ZONE,
    is_generated_bri BOOLEAN NOT NULL DEFAULT FALSE,
    generated_bri_at TIMESTAMP WITH TIME ZONE
);
CREATE INDEX IF NOT EXISTS idx_payment_run ON sap_payment_proposals(payment_run_date, payment_run_id);

-- RICEF 9: Fixed Asset master dari SAP
CREATE TABLE IF NOT EXISTS sap_fixed_assets (
    company_code VARCHAR(10) NOT NULL,
    master_fixed_asset VARCHAR(20) NOT NULL,
    fixed_asset VARCHAR(10) NOT NULL,
    description TEXT,
    asset_class VARCHAR(20),
    capitalization_date DATE,
    raw JSONB NOT NULL,
    synced_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    PRIMARY KEY (company_code, master_fixed_asset, fixed_asset)
);

-- RICEF 8: Parking & approval jurnal pengakuan aset
CREATE TABLE IF NOT EXISTS asset_acquisitions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    document_number VARCHAR(50),
    reference_no VARCHAR(50) NOT NULL UNIQUE,
    company_code VARCHAR(10) NOT NULL,
    master_fixed_asset VARCHAR(20) NOT NULL,
    fixed_asset VARCHAR(10) NOT NULL DEFAULT '0',
    document_date DATE NOT NULL,
    posting_date DATE NOT NULL,
    asset_value_date DATE NOT NULL,
    exchange_rate_date DATE,
    amount NUMERIC(18, 2) NOT NULL,
    currency VARCHAR(5) NOT NULL,
    offsetting_account VARCHAR(20) NOT NULL,
    item_text TEXT,
    status VARCHAR(20) NOT NULL DEFAULT 'PARKED', -- PARKED, APPROVED, POSTED, FAILED, REJECTED
    parked_by VARCHAR(100) NOT NULL,
    approved_by VARCHAR(100),
    approved_at TIMESTAMP WITH TIME ZONE,
    rejected_by VARCHAR(100),
    reject_reason TEXT,
    sap_document_no VARCHAR(50),
    error_message TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_asset_acq_status ON asset_acquisitions(status);

-- RICEF 1: atribut pagu tambahan (dokumen "BPI_MAPPING_API_MAXIMO_to_SAP (FinanceModule)", sheet Budget)
-- budget_combination berformat [MainAccount]-[BudgetCode], contoh 513043-28011.
ALTER TABLE budget_masters ADD COLUMN IF NOT EXISTS budget_code VARCHAR(20);
ALTER TABLE budget_masters ADD COLUMN IF NOT EXISTS budget_type VARCHAR(3);          -- OPX / CPX
ALTER TABLE budget_masters ADD COLUMN IF NOT EXISTS remaining_budget_payment_based NUMERIC(18, 2);

-- RICEF 7: mapping kebijakan reimbursement -> GL account & budget code
-- (dokumen "Mapping Table Reimbers & Business trip to golang", sheet BT)
CREATE TABLE IF NOT EXISTS reimbursement_gl_mappings (
    id SERIAL PRIMARY KEY,
    policy_name VARCHAR(150) NOT NULL,
    policy_key VARCHAR(150) NOT NULL,              -- nama ternormalisasi untuk pencocokan
    cip_flag VARCHAR(10) NOT NULL,                 -- CIP / NON_CIP
    gl_account VARCHAR(20) NOT NULL,
    budget_code VARCHAR(20) NOT NULL,
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_reimb_policy UNIQUE (policy_key, cip_flag)
);

-- RICEF 7: vendor karyawan -> status CIP / Non CIP & Outbound Master Data Vendor
CREATE TABLE IF NOT EXISTS employee_vendor_mappings (
    vendor_code VARCHAR(50) PRIMARY KEY,
    cip_flag VARCHAR(20) NOT NULL,                 -- CIP / NON_CIP
    email VARCHAR(150),
    bank_key VARCHAR(100),
    bank_account VARCHAR(100),
    account_holder VARCHAR(150),
    description VARCHAR(255),
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);
ALTER TABLE employee_vendor_mappings ADD COLUMN IF NOT EXISTS email VARCHAR(150);
ALTER TABLE employee_vendor_mappings ADD COLUMN IF NOT EXISTS bank_key VARCHAR(100);
ALTER TABLE employee_vendor_mappings ADD COLUMN IF NOT EXISTS bank_account VARCHAR(100);
ALTER TABLE employee_vendor_mappings ADD COLUMN IF NOT EXISTS account_holder VARCHAR(150);

-- Outbound Master Data Vendor: multiple bank accounts per vendor (11 Field OData to_BusinessPartnerBank)
CREATE TABLE IF NOT EXISTS vendor_bank_accounts (
    id BIGSERIAL PRIMARY KEY,
    vendor_code VARCHAR(50) NOT NULL REFERENCES employee_vendor_mappings(vendor_code) ON DELETE CASCADE,
    bank_identification VARCHAR(20) NOT NULL,        -- 4. <d:BankIdentification>
    bank_country_key VARCHAR(10),                    -- 5. <d:BankCountryKey>
    bank_number VARCHAR(50),                         -- 1. d:BankNumber (Bank Key)
    bank_account VARCHAR(100) NOT NULL,              -- 2. d:BankAccount (Bank Account)
    swift_code VARCHAR(50),                          -- 6. <d:SWIFTCode>
    bank_name VARCHAR(150),                          -- 7. <d:BankName>
    bank_control_key VARCHAR(20),                    -- 8. <d:BankControlKey>
    iban VARCHAR(50),                                -- 9. <d:IBAN>
    bank_account_reference_text VARCHAR(255),        -- 10. <d:BankAccountReferenceText>
    bank_account_holder_name VARCHAR(150),           -- 3. d:BankAccountHolderName
    bank_account_name VARCHAR(150),                  -- 11. <d:BankAccountName>
    is_default BOOLEAN DEFAULT FALSE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_vendor_bank_account UNIQUE (vendor_code, bank_identification)
);
CREATE INDEX IF NOT EXISTS idx_vendor_bank_vendor ON vendor_bank_accounts(vendor_code);

-- SAP -> Maximo: supplier invoice yang ditarik dari SAP (API_SUPPLIERINVOICE_PROCESS_SRV)
CREATE TABLE IF NOT EXISTS sap_supplier_invoices (
    supplier_invoice VARCHAR(10) NOT NULL,
    fiscal_year VARCHAR(4) NOT NULL,
    company_code VARCHAR(10),
    posting_date DATE,
    raw JSONB NOT NULL,
    synced_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    PRIMARY KEY (supplier_invoice, fiscal_year)
);

-- SAP -> Maximo: riwayat penulisan ke dbo.mxinvoice (mencegah dokumen ditulis dua kali)
CREATE TABLE IF NOT EXISTS maximo_invoice_exports (
    source_type VARCHAR(10) NOT NULL,             -- INVOICE / JOURNAL
    source_key VARCHAR(60) NOT NULL,
    status VARCHAR(10) NOT NULL,                  -- EXPORTED / FAILED
    line_count INT DEFAULT 0,
    trans_ids TEXT,
    error_message TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    PRIMARY KEY (source_type, source_key)
);

-- RICEF 7: Riwayat upload Excel
CREATE TABLE IF NOT EXISTS excel_upload_batches (
    id BIGSERIAL PRIMARY KEY,
    file_name VARCHAR(255),
    uploaded_by VARCHAR(100),
    total_rows INT DEFAULT 0,
    total_invoices INT DEFAULT 0,
    status VARCHAR(20) NOT NULL,                  -- QUEUED, REJECTED
    errors JSONB,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- RICEF 7: Staging penampung Reimbursement & Business Trip
CREATE TABLE IF NOT EXISTS reimbursement_requests (
    id BIGSERIAL PRIMARY KEY,
    batch_id BIGINT REFERENCES excel_upload_batches(id) ON DELETE SET NULL,
    doc_type VARCHAR(30) NOT NULL,              -- 'REIMBURSEMENT' / 'BUSINESS_TRIP'
    transaction_id VARCHAR(50) NOT NULL,        -- Transaction Id atau Trip ID
    employee_id VARCHAR(50) NOT NULL,           -- Employee ID atau vendor code
    employee_name VARCHAR(150),                 -- Full Name atau Requested By Name
    policy_or_trip_type VARCHAR(100),           -- Policy Name atau Trip Type (Domestic/International)
    benefit_or_destination VARCHAR(150),        -- Benefit Name 1..7 / Destination
    description_or_notes TEXT,                  -- Notes / Keterangan
    effective_date DATE,                        -- Document / Effective Date
    posting_date DATE,                          -- Posting Date
    currency VARCHAR(10) DEFAULT 'IDR',
    gross_amount NUMERIC(18, 2) NOT NULL,
    paid_amount NUMERIC(18, 2) NOT NULL,
    cip_flag VARCHAR(20),                       -- CIP / NON_CIP
    gl_account VARCHAR(20),                     -- Akun GL dari mapping
    cost_center VARCHAR(20),                    -- Budget Code / Cost Center dari mapping
    status VARCHAR(30) DEFAULT 'PENDING',       -- PENDING, QUEUED, SUCCESS, ERROR
    sap_document_no VARCHAR(50),
    error_message TEXT,
    raw_data JSONB,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_reimb_req_tx ON reimbursement_requests(transaction_id);
CREATE INDEX IF NOT EXISTS idx_reimb_req_emp ON reimbursement_requests(employee_id);
CREATE INDEX IF NOT EXISTS idx_reimb_req_type ON reimbursement_requests(doc_type);



-- DJ-MM-ENH-ZME003: Pemetaan Valuation Class ke Akun GL & Cost Center (Goods Issue & Stock Adjustment)
CREATE TABLE IF NOT EXISTS valuation_class_gl_mappings (
    id BIGSERIAL PRIMARY KEY,
    valuation_class VARCHAR(20) NOT NULL UNIQUE,
    inventory_posting_gl VARCHAR(30) NOT NULL,
    goods_issue_gl VARCHAR(30) NOT NULL,
    stock_adj_gl VARCHAR(30) NOT NULL,
    cost_center VARCHAR(30) NOT NULL,
    description VARCHAR(100),
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_val_class_gl ON valuation_class_gl_mappings(valuation_class);

-- Sinkronisasi kolom financial ke material_config_mappings untuk Panel UI (aman jika tabel belum dibuat)
DO $$
BEGIN
    IF to_regclass('public.material_config_mappings') IS NOT NULL THEN
        ALTER TABLE material_config_mappings ADD COLUMN IF NOT EXISTS inventory_posting_gl VARCHAR(50);
        ALTER TABLE material_config_mappings ADD COLUMN IF NOT EXISTS goods_issue_gl VARCHAR(50);
        ALTER TABLE material_config_mappings ADD COLUMN IF NOT EXISTS stock_adj_gl VARCHAR(50);
        ALTER TABLE material_config_mappings ADD COLUMN IF NOT EXISTS cost_center VARCHAR(50);

        UPDATE material_config_mappings SET inventory_posting_gl = '114231', goods_issue_gl = '523001', stock_adj_gl = '523001', cost_center = '71098' WHERE UPPER(sap_value) = 'S001' AND (inventory_posting_gl IS NULL OR inventory_posting_gl = '' OR inventory_posting_gl = '114001');
        UPDATE material_config_mappings SET inventory_posting_gl = '114242', goods_issue_gl = '524002', stock_adj_gl = '524002', cost_center = '71099' WHERE UPPER(sap_value) = 'S002' AND (inventory_posting_gl IS NULL OR inventory_posting_gl = '' OR inventory_posting_gl = '114004');
        UPDATE material_config_mappings SET inventory_posting_gl = '114241', goods_issue_gl = '524001', stock_adj_gl = '524001', cost_center = '71099' WHERE UPPER(sap_value) = 'S003' AND (inventory_posting_gl IS NULL OR inventory_posting_gl = '' OR inventory_posting_gl = '114009');
        UPDATE material_config_mappings SET inventory_posting_gl = '114243', goods_issue_gl = '524003', stock_adj_gl = '524003', cost_center = '71099' WHERE UPPER(sap_value) = 'S004' AND (inventory_posting_gl IS NULL OR inventory_posting_gl = '' OR inventory_posting_gl = '114012');
        UPDATE material_config_mappings SET inventory_posting_gl = '114245', goods_issue_gl = '524005', stock_adj_gl = '524005', cost_center = '71099' WHERE UPPER(sap_value) = 'S006' AND (inventory_posting_gl IS NULL OR inventory_posting_gl = '' OR inventory_posting_gl = '114006');
        UPDATE material_config_mappings SET inventory_posting_gl = '114211', goods_issue_gl = '521001', stock_adj_gl = '521001', cost_center = '71099' WHERE UPPER(sap_value) = 'S007' AND (inventory_posting_gl IS NULL OR inventory_posting_gl = '');
        UPDATE material_config_mappings SET inventory_posting_gl = '114221', goods_issue_gl = '522001', stock_adj_gl = '522001', cost_center = '71099' WHERE UPPER(sap_value) = 'S008' AND (inventory_posting_gl IS NULL OR inventory_posting_gl = '');
        UPDATE material_config_mappings SET inventory_posting_gl = '114244', goods_issue_gl = '524004', stock_adj_gl = '524004', cost_center = '71099' WHERE UPPER(sap_value) = 'S011' AND (inventory_posting_gl IS NULL OR inventory_posting_gl = '' OR inventory_posting_gl = '114016');
    END IF;
END $$;

-- RICEF 9: AssetAdditionalDescription
ALTER TABLE sap_fixed_assets ADD COLUMN IF NOT EXISTS additional_description VARCHAR(100);

-- RICEF 8: Approve/Reject hanya setelah Print Form (RICEF 11) dicetak
CREATE TABLE IF NOT EXISTS asset_acquisition_prints (
    id BIGSERIAL PRIMARY KEY,
    acquisition_id UUID NOT NULL REFERENCES asset_acquisitions(id) ON DELETE CASCADE,
    printed_by VARCHAR(100) NOT NULL,
    printed_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_asset_acq_prints ON asset_acquisition_prints(acquisition_id);

-- TABEL APP CONFIGS (Runtime System Configuration / Panel System)
CREATE TABLE IF NOT EXISTS configs (
    key VARCHAR(100) PRIMARY KEY,
    value TEXT NOT NULL,
    description TEXT,
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

INSERT INTO configs (key, value, description, updated_at) VALUES
('bot_base_url', 'http://localhost:8085/api/v1', 'Base URL untuk Bot Poller / Ingestion Engine integrasi Maximo', NOW()),
('bpa_base_url', 'https://spa-api.eu10.process-automation.sap.biz', 'Base URL SAP Build Process Automation (BPA) trigger API', NOW()),
('sap_base_url', 'https://my445160-api.s4hana.cloud.sap', 'Host sentral SAP S/4HANA Grow Cloud untuk seluruh layanan OData', NOW()),
('sap_username', 'CU_SAP_COM_0053', 'Communication User default untuk koneksi SAP S/4HANA', NOW()),
('sap_password', 'PowerofOne@123456789', 'Communication Password default untuk koneksi SAP S/4HANA', NOW()),
('erp_callback_url', 'http://host.docker.internal:1433/maximo/api/webhook/status', 'Webhook callback URL ke IBM Maximo untuk update status dokumen SAP', NOW()),
('prefix_bot_mapping', '{"45": "BPA_PO_NORMAL_TRIGGER", "47": "BPA_PO_CONTRACT_TRIGGER"}', 'Mapping prefix nomor PO Maximo ke BPA Workflow Trigger ID', NOW()),
('doc_type_bot_mapping', '{"NB": "WF_STANDARD_PO", "ZPRC": "WF_PROJECT_PO", "ZCTR": "WF_CONTRACT_PO"}', 'Mapping Document Type Maximo ke Workflow Definition ID', NOW())
ON CONFLICT (key) DO NOTHING;

-- Sinkronisasi default value PRODUCT_PLANTS & PO (aman jika sap_default_values belum dibuat)
DO $$
BEGIN
    IF to_regclass('public.sap_default_values') IS NOT NULL THEN
        UPDATE sap_default_values 
        SET value = '1000,2000', default_value = '1000,2000' 
        WHERE key = 'PRODUCT_PLANTS' AND (value = '5110,BTNG' OR value = '');

        UPDATE sap_default_values 
        SET value = '1000', default_value = '1000' 
        WHERE key = 'PO_COMPANY_CODE' AND (value = '5110' OR value = '' OR default_value = '5110');

        UPDATE sap_default_values 
        SET value = 'BPI', default_value = 'BPI' 
        WHERE key = 'PO_PURCHASING_ORG' AND (value = '5110' OR value = '' OR default_value = '5110');

        UPDATE sap_default_values 
        SET value = 'ZBPI', default_value = 'ZBPI' 
        WHERE key IN ('PO_TYPE_DEFAULT', 'PO_TYPE_PREFIX_45', 'PO_TYPE_PREFIX_47') AND value IN ('ZPRC', 'ZCTR', 'NB', '');

        UPDATE sap_default_values 
        SET value = '1000', default_value = '1000' 
        WHERE key = 'PO_DEFAULT_PLANT' AND (value = '5110' OR value = '' OR default_value = '5110');
    END IF;
END $$;

-- RICEF 6: Whitelist mata uang KMK yang dikirim ke SAP (IDR, USD, JPY, SGD, GBP, AUD, EUR)
CREATE TABLE IF NOT EXISTS exchange_rate_allowed_currencies (
    id            BIGSERIAL PRIMARY KEY,
    currency_code VARCHAR(10) NOT NULL UNIQUE,
    currency_name VARCHAR(100) NOT NULL DEFAULT '',
    quotation     VARCHAR(1) NOT NULL DEFAULT 'D',
    scale_divisor NUMERIC(18, 6) NOT NULL DEFAULT 1,
    is_active     BOOLEAN NOT NULL DEFAULT TRUE,
    created_at    TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at    TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- RICEF 8: Document Number Parking Aset (immutable di staging DB)
CREATE SEQUENCE IF NOT EXISTS asset_acq_doc_seq START WITH 1;
ALTER TABLE asset_acquisitions ADD COLUMN IF NOT EXISTS document_number VARCHAR(50);
UPDATE asset_acquisitions
SET document_number = 'PA-' || TO_CHAR(COALESCE(created_at, NOW()), 'YYYYMM') || '-' || LPAD(nextval('asset_acq_doc_seq')::text, 6, '0')
WHERE COALESCE(document_number, '') = '';
CREATE UNIQUE INDEX IF NOT EXISTS uq_asset_acq_doc_number ON asset_acquisitions(document_number);
ALTER TABLE asset_acquisitions ADD COLUMN IF NOT EXISTS exchange_rate_date DATE;

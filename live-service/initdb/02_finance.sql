-- ============================================================================
-- BPI MIDDLEWARE LIVE - FINANCE & ENHANCEMENT DDL (02_finance.sql)
-- Based on finance.sql + enhancement.sql + module/gl_doc_type DDL.
-- Stripped of all Dev sample rows (sap_gl_line_items samples, VND-0009/0061, configs).
-- ============================================================================

-- RICEF 1: Budget Adjustments (Supplement / Transfer)
CREATE TABLE IF NOT EXISTS budget_adjustments (
    id BIGSERIAL PRIMARY KEY,
    document_no VARCHAR(50) NOT NULL UNIQUE,
    adjustment_type VARCHAR(20) NOT NULL,
    budget_year INT NOT NULL,
    from_combination VARCHAR(50),
    to_combination VARCHAR(50) NOT NULL,
    amount NUMERIC(18, 2) NOT NULL,
    reason TEXT,
    requested_by VARCHAR(100),
    status VARCHAR(20) NOT NULL DEFAULT 'PENDING',
    error_message TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

ALTER TABLE budget_transaction_locks ALTER COLUMN reference_doc_no TYPE VARCHAR(120);

ALTER TABLE budget_masters ADD COLUMN IF NOT EXISTS budget_code VARCHAR(20);
ALTER TABLE budget_masters ADD COLUMN IF NOT EXISTS budget_type VARCHAR(3);
ALTER TABLE budget_masters ADD COLUMN IF NOT EXISTS remaining_budget_payment_based NUMERIC(18, 2);

-- RICEF 3 & 4: SAP GL Account Line Items (Starts empty in Live)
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

-- RICEF 5: SAP Payment Proposals (Starts empty in Live)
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
    generated_bri_at TIMESTAMP WITH TIME ZONE,
    accounting_document VARCHAR(50)
);
CREATE INDEX IF NOT EXISTS idx_payment_run ON sap_payment_proposals(payment_run_date, payment_run_id);
CREATE INDEX IF NOT EXISTS idx_payment_acct_doc ON sap_payment_proposals(accounting_document);

-- RICEF 9: SAP Fixed Assets Master (Starts empty in Live)
CREATE TABLE IF NOT EXISTS sap_fixed_assets (
    company_code VARCHAR(10) NOT NULL,
    master_fixed_asset VARCHAR(20) NOT NULL,
    fixed_asset VARCHAR(10) NOT NULL,
    description TEXT,
    asset_class VARCHAR(20),
    capitalization_date DATE,
    additional_description VARCHAR(100),
    cost_center VARCHAR(30),
    profit_center VARCHAR(30),
    plant VARCHAR(20),
    raw JSONB NOT NULL,
    synced_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    PRIMARY KEY (company_code, master_fixed_asset, fixed_asset)
);

-- RICEF 8: Asset Acquisitions Parking & Approval (Starts empty in Live)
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
    document_header_text VARCHAR(100),
    asset_description TEXT,
    profit_center VARCHAR(30),
    cost_center VARCHAR(30),
    status VARCHAR(20) NOT NULL DEFAULT 'PARKED',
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
CREATE UNIQUE INDEX IF NOT EXISTS uq_asset_acq_doc_number ON asset_acquisitions(document_number);

-- RICEF 8 & 11: Asset Acquisition Print Audit (Starts empty in Live)
CREATE TABLE IF NOT EXISTS asset_acquisition_prints (
    id BIGSERIAL PRIMARY KEY,
    acquisition_id UUID NOT NULL REFERENCES asset_acquisitions(id) ON DELETE CASCADE,
    printed_by VARCHAR(100) NOT NULL,
    printed_at TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_asset_acq_prints ON asset_acquisition_prints(acquisition_id);

-- RICEF 7: Reimbursement Policy -> GL Account & Budget Code Mappings
CREATE TABLE IF NOT EXISTS reimbursement_gl_mappings (
    id SERIAL PRIMARY KEY,
    policy_name VARCHAR(150) NOT NULL,
    policy_key VARCHAR(150) NOT NULL,
    cip_flag VARCHAR(10) NOT NULL,
    gl_account VARCHAR(20) NOT NULL,
    budget_code VARCHAR(20) NOT NULL,
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_reimb_policy UNIQUE (policy_key, cip_flag)
);

-- SAP -> Maximo: Supplier Invoices & Export History (Starts empty in Live)
CREATE TABLE IF NOT EXISTS sap_supplier_invoices (
    supplier_invoice VARCHAR(10) NOT NULL,
    fiscal_year VARCHAR(4) NOT NULL,
    company_code VARCHAR(10),
    posting_date DATE,
    raw JSONB NOT NULL,
    synced_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    PRIMARY KEY (supplier_invoice, fiscal_year)
);

CREATE TABLE IF NOT EXISTS maximo_invoice_exports (
    source_type VARCHAR(10) NOT NULL,
    source_key VARCHAR(60) NOT NULL,
    status VARCHAR(10) NOT NULL,
    line_count INT DEFAULT 0,
    trans_ids TEXT,
    error_message TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    PRIMARY KEY (source_type, source_key)
);

-- DJ-MM-ENH-ZME003: Valuation Class -> GL Account & Cost Center Mappings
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

-- RICEF 6: Whitelist Currencies for KMK Exchange Rates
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

-- RICEF 3 & 4: Master GL Document Types
CREATE TABLE IF NOT EXISTS gl_document_types (
    code              VARCHAR(4) NOT NULL,
    description       VARCHAR(120),
    category          VARCHAR(10) NOT NULL CHECK (category IN ('journal','invoice')),
    pull_from_sap     BOOLEAN NOT NULL DEFAULT TRUE,
    export_to_maximo  BOOLEAN NOT NULL DEFAULT TRUE,
    is_active         BOOLEAN NOT NULL DEFAULT TRUE,
    updated_by        VARCHAR(100),
    created_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    PRIMARY KEY (code, category)
);

-- RICEF 8: Master Offsetting Accounts
CREATE TABLE IF NOT EXISTS master_offsetting_accounts (
    account_no VARCHAR(50) PRIMARY KEY,
    description VARCHAR(255) NOT NULL,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- Close Periods (Open by default; rows only for explicitly configured months)
CREATE TABLE IF NOT EXISTS close_periods (
    period_year  INT NOT NULL,
    period_month INT NOT NULL CHECK (period_month BETWEEN 1 AND 12),
    is_closed    BOOLEAN NOT NULL DEFAULT FALSE,
    updated_by   VARCHAR(100),
    updated_at   TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    PRIMARY KEY (period_year, period_month)
);

-- Idempotency Columns & Realtime Queue Trigger on Documents
ALTER TABLE documents ADD COLUMN IF NOT EXISTS is_sent BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE documents ADD COLUMN IF NOT EXISTS is_processing BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE documents ADD COLUMN IF NOT EXISTS idempotency_key VARCHAR(255)
    GENERATED ALWAYS AS (doc_type || ':' || document_no || ':' || COALESCE(flow_type, 'forward')) STORED;
ALTER TABLE documents ADD COLUMN IF NOT EXISTS sent_at TIMESTAMP WITH TIME ZONE;
CREATE UNIQUE INDEX IF NOT EXISTS uq_documents_idempotency_key ON documents (idempotency_key);

-- Integration Module Schedules (Seeded as MANUAL by 03_master_seed.sql)
CREATE TABLE IF NOT EXISTS integration_module_schedules (
    code              VARCHAR(40) PRIMARY KEY,
    mode              VARCHAR(10) NOT NULL DEFAULT 'MANUAL' CHECK (mode IN ('AUTO','MANUAL','REALTIME')),
    interval_minutes  INT NOT NULL DEFAULT 60 CHECK (interval_minutes BETWEEN 1 AND 10080),
    last_run_at       TIMESTAMP WITH TIME ZONE,
    last_status       VARCHAR(10),
    last_message      TEXT,
    last_trigger      VARCHAR(10),
    last_duration_ms  BIGINT,
    updated_by        VARCHAR(100),
    updated_at        TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    batch_limit       INT,
    schedule_type     VARCHAR(20) NOT NULL DEFAULT 'INTERVAL',
    interval_value    INT NOT NULL DEFAULT 1,
    interval_unit     VARCHAR(16) NOT NULL DEFAULT 'MINUTES',
    run_time          VARCHAR(8) NOT NULL DEFAULT '00:00',
    weekly_days       VARCHAR(40) NOT NULL DEFAULT '',
    monthly_days      VARCHAR(100) NOT NULL DEFAULT '',
    cron_expr         VARCHAR(100) NOT NULL DEFAULT ''
);

CREATE OR REPLACE FUNCTION notify_document_queued() RETURNS trigger AS $$
BEGIN
    IF NEW.status = 'pending' AND COALESCE(NEW.is_sent, FALSE) = FALSE
       AND (TG_OP = 'INSERT' OR OLD.status IS DISTINCT FROM 'pending' OR COALESCE(OLD.is_sent, FALSE) = TRUE) THEN
        PERFORM pg_notify('documents_queued', UPPER(NEW.doc_type));
    END IF;
    RETURN NULL;
END $$ LANGUAGE plpgsql;

CREATE OR REPLACE TRIGGER trg_documents_queued
    AFTER INSERT OR UPDATE OF status, is_sent ON documents
    FOR EACH ROW EXECUTE FUNCTION notify_document_queued();

-- PO Outstanding Legacy Upload Staging (Starts empty in Live)
CREATE TABLE IF NOT EXISTS stg_po_outstanding_legacy (
    id                  BIGSERIAL PRIMARY KEY,
    batch_id            VARCHAR(50) NOT NULL,
    source_system       VARCHAR(10) NOT NULL,
    row_number          INT,
    currencycode        VARCHAR(10),
    orderdate           DATE NOT NULL,
    dp_percentage       NUMERIC(9, 4),
    dp_due_date         DATE,
    actual_date_po      DATE,
    ponum               VARCHAR(50) NOT NULL,
    siteid              VARCHAR(20),
    vendor              VARCHAR(50),
    bpibudgetcode       VARCHAR(50),
    pol_desc_ld         TEXT,
    itemnum             VARCHAR(50),
    orderqty            NUMERIC(18, 4),
    orderunit           VARCHAR(20),
    polinenum           INT NOT NULL,
    taxcode1            VARCHAR(20),
    unitcost            NUMERIC(18, 4),
    sync_status         VARCHAR(20) NOT NULL DEFAULT 'PENDING',
    sap_po_number       VARCHAR(20),
    error_message       TEXT,
    is_sent             BOOLEAN NOT NULL DEFAULT FALSE,
    is_processing       BOOLEAN NOT NULL DEFAULT FALSE,
    sent_at             TIMESTAMP WITH TIME ZONE,
    retry_count         INT NOT NULL DEFAULT 0,
    uploaded_by         VARCHAR(100),
    created_at          TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at          TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    sap_payload         TEXT,
    CONSTRAINT uq_po_outstanding_line UNIQUE (source_system, ponum, polinenum)
);
CREATE INDEX IF NOT EXISTS idx_po_outstanding_status ON stg_po_outstanding_legacy (sync_status);
CREATE INDEX IF NOT EXISTS idx_po_outstanding_ponum ON stg_po_outstanding_legacy (ponum);

-- PO Outstanding DP & Condition Upload Staging (Starts empty in Live)
CREATE TABLE IF NOT EXISTS stg_po_dp_condition_uploads (
    id            BIGSERIAL PRIMARY KEY,
    batch_id      VARCHAR(50) NOT NULL,
    row_number    INT,
    ponum         VARCHAR(50) NOT NULL,
    polinenum     INT NOT NULL,
    taxcode1      VARCHAR(20),
    dp_percentage NUMERIC(9, 4) NOT NULL DEFAULT 0,
    dp_date       DATE,
    currency      VARCHAR(10),
    sync_status   VARCHAR(20) NOT NULL DEFAULT 'PENDING',
    sap_po_number VARCHAR(20),
    error_message TEXT,
    is_sent       BOOLEAN NOT NULL DEFAULT FALSE,
    is_processing BOOLEAN NOT NULL DEFAULT FALSE,
    sent_at       TIMESTAMP WITH TIME ZONE,
    retry_count   INT NOT NULL DEFAULT 0,
    uploaded_by   VARCHAR(100),
    created_at    TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at    TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    sap_payload   TEXT,
    CONSTRAINT uq_po_dp_cond_line UNIQUE (ponum, polinenum)
);
CREATE INDEX IF NOT EXISTS idx_po_dp_cond_status ON stg_po_dp_condition_uploads (sync_status);
CREATE INDEX IF NOT EXISTS idx_po_dp_cond_ponum ON stg_po_dp_condition_uploads (ponum);

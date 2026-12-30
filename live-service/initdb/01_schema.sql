-- ============================================================================
-- BPI MIDDLEWARE LIVE - CORE DATABASE DDL (01_schema.sql)
-- Database: PostgreSQL 16 (bpi_middleware_live)
-- Clean schema without Dev/UAT seed data or hardcoded credentials.
-- ============================================================================

CREATE EXTENSION IF NOT EXISTS "uuid-ossp";

-- 1. Staging Ingestion (Raw delta from IBM Maximo SQL Server)
CREATE TABLE IF NOT EXISTS staging_documents (
    id UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    doc_type VARCHAR(50) NOT NULL,
    document_no VARCHAR(50) NOT NULL,
    flow_type VARCHAR(20) NOT NULL DEFAULT 'forward',
    raw_payload JSONB NOT NULL,
    status VARCHAR(30) NOT NULL DEFAULT 'PENDING',
    error_msg TEXT DEFAULT '-',
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_staging_doc UNIQUE (doc_type, document_no, flow_type)
);

CREATE INDEX IF NOT EXISTS idx_staging_status ON staging_documents(status);
CREATE INDEX IF NOT EXISTS idx_staging_doc_type ON staging_documents(doc_type);

-- 2. Core Documents (State Machine & SAP OData Payloads)
CREATE TABLE IF NOT EXISTS documents (
    id UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
    doc_type VARCHAR(50) NOT NULL,
    document_no VARCHAR(50) NOT NULL,
    flow_type VARCHAR(20) NOT NULL DEFAULT 'forward',
    group_id VARCHAR(100) NOT NULL,
    parent_doc_type VARCHAR(50),
    parent_document_no VARCHAR(50),
    raw_payload JSONB NOT NULL,
    sap_payload JSONB,
    status VARCHAR(30) NOT NULL DEFAULT 'pending',
    retry_count INT DEFAULT 0,
    last_attempt_at TIMESTAMP WITH TIME ZONE,
    sap_document_no VARCHAR(50),
    sap_response JSONB,
    error_message TEXT,
    sync_back_status VARCHAR(20) DEFAULT 'pending',
    document_date DATE,
    blocked_reason TEXT,
    workflow_instance_id TEXT,
    has_children BOOLEAN,
    parent_status TEXT,
    parent_status_str TEXT,
    parent_display_no TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_core_documents UNIQUE (doc_type, document_no, flow_type)
);

CREATE INDEX IF NOT EXISTS idx_doc_lifecycle ON documents(status, retry_count);
CREATE INDEX IF NOT EXISTS idx_doc_lookup ON documents(doc_type, document_no);
CREATE INDEX IF NOT EXISTS idx_doc_group ON documents(group_id);
CREATE INDEX IF NOT EXISTS idx_doc_sap_payload_gin ON documents USING GIN (sap_payload);

-- 3. Budget Masters & Transaction Locks
CREATE TABLE IF NOT EXISTS budget_masters (
    id BIGSERIAL PRIMARY KEY,
    budget_combination VARCHAR(50) NOT NULL,
    budget_year INT NOT NULL,
    approved_budget NUMERIC(18, 2) NOT NULL,
    remaining_budget NUMERIC(18, 2) NOT NULL,
    status VARCHAR(20) DEFAULT 'APPR',
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_budget_key UNIQUE (budget_combination, budget_year)
);

CREATE TABLE IF NOT EXISTS budget_transaction_locks (
    id BIGSERIAL PRIMARY KEY,
    budget_combination VARCHAR(50) NOT NULL,
    budget_year INT NOT NULL,
    reference_doc_type VARCHAR(30) NOT NULL,
    reference_doc_no VARCHAR(120) NOT NULL,
    lock_amount NUMERIC(18, 2) NOT NULL,
    lock_status VARCHAR(20) NOT NULL DEFAULT 'RESERVED',
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_budget_lock_ref UNIQUE (reference_doc_type, reference_doc_no)
);

CREATE INDEX IF NOT EXISTS idx_budget_lock_query ON budget_transaction_locks(budget_combination, budget_year, lock_status);

-- 4. Generic Integration Mappings
CREATE TABLE IF NOT EXISTS integration_mappings (
    id BIGSERIAL PRIMARY KEY,
    mapping_type VARCHAR(50) NOT NULL,
    source_key VARCHAR(100) NOT NULL,
    target_key VARCHAR(100) NOT NULL,
    description VARCHAR(255),
    is_active BOOLEAN DEFAULT TRUE,
    CONSTRAINT uq_mapping_key UNIQUE (mapping_type, source_key)
);

-- 5. SAP Sync Watermark Tracker (Starts empty for clean Live cutover)
CREATE TABLE IF NOT EXISTS sap_sync_tracker (
    interface_id VARCHAR(50) PRIMARY KEY,
    last_sync_timestamp TIMESTAMP WITH TIME ZONE NOT NULL,
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 6. Legacy Scheduler Config (Defaults inactive for safe Go-Live cutover)
CREATE TABLE IF NOT EXISTS scheduler_configs (
    id INT PRIMARY KEY DEFAULT 1,
    pull_is_active BOOLEAN DEFAULT FALSE,
    pull_interval INT DEFAULT 3,
    push_is_active BOOLEAN DEFAULT FALSE,
    push_interval INT DEFAULT 1,
    is_active BOOLEAN DEFAULT FALSE,
    frequency VARCHAR(20) DEFAULT 'daily',
    start_date VARCHAR(15),
    start_time VARCHAR(10),
    recur_every BIGINT DEFAULT 1,
    is_repeat_enabled BOOLEAN DEFAULT FALSE,
    repeat_interval_mins BIGINT DEFAULT 0,
    weekly_days VARCHAR(50),
    monthly_months VARCHAR(100),
    monthly_days VARCHAR(100),
    batch_limit BIGINT DEFAULT 1,
    mode VARCHAR(20) DEFAULT 'scheduler',
    last_check_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    deleted_at TIMESTAMP WITH TIME ZONE
);

CREATE INDEX IF NOT EXISTS idx_scheduler_configs_deleted_at ON scheduler_configs(deleted_at);

-- 7. Integration Audit Logs
CREATE TABLE IF NOT EXISTS integration_logs (
    id BIGSERIAL PRIMARY KEY,
    trace_id VARCHAR(100),
    source_system VARCHAR(50) NOT NULL,
    target_system VARCHAR(50) NOT NULL,
    document_type VARCHAR(50) NOT NULL,
    document_no VARCHAR(100) NOT NULL,
    status VARCHAR(30) NOT NULL,
    error_message TEXT,
    metadata TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_integration_logs_doc ON integration_logs(document_type, document_no);
CREATE INDEX IF NOT EXISTS idx_integration_logs_created ON integration_logs(created_at);
CREATE INDEX IF NOT EXISTS idx_integration_logs_document_no ON integration_logs(document_no);
CREATE INDEX IF NOT EXISTS idx_integration_logs_document_type ON integration_logs(document_type);
CREATE INDEX IF NOT EXISTS idx_integration_logs_trace_id ON integration_logs(trace_id);

-- 8. SAP Endpoints & Credential Registry (Credentials seeded blank by 03_master_seed.sql)
CREATE TABLE IF NOT EXISTS sap_endpoints (
    id SERIAL PRIMARY KEY,
    service_code VARCHAR(50) NOT NULL UNIQUE,
    service_name VARCHAR(100) NOT NULL,
    scenario_id VARCHAR(50) NOT NULL,
    odata_version VARCHAR(10) NOT NULL DEFAULT 'v4',
    base_url TEXT NOT NULL DEFAULT 'https://YOUR_SAP_LIVE_HOST',
    endpoint_path TEXT NOT NULL,
    csrf_path TEXT,
    username VARCHAR(100) NOT NULL DEFAULT '',
    password TEXT NOT NULL DEFAULT '',
    is_active BOOLEAN DEFAULT TRUE,
    last_status VARCHAR(30),
    last_response TEXT,
    last_tested_at TIMESTAMP WITH TIME ZONE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 9. Maximo Source Table to SAP API Mapping Matrix
CREATE TABLE IF NOT EXISTS table_api_mappings (
    id SERIAL PRIMARY KEY,
    source_table VARCHAR(100) NOT NULL UNIQUE,
    source_desc VARCHAR(255),
    target_service_code VARCHAR(50) NOT NULL,
    direction VARCHAR(30) DEFAULT 'OUTBOUND',
    sync_mode VARCHAR(30) DEFAULT 'BATCH_SCHEDULE',
    is_active BOOLEAN DEFAULT TRUE,
    notes TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    deleted_at TIMESTAMP WITH TIME ZONE
);

CREATE INDEX IF NOT EXISTS idx_table_api_mappings_deleted_at ON table_api_mappings(deleted_at);

-- 10. Exchange Rates (KMK / Kurs Pajak)
CREATE TABLE IF NOT EXISTS exchange_rate_log_headers (
    id            BIGSERIAL PRIMARY KEY,
    receipt_no    VARCHAR(40) NOT NULL UNIQUE,
    event         VARCHAR(50),
    source        VARCHAR(50),
    sent_at       VARCHAR(50),
    kmk_number    VARCHAR(100) NOT NULL,
    valid_from    DATE,
    valid_to      DATE,
    document_url  TEXT,
    payload_hash  VARCHAR(64) NOT NULL,
    is_duplicate  BOOLEAN NOT NULL DEFAULT FALSE,
    duplicate_of  BIGINT REFERENCES exchange_rate_log_headers(id),
    received_via  VARCHAR(20) NOT NULL DEFAULT 'WEBHOOK',
    received_by   VARCHAR(100),
    raw_payload   JSONB,
    received_at   TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_exr_headers_kmk ON exchange_rate_log_headers(kmk_number);
CREATE INDEX IF NOT EXISTS idx_exr_headers_hash ON exchange_rate_log_headers(payload_hash);

CREATE TABLE IF NOT EXISTS exchange_rate_logs (
    id             BIGSERIAL PRIMARY KEY,
    header_id      BIGINT NOT NULL REFERENCES exchange_rate_log_headers(id) ON DELETE CASCADE,
    currency_code  VARCHAR(10) NOT NULL,
    currency_name  VARCHAR(100),
    rate           NUMERIC(18, 4) NOT NULL,
    unit           INT NOT NULL DEFAULT 1,
    rate_per_unit  NUMERIC(18, 6),
    change         NUMERIC(18, 4),
    status         VARCHAR(20) NOT NULL DEFAULT 'RECEIVED',
    document_no    VARCHAR(50),
    attempts       INT NOT NULL DEFAULT 0,
    error_message  TEXT,
    created_at     TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    UNIQUE (header_id, currency_code)
);
CREATE INDEX IF NOT EXISTS idx_exr_logs_status ON exchange_rate_logs(status);
CREATE INDEX IF NOT EXISTS idx_exr_logs_document ON exchange_rate_logs(document_no);

CREATE TABLE IF NOT EXISTS exchange_rate_transactions (
    id                  BIGSERIAL PRIMARY KEY,
    log_id              BIGINT NOT NULL REFERENCES exchange_rate_logs(id) ON DELETE CASCADE,
    header_id           BIGINT NOT NULL REFERENCES exchange_rate_log_headers(id) ON DELETE CASCADE,
    kmk_number          VARCHAR(100) NOT NULL,
    valid_from          DATE,
    valid_to            DATE,
    currency_code       VARCHAR(10) NOT NULL,
    source_currency     VARCHAR(10) NOT NULL,
    target_currency     VARCHAR(10) NOT NULL,
    exchange_rate_type  VARCHAR(5),
    quotation           VARCHAR(2),
    effective_date      DATE,
    kmk_rate            NUMERIC(18, 4) NOT NULL,
    kmk_unit            INT NOT NULL DEFAULT 1,
    kmk_rate_per_unit   NUMERIC(18, 6),
    sap_rate            NUMERIC(18, 5) NOT NULL,
    is_reverse          BOOLEAN NOT NULL DEFAULT FALSE,
    document_no         VARCHAR(50) NOT NULL,
    sap_document_no     TEXT,
    posted_at           TIMESTAMP WITH TIME ZONE NOT NULL DEFAULT NOW(),
    UNIQUE (log_id, is_reverse)
);
CREATE INDEX IF NOT EXISTS idx_exr_trans_kmk ON exchange_rate_transactions(kmk_number);
CREATE INDEX IF NOT EXISTS idx_exr_trans_ccy ON exchange_rate_transactions(currency_code, effective_date);

-- 11. UOM Mappings
CREATE TABLE IF NOT EXISTS uom_mappings (
    id SERIAL PRIMARY KEY,
    maximo_uom VARCHAR(50) NOT NULL UNIQUE,
    sap_uom VARCHAR(50) NOT NULL,
    description VARCHAR(255),
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 12. Panel Users & RBAC Access (Initial admin created by panel SeedAdminUser from .env)
CREATE TABLE IF NOT EXISTS users (
    id BIGSERIAL PRIMARY KEY,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    deleted_at TIMESTAMP WITH TIME ZONE,
    username VARCHAR(100) NOT NULL UNIQUE,
    password VARCHAR(255) NOT NULL,
    full_name VARCHAR(100),
    email VARCHAR(100),
    role VARCHAR(30) DEFAULT 'operator',
    allowed_menus TEXT DEFAULT '*',
    auth_source VARCHAR(20) DEFAULT 'local',
    is_active BOOLEAN DEFAULT TRUE,
    last_login_at TIMESTAMP WITH TIME ZONE
);

CREATE INDEX IF NOT EXISTS idx_users_deleted_at ON users(deleted_at);

-- 13. Material GL Mappings
CREATE TABLE IF NOT EXISTS material_gl_mappings (
    id BIGSERIAL PRIMARY KEY,
    ctg_item VARCHAR(100),
    gl_account VARCHAR(50),
    description TEXT,
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 14. Backup Schedules
CREATE TABLE IF NOT EXISTS backup_schedules (
    id BIGSERIAL PRIMARY KEY,
    database_name TEXT,
    database_type TEXT,
    backup_level TEXT,
    backup_location TEXT,
    schedule_mode TEXT,
    execution_time TEXT,
    weekly_days TEXT,
    monthly_days TEXT,
    cron_expression TEXT,
    retention_days BIGINT DEFAULT 7,
    is_active BOOLEAN DEFAULT FALSE,
    last_backup_time TIMESTAMP WITH TIME ZONE,
    last_backup_status TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 15. App Configs (System Configuration Key-Value Store)
CREATE TABLE IF NOT EXISTS configs (
    key VARCHAR(100) PRIMARY KEY,
    value TEXT NOT NULL DEFAULT '',
    description TEXT,
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 15b. SAP Default Values
CREATE TABLE IF NOT EXISTS sap_default_values (
    key VARCHAR(100) PRIMARY KEY,
    value TEXT NOT NULL DEFAULT '',
    default_value TEXT NOT NULL DEFAULT '',
    category VARCHAR(30) NOT NULL DEFAULT 'GENERAL',
    description TEXT,
    updated_by VARCHAR(100),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 16. System Logs
CREATE TABLE IF NOT EXISTS system_logs (
    id BIGSERIAL PRIMARY KEY,
    level VARCHAR(20),
    message TEXT,
    trace_id TEXT,
    metadata JSONB,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 17. BP Group Mappings
CREATE TABLE IF NOT EXISTS bp_group_mappings (
    id SERIAL PRIMARY KEY,
    vendor_group VARCHAR(50) NOT NULL UNIQUE,
    bp_grouping VARCHAR(50) NOT NULL,
    description VARCHAR(255),
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 18. Recon Account & BP Grouping Mappings
CREATE TABLE IF NOT EXISTS recon_account_mappings (
    id SERIAL PRIMARY KEY,
    vendor_group VARCHAR(50) NOT NULL UNIQUE,
    bp_grouping VARCHAR(50) NOT NULL DEFAULT 'Z001',
    company_code VARCHAR(20) DEFAULT '1000',
    recon_account VARCHAR(50) NOT NULL,
    description VARCHAR(255),
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 19. Material Config Mappings
CREATE TABLE IF NOT EXISTS material_config_mappings (
    id SERIAL PRIMARY KEY,
    config_type VARCHAR(50) NOT NULL,
    maximo_value VARCHAR(50) NOT NULL,
    sap_value VARCHAR(50) NOT NULL,
    inventory_posting_gl VARCHAR(50),
    goods_issue_gl VARCHAR(50),
    stock_adj_gl VARCHAR(50),
    cost_center VARCHAR(50),
    description VARCHAR(255),
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT uq_material_config UNIQUE (config_type, maximo_value)
);
CREATE INDEX IF NOT EXISTS idx_mat_cfg_type ON material_config_mappings(config_type);
CREATE INDEX IF NOT EXISTS idx_mat_cfg_maximo ON material_config_mappings(maximo_value);

-- 20. Vendor Master & Multiple Bank Accounts (Starts empty in Live)
CREATE TABLE IF NOT EXISTS employee_vendor_mappings (
    vendor_code VARCHAR(50) PRIMARY KEY,
    cip_flag VARCHAR(20) NOT NULL,
    email VARCHAR(150),
    bank_key VARCHAR(100),
    bank_account VARCHAR(100),
    account_holder VARCHAR(150),
    description VARCHAR(255),
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS vendor_bank_accounts (
    id BIGSERIAL PRIMARY KEY,
    vendor_code VARCHAR(50) NOT NULL REFERENCES employee_vendor_mappings(vendor_code) ON DELETE CASCADE,
    bank_identification VARCHAR(20) NOT NULL,
    bank_country_key VARCHAR(10),
    bank_number VARCHAR(50),
    bank_account VARCHAR(100) NOT NULL,
    swift_code VARCHAR(50),
    bank_name VARCHAR(150),
    bank_control_key VARCHAR(20),
    iban VARCHAR(50),
    bank_account_reference_text VARCHAR(255),
    bank_account_holder_name VARCHAR(150),
    bank_account_name VARCHAR(150),
    is_default BOOLEAN DEFAULT FALSE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_vendor_bank_account UNIQUE (vendor_code, bank_identification)
);
CREATE INDEX IF NOT EXISTS idx_vendor_bank_vendor ON vendor_bank_accounts(vendor_code);

-- 21. RICEF 7: Excel Upload Batches & Reimbursement Requests (Starts empty in Live)
CREATE TABLE IF NOT EXISTS excel_upload_batches (
    id BIGSERIAL PRIMARY KEY,
    file_name VARCHAR(255),
    uploaded_by VARCHAR(100),
    total_rows INT DEFAULT 0,
    total_invoices INT DEFAULT 0,
    status VARCHAR(20) NOT NULL,
    errors JSONB,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS reimbursement_requests (
    id BIGSERIAL PRIMARY KEY,
    batch_id BIGINT REFERENCES excel_upload_batches(id) ON DELETE SET NULL,
    doc_type VARCHAR(30) NOT NULL,
    transaction_id VARCHAR(50) NOT NULL,
    employee_id VARCHAR(50) NOT NULL,
    employee_name VARCHAR(150),
    policy_or_trip_type VARCHAR(100),
    benefit_or_destination VARCHAR(150),
    description_or_notes TEXT,
    effective_date DATE,
    posting_date DATE,
    currency VARCHAR(10) DEFAULT 'IDR',
    gross_amount NUMERIC(18, 2) NOT NULL,
    paid_amount NUMERIC(18, 2) NOT NULL,
    cip_flag VARCHAR(20),
    gl_account VARCHAR(20),
    cost_center VARCHAR(20),
    status VARCHAR(30) DEFAULT 'PENDING',
    sap_document_no VARCHAR(50),
    error_message TEXT,
    raw_data JSONB,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_reimb_req_tx ON reimbursement_requests(transaction_id);
CREATE INDEX IF NOT EXISTS idx_reimb_req_emp ON reimbursement_requests(employee_id);
CREATE INDEX IF NOT EXISTS idx_reimb_req_type ON reimbursement_requests(doc_type);

-- 22. One-Time Seed History Tracking
CREATE TABLE IF NOT EXISTS seed_history (
    seed_key   VARCHAR(100) PRIMARY KEY,
    applied_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- 23. Asset Acquisition Document Number Sequence (Starts at 1 in Live)
CREATE SEQUENCE IF NOT EXISTS asset_acq_doc_seq START WITH 1;

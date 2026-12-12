-- PRD "Enhancement MW Panel & Golang Middleware" (Close Period, PO Outstanding < 2025, Idempotency).
-- Idempotent: aman dijalankan setiap start Engine.

-- ===================== Fitur 2: Close Period (FSD Close Period Service) =====================
-- Satu baris per (tahun, bulan). Bulan tanpa baris = terbuka.
CREATE TABLE IF NOT EXISTS close_periods (
    period_year  INT NOT NULL,
    period_month INT NOT NULL CHECK (period_month BETWEEN 1 AND 12),
    is_closed    BOOLEAN NOT NULL DEFAULT FALSE,
    updated_by   VARCHAR(100),
    updated_at   TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    PRIMARY KEY (period_year, period_month)
);

-- ===================== Fitur 4: Idempotency flag pada documents =====================
ALTER TABLE documents ADD COLUMN IF NOT EXISTS is_sent BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE documents ADD COLUMN IF NOT EXISTS is_processing BOOLEAN NOT NULL DEFAULT FALSE;
-- Kunci idempotency = DOC_TYPE:DOC_NUM:DIRECTION (flow_type), selalu terisi untuk semua jalur insert.
-- Revisi (REVISIONNUM) memakai baris yang sama: payload yang berubah me-reset is_sent agar revisi terkirim.
ALTER TABLE documents ADD COLUMN IF NOT EXISTS idempotency_key VARCHAR(255)
    GENERATED ALWAYS AS (doc_type || ':' || document_no || ':' || COALESCE(flow_type, 'forward')) STORED;
ALTER TABLE documents ADD COLUMN IF NOT EXISTS sent_at TIMESTAMP WITH TIME ZONE;
-- Data lama: dokumen yang sudah sukses dianggap sudah terkirim.
UPDATE documents SET is_sent = TRUE, sent_at = COALESCE(sent_at, updated_at)
WHERE status = 'success' AND is_sent = FALSE;
CREATE UNIQUE INDEX IF NOT EXISTS uq_documents_idempotency_key ON documents (idempotency_key);

-- ===================== Fitur 3: PO Outstanding (minimal 2026-01-01 ke atas + DP Due Date & Actual Date PO) =====================
-- Satu baris per line item sesuai Template PO Outstanding.
CREATE TABLE IF NOT EXISTS stg_po_outstanding_legacy (
    id                  BIGSERIAL PRIMARY KEY,
    batch_id            VARCHAR(50) NOT NULL,
    source_system       VARCHAR(10) NOT NULL,              -- MAXIMO / AX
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
    sync_status         VARCHAR(20) NOT NULL DEFAULT 'PENDING', -- PENDING / PROCESSING / SYNCED / FAILED
    sap_po_number       VARCHAR(20),
    error_message       TEXT,
    is_sent             BOOLEAN NOT NULL DEFAULT FALSE,
    is_processing       BOOLEAN NOT NULL DEFAULT FALSE,
    sent_at             TIMESTAMP WITH TIME ZONE,
    retry_count         INT NOT NULL DEFAULT 0,
    uploaded_by         VARCHAR(100),
    created_at          TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at          TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_po_outstanding_line UNIQUE (source_system, ponum, polinenum)
);
ALTER TABLE stg_po_outstanding_legacy DROP CONSTRAINT IF EXISTS ck_po_outstanding_before_2025;
ALTER TABLE stg_po_outstanding_legacy ADD COLUMN IF NOT EXISTS dp_due_date DATE;
ALTER TABLE stg_po_outstanding_legacy ADD COLUMN IF NOT EXISTS actual_date_po DATE;
ALTER TABLE stg_po_outstanding_legacy ADD COLUMN IF NOT EXISTS sap_payload TEXT;
CREATE INDEX IF NOT EXISTS idx_po_outstanding_status ON stg_po_outstanding_legacy (sync_status);
CREATE INDEX IF NOT EXISTS idx_po_outstanding_ponum ON stg_po_outstanding_legacy (ponum);

-- ===================== Fitur 5: Payment Proposals Bank File Generation Flags & Accounting Document =====================
ALTER TABLE sap_payment_proposals ADD COLUMN IF NOT EXISTS is_generated_btmu BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE sap_payment_proposals ADD COLUMN IF NOT EXISTS generated_btmu_at TIMESTAMP WITH TIME ZONE;
ALTER TABLE sap_payment_proposals ADD COLUMN IF NOT EXISTS is_generated_btmu_v2 BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE sap_payment_proposals ADD COLUMN IF NOT EXISTS generated_btmu_v2_at TIMESTAMP WITH TIME ZONE;
ALTER TABLE sap_payment_proposals ADD COLUMN IF NOT EXISTS is_generated_bri BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE sap_payment_proposals ADD COLUMN IF NOT EXISTS generated_bri_at TIMESTAMP WITH TIME ZONE;
ALTER TABLE sap_payment_proposals ADD COLUMN IF NOT EXISTS accounting_document VARCHAR(50);
CREATE INDEX IF NOT EXISTS idx_payment_acct_doc ON sap_payment_proposals(accounting_document);
UPDATE sap_payment_proposals 
SET accounting_document = COALESCE(NULLIF(accounting_document, ''), raw->>'AccountingDocument', raw->>'DocumentReferenceID', raw->>'BELNR', '') 
WHERE (accounting_document IS NULL OR accounting_document = '') AND raw IS NOT NULL;

-- ===================== Seed History (one-time seed tracking agar data yang dihapus dari Panel tidak muncul lagi saat restart) =====================
CREATE TABLE IF NOT EXISTS seed_history (
    seed_key   VARCHAR(100) PRIMARY KEY,
    applied_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- ===================== RICEF 8: Asset Acquisition Header Text & Offsetting Account Master =====================
ALTER TABLE asset_acquisitions ADD COLUMN IF NOT EXISTS document_header_text VARCHAR(100);

CREATE TABLE IF NOT EXISTS master_offsetting_accounts (
    account_no VARCHAR(50) PRIMARY KEY,
    description VARCHAR(255) NOT NULL,
    is_active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
);

-- ===================== Upload PO Outstanding DP & Condition (DRG1) =====================
-- Template: Template PO DP and TAX.xlsx (ponum, polinenum, taxcode1, dppercent, dpdate, currency).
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
    sync_status   VARCHAR(20) NOT NULL DEFAULT 'PENDING', -- PENDING / PROCESSING / SYNCED / FAILED
    sap_po_number VARCHAR(20),
    error_message TEXT,
    is_sent       BOOLEAN NOT NULL DEFAULT FALSE,
    is_processing BOOLEAN NOT NULL DEFAULT FALSE,
    sent_at       TIMESTAMP WITH TIME ZONE,
    retry_count   INT NOT NULL DEFAULT 0,
    uploaded_by   VARCHAR(100),
    created_at    TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    updated_at    TIMESTAMP WITH TIME ZONE DEFAULT NOW(),
    CONSTRAINT uq_po_dp_cond_line UNIQUE (ponum, polinenum)
);
CREATE INDEX IF NOT EXISTS idx_po_dp_cond_status ON stg_po_dp_condition_uploads (sync_status);
CREATE INDEX IF NOT EXISTS idx_po_dp_cond_ponum ON stg_po_dp_condition_uploads (ponum);
ALTER TABLE stg_po_dp_condition_uploads ADD COLUMN IF NOT EXISTS sap_payload TEXT;
ALTER TABLE stg_po_dp_condition_uploads ADD COLUMN IF NOT EXISTS currency VARCHAR(10);

-- ===================== RICEF 8 & 9: Asset Master & Parking Enrichment =====================
ALTER TABLE sap_fixed_assets ADD COLUMN IF NOT EXISTS cost_center VARCHAR(30);
ALTER TABLE sap_fixed_assets ADD COLUMN IF NOT EXISTS profit_center VARCHAR(30);
ALTER TABLE sap_fixed_assets ADD COLUMN IF NOT EXISTS plant VARCHAR(20);

ALTER TABLE asset_acquisitions ADD COLUMN IF NOT EXISTS asset_description TEXT;
ALTER TABLE asset_acquisitions ADD COLUMN IF NOT EXISTS profit_center VARCHAR(30);
ALTER TABLE asset_acquisitions ADD COLUMN IF NOT EXISTS cost_center VARCHAR(30);





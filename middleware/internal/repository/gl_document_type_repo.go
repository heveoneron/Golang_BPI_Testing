package repository

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"
)

// ===================== RICEF 3/4: Master tipe dokumen G/L =====================
//
// Tipe dokumen akuntansi SAP (AccountingDocumentType, mis. SA/KR/RE) yang dikelola dari Panel.
// - pull_from_sap    : ikut ditarik dari SAP (GLAccountLineItem)
// - export_to_maximo : ikut diekspor ke Maximo (mxinvoice)
// Tipe baru di SAP/Maximo cukup ditambahkan di sini tanpa ubah kode / env.

const glDocTypeDDL = `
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
DO $$
BEGIN
    IF (SELECT array_length(i.indkey, 1)
        FROM pg_index i
        JOIN pg_class c ON c.oid = i.indrelid
        WHERE c.relname = 'gl_document_types' AND i.indisprimary) = 1 THEN
        ALTER TABLE gl_document_types DROP CONSTRAINT gl_document_types_pkey;
        ALTER TABLE gl_document_types ADD PRIMARY KEY (code, category);
    END IF;
END $$;
`

// GLDocumentType adalah satu tipe dokumen G/L yang dipetakan di middleware.
type GLDocumentType struct {
	Code           string    `json:"code" example:"KR"`
	Description    string    `json:"description" example:"Vendor Invoice"`
	Category       string    `json:"category" example:"invoice"` // journal (RICEF 3) / invoice (RICEF 4)
	PullFromSAP    bool      `json:"pull_from_sap"`
	ExportToMaximo bool      `json:"export_to_maximo"`
	IsActive       bool      `json:"is_active"`
	UpdatedBy      string    `json:"updated_by,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

var glDocTypeCodeRe = regexp.MustCompile(`^[A-Z0-9]{1,4}$`)

// NormalizeGLDocumentType merapikan & memvalidasi input tipe dokumen G/L.
func NormalizeGLDocumentType(t *GLDocumentType) []string {
	t.Code = strings.ToUpper(strings.TrimSpace(t.Code))
	t.Description = strings.TrimSpace(t.Description)
	t.Category = strings.ToLower(strings.TrimSpace(t.Category))
	var errs []string
	if !glDocTypeCodeRe.MatchString(t.Code) {
		errs = append(errs, "document type code must be 1-4 letters or digits (e.g. KR, RE, SA)")
	}
	if t.Category != "journal" && t.Category != "invoice" {
		errs = append(errs, "category must be journal (RICEF 3) or invoice (RICEF 4)")
	}
	if len(t.Description) > 120 {
		errs = append(errs, "description is limited to 120 characters")
	}
	return errs
}

func splitDocTypesEnv(key, def string) []string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		v = def
	}
	var out []string
	for _, p := range strings.Split(v, ",") {
		if c := strings.ToUpper(strings.TrimSpace(p)); c != "" {
			out = append(out, c)
		}
	}
	return out
}

var bpiV2GLDocTypes = []GLDocumentType{
	// Invoice (RICEF 4)
	{Code: "RE", Description: "Invoice PO & Non PO", Category: "invoice"},
	{Code: "ZB", Description: "Vendor Employee", Category: "invoice"},
	{Code: "RT", Description: "Retentions", Category: "invoice"},
	{Code: "VR", Description: "Reverse Invoice", Category: "invoice"},
	// General Journal / GJ (RICEF 3)
	{Code: "AC", Description: "Accrue Journal", Category: "journal"},
	{Code: "SA", Description: "General Journal", Category: "journal"},
	{Code: "SJ", Description: "Petty Cash", Category: "journal"},
	{Code: "VC", Description: "Reverse Accrue", Category: "journal"},
	{Code: "RE", Description: "Invoice PO & Non PO", Category: "journal"},
	{Code: "ZB", Description: "Vendor Employee", Category: "journal"},
	{Code: "RT", Description: "Retentions", Category: "journal"},
	{Code: "VR", Description: "Reverse Invoice", Category: "journal"},
	{Code: "VA", Description: "Reverse GJ", Category: "journal"},
	{Code: "VJ", Description: "Reverse Petty Cash", Category: "journal"},
}

// EnsureGLDocumentTypes membuat tabel, mengisi awal dari env lama bila masih kosong,
// serta menjalankan migrasi satu kali daftar master BPI v2 (ditandai di seed_history).
func (r *PostgresRepository) EnsureGLDocumentTypes(ctx context.Context) error {
	if r == nil || r.Pool == nil {
		return nil
	}
	if _, err := r.Pool.Exec(ctx, glDocTypeDDL); err != nil {
		return err
	}
	var n int
	if err := r.Pool.QueryRow(ctx, `SELECT COUNT(*) FROM gl_document_types`).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		desc := map[string]string{"SA": "G/L Account Document", "KR": "Vendor Invoice", "RE": "Gross Invoice Receipt", "KZ": "Vendor Payment", "DR": "Customer Invoice"}
		seed := func(category string, codes []string) error {
			for _, c := range codes {
				if _, err := r.Pool.Exec(ctx, `
					INSERT INTO gl_document_types (code, description, category, updated_by)
					VALUES ($1, $2, $3, 'seed') ON CONFLICT (code, category) DO NOTHING`, c, desc[c], category); err != nil {
					return err
				}
			}
			return nil
		}
		if err := seed("journal", splitDocTypesEnv("FIN_JE_DOC_TYPES", "SA")); err != nil {
			return err
		}
		if err := seed("invoice", splitDocTypesEnv("FIN_INVOICE_DOC_TYPES", "RE,KR")); err != nil {
			return err
		}
	}
	return r.seedGLDocumentTypesBPIV2(ctx)
}

func (r *PostgresRepository) seedGLDocumentTypesBPIV2(ctx context.Context) error {
	if _, err := r.Pool.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS seed_history (
			seed_key   VARCHAR(100) PRIMARY KEY,
			applied_at TIMESTAMP WITH TIME ZONE DEFAULT NOW()
		)`); err != nil {
		return err
	}

	const seedKey = "gl_document_types_bpi_v2"
	var applied bool
	if err := r.Pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM seed_history WHERE seed_key = $1)`, seedKey).Scan(&applied); err != nil {
		return err
	}
	if applied {
		return nil
	}

	for _, s := range bpiV2GLDocTypes {
		if _, err := r.Pool.Exec(ctx, `
			INSERT INTO gl_document_types (code, description, category, pull_from_sap, export_to_maximo, is_active, updated_by)
			VALUES ($1, $2, $3, TRUE, TRUE, TRUE, 'seed')
			ON CONFLICT (code, category) DO UPDATE SET
				description = EXCLUDED.description,
				updated_by  = EXCLUDED.updated_by,
				updated_at  = NOW()`, s.Code, s.Description, s.Category); err != nil {
			return err
		}
	}

	_, err := r.Pool.Exec(ctx, `INSERT INTO seed_history (seed_key) VALUES ($1) ON CONFLICT (seed_key) DO NOTHING`, seedKey)
	return err
}

// ListGLDocumentTypes menampilkan seluruh tipe dokumen G/L (urut kategori, kode).
func (r *PostgresRepository) ListGLDocumentTypes(ctx context.Context) ([]GLDocumentType, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT code, COALESCE(description, ''), category, pull_from_sap, export_to_maximo, is_active,
		       COALESCE(updated_by, ''), created_at, updated_at
		FROM gl_document_types ORDER BY category, code`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GLDocumentType{}
	for rows.Next() {
		var t GLDocumentType
		if err := rows.Scan(&t.Code, &t.Description, &t.Category, &t.PullFromSAP, &t.ExportToMaximo, &t.IsActive,
			&t.UpdatedBy, &t.CreatedAt, &t.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// SaveGLDocumentType menambah atau mengubah satu tipe dokumen G/L per kategori.
func (r *PostgresRepository) SaveGLDocumentType(ctx context.Context, t GLDocumentType) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	_, err := r.Pool.Exec(ctx, `
		INSERT INTO gl_document_types (code, description, category, pull_from_sap, export_to_maximo, is_active, updated_by)
		VALUES ($1, NULLIF($2::text, ''), $3, $4, $5, $6, NULLIF($7::text, ''))
		ON CONFLICT (code, category) DO UPDATE SET
			description = EXCLUDED.description,
			pull_from_sap = EXCLUDED.pull_from_sap, export_to_maximo = EXCLUDED.export_to_maximo,
			is_active = EXCLUDED.is_active, updated_by = EXCLUDED.updated_by, updated_at = NOW()`,
		t.Code, t.Description, t.Category, t.PullFromSAP, t.ExportToMaximo, t.IsActive, t.UpdatedBy)
	return err
}

// DeleteGLDocumentType menghapus satu tipe dokumen G/L (spesifik kategori bila category diisi).
func (r *PostgresRepository) DeleteGLDocumentType(ctx context.Context, code, category string) error {
	if r.Pool == nil {
		return fmt.Errorf("postgres pool not available")
	}
	code = strings.ToUpper(strings.TrimSpace(code))
	category = strings.ToLower(strings.TrimSpace(category))
	if err := r.glDocumentTypeUsage(ctx, code, category); err != nil {
		return err
	}
	tag, err := r.Pool.Exec(ctx, `DELETE FROM gl_document_types WHERE code = $1 AND ($2 = '' OR category = $2)`, code, category)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// GLDocTypeCodes mengembalikan kode tipe dokumen aktif per kategori ("" = semua kategori) untuk tujuan tertentu:
// purpose "pull" (ditarik dari SAP), "export" (dikirim ke Maximo), atau "" (semua yang terdaftar, untuk filter tampilan).
func (r *PostgresRepository) GLDocTypeCodes(ctx context.Context, category, purpose string) ([]string, error) {
	if r.Pool == nil {
		return nil, fmt.Errorf("postgres pool not available")
	}
	cond := "TRUE"
	switch purpose {
	case "pull":
		cond = "is_active AND pull_from_sap"
	case "export":
		cond = "is_active AND export_to_maximo"
	}
	rows, err := r.Pool.Query(ctx, `
		SELECT DISTINCT code FROM gl_document_types
		WHERE `+cond+` AND ($1 = '' OR category = $1)
		ORDER BY code`, strings.ToLower(strings.TrimSpace(category)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

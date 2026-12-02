package services

import (
	"errors"
	"fmt"
	"regexp"
	"strings"

	"middleware-panel/config"
)

// ErrMasterInUse dipakai dengan errors.Is untuk mengenali master yang tidak boleh dihapus.
var ErrMasterInUse = errors.New("master sudah dipakai")

// MasterInUseError: master data sudah dipakai dokumen/transaksi sehingga tidak boleh dihapus (cukup dinonaktifkan).
type MasterInUseError struct {
	Master, Key, Where, Example string
	Count                       int64
}

func (e *MasterInUseError) Error() string {
	ex := ""
	if e.Example != "" {
		ex = " (contoh: " + e.Example + ")"
	}
	return fmt.Sprintf("%s %s tidak bisa dihapus karena sudah dipakai di %d %s%s. Nonaktifkan saja bila tidak ingin dipakai lagi.",
		e.Master, e.Key, e.Count, e.Where, ex)
}

func (e *MasterInUseError) Is(target error) bool { return target == ErrMasterInUse }

// builtinSAPServices adalah service code yang dipanggil langsung oleh kode Engine (PO/GRN/BP/PRODUCT, finance RICEF).
var builtinSAPServices = map[string]bool{
	"PO": true, "PO_CHANGE_HEADER": true, "PO_CHANGE_ITEM": true, "GRN": true, "GR_WITH_PO": true, "GR_NON_PO": true,
	"CANCEL_GR": true, "MATERIAL_DOC_DETAIL": true, "BP": true, "PRODUCT": true, "BUDGET": true, "JOURNAL_GI": true,
	"EXCHANGE_RATE": true, "SUPPLIER_INVOICE": true, "ASSET_ACQ": true, "FIXED_ASSET": true,
	"GL_ACCOUNT_LINE_ITEMS": true, "PAYMENT_PROPOSAL": true,
}

// jsonValueRe: regex Postgres (~*) untuk pasangan "<field>": "<value>" di teks JSON payload dokumen.
func jsonValueRe(fieldPattern, value string) string {
	return `"` + fieldPattern + `"\s*:\s*"` + regexp.QuoteMeta(strings.TrimSpace(value)) + `"`
}

func usage(master, key, where, query string, args ...interface{}) error {
	if config.DB == nil {
		return nil
	}
	var row struct {
		N       int64
		Example string
	}
	if err := config.DB.Raw(query, args...).Scan(&row).Error; err != nil {
		return fmt.Errorf("cek pemakaian %s %s: %w", master, key, err)
	}
	if row.N > 0 {
		return &MasterInUseError{Master: master, Key: key, Where: where, Count: row.N, Example: row.Example}
	}
	return nil
}

// lookupValue membaca satu kolom master berdasarkan id (untuk ditampilkan & dicari di dokumen).
func lookupValue(table, column string, id uint) (string, error) {
	var v string
	err := config.DB.Raw(fmt.Sprintf(`SELECT COALESCE(%s, '') FROM %s WHERE id = ?`, column, table), id).Scan(&v).Error
	return strings.TrimSpace(v), err
}

// docPayloadUsage: master hasil transform Maximo dipakai bila nilainya muncul di field payload dokumen yang relevan.
func docPayloadUsage(master, table, column, fieldPattern string, id uint) error {
	if config.DB == nil {
		return nil
	}
	val, err := lookupValue(table, column, id)
	if err != nil || val == "" {
		return err
	}
	re := jsonValueRe(fieldPattern, val)
	return usage(master, val, "dokumen integrasi", `
		SELECT COUNT(*) AS n, COALESCE(MIN(doc_type || ' ' || document_no), '') AS example FROM documents
		WHERE raw_payload::text ~* ? OR sap_payload::text ~* ?`, re, re)
}

func CheckUOMUsage(id uint) error {
	return docPayloadUsage("UoM", "uom_mappings", "maximo_uom", `[a-z_]*unit[a-z_]*`, id)
}

func CheckMaterialConfigUsage(id uint) error {
	return docPayloadUsage("Material config", "material_config_mappings", "maximo_value",
		`[a-z_]*(itemgroup|itemtype|stocktype|productgroup|producttype)[a-z_]*`, id)
}

func CheckReconAccountUsage(id uint) error {
	return docPayloadUsage("Vendor group", "recon_account_mappings", "vendor_group", `[a-z_]*vendorgroup[a-z_]*`, id)
}

func CheckBPGroupUsage(id uint) error {
	return docPayloadUsage("Vendor group", "bp_group_mappings", "vendor_group", `[a-z_]*vendorgroup[a-z_]*`, id)
}

func CheckMaterialGLUsage(id uint) error {
	return docPayloadUsage("CTG item", "material_gl_mappings", "ctg_item", `[a-z_]*ctg[a-z_]*`, id)
}

// CheckVendorUsage: vendor karyawan dipakai di data reimbursement (employee_id) atau payload dokumen.
func CheckVendorUsage(code string) error {
	code = strings.TrimSpace(code)
	clean := strings.TrimPrefix(code, "VND-")
	re := jsonValueRe(`[A-Za-z_]+`, code)
	return usage("Vendor", code, "data reimbursement / dokumen integrasi", `
		SELECT (SELECT COUNT(*) FROM reimbursement_requests WHERE employee_id IN (?, ?))
		     + (SELECT COUNT(*) FROM documents WHERE sap_payload::text ~* ? OR raw_payload::text ~* ?) AS n,
		       COALESCE((SELECT MIN('reimbursement ' || transaction_id) FROM reimbursement_requests WHERE employee_id IN (?, ?)),
		                (SELECT MIN(doc_type || ' ' || document_no) FROM documents WHERE sap_payload::text ~* ? OR raw_payload::text ~* ?), '') AS example`,
		code, clean, re, re, code, clean, re, re)
}

// CheckSAPEndpointUsage: endpoint dipakai bila dipanggil kode Engine, dipetakan di Table-to-API Mapping, atau sudah ada dokumennya.
func CheckSAPEndpointUsage(code string) error {
	code = strings.ToUpper(strings.TrimSpace(code))
	if builtinSAPServices[code] {
		return &MasterInUseError{Master: "Layanan SAP", Key: code, Where: "modul integrasi bawaan Engine", Count: 1, Example: "dipanggil langsung oleh Engine"}
	}
	return usage("Layanan SAP", code, "mapping / dokumen", `
		SELECT (SELECT COUNT(*) FROM table_api_mappings WHERE deleted_at IS NULL AND UPPER(target_service_code) = ?)
		     + (SELECT COUNT(*) FROM documents WHERE UPPER(doc_type) = ?) AS n,
		       COALESCE((SELECT MIN('mapping ' || source_table) FROM table_api_mappings WHERE deleted_at IS NULL AND UPPER(target_service_code) = ?),
		                (SELECT MIN(doc_type || ' ' || document_no) FROM documents WHERE UPPER(doc_type) = ?), '') AS example`,
		code, code, code, code)
}

// CheckTableAPIMappingUsage: mapping dipakai bila sudah ada dokumen/staging dari tabel sumbernya.
func CheckTableAPIMappingUsage(id uint) error {
	if config.DB == nil {
		return nil
	}
	src, err := lookupValue("table_api_mappings", "source_table", id)
	if err != nil || src == "" {
		return err
	}
	src = strings.ToUpper(src)
	return usage("Mapping tabel", src, "dokumen", `
		SELECT (SELECT COUNT(*) FROM documents WHERE UPPER(doc_type) = ?)
		     + (SELECT COUNT(*) FROM staging_documents WHERE UPPER(doc_type) = ?) AS n,
		       COALESCE((SELECT MIN(doc_type || ' ' || document_no) FROM documents WHERE UPPER(doc_type) = ?),
		                (SELECT MIN(doc_type || ' ' || document_no) FROM staging_documents WHERE UPPER(doc_type) = ?), '') AS example`,
		src, src, src, src)
}

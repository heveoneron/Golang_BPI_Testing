package controller

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"golang-bpi-testing/internal/service"

	"github.com/gin-gonic/gin"
)

// panelUser: nama user Panel yang diteruskan proxy Panel (header X-Panel-User).
func panelUser(ctx *gin.Context) string {
	if u := strings.TrimSpace(ctx.GetHeader("X-Panel-User")); u != "" {
		return u
	}
	return "api"
}

func respondEnhancementError(ctx *gin.Context, err error) {
	var ve *service.ValidationError
	if errors.As(err, &ve) {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": strings.Join(ve.Messages, "; "), "errors": ve.Messages})
		return
	}
	ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": err.Error()})
}

// PreviewTransform godoc
// @Summary      Preview mapping staging -> SAP OData (inline edit Tab 1 Panel)
// @Description  Menjalankan ulang mapping engine untuk raw payload hasil edit tanpa menyimpan dan tanpa lock budget.
// @Tags         Documents
// @Accept       json
// @Produce      json
// @Param        body  body  object  true  "{doc_type, raw_payload}"
// @Router       /documents/transform-preview [post]
func (c *WebController) PreviewTransform(ctx *gin.Context) {
	if c.SyncSvc == nil {
		ctx.JSON(http.StatusServiceUnavailable, gin.H{"status": "error", "message": "Sync service is not initialized"})
		return
	}
	var req struct {
		DocType    string          `json:"doc_type"`
		RawPayload json.RawMessage `json:"raw_payload"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil || strings.TrimSpace(req.DocType) == "" || len(req.RawPayload) == 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "doc_type and raw_payload (JSON object) are required"})
		return
	}
	out, err := c.SyncSvc.PreviewTransform(ctx.Request.Context(), req.DocType, req.RawPayload)
	if err != nil {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": err.Error()})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "sap_payload": json.RawMessage(out)})
}

// POOutstandingTemplate godoc
// @Summary      Download template CSV PO Outstanding
// @Tags         PO Outstanding
// @Produce      text/csv
// @Router       /po-outstanding/template [get]
func (c *WebController) POOutstandingTemplate(ctx *gin.Context) {
	sample := []string{"IDR", "2026-01-08", "20", "2026-02-08", "2025-12-15", "4500010135", "BTNG", "VND-2721", "16011", "Data Communication Subscription Jan-Mar 2026", "92-00016", "3", "MONTH", "1", "11PPN", "3410000"}
	body := "\xEF\xBB\xBF" + strings.Join(service.POOutstandingTemplateHeaders, ";") + "\r\n" + strings.Join(sample, ";") + "\r\n"
	ctx.Header("Content-Disposition", `attachment; filename="Template_PO_Outstanding.csv"`)
	ctx.Data(http.StatusOK, "text/csv; charset=utf-8", []byte(body))
}

// UploadPOOutstanding godoc
// @Summary      Upload template PO Outstanding < 2025 (.xlsx / .csv) ke staging
// @Tags         PO Outstanding
// @Accept       multipart/form-data
// @Produce      json
// @Param        file           formData  file    true  "Template PO Outstanding and AX (.xlsx / .csv)"
// @Param        source_system  formData  string  true  "MAXIMO / AX"
// @Router       /po-outstanding/upload [post]
func (c *WebController) UploadPOOutstanding(ctx *gin.Context) {
	fh, err := ctx.FormFile("file")
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "a file is required"})
		return
	}
	if fh.Size > 20<<20 {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "file size limit is 20 MB"})
		return
	}
	f, err := fh.Open()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": err.Error()})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 20<<20))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": err.Error()})
		return
	}
	res, err := c.SyncSvc.UploadPOOutstanding(ctx.Request.Context(), fh.Filename, data, ctx.PostForm("source_system"), panelUser(ctx))
	if err != nil {
		respondEnhancementError(ctx, err)
		return
	}
	if len(res.Errors) > 0 {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": "file rejected; fix the rows with errors and upload again", "data": res})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "upload saved", "data": res})
}

// ListPOOutstanding godoc
// @Summary      Daftar staging PO Outstanding < 2025
// @Tags         PO Outstanding
// @Produce      json
// @Param        status  query  string  false  "PENDING / PROCESSING / SYNCED / FAILED"
// @Param        q       query  string  false  "Cari ponum / vendor / itemnum"
// @Router       /po-outstanding [get]
func (c *WebController) ListPOOutstanding(ctx *gin.Context) {
	items, err := c.PGRepo.ListPOOutstanding(ctx.Request.Context(), ctx.Query("status"), ctx.Query("q"), 5000)
	if err != nil {
		respondEnhancementError(ctx, err)
		return
	}
	stats, _ := c.PGRepo.POOutstandingStats(ctx.Request.Context())
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items, "stats": stats})
}

// SyncPOOutstanding godoc
// @Summary      Kirim PO Outstanding < 2025 ke SAP (Sync Selected / Sync All Pending)
// @Tags         PO Outstanding
// @Accept       json
// @Produce      json
// @Param        body  body  object  true  "{ids: [id baris], all_pending: bool}"
// @Router       /po-outstanding/sync [post]
func (c *WebController) SyncPOOutstanding(ctx *gin.Context) {
	var req struct {
		IDs        []int64 `json:"ids"`
		AllPending bool    `json:"all_pending"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "invalid format"})
		return
	}
	res, err := c.SyncSvc.SyncPOOutstanding(ctx.Request.Context(), req.IDs, req.AllPending)
	if err != nil {
		respondEnhancementError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": res})
}

// DeletePOOutstanding menghapus baris PO Outstanding yang belum terkirim & tidak sedang diproses.
func (c *WebController) DeletePOOutstanding(ctx *gin.Context) {
	var ids []int64
	if idStr := strings.TrimSpace(ctx.Param("id")); idStr != "" {
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || id <= 0 {
			ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "invalid id"})
			return
		}
		ids = []int64{id}
	} else {
		var req struct {
			IDs []int64 `json:"ids"`
		}
		if err := ctx.ShouldBindJSON(&req); err != nil || len(req.IDs) == 0 {
			ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "select at least one row to delete"})
			return
		}
		ids = req.IDs
	}
	deleted, skipped, err := c.PGRepo.DeletePOOutstanding(ctx.Request.Context(), ids)
	if err != nil {
		respondEnhancementError(ctx, err)
		return
	}
	if deleted == 0 && skipped > 0 {
		ctx.JSON(http.StatusConflict, gin.H{"status": "error", "message": "selected row(s) are already SYNCED or PROCESSING and cannot be deleted"})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "deleted": deleted, "skipped": skipped})
}

// ===================== Upload PO Outstanding DP & Condition (DRG1) =====================

func (c *WebController) PODPConditionTemplate(ctx *gin.Context) {
	data, err := service.PODPConditionTemplateXLSX()
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": err.Error()})
		return
	}
	ctx.Header("Content-Disposition", `attachment; filename="Template_PO_DP_and_TAX.xlsx"`)
	ctx.Data(http.StatusOK, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", data)
}

func (c *WebController) UploadPODPCondition(ctx *gin.Context) {
	fh, err := ctx.FormFile("file")
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "a file is required"})
		return
	}
	if fh.Size > 20<<20 {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "file size limit is 20 MB"})
		return
	}
	f, err := fh.Open()
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": err.Error()})
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 20<<20))
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": err.Error()})
		return
	}
	res, err := c.SyncSvc.UploadPODPCondition(ctx.Request.Context(), fh.Filename, data, panelUser(ctx))
	if err != nil {
		respondEnhancementError(ctx, err)
		return
	}
	if len(res.Errors) > 0 {
		ctx.JSON(http.StatusUnprocessableEntity, gin.H{"status": "error", "message": "file rejected; fix the rows with errors and upload again", "data": res})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "upload saved", "data": res})
}

func (c *WebController) ListPODPCondition(ctx *gin.Context) {
	items, err := c.PGRepo.ListPODPCondition(ctx.Request.Context(), ctx.Query("status"), ctx.Query("q"), 5000)
	if err != nil {
		respondEnhancementError(ctx, err)
		return
	}
	stats, _ := c.PGRepo.PODPConditionStats(ctx.Request.Context())
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": items, "stats": stats})
}

func (c *WebController) SyncPODPCondition(ctx *gin.Context) {
	var req struct {
		IDs        []int64 `json:"ids"`
		AllPending bool    `json:"all_pending"`
	}
	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "invalid format"})
		return
	}
	res, err := c.SyncSvc.SyncPODPCondition(ctx.Request.Context(), req.IDs, req.AllPending)
	if err != nil {
		respondEnhancementError(ctx, err)
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": res})
}

// DeletePODPCondition menghapus baris Upload PO DP & DRG1 yang belum terkirim & tidak sedang diproses.
func (c *WebController) DeletePODPCondition(ctx *gin.Context) {
	var ids []int64
	if idStr := strings.TrimSpace(ctx.Param("id")); idStr != "" {
		id, err := strconv.ParseInt(idStr, 10, 64)
		if err != nil || id <= 0 {
			ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "invalid id"})
			return
		}
		ids = []int64{id}
	} else {
		var req struct {
			IDs []int64 `json:"ids"`
		}
		if err := ctx.ShouldBindJSON(&req); err != nil || len(req.IDs) == 0 {
			ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "select at least one row to delete"})
			return
		}
		ids = req.IDs
	}
	deleted, skipped, err := c.PGRepo.DeletePODPCondition(ctx.Request.Context(), ids)
	if err != nil {
		respondEnhancementError(ctx, err)
		return
	}
	if deleted == 0 && skipped > 0 {
		ctx.JSON(http.StatusConflict, gin.H{"status": "error", "message": "selected row(s) are already SYNCED or PROCESSING and cannot be deleted"})
		return
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "deleted": deleted, "skipped": skipped})
}


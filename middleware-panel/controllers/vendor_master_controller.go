package controllers

import (
	"io"
	"middleware-panel/models"
	"middleware-panel/services"
	"net/http"
	"strings"
	"time"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

type VendorMasterController struct {
	svc services.VendorMasterService
}

func NewVendorMasterController(svc services.VendorMasterService) *VendorMasterController {
	return &VendorMasterController{svc: svc}
}

func (c *VendorMasterController) ShowVendorMaster(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.Redirect(http.StatusFound, "/login")
		return
	}

	username := "Admin"
	if u := session.Get("username"); u != nil {
		username = u.(string)
	}

	vendors, err := c.svc.GetVendors()
	if err != nil {
		vendors = []models.VendorMaster{}
	}

	cipCount := 0
	nonCipCount := 0
	bankCount := 0
	activeCount := 0

	for _, v := range vendors {
		if v.IsActive {
			activeCount++
		}
		if strings.EqualFold(v.CIPFlag, "CIP") {
			cipCount++
		} else {
			nonCipCount++
		}
		if len(v.BankAccounts) > 0 {
			bankCount += len(v.BankAccounts)
		} else if strings.TrimSpace(v.BankAccount) != "" {
			bankCount++
		}
	}

	ctx.HTML(http.StatusOK, "vendor_master.html", gin.H{
		"Title":       "Vendor Master Data (Maximo & SAP S/4HANA)",
		"Username":    username,
		"Vendors":     vendors,
		"Total":       len(vendors),
		"ActiveCount": activeCount,
		"CIPCount":    cipCount,
		"NonCIPCount": nonCipCount,
		"BankCount":   bankCount,
		"ActiveMenu":  "vendor_master",
	})
}

func (c *VendorMasterController) HandleSave(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": "Unauthorized"})
		return
	}

	var req struct {
		VendorCode    string                     `json:"vendor_code" binding:"required"`
		CIPFlag       string                     `json:"cip_flag" binding:"required"`
		Email         string                     `json:"email"`
		BankKey       string                     `json:"bank_key"`
		BankAccount   string                     `json:"bank_account"`
		AccountHolder string                     `json:"account_holder"`
		Description   string                     `json:"description"`
		IsActive      bool                       `json:"is_active"`
		BankAccounts  []models.VendorBankAccount `json:"bank_accounts"`
	}

	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Invalid input: " + err.Error()})
		return
	}

	cip := strings.ToUpper(strings.TrimSpace(req.CIPFlag))
	if cip != "CIP" && cip != "NON_CIP" {
		cip = "NON_CIP"
	}

	bankKey := strings.TrimSpace(req.BankKey)
	bankAccount := strings.TrimSpace(req.BankAccount)
	accountHolder := strings.TrimSpace(req.AccountHolder)

	// Jika ada multiple bank accounts, ambil data default/pertama untuk kolom fallback
	if len(req.BankAccounts) > 0 {
		first := req.BankAccounts[0]
		for _, b := range req.BankAccounts {
			if b.IsDefault {
				first = b
				break
			}
		}
		if bankKey == "" {
			bankKey = first.BankName
			if bankKey == "" {
				bankKey = first.BankNumber
			}
		}
		if bankAccount == "" {
			bankAccount = first.BankAccount
		}
		if accountHolder == "" {
			accountHolder = first.BankAccountHolderName
		}
	}

	vm := models.VendorMaster{
		VendorCode:    strings.TrimSpace(req.VendorCode),
		CIPFlag:       cip,
		Email:         strings.TrimSpace(req.Email),
		BankKey:       bankKey,
		BankAccount:   bankAccount,
		AccountHolder: accountHolder,
		Description:   strings.TrimSpace(req.Description),
		IsActive:      req.IsActive,
		BankAccounts:  req.BankAccounts,
	}

	if err := c.svc.SaveVendor(&vm); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "Could not save vendor: " + err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Vendor saved", "data": vm})
}

func (c *VendorMasterController) HandleGetByCode(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": "Unauthorized"})
		return
	}

	code := ctx.Param("code")
	if strings.TrimSpace(code) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Vendor code is required"})
		return
	}

	vm, err := c.svc.GetVendorByCode(code)
	if err != nil {
		ctx.JSON(http.StatusNotFound, gin.H{"status": "error", "message": "Vendor not found: " + err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{"status": "success", "data": vm})
}

func (c *VendorMasterController) HandleDelete(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": "Unauthorized"})
		return
	}

	code := ctx.Param("code")
	if strings.TrimSpace(code) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Vendor code is required"})
		return
	}

	if err := c.svc.DeleteVendor(code); err != nil {
		ctx.JSON(deleteErrorStatus(err), gin.H{"status": "error", "message": "Could not delete: " + err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Vendor " + code + " deleted"})
}

func (c *VendorMasterController) HandleToggleActive(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": "Unauthorized"})
		return
	}

	code := ctx.Param("code")
	if strings.TrimSpace(code) == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Vendor code is required"})
		return
	}

	if err := c.svc.ToggleActive(code); err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "Could not update status: " + err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": "Vendor status updated"})
}

func (c *VendorMasterController) HandleSyncSAP(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": "Unauthorized"})
		return
	}

	targetURL := middlewareBaseURL() + "/finance/vendor-master/sync-sap"
	req, err := http.NewRequestWithContext(ctx.Request.Context(), http.MethodPost, targetURL, nil)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": "Could not create sync request: " + err.Error()})
		return
	}
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 60 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		ctx.JSON(http.StatusBadGateway, gin.H{"status": "error", "message": "Cannot reach the middleware engine: " + err.Error()})
		return
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	ctx.Data(resp.StatusCode, "application/json", body)
}

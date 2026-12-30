package routes

import (
	"net/http"

	"golang-bpi-testing/docs"
	"golang-bpi-testing/internal/controller"

	"github.com/gin-gonic/gin"
	swaggerFiles "github.com/swaggo/files"
	ginSwagger "github.com/swaggo/gin-swagger"
)

func SetupRouter(ctrl *controller.WebController) *gin.Engine {
	docs.SwaggerInfo.Host = ""

	r := gin.Default()

	// CORS Middleware agar bisa diakses dari browser/VPN laptop
	r.Use(func(c *gin.Context) {
		// ENGINE_CORS_ORIGINS membatasi origin browser; kosong = "*" (perilaku lama).
		origin := corsOrigin(c.GetHeader("Origin"))
		if origin != "" {
			c.Writer.Header().Set("Access-Control-Allow-Origin", origin)
		}
		if origin != "*" && origin != "" {
			c.Writer.Header().Set("Access-Control-Allow-Credentials", "true")
			c.Writer.Header().Add("Vary", "Origin")
		}
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, X-API-Key, accept, origin, Cache-Control, X-Requested-With")
		c.Writer.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS, GET, PUT, DELETE, PATCH")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(http.StatusNoContent)
			return
		}

		c.Next()
	})
	r.Use(apiKeyAuth())

	// Redirect root & /swagger path ke Swagger UI
	r.GET("/", func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, "/swagger/index.html")
	})
	r.GET("/swagger", func(c *gin.Context) {
		c.Redirect(http.StatusMovedPermanently, "/swagger/index.html")
	})

	// Swagger UI handler
	r.GET("/swagger/*any", ginSwagger.WrapHandler(swaggerFiles.Handler, ginSwagger.PersistAuthorization(true)))

	api := r.Group("/api/v1")
	{
		api.GET("/health", ctrl.HealthCheck)
		api.GET("/system/connections", ctrl.GetSystemConnections)
		api.GET("/system/logs", ctrl.GetSystemLogs)
		api.GET("/documents", ctrl.GetDocuments)
		api.GET("/integration-logs", ctrl.GetIntegrationLogs)
		api.POST("/ingest/po", ctrl.IngestManualPO)
		api.POST("/ingest/vendor", ctrl.IngestManualVendor)
		api.POST("/ingest/bp", ctrl.IngestManualVendor)
		api.POST("/ingest/item", ctrl.IngestManualItem)
		api.POST("/ingest/product", ctrl.IngestManualItem)
		api.POST("/trigger/push", ctrl.TriggerPush)
		api.POST("/trigger/pull", ctrl.TriggerPull)
		api.GET("/trigger/pull", ctrl.TriggerPull)
		api.GET("/sap/endpoints", ctrl.GetSAPEndpoints)
		api.POST("/sap/endpoints/test", ctrl.TestSAPEndpoint)
		api.POST("/sap/endpoints", ctrl.SaveSAPEndpoint)
		api.POST("/sap/execute-test", ctrl.ExecuteSAPTest)
		api.POST("/exchange-rate", ctrl.ReceiveExchangeRate)
		api.GET("/exchange-rates", ctrl.GetExchangeRates)
		api.GET("/uom-mappings", ctrl.GetUOMMappings)
		api.GET("/sap/material-document/:doc_no", ctrl.GetSAPMaterialDocumentDetail)
		// PRD enhancement: inline edit payload & migrasi PO Outstanding < 2025
		api.POST("/documents/transform-preview", ctrl.PreviewTransform)
		api.GET("/po-outstanding", ctrl.ListPOOutstanding)
		api.GET("/po-outstanding/template", ctrl.POOutstandingTemplate)
		api.POST("/po-outstanding/upload", ctrl.UploadPOOutstanding)
		api.POST("/po-outstanding/sync", ctrl.SyncPOOutstanding)
		api.POST("/po-outstanding/delete", ctrl.DeletePOOutstanding)
		api.DELETE("/po-outstanding/:id", ctrl.DeletePOOutstanding)
		api.GET("/po-dp-condition", ctrl.ListPODPCondition)
		api.GET("/po-dp-condition/template", ctrl.PODPConditionTemplate)
		api.POST("/po-dp-condition/upload", ctrl.UploadPODPCondition)
		api.POST("/po-dp-condition/sync", ctrl.SyncPODPCondition)
		api.POST("/po-dp-condition/delete", ctrl.DeletePODPCondition)
		api.DELETE("/po-dp-condition/:id", ctrl.DeletePODPCondition)
	}

	// Kompatibilitas dengan endpoint ShoeTown /admin/integration-logs
	admin := r.Group("/admin")
	{
		admin.GET("/integration-logs", ctrl.GetIntegrationLogs)
	}

	return r
}

// RegisterFinanceRoutes mendaftarkan endpoint RICEF 1-9 di bawah /api/v1/finance.
func RegisterFinanceRoutes(r *gin.Engine, fc *controller.FinanceController) {
	fin := r.Group("/api/v1/finance")
	{
		// RICEF 1
		fin.GET("/budget/masters", fc.ListBudgetMasters)
		fin.POST("/budget/masters", fc.SaveBudgetMaster)
		fin.POST("/budget/supplement", fc.SupplementBudget)
		fin.POST("/budget/transfer", fc.TransferBudget)
		fin.GET("/budget/locks", fc.ListBudgetLocks)
		fin.POST("/budget/locks/release", fc.ReleaseBudgetLock)
		// RICEF 2
		fin.GET("/journal-entries", fc.ListJournalEntries)
		fin.POST("/journal-entries", fc.CreateJournalEntry)
		fin.POST("/goods-issue-adjustment", fc.ProcessGoodsIssueOrAdjustment)
		fin.GET("/valuation-class-mappings", fc.ListValuationClassGLMappings)
		fin.POST("/valuation-class-mappings", fc.SaveValuationClassGLMapping)
		fin.POST("/inventory/sync", fc.SyncInventoryJournals)
		fin.GET("/sap-environment", fc.GetSAPEnvironment)
		fin.PUT("/sap-environment", fc.SetSAPEnvironment)
		// RICEF 3/4, 5, 9
		fin.GET("/gl-line-items", fc.ListGLLineItems)
		fin.GET("/gl-line-items/detail", fc.GetGLLineItemDetail)
		fin.GET("/payment-proposals", fc.ListPaymentProposals)
		fin.GET("/payment-proposals/bank-file", fc.DownloadBankFile)
		fin.GET("/payment-proposals/print-data", fc.GetPaymentJournalPrintData)
		fin.GET("/fixed-assets", fc.ListFixedAssets)
		fin.GET("/fixed-assets/detail", fc.GetFixedAssetDetail)
		fin.GET("/fixed-assets/template", fc.FixedAssetMasterTemplate)
		fin.POST("/fixed-assets/upload", fc.UploadFixedAssetMasters)
		fin.POST("/sync/:target", fc.TriggerSync)
		// RICEF 6
		fin.POST("/exchange-rates/queue", fc.QueueExchangeRates)
		fin.GET("/exchange-rates/documents", fc.ListExchangeRateDocuments)
		fin.POST("/exchange-rates/documents/:id/retry", fc.RetryExchangeRateDocument)
		fin.DELETE("/exchange-rates/documents/:id", fc.DeleteExchangeRateDocument)
		fin.GET("/exchange-rates/kmk-list", fc.ListExchangeRateKMKs)
		fin.GET("/exchange-rates/logs", fc.ListExchangeRateLogs)
		fin.GET("/gl-document-types", fc.ListGLDocumentTypes)
		fin.POST("/gl-document-types", fc.SaveGLDocumentType)
		fin.DELETE("/gl-document-types/:code", fc.DeleteGLDocumentType)
		fin.GET("/scheduler/modules", fc.ListModuleSchedules)
		fin.PUT("/scheduler/modules/:code", fc.UpdateModuleSchedule)
		fin.POST("/scheduler/modules/:code/run", fc.RunModuleNow)
		fin.GET("/exchange-rates/transactions", fc.ListExchangeRateTransactions)
		fin.GET("/exchange-rates/allowed-currencies", fc.ListAllowedCurrencies)
		fin.POST("/exchange-rates/allowed-currencies", fc.SaveAllowedCurrency)
		fin.DELETE("/exchange-rates/allowed-currencies/:code", fc.DeleteAllowedCurrency)
		fin.GET("/exchange-rates/batch-preview", fc.PreviewExchangeRateBatch)
		// RICEF 7
		fin.POST("/supplier-invoices/upload", fc.UploadSupplierInvoices)
		fin.GET("/supplier-invoices", fc.ListSupplierInvoices)
		fin.GET("/supplier-invoices/template", fc.SupplierInvoiceTemplate)
		fin.PUT("/supplier-invoices/:id", fc.UpdateSupplierInvoice)
		fin.POST("/supplier-invoices/:id/enqueue", fc.EnqueueSupplierInvoice)
		fin.POST("/supplier-invoices/:id/retry", fc.RetrySupplierInvoice)
		fin.DELETE("/supplier-invoices/:id", fc.DeleteSupplierInvoice)
		fin.DELETE("/supplier-invoices/batches/:id", fc.DeleteUploadBatch)
		fin.GET("/reimbursement-mappings", fc.ListReimbursementMappings)
		fin.POST("/reimbursement-mappings", fc.SaveReimbursementMapping)
		fin.PUT("/reimbursement-mappings/:id", fc.UpdateReimbursementMapping)
		fin.DELETE("/reimbursement-mappings/:id", fc.DeleteReimbursementMapping)
		fin.GET("/employee-vendors", fc.ListEmployeeVendors)
		fin.POST("/employee-vendors", fc.SaveEmployeeVendor)
		fin.POST("/employee-vendors/import", fc.ImportEmployeeVendors)
		fin.DELETE("/employee-vendors/:code", fc.DeleteEmployeeVendor)
		fin.POST("/vendor-master/sync-sap", fc.SyncVendorMaster)
		// SAP -> Maximo (dbo.mxinvoice)
		fin.POST("/maximo/export", fc.ExportToMaximo)
		fin.GET("/maximo/exports", fc.ListMaximoExports)
		// RICEF 8
		fin.GET("/assets/acquisitions", fc.ListAssetAcquisitions)
		fin.GET("/assets/acquisitions/export", fc.ExportAssetAcquisitions)
		fin.GET("/assets/acquisitions/template", fc.AssetAcquisitionTemplate)
		fin.POST("/assets/acquisitions/upload", fc.UploadAssetAcquisitions)
		fin.POST("/assets/acquisitions", fc.ParkAssetAcquisition)
		fin.GET("/assets/offsetting-accounts", fc.ListMasterOffsettingAccounts)
		fin.POST("/assets/offsetting-accounts", fc.CreateMasterOffsettingAccount)
		fin.PUT("/assets/offsetting-accounts/:account_no", fc.UpdateMasterOffsettingAccount)
		fin.DELETE("/assets/offsetting-accounts/:account_no", fc.DeleteMasterOffsettingAccount)
		fin.GET("/assets/acquisitions/:id", fc.GetAssetAcquisition)
		fin.PUT("/assets/acquisitions/:id", fc.EditAssetAcquisition)
		fin.POST("/assets/acquisitions/:id/print", fc.PrintAssetAcquisition)
		fin.POST("/assets/acquisitions/:id/approve", fc.ApproveAssetAcquisition)
		fin.POST("/assets/acquisitions/:id/reject", fc.RejectAssetAcquisition)
	}
}

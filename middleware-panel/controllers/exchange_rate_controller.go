package controllers

import (
	"io"
	"middleware-panel/models"
	"middleware-panel/services"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

type ExchangeRateController struct {
	svc services.ExchangeRateService
}

func NewExchangeRateController(svc services.ExchangeRateService) *ExchangeRateController {
	return &ExchangeRateController{svc: svc}
}

func (c *ExchangeRateController) ShowExchangeRates(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.Redirect(http.StatusFound, "/login")
		return
	}

	username := "Admin"
	if u := session.Get("username"); u != nil {
		username = u.(string)
	}

	search := ctx.Query("q")
	kmk := strings.TrimSpace(ctx.Query("kmk"))
	page := 1
	if p := ctx.Query("page"); p != "" {
		if val, err := strconv.Atoi(p); err == nil && val > 0 {
			page = val
		}
	}
	pageSize := 25
	if ps := ctx.Query("page_size"); ps != "" {
		if val, err := strconv.Atoi(ps); err == nil && (val == 10 || val == 25 || val == 50 || val == 100) {
			pageSize = val
		}
	}

	rates, totalCount, err := c.svc.GetRatesPaged(page, pageSize, search, kmk)
	if err != nil {
		rates = []models.ExchangeRate{}
	}

	totalPages := int((totalCount + int64(pageSize) - 1) / int64(pageSize))
	if totalPages < 1 {
		totalPages = 1
	}
	if page > totalPages {
		page = totalPages
		if rates, totalCount, err = c.svc.GetRatesPaged(page, pageSize, search, kmk); err != nil {
			rates = []models.ExchangeRate{}
		}
	}

	startItem, endItem := 0, 0
	if totalCount > 0 && len(rates) > 0 {
		startItem = (page-1)*pageSize + 1
		endItem = startItem + len(rates) - 1
	}

	prevPage := page - 1
	if prevPage < 1 {
		prevPage = 1
	}
	nextPage := page + 1
	if nextPage > totalPages {
		nextPage = totalPages
	}

	// Buat daftar nomor halaman (jendela maksimal 7 tombol)
	startP := page - 3
	if startP < 1 {
		startP = 1
	}
	endP := startP + 6
	if endP > totalPages {
		endP = totalPages
		startP = endP - 6
		if startP < 1 {
			startP = 1
		}
	}
	var pageNumbers []int
	for i := startP; i <= endP; i++ {
		pageNumbers = append(pageNumbers, i)
	}

	kmkList, _ := c.svc.GetKMKNumbers()
	summary, err := c.svc.GetSummary()
	if err != nil {
		summary = models.ExchangeRateSummary{}
	}

	ctx.HTML(http.StatusOK, "exchange_rates.html", gin.H{
		"Title":       "Master Data Exchange Rate (Kurs Pajak)",
		"Username":    username,
		"Rates":       rates,
		"Summary":     summary,
		"Search":      search,
		"SelectedKMK": kmk,
		"KMKList":     kmkList,
		"Page":        page,
		"PageSize":    pageSize,
		"PageSizes":   []int{10, 25, 50, 100},
		"TotalCount":  totalCount,
		"TotalPages":  totalPages,
		"StartItem":   startItem,
		"EndItem":     endItem,
		"PrevPage":    prevPage,
		"NextPage":    nextPage,
		"PageNumbers": pageNumbers,
		"ActiveMenu":  "exchange_rates",
	})
}

func (c *ExchangeRateController) HandleUploadJSON(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": "Unauthorized"})
		return
	}

	var rawBytes []byte
	var err error

	// Cek apakah payload dikirim via form field 'raw_json' atau body langsung
	rawJSONStr := ctx.PostForm("raw_json")
	if strings.TrimSpace(rawJSONStr) != "" {
		rawBytes = []byte(rawJSONStr)
	} else {
		rawBytes, err = io.ReadAll(ctx.Request.Body)
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Gagal membaca body request: " + err.Error()})
			return
		}
	}

	if len(rawBytes) == 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Payload JSON kosong"})
		return
	}

	count, err := c.svc.ProcessJSONPayload(rawBytes)
	if err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Gagal memproses payload kurs: " + err.Error()})
		return
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status":      "success",
		"message":     "Berhasil mengupload dan menyimpan " + strconv.Itoa(count) + " baris data Exchange Rate",
		"rates_count": count,
	})
}

func (c *ExchangeRateController) GetRatesAPI(ctx *gin.Context) {
	search := ctx.Query("q")
	kmk := strings.TrimSpace(ctx.Query("kmk"))
	page := 1
	if p := ctx.Query("page"); p != "" {
		if val, err := strconv.Atoi(p); err == nil && val > 0 {
			page = val
		}
	}
	pageSize := 25
	if ps := ctx.Query("page_size"); ps != "" {
		if val, err := strconv.Atoi(ps); err == nil && val > 0 {
			pageSize = val
		}
	} else if l := ctx.Query("limit"); l != "" {
		if val, err := strconv.Atoi(l); err == nil && val > 0 {
			pageSize = val
		}
	}

	rates, total, err := c.svc.GetRatesPaged(page, pageSize, search, kmk)
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": err.Error()})
		return
	}

	totalPages := int((total + int64(pageSize) - 1) / int64(pageSize))
	if totalPages < 1 {
		totalPages = 1
	}

	ctx.JSON(http.StatusOK, gin.H{
		"status":      "success",
		"total":       total,
		"page":        page,
		"page_size":   pageSize,
		"total_pages": totalPages,
		"data":        rates,
	})
}

package controllers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"middleware-panel/models"
	"middleware-panel/repository"
	"middleware-panel/services"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

type ExchangeRateController struct {
	svc services.ExchangeRateService
}

func NewExchangeRateController(svc services.ExchangeRateService) *ExchangeRateController {
	return &ExchangeRateController{svc: svc}
}

// exchangeRateFilterFromQuery membaca filter halaman Kurs dari query string.
func exchangeRateFilterFromQuery(ctx *gin.Context, allowAnySize bool) (repository.ExchangeRateFilter, string) {
	view := strings.ToLower(strings.TrimSpace(ctx.Query("view")))
	if view != "trans" {
		view = "log"
	}
	f := repository.ExchangeRateFilter{
		Page:     1,
		PageSize: 25,
		Search:   strings.TrimSpace(ctx.Query("q")),
		KMK:      strings.TrimSpace(ctx.Query("kmk")),
		Status:   strings.TrimSpace(ctx.Query("status")),
	}
	if v, err := strconv.Atoi(ctx.Query("page")); err == nil && v > 0 {
		f.Page = v
	}
	if v, err := strconv.Atoi(ctx.Query("page_size")); err == nil && (allowAnySize || v == 10 || v == 25 || v == 50 || v == 100) {
		f.PageSize = v
	}
	if v, err := strconv.ParseInt(ctx.Query("log_id"), 10, 64); err == nil && v > 0 {
		f.LogID = v
	}
	if v, err := strconv.ParseInt(ctx.Query("header_id"), 10, 64); err == nil && v > 0 {
		f.HeaderID = v
	}
	return f, view
}

func (c *ExchangeRateController) loadPage(f repository.ExchangeRateFilter, view string) (interface{}, int64) {
	if view == "trans" {
		list, total, err := c.svc.GetTransactionsPaged(f)
		if err != nil || list == nil {
			list = []models.ExchangeRateTransaction{}
		}
		return list, total
	}
	list, total, err := c.svc.GetLogsPaged(f)
	if err != nil || list == nil {
		list = []models.ExchangeRateLog{}
	}
	return list, total
}

func sliceLen(v interface{}) int {
	switch x := v.(type) {
	case []models.ExchangeRateLog:
		return len(x)
	case []models.ExchangeRateTransaction:
		return len(x)
	}
	return 0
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

	f, view := exchangeRateFilterFromQuery(ctx, false)
	if view == "trans" {
		f.Status = ""
	}
	rows, totalCount := c.loadPage(f, view)

	totalPages := int((totalCount + int64(f.PageSize) - 1) / int64(f.PageSize))
	if totalPages < 1 {
		totalPages = 1
	}
	if f.Page > totalPages {
		f.Page = totalPages
		rows, totalCount = c.loadPage(f, view)
	}
	n := sliceLen(rows)
	startItem, endItem := 0, 0
	if totalCount > 0 && n > 0 {
		startItem = (f.Page-1)*f.PageSize + 1
		endItem = startItem + n - 1
	}
	prevPage, nextPage := f.Page-1, f.Page+1
	if prevPage < 1 {
		prevPage = 1
	}
	if nextPage > totalPages {
		nextPage = totalPages
	}
	startP := f.Page - 3
	if startP < 1 {
		startP = 1
	}
	endP := startP + 6
	if endP > totalPages {
		endP = totalPages
		if startP = endP - 6; startP < 1 {
			startP = 1
		}
	}
	var pageNumbers []int
	for i := startP; i <= endP; i++ {
		pageNumbers = append(pageNumbers, i)
	}

	// Query string filter (tanpa page) untuk link pagination & tab.
	qs := url.Values{}
	qs.Set("view", view)
	qs.Set("page_size", strconv.Itoa(f.PageSize))
	for k, v := range map[string]string{"q": f.Search, "kmk": f.KMK, "status": f.Status} {
		if v != "" {
			qs.Set(k, v)
		}
	}
	if f.LogID > 0 {
		qs.Set("log_id", strconv.FormatInt(f.LogID, 10))
	}
	if f.HeaderID > 0 {
		qs.Set("header_id", strconv.FormatInt(f.HeaderID, 10))
	}

	kmkList, _ := c.svc.GetKMKNumbers()
	summary, err := c.svc.GetSummary()
	if err != nil {
		summary = models.ExchangeRateSummary{LatestKMK: "-"}
	}

	data := gin.H{
		"Title":          "Master Data Exchange Rate (Kurs Pajak)",
		"Username":       username,
		"View":           view,
		"Summary":        summary,
		"Search":         f.Search,
		"SelectedKMK":    f.KMK,
		"SelectedStatus": strings.ToUpper(f.Status),
		"LogID":          f.LogID,
		"HeaderID":       f.HeaderID,
		"KMKList":        kmkList,
		"Statuses":       []string{"RECEIVED", "QUEUED", "SENT", "FAILED", "SKIPPED", "SUPERSEDED", "DUPLICATE"},
		"Page":           f.Page,
		"PageSize":       f.PageSize,
		"PageSizes":      []int{10, 25, 50, 100},
		"TotalCount":     totalCount,
		"TotalPages":     totalPages,
		"StartItem":      startItem,
		"EndItem":        endItem,
		"PrevPage":       prevPage,
		"NextPage":       nextPage,
		"PageNumbers":    pageNumbers,
		"FilterQS":       template.URL(qs.Encode()),
		"ActiveMenu":     "exchange_rates",
	}
	if view == "trans" {
		data["Transactions"] = rows
	} else {
		data["Logs"] = rows
	}
	ctx.HTML(http.StatusOK, "exchange_rates.html", data)
}

// HandleUploadJSON meneruskan payload kurs ke webhook Engine (POST /exchange-rate) dengan received_via=PANEL
// sehingga upload dari Panel mengikuti alur yang sama dengan webhook: log → antrean SAP → transaksi.
func (c *ExchangeRateController) HandleUploadJSON(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": "Unauthorized"})
		return
	}

	var rawBytes []byte
	if rawJSONStr := ctx.PostForm("raw_json"); strings.TrimSpace(rawJSONStr) != "" {
		rawBytes = []byte(rawJSONStr)
	} else {
		var err error
		rawBytes, err = io.ReadAll(io.LimitReader(ctx.Request.Body, 5<<20))
		if err != nil {
			ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Gagal membaca body request: " + err.Error()})
			return
		}
	}
	if len(bytes.TrimSpace(rawBytes)) == 0 {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Payload JSON kosong"})
		return
	}
	if !json.Valid(rawBytes) {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Format JSON tidak valid"})
		return
	}

	q := url.Values{}
	q.Set("received_via", "PANEL")
	q.Set("received_by", sessionUsername(ctx))
	target := fmt.Sprintf("%s/exchange-rate?%s", middlewareBaseURL(), q.Encode())
	req, err := http.NewRequestWithContext(ctx.Request.Context(), http.MethodPost, target, bytes.NewReader(rawBytes))
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": err.Error()})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 60 * time.Second}).Do(req)
	if err != nil {
		ctx.JSON(http.StatusBadGateway, gin.H{"status": "error", "message": "Middleware Engine tidak dapat dihubungi: " + err.Error()})
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))

	var engine map[string]interface{}
	_ = json.Unmarshal(body, &engine)
	if resp.StatusCode >= 300 {
		msg := fmt.Sprintf("Engine menolak payload (HTTP %d)", resp.StatusCode)
		if e, ok := engine["error"].(string); ok && e != "" {
			msg = e
		}
		if details, ok := engine["details"].([]interface{}); ok && len(details) > 0 {
			parts := make([]string, 0, len(details))
			for _, d := range details {
				parts = append(parts, fmt.Sprint(d))
			}
			msg += ": " + strings.Join(parts, "; ")
		}
		ctx.JSON(resp.StatusCode, gin.H{"status": "error", "message": msg, "engine": engine})
		return
	}
	msg, _ := engine["message"].(string)
	if qe, ok := engine["queue_error"].(string); ok && qe != "" {
		msg += " — antre ke SAP gagal: " + qe
	}
	ctx.JSON(http.StatusOK, gin.H{"status": "success", "message": msg, "engine": engine})
}

// GetRatesAPI mengembalikan log (view=log, default) atau transaksi SAP (view=trans) dalam JSON.
func (c *ExchangeRateController) GetRatesAPI(ctx *gin.Context) {
	f, view := exchangeRateFilterFromQuery(ctx, true)
	if l, err := strconv.Atoi(ctx.Query("limit")); err == nil && l > 0 && ctx.Query("page_size") == "" {
		f.PageSize = l
	}
	var (
		data  interface{}
		total int64
		err   error
	)
	if view == "trans" {
		data, total, err = c.svc.GetTransactionsPaged(f)
	} else {
		data, total, err = c.svc.GetLogsPaged(f)
	}
	if err != nil {
		ctx.JSON(http.StatusInternalServerError, gin.H{"status": "error", "message": err.Error()})
		return
	}
	totalPages := int((total + int64(f.PageSize) - 1) / int64(f.PageSize))
	if totalPages < 1 {
		totalPages = 1
	}
	ctx.JSON(http.StatusOK, gin.H{
		"status":      "success",
		"view":        view,
		"total":       total,
		"page":        f.Page,
		"page_size":   f.PageSize,
		"total_pages": totalPages,
		"data":        data,
	})
}

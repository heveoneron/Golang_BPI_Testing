package routes

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/render"
)

func TestEnvHTMLRender_InjectsEnvAndDBMetadata(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tmpl := template.Must(template.New("").Funcs(template.FuncMap{
		"add": func(a, b int) int { return a + b },
	}).ParseGlob("../templates/*"))

	renderer := &envHTMLRender{
		base:           render.HTMLProduction{Template: tmpl},
		sapBaseURLFunc: func() string { return "https://live-sap.example.com" },
	}

	r := gin.New()
	r.HTMLRender = renderer
	r.GET("/login-test", func(c *gin.Context) {
		c.HTML(http.StatusOK, "login.html", nil)
	})
	r.GET("/sidebar-test", func(c *gin.Context) {
		c.HTML(http.StatusOK, "dashboard.html", gin.H{
			"Username": "tester",
		})
	})

	t.Setenv("APP_ENV", "live")
	t.Setenv("DB_NAME", "bpi_middleware_live")
	t.Setenv("MIDDLEWARE_API_URL", "http://middleware:8086/api/v1")

	req := httptest.NewRequest(http.MethodGet, "/login-test", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("login-test status = %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "LIVE PRODUCTION") || !strings.Contains(body, "bpi_middleware_live") {
		t.Fatalf("expected LIVE PRODUCTION and bpi_middleware_live in login.html output")
	}

	req2 := httptest.NewRequest(http.MethodGet, "/sidebar-test", nil)
	w2 := httptest.NewRecorder()
	r.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK {
		t.Fatalf("sidebar-test status = %d", w2.Code)
	}
	body2 := w2.Body.String()
	if !strings.Contains(body2, "LIVE PRODUCTION") || !strings.Contains(body2, "bpi_middleware_live") || !strings.Contains(body2, "https://live-sap.example.com") {
		t.Fatalf("expected LIVE PRODUCTION, bpi_middleware_live, and SAPBaseURL in dashboard.html sidebar output")
	}
	if !strings.Contains(body2, `data-engine-port="8086"`) {
		t.Fatalf("expected Swagger sidebar link to target live port 8086, got output without data-engine-port=\"8086\"")
	}

	t.Setenv("APP_ENV", "dev")
	t.Setenv("DB_NAME", "bpi_middleware_db")
	t.Setenv("MIDDLEWARE_API_URL", "http://localhost:8085/api/v1")
	req3 := httptest.NewRequest(http.MethodGet, "/sidebar-test", nil)
	w3 := httptest.NewRecorder()
	r.ServeHTTP(w3, req3)
	if w3.Code != http.StatusOK {
		t.Fatalf("sidebar-test dev status = %d", w3.Code)
	}
	body3 := w3.Body.String()
	if !strings.Contains(body3, "DEV / UAT") || !strings.Contains(body3, "bpi_middleware_db") || !strings.Contains(body3, `data-engine-port="8085"`) {
		t.Fatalf("expected DEV / UAT, bpi_middleware_db, and data-engine-port=\"8085\" in dev sidebar output")
	}
}

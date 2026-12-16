package controllers

import (
	"middleware-panel/services"
	"net/http"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

type AuthController struct {
	service services.AuthService
}

func NewAuthController(s services.AuthService) *AuthController {
	return &AuthController{service: s}
}

func (c *AuthController) ShowLogin(ctx *gin.Context) {
	ctx.HTML(http.StatusOK, "login.html", nil)
}

func (c *AuthController) ProcessLogin(ctx *gin.Context) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}

	if err := ctx.ShouldBindJSON(&req); err != nil {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Invalid request."})
		return
	}

	if req.Username == "" || req.Password == "" {
		ctx.JSON(http.StatusBadRequest, gin.H{"status": "error", "message": "Username and password are required."})
		return
	}

	apiResp, err := c.service.Authenticate(req.Username, req.Password)
	if err != nil {
		ctx.JSON(http.StatusUnauthorized, gin.H{"status": "error", "message": err.Error()})
		return
	}

	sessionUsername := req.Username
	if apiResp.Username != "" {
		sessionUsername = apiResp.Username
	}

	session := sessions.Default(ctx)
	session.Set("user_id", sessionUsername)
	session.Set("username", sessionUsername)
	session.Set("token", apiResp.Token)
	session.Set("role", apiResp.Role)
	session.Set("allowed_menus", apiResp.AllowedMenus)
	session.Save()

	ctx.JSON(http.StatusOK, gin.H{
		"status":        "success",
		"message":       "Login successful. Preparing your workspace...",
		"username":      sessionUsername,
		"role":          apiResp.Role,
		"allowed_menus": apiResp.AllowedMenus,
	})
}

func (c *AuthController) ProcessLogout(ctx *gin.Context) {
	session := sessions.Default(ctx)
	session.Clear()
	session.Save()
	ctx.Redirect(http.StatusFound, "/login")
}

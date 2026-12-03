package controllers

import (
	"net/http"

	"github.com/gin-contrib/sessions"
	"github.com/gin-gonic/gin"
)

// SchedulerController menampilkan halaman Scheduler. Semua jadwal integrasi (termasuk tarik antrean Maximo)
// diatur per modul lewat /api/scheduler/modules yang diteruskan ke Engine.
type SchedulerController struct{}

func NewSchedulerController() *SchedulerController {
	return &SchedulerController{}
}

func (c *SchedulerController) ShowSchedulerConfig(ctx *gin.Context) {
	session := sessions.Default(ctx)
	if session.Get("user_id") == nil {
		ctx.Redirect(http.StatusFound, "/login")
		return
	}
	ctx.HTML(http.StatusOK, "scheduler_config.html", gin.H{
		"Username":   session.Get("username"),
		"ActiveMenu": "scheduler",
	})
}

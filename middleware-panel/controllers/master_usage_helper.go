package controllers

import (
	"errors"
	"net/http"

	"middleware-panel/services"
)

// deleteErrorStatus: 409 bila master sudah dipakai (tidak boleh dihapus), selain itu 500.
func deleteErrorStatus(err error) int {
	if errors.Is(err, services.ErrMasterInUse) {
		return http.StatusConflict
	}
	return http.StatusInternalServerError
}

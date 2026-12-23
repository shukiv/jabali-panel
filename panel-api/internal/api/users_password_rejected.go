package api

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"git.jabali-panel.com/shukivaknin/jabali2/panel-api/internal/userops"
)

// passwordRejected answers a password refused for its characters or length.
func passwordRejected(c *gin.Context, err error) {
	if errors.Is(err, userops.ErrPasswordInvalid) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_password", "detail": err.Error()})
		return
	}
	passwordTooLong(c)
}

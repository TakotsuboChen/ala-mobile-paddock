package common

import (
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

// DecodeJSON unmarshals an HTTP request body strictly into dst.
func DecodeJSON(body io.Reader, dst any) error {
	dec := json.NewDecoder(body)
	return dec.Decode(dst)
}

// MobileError writes a mobile-compatible /v1/* error JSON payload: {"error": "..."}.
func MobileError(c *gin.Context, status int, msg string) {
	c.JSON(status, gin.H{"error": msg})
}

// ApiSuccess writes a NewAPI-style response envelope: {"success": true, "message": "", "data": data}.
func ApiSuccess(c *gin.Context, data any) {
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": "",
		"data":    data,
	})
}

// ApiSuccessMessage writes a NewAPI-style response envelope with message and optional data.
func ApiSuccessMessage(c *gin.Context, message string, data any) {
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"message": message,
		"data":    data,
	})
}

// ApiError writes a NewAPI-style failure response with HTTP status and {success: false, message}.
func ApiError(c *gin.Context, status int, msg string) {
	c.JSON(status, gin.H{
		"success": false,
		"message": msg,
	})
}

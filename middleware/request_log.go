package middleware

import (
	"time"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/gin-gonic/gin"
)

// RequestLogger logs HTTP requests concisely into common.RuntimeLogs without noisy polling spam.
func RequestLogger() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		c.Next()
		path := c.Request.URL.Path
		if path == "/api/paddock/logs/runtime" || path == "/v1/health" {
			return
		}
		latency := time.Since(start)
		status := c.Writer.Status()
		msg := "%s %s -> %d (%s)"
		if status >= 500 {
			common.SysError("http", msg, c.Request.Method, path, status, common.FormatDurationMs(latency))
		} else if status >= 400 {
			common.SysWarn("http", msg, c.Request.Method, path, status, common.FormatDurationMs(latency))
		} else {
			common.SysInfo("http", msg, c.Request.Method, path, status, common.FormatDurationMs(latency))
		}
	}
}

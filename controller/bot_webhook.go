package controller

import (
	"io"
	"net/http"

	"github.com/TakotsuboChen/ala-mobile-paddock/common"
	"github.com/TakotsuboChen/ala-mobile-paddock/model"
	"github.com/TakotsuboChen/ala-mobile-paddock/service"
	"github.com/gin-gonic/gin"
	"github.com/jackc/pgx/v5/pgxpool"
)

// BotPing handles GET /qq/ and GET /tg/.
func BotPing() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	}
}

// QQWebhook handles POST /qq/webhook with Ed25519 signature verification and op=13/op=0 dispatch.
func QQWebhook(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 2*1024*1024))
		if err != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		secret, _ := model.GetConfig(c.Request.Context(), pool, "bot_app_secret")
		if secret != "" {
			ts := c.GetHeader("X-Signature-Timestamp")
			sig := c.GetHeader("X-Signature-Ed25519")
			if !service.VerifyQQSignature(secret, ts, sig, body) {
				common.SysWarn("qq_bot", "invalid Ed25519 webhook signature from %s", c.ClientIP())
				c.Status(http.StatusUnauthorized)
				return
			}
		}
		status, payload := service.HandleQQWebhookPayload(c.Request.Context(), pool, body)
		c.JSON(status, payload)
	}
}

// TelegramWebhook handles POST /tg/webhook with X-Telegram-Bot-Api-Secret-Token verification.
func TelegramWebhook(pool *pgxpool.Pool) gin.HandlerFunc {
	return func(c *gin.Context) {
		secret, _ := model.GetConfig(c.Request.Context(), pool, "tg_webhook_secret")
		if secret != "" {
			got := c.GetHeader("X-Telegram-Bot-Api-Secret-Token")
			if !common.ConstantTimeEqual(got, secret) {
				c.Status(http.StatusUnauthorized)
				return
			}
		}
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 2*1024*1024))
		if err != nil {
			c.Status(http.StatusBadRequest)
			return
		}
		service.HandleTelegramWebhookPayload(pool, body)
		c.Status(http.StatusOK)
	}
}

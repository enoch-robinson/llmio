package middleware

import (
	"log/slog"
	"time"

	"github.com/gin-gonic/gin"
)

// Never format request dumps or raw URIs for privacy or protected endpoints.
func AccessLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		defer func() {
			if recover() != nil {
				c.AbortWithStatus(500)
			}
			slog.Info("http", "method", c.Request.Method, "route", c.FullPath(), "status", c.Writer.Status(), "elapsed", time.Since(start))
		}()
		c.Next()
	}
}

package middleware

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// Log route templates only: raw URIs and request dumps can contain credentials.
func AccessLog() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		defer func() {
			v := recover()
			if v != nil && v != http.ErrAbortHandler {
				c.AbortWithStatus(500)
			}
			slog.Info("http", "method", c.Request.Method, "route", c.FullPath(), "status", c.Writer.Status(), "elapsed", time.Since(start), "aborted", v == http.ErrAbortHandler)
			if v == http.ErrAbortHandler {
				// 交给 net/http 关闭连接或重置 HTTP/2 流，不能把断流写成正常 EOF。
				panic(v)
			}
		}()
		c.Next()
	}
}

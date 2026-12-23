package main

import (
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRouterRegistersOpenCodeModelsRoute(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range newRouter("admin-token").Routes() {
		if route.Method == "GET" && route.Path == "/api/models/opencode/:id" {
			return
		}
	}
	t.Fatal("GET /api/models/opencode/:id is not registered")
}

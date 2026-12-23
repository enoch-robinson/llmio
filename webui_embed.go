//go:build !devui

package main

import (
	"embed"
	"io/fs"
	"net/http"

	"github.com/gin-gonic/gin"
)

const listenHost = ""

// Require both the entry and built assets. A missing production build must
// fail compilation rather than silently produce an API-only release.
//
//go:embed webui/dist/assets
var distFiles embed.FS

//go:embed webui/dist/index.html
var indexHTML []byte

func mountAssets(r *gin.Engine) {
	assets, err := fs.Sub(distFiles, "webui/dist/assets")
	if err != nil {
		panic(err)
	}
	r.StaticFS("/assets", http.FS(assets))
}

//go:build devui

package main

import "github.com/gin-gonic/gin"

// Vite owns the frontend during development. Never expose an unconfigured
// development API on the LAN.
const listenHost = "127.0.0.1"

var indexHTML = []byte(`<!doctype html><title>LLMIO</title><a href="http://127.0.0.1:5173/">Open LLMIO in Vite</a>`)

func mountAssets(*gin.Engine) {}

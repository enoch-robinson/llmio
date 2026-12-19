//go:build linux && privacysoak

package handler

import (
	"testing"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
)

func soakAuditLost() uint64 { return service.AuditLost() }

// The baseline build of the soak test replaces only this setup hook.
func configureSoak(t *testing.T, mode string) {
	t.Helper()
	cfg := privacy.Default()
	cfg.Policies[0].Personal = true
	cfg.Policies[0].Mode = mode
	if _, err := service.PublishPrivacy(models.DB, cfg, 0, 0); err != nil {
		t.Fatal(err)
	}
}

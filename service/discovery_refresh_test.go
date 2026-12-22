package service

import (
	"context"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service/modelmeta"
)

type discoverySource struct {
	name  string
	fetch chan string
}

func (s discoverySource) Name() string { return s.name }
func (s discoverySource) Fetch(context.Context) (*modelmeta.Catalog, error) {
	s.fetch <- s.name
	return modelmeta.NewCatalog(s.name, time.Now(), nil, nil), nil
}

func TestWarmDiscoveryUsesConfiguredSources(t *testing.T) {
	db, err := models.OpenSQLite(t.TempDir()+"/catalog.db", false)
	if err != nil {
		t.Fatal(err)
	}
	prev := models.DB
	models.DB = db
	t.Cleanup(func() {
		models.DB = prev
		sqlDB, _ := db.DB()
		sqlDB.Close()
	})
	if err := db.AutoMigrate(&models.Config{}, &models.ModelWithProvider{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLMIO_DISCOVERY_AUTO", "true")
	ctx := t.Context()
	cfg := models.Config{Key: models.KeyModelAutofillPolicy}
	fetch := make(chan string, 4)
	manager := modelmeta.NewManager(discoverySource{modelmeta.SourceModelsDev, fetch}, discoverySource{modelmeta.SourceLiteLLM, fetch})
	for _, value := range []string{`{"enabled":false}`, `oops`, `null`, `{"enabled":true,"sources":["vercel"]}`} {
		cfg.Value = value
		if err := db.Save(&cfg).Error; err != nil {
			t.Fatal(err)
		}
		if discoveryPolicy(ctx).Enabled {
			t.Fatalf("expected no automatic downloads: %s", value)
		}
	}
	cfg.Value = `{"enabled":true,"sources":["litellm","huggingface"]}`
	if err := db.Save(&cfg).Error; err != nil {
		t.Fatal(err)
	}
	if p := discoveryPolicy(ctx); !p.Enabled || len(p.Sources) != 1 || p.Sources[0] != modelmeta.SourceLiteLLM {
		t.Fatal(p)
	}
	if err := db.Create(&models.ModelWithProvider{Status: new(true)}).Error; err != nil {
		t.Fatal(err)
	}
	warmDiscovery(ctx, manager)
	select {
	case src := <-fetch:
		if src != modelmeta.SourceLiteLLM {
			t.Fatal(src)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("enabled catalog was not warmed")
	}
}

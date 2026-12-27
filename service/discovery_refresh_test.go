package service

import (
	"context"
	"slices"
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
	requireNoError(t, err)
	prev := models.DB
	models.DB = db
	t.Cleanup(func() {
		models.DB = prev
		sqlDB, _ := db.DB()
		sqlDB.Close()
	})
	requireNoError(t, db.AutoMigrate(&models.Config{}, &models.ModelWithProvider{}))
	t.Setenv("LLMIO_DISCOVERY_AUTO", "true")
	ctx := t.Context()
	cfg := models.Config{Key: models.KeyModelAutofillPolicy}
	fetch := make(chan string, 4)
	manager := modelmeta.NewManager(discoverySource{modelmeta.SourceModelsDev, fetch}, discoverySource{modelmeta.SourceLiteLLM, fetch})
	checkPolicy := func(value string, want ...string) {
		t.Helper()
		cfg.Value = value
		requireNoError(t, db.Save(&cfg).Error)
		if p := discoveryPolicy(ctx); p.Enabled != (len(want) > 0) || !slices.Equal(p.Sources, want) {
			t.Fatalf("policy %s: %+v, want sources %v", value, p, want)
		}
	}
	for _, value := range []string{`{"enabled":false}`, `oops`, `null`, `{"enabled":true,"sources":["vercel"]}`} {
		checkPolicy(value)
	}
	checkPolicy(`{"enabled":true}`, modelmeta.SourceModelsDev, modelmeta.SourceLiteLLM)
	checkPolicy(`{"enabled":true,"sources":["vercel"," litellm ","models.dev"]}`, modelmeta.SourceLiteLLM, modelmeta.SourceModelsDev)
	checkPolicy(`{"enabled":true,"sources":["litellm","huggingface"]}`, modelmeta.SourceLiteLLM)
	requireNoError(t, db.Create(&models.ModelWithProvider{Status: new(true)}).Error)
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

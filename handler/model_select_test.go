package handler

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type modelSelectLog struct {
	logger.Interface
	queries []string
}

func (l *modelSelectLog) Trace(_ context.Context, _ time.Time, sql func() (string, int64), _ error) {
	query, _ := sql()
	l.queries = append(l.queries, strings.ToUpper(query))
}

func traceModelQueries() *modelSelectLog {
	log := &modelSelectLog{Interface: models.DB.Logger}
	models.DB = models.DB.Session(&gorm.Session{Logger: log})
	return log
}

func TestGetModelListAssociationCounts(t *testing.T) {
	setupWritePathDB(t)
	second := models.Model{Name: "unlinked", Discovery: &models.ModelDiscovery{DisplayName: "Second"}}
	insertFixture(t, &second)
	links := []models.ModelWithProvider{
		{ModelID: 1, ProviderID: 1, Status: new(true)},
		{ModelID: 1, ProviderID: 1, Status: new(false), Backup: new(true)},
		{ModelID: 1, ProviderID: 99},
		{ModelID: second.ID, ProviderID: 1},
	}
	insertFixture(t, &links)
	if err := models.DB.Delete(&links[3]).Error; err != nil {
		t.Fatal(err)
	}
	log := traceModelQueries()
	list := func(query string) []map[string]any {
		t.Helper()
		log.queries = nil
		var data []map[string]any
		checkAPI(t, GetModelList, http.MethodGet, "/api/models/select"+query, nil, 200, &data)
		return data
	}
	plain := list("")
	if len(plain) != 2 || plain[0]["Name"] != second.Name || plain[1]["Name"] != "gpt-4o" || len(log.queries) != 1 {
		t.Fatalf("default list: %v, queries: %v", plain, log.queries)
	}
	if _, ok := plain[0]["association_count"]; ok || !reflect.DeepEqual(list("?with_counts=0"), plain) {
		t.Fatal("counts must be opt-in")
	}
	typed := list("?type=openai")
	if len(log.queries) != 1 {
		t.Fatalf("expected one typed model query: %v", log.queries)
	}
	if len(typed) != 1 || !reflect.DeepEqual(typed, plain[1:]) || !reflect.DeepEqual(list("?type=openai&with_counts=1"), typed) {
		t.Fatalf("type filter changed: %v", typed)
	}
	counted := list("?with_counts=1")
	if len(counted) != 2 || counted[0]["association_count"] != float64(0) || counted[1]["association_count"] != float64(3) {
		t.Fatalf("unexpected association counts: %v", counted)
	}
	for _, row := range counted {
		delete(row, "association_count")
	}
	if !reflect.DeepEqual(counted, plain) {
		t.Fatalf("model fields or order changed: %v vs %v", counted, plain)
	}
	if len(log.queries) > 2 || strings.Count(strings.Join(log.queries, "\n"), "GROUP BY") != 1 {
		t.Fatalf("expected one batch aggregation: %v", log.queries)
	}
}

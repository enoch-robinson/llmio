package service

import (
	"testing"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
)

func BenchmarkBatchKeyCoverage(b *testing.B) {
	keys := make([]models.AuthKey, 1024)
	routes := make([]PrivacyRoute, 512)
	var ids []uint
	for i := range keys {
		keys[i].ID = uint(i + 1)
		keys[i].AllowAll = new(true)
		ids = append(ids, keys[i].ID)
	}
	for i := range routes {
		routes[i] = PrivacyRoute{ID: uint(i + 1), Enabled: true, Model: "m", ProviderID: 1}
	}
	e, err := privacy.Compile(privacy.Config{RetentionDays: 1, Policies: []privacy.Policy{{Name: "bulk", Mode: "enforce", Secrets: true, Bind: privacy.Binding{Keys: ids}}}}, 1)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if KeyCoverage(e, routes, keys)[1024].Enforce != 512 {
			b.Fatal("coverage")
		}
	}
}

func TestKeyCoveragePermissionClasses(t *testing.T) {
	e, err := privacy.Compile(privacy.Config{RetentionDays: 1, Policies: []privacy.Policy{
		{Name: "bulk", Mode: "enforce", Bind: privacy.Binding{Keys: []uint{1, 2, 3}, Models: []string{"a"}}},
		{Name: "direct", Mode: "observe", Bind: privacy.Binding{Keys: []uint{3}}},
	}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	routes := []PrivacyRoute{{Model: "a", Enabled: true}, {Model: "b", Enabled: true}, {Model: "a"}}
	keys := make([]models.AuthKey, 4)
	for i := range keys {
		keys[i].ID = uint(i + 1)
		keys[i].AllowAll = new(true)
	}
	keys[1].AllowAll = nil
	keys[1].Models = []string{"b", "b", "c"}
	want := []privacy.Coverage{
		{Total: 2, Enforce: 1, Shared: true}, {Total: 1}, {Total: 2, Enforce: 1, Observe: 1, Direct: true, Shared: true}, {Total: 2},
	}
	for id, got := range KeyCoverage(e, routes, keys) {
		if got != want[id-1] {
			t.Fatal(id, got)
		}
	}
}

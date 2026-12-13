package privacy

import "testing"

func TestCoverageSeparatesConditionalAndInheritedRoutes(t *testing.T) {
	e, err := Compile(Config{RetentionDays: 1, Policies: []Policy{
		{Name: "disabled", Mode: "off", Bind: Binding{Models: []string{"chat"}}},
		{Name: "observe", Mode: "observe", Secrets: true},
		{Name: "primary", Mode: "enforce", Personal: true, Bind: Binding{Providers: []uint{1}, Associations: []uint{10}}},
		{Name: "backup", Mode: "enforce", Secrets: true, Bind: Binding{Models: []string{"chat"}, Keys: []uint{9}, Providers: []uint{2}}},
	}}, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		scope string
		key   uint
		want  Coverage
	}{
		{"models", 0, Coverage{Total: 2, Enforce: 1, Observe: 1, Conditional: 1, Shared: true}},
		{"auth_key_ids", 9, Coverage{Total: 2, Enforce: 2, Shared: true}},
		{"auth_key_ids", 8, Coverage{Total: 2, Enforce: 1, Observe: 1, Shared: true}},
	} {
		var got Coverage
		e.AddRoute(&got, tc.scope, tc.key, "chat", 1, 10)
		e.AddRoute(&got, tc.scope, tc.key, "chat", 2, 20)
		if got != tc.want {
			t.Errorf("%s/%d: %+v, want %+v", tc.scope, tc.key, got, tc.want)
		}
	}
}

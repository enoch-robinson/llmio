package service

import "testing"

func TestDecisionImageRouting(t *testing.T) {
	for _, tc := range []struct {
		input, instructions string
		want                bool
	}{
		{`"text"`, `"judge"`, false},
		{`[{"role":"user","content":[{"type":"input_image"}]}]`, `"judge"`, true},
		{`"text"`, `[{"type":"input_image"}]`, true},
		{`[{"role":"user","content":[{"type":"input_json","data":{"type":"input_image"}}]}]`, `"judge"`, false},
	} {
		body := `{"model":"alias","input":` + tc.input + `,"questions":[{"type":"predicate","instructions":` + tc.instructions + `}]}`
		before, err := BeforerOpenAIDecisions([]byte(body))
		if err != nil || before.image != tc.want {
			t.Errorf("image routing for %s: %v, %v", body, before, err)
		}
	}
}

package privacy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// Check values independently of the scanner. Do not search object keys or
// join unrelated fields. A tool result may itself be JSON encoded as a string.
func corpusValues(raw []byte) []string {
	var values []string
	var visit func(gjson.Result, int)
	visit = func(v gjson.Result, depth int) {
		switch v.Type {
		case gjson.JSON:
			v.ForEach(func(_, child gjson.Result) bool {
				visit(child, depth)
				return true
			})
		case gjson.String:
			text := strings.TrimSpace(v.Str)
			if depth < 8 && (strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[")) && gjson.Valid(text) {
				visit(gjson.Parse(text), depth+1)
			} else {
				values = append(values, v.Str)
			}
		case gjson.Number:
			values = append(values, v.Raw)
		}
	}
	visit(gjson.ParseBytes(raw), 0)
	return values
}

func corpusContains(values []string, target string) bool {
	for _, value := range values {
		if strings.Contains(value, target) {
			return true
		}
	}
	return false
}

// TestPrivacyCorpus scores externally labeled synthetic documents without
// printing any input or predicted value. See tools/privacy/evaluate.py.
func TestPrivacyCorpus(t *testing.T) {
	path := os.Getenv("LLMIO_TEST_PRIVACY_CORPUS")
	if path == "" {
		t.Skip("set LLMIO_TEST_PRIVACY_CORPUS to a normalized synthetic corpus")
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	cfg := policy()
	cfg.CredentialScope = os.Getenv("LLMIO_TEST_CREDENTIAL_SCOPE")
	cfg.UnlabeledCredentials = os.Getenv("LLMIO_TEST_UNLABELED_CREDENTIALS") == "1"
	if names := os.Getenv("LLMIO_TEST_HEX_FIELDS"); names != "" {
		cfg.HexCredentialFields = strings.Split(names, ",")
	}
	e := engineFor(t, cfg)
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	n := 0
	for lines.Scan() {
		n++
		var row struct {
			Text    string
			Request json.RawMessage
			Gold    map[string][]string
		}
		if err := json.Unmarshal(lines.Bytes(), &row); err != nil || (row.Text == "") == (row.Request == nil) || len(row.Gold) == 0 {
			t.Fatalf("invalid corpus row %d", n)
		}
		raw := row.Request
		if raw == nil {
			raw, _ = json.Marshal(map[string]string{"text": row.Text})
		} else {
			input := corpusValues(raw)
			for _, labels := range row.Gold {
				for _, label := range labels {
					if label == "" || !corpusContains(input, label) {
						t.Fatalf("invalid request annotation at row %d", n)
					}
				}
			}
		}
		p := e.Match(1, "m")
		body, err := p.Prepare(t.Context(), raw)
		_, credentialSet := row.Gold["CREDENTIAL"]
		if credentialSet {
			// Score exact evidence separately, preserving historical single-kind scores.
			row.Gold["CREDENTIAL_EXACT"] = row.Gold["CREDENTIAL"]
			if values, ok := row.Gold["API_KEY"]; ok {
				row.Gold["API_KEY_EXACT"] = values
			}
		}
		var sent []string
		foundValues := p.values
		switch {
		case err == Opaque && (credentialSet || row.Request != nil):
			// The request was rejected. Give no detection credit, even
			// for partial matches, and don't count unsent values as leaks.
			foundValues = nil
		case err != nil:
			t.Fatalf("inspection failed at row %d: %v", n, err)
		default:
			out, err := body.Bytes()
			if err != nil {
				t.Fatal(err)
			}
			if row.Request != nil {
				out, err = p.Recheck(t.Context(), out, "", 1, "m")
				if err != nil {
					t.Fatalf("request recheck failed at row %d: %v", n, err)
				}
				sent = corpusValues(out)
			} else {
				sent = []string{gjson.GetBytes(out, "text").Str}
			}
		}
		type counts struct {
			TP, FP, FN, Visible int
			Rejected            int `json:",omitempty"`
		}
		result := make(map[string]counts, len(row.Gold))
		for category, values := range row.Gold {
			var score counts
			if err == Opaque {
				score.Rejected = 1
			}
			expected := make(map[string]bool, len(values))
			for _, v := range values {
				if !expected[v] && corpusContains(sent, v) {
					score.Visible++
				}
				expected[v] = true
			}
			for _, found := range foundValues {
				var predicted bool
				switch category {
				case "CREDENTIAL":
					predicted = credentialClass(found.Kind) != 0
				case "CREDENTIAL_EXACT":
					predicted = found.exact != 0
				case "API_KEY_EXACT":
					predicted = found.exact&credentialClass("API_KEY") != 0
				default:
					predicted = found.Kind == category
				}
				if !predicted {
					continue
				}
				if expected[found.Value] {
					score.TP++
					delete(expected, found.Value)
				} else {
					score.FP++
				}
			}
			score.FN = len(expected)
			result[category] = score
		}
		b, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("SCORE %s\n", b)
	}
	if lines.Err() != nil || n == 0 {
		t.Fatal("unreadable or empty corpus")
	}
}

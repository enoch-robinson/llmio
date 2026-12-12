package privacy

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
)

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
			Text string
			Gold map[string][]string
		}
		if err := json.Unmarshal(lines.Bytes(), &row); err != nil || row.Text == "" || len(row.Gold) == 0 {
			t.Fatalf("invalid corpus row %d", n)
		}
		raw, err := json.Marshal(map[string]string{"text": row.Text})
		if err != nil {
			t.Fatal(err)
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
		var sent struct{ Text string }
		foundValues := p.values
		switch {
		case err == Opaque && credentialSet:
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
			if err := json.Unmarshal(out, &sent); err != nil {
				t.Fatal(err)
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
				if !expected[v] && strings.Contains(sent.Text, v) {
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

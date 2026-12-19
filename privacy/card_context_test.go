package privacy

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestCardContext(t *testing.T) {
	const (
		pids = "235741 235766 235780"
		ms   = "1782943210783"
		late = "9123456789016"
		pan  = "4712 9384 7561 2844"
		mask = "0000000000012849"
		zero = "0000000000000000"
		loop = `for p in ` + pids + `; do echo "$p"; done`
	)
	for _, v := range []string{pids, ms, late, pan, zero, mask} {
		if !luhn(v) {
			t.Fatalf("invalid fixture %s", v)
		}
	}
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		e := engineFor(t, cfg)
		for _, prefix := range []string{"", strings.Repeat("plain text\n", sparseMin/8)} {
			for _, tc := range []struct{ text, card string }{
				{loop, ""},
				{"for pid in " + pids + "; do ps -p $pid; done", ""},
				{"for PID in " + pids + "\ndo\ncat /proc/$PID/status\ndone", ""},
				{"SigBlk:\t" + zero, ""},
				{"cat /proc/235741/status\nSigIgn:\t" + mask + "\n", ""},
				{"SigPnd:\t000000000000000a\r\nSigBlk:\t" + mask + "\r\n", ""},
				{"SigCgt:\t" + mask + "\nSigIgn:\t000000000000000a", ""},
				{zero, ""},
				{"0000-0000-0000-0000", ""},
				{"1 " + zero, ""},
				{`button "e2e-search-` + ms + ` details"`, ""},
				{`button "Approval E2E stale-` + ms + `-xzq"`, ""},
				{`button "Approval E2E expire-` + ms + `-qa8tzx"`, ""},
				{`button "e2e-refresh-` + ms + `-a2pq8"`, ""},
				{`button "e2e-refresh-` + ms + `-8azx9"`, ""},
				{`button "E2E retry-` + ms + ` action"`, ""},
				{pids, pids},
				{"for p in " + pids + "; echo", pids},
				{"for p in " + pan + "; do echo", pan},
				{"for card in " + pids + "; do echo", pids},
				{"for pid in " + pan + "; do ps", pan},
				{"for pid in " + pids + "; done", pids},
				{"SigBlk: " + pan, pan},
				{"SigBlk:\t" + mask, mask},
				{"cat /proc/self/status\nSigBlk:\t" + mask + " more", mask},
				{"cat /proc/self/status\nNotSigBlk:\t" + mask, mask},
				{"cat /proc/self/status\nSigBlk:\t" + pan, pan},
				{"cat /proc/self/status\ncard_number:\t" + mask, mask},
				{"cat /proc/self/status\nSigCgt:\t" + mask + "\ncard_number: " + pan, pan},
				{"id,card_number\n1," + pan, pan},
				{"id,card_number\n1," + zero, zero},
				{"name;credit_card_number\nLee;\"0000-0000-0000-0000\"", "0000-0000-0000-0000"},
				{"card number: " + zero, zero},
				{"credit card: " + zero, zero},
				{"Account number: 0000 0000 0000 0000", "0000 0000 0000 0000"},
				{"银行卡号：" + zero, zero},
				{"card: " + zero, zero},
				{"order-" + ms + " details", ms},
				{"search-" + ms + "-qa8tzx", ms},
				{"E2E card-" + ms + " details", ms},
				{"e2e-creditcard-" + ms + " details", ms},
				{"E2E pan-" + ms + " details", ms},
				{"E2E stale-" + ms + "-125", ms + "-125"},
				{"e2e-search-4712938475612844 details", "4712938475612844"},
				{"note2e-search-" + ms + " details", ms},
				{"e2e-search-" + late + " details", late},
				{"Approval E2E stale-" + ms + "-?", ms},
				{loop + "; echo " + pan, pan},
				{"e2e-search-" + ms + " email dev@example.org", ""},
			} {
				p := e.Match(1, "m")
				raw, err := json.Marshal(map[string]string{"content": prefix + tc.text})
				if err != nil {
					t.Fatal(err)
				}
				out := personalProjection(t, p, string(raw))
				text := prefix + tc.text
				h := personalDisplayHits(t, p, text, "content")
				want := tc.card
				kind := "CARD"
				if strings.Contains(tc.text, "@") {
					want, kind = "dev@example.org", "EMAIL"
				}
				if want == "" {
					if len(h) != 0 || !bytes.Equal(raw, out) {
						t.Errorf("%s unexpected match %q %+v", mode, tc.text, h)
					}
				} else if len(h) != 1 || h[0].kind != kind || text[h[0].start:h[0].end] != want || bytes.Contains(out, []byte(want)) {
					t.Errorf("%s prefix=%d %q: %+v", mode, len(prefix), tc.text, h)
				}
				got := inspect(t, p, string(raw))
				if kind == "CARD" {
					if len(p.Counts) != 0 || !bytes.Equal(raw, got) {
						t.Errorf("card prose affected request: %q", tc.text)
					}
				} else if p.Counts["EMAIL"] != 1 || (mode == "observe") != bytes.Equal(raw, got) {
					t.Errorf("%s email: %v", mode, p.Counts)
				}
			}
		}
		p := e.Match(1, "m")
		personalRequestUnchanged(t, p, []byte(`{"credit_card_number":"`+zero+`"}`))
		if h := personalDisplayHits(t, p, zero, "credit_card_number"); len(h) != 1 || h[0].kind != "CARD" {
			t.Errorf("explicit zero PAN: %+v", h)
		}
		inspect(t, p, `{"credit_card_number":"`+pan+`"}`)
		if p.Counts["CARD"] != 1 {
			t.Errorf("%s structured card: %v", mode, p.Counts)
		}
	}
}

package privacy

import (
	"bytes"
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
	for _, mode := range []string{"observe", "enforce"} {
		cfg := policy()
		cfg.Mode = mode
		e := engineFor(t, cfg)
		for _, prefix := range []string{"", strings.Repeat("plain text\n", 256)} {
			for _, text := range []string{
				loop,
				"for pid in " + pids + "; do ps -p $pid; done",
				"for PID in " + pids + "\ndo\ncat /proc/$PID/status\ndone",
				"SigBlk:\t" + zero,
				"cat /proc/235741/status\nSigIgn:\t" + mask + "\n",
				"SigPnd:\t000000000000000a\r\nSigBlk:\t" + mask + "\r\n",
				"SigCgt:\t" + mask + "\nSigIgn:\t000000000000000a",
				zero,
				"0000-0000-0000-0000",
				"1 " + zero,
				`button "e2e-search-` + ms + ` details"`,
				`button "Approval E2E stale-` + ms + `-xzq"`,
				`button "Approval E2E expire-` + ms + `-qa8tzx"`,
				`button "e2e-refresh-` + ms + `-a2pq8"`,
				`button "e2e-refresh-` + ms + `-8azx9"`,
				`button "E2E retry-` + ms + ` action"`,
				pids,
				"for p in " + pids + "; echo",
				"for p in " + pan + "; do echo",
				"for card in " + pids + "; do echo",
				"for pid in " + pan + "; do ps",
				"for pid in " + pids + "; done",
				"SigBlk: " + pan,
				"SigBlk:\t" + mask,
				"cat /proc/self/status\nSigBlk:\t" + mask + " more",
				"cat /proc/self/status\nNotSigBlk:\t" + mask,
				"cat /proc/self/status\nSigBlk:\t" + pan,
				"cat /proc/self/status\ncard_number:\t" + mask,
				"cat /proc/self/status\nSigCgt:\t" + mask + "\ncard_number: " + pan,
				"id,card_number\n1," + pan,
				"id,card_number\n1," + zero,
				"name;credit_card_number\nLee;\"0000-0000-0000-0000\"",
				"card number: " + zero,
				"credit card: " + zero,
				"Account number: 0000 0000 0000 0000",
				"银行卡号：" + zero,
				"card: " + zero,
				"order-" + ms + " details",
				"search-" + ms + "-qa8tzx",
				"E2E card-" + ms + " details",
				"e2e-creditcard-" + ms + " details",
				"E2E pan-" + ms + " details",
				"E2E stale-" + ms + "-125",
				"e2e-search-4712938475612844 details",
				"note2e-search-" + ms + " details",
				"e2e-search-" + late + " details",
				"Approval E2E stale-" + ms + "-?",
				loop + "; echo " + pan,
				"e2e-search-" + ms + " email dev@example.org",
			} {
				p := e.Match(1, "m")
				raw := mustJSON(t, map[string]string{"content": prefix + text})
				got := inspect(t, p, string(raw))
				if !strings.Contains(text, "@") {
					if len(p.Counts) != 0 || !bytes.Equal(raw, got) {
						t.Errorf("card prose affected request: %q", text)
					}
				} else if p.Counts["EMAIL"] != 1 || (mode == "observe") != bytes.Equal(raw, got) {
					t.Errorf("%s email: %v", mode, p.Counts)
				}
			}
		}
		p := e.Match(1, "m")
		checkCredentialRequestUnchanged(t, p, []byte(`{"credit_card_number":"`+zero+`"}`))
		inspect(t, p, `{"credit_card_number":"`+pan+`"}`)
		if p.Counts["CARD"] != 1 {
			t.Errorf("%s structured card: %v", mode, p.Counts)
		}
	}
}

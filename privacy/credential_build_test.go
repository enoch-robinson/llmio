package privacy

import (
	"strings"
	"testing"
)

func TestBuildOutputCredentials(t *testing.T) {
	const listing = "-rw-r--r-- 1 user staff 42 Jun 12 09:10 xtask-clippy-7.log\n" +
		"-rw-r--r-- 1 user staff 81 Jun 12 09:11 /build/xtask-compile-8.log\n"
	const comment = "// Test fixtures (synthetic bearer identities\n// only) are local.\n"
	e := engineFor(t, policy())
	for _, pad := range []string{"", strings.Repeat("plain text\n", 205)} {
		for _, text := range []string{
			listing,
			"task-package-12.log\n/build/xtask-integration-103.log",
			comment,
			strings.ReplaceAll(comment, "\n", "\r\n"),
			"Fixtures ( Mock\tBEARER  Identity )",
			"  // TEST  bearer credentials \r\n",
			"# synthetic bearer TOKENS",
			"/* mock bearer identities */",
			listing + "prefixsk-aB12cd34",
			comment + "Bearer aB12cd34",
			"/build/sk-clippy-7.log",
			"prefixxtask-compile-8.log",
			"xtask-aB12cd34.log",
			"task-aB12cd34-8.log",
			"task-abcdefghijklmnop-2.log",
			"xtask-package-12.log/next",
			"xtask-compile-1234.log",
			"xtask-clippy-7",
			"xtask-clippy-7.log.extra",
			"api_key=xtask-compile-8.log",
			"Authorization: Bearer identities\n",
			"X-Auth: bearer identities\n",
			"curl --oauth2-bearer identities\n",
			"bearer identities\n",
			"mock bearer credentials\n",
			"(test bearer alphabetic)",
			"(test bearer tokens=abc)",
			"X-Header: mock bearer tokens\n",
			"curl --oauth2-bearer credentials",
			"(synthetic bearer identities42\n",
		} {
			p := e.Match(1, "m")
			if text != "Authorization: Bearer identities\n" {
				checkCredentialRequestUnchanged(t, p, contextPayload(t, pad+text))
			} else {
				inspect(t, p, string(contextPayload(t, pad+text)))
				if p.Counts["TOKEN"] != 1 || p.copies["identities"].tag == "" {
					t.Fatal("missing parsed Authorization header")
				}
			}
		}
	}
}

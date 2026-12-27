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
	for _, pad := range []string{"", strings.Repeat("plain text\n", sparseMin/10)} {
		for _, tc := range []struct{ text, value string }{
			{listing, ""},
			{"task-package-12.log\n/build/xtask-integration-103.log", ""},
			{comment, ""},
			{strings.ReplaceAll(comment, "\n", "\r\n"), ""},
			{"Fixtures ( Mock\tBEARER  Identity )", ""},
			{"  // TEST  bearer credentials \r\n", ""},
			{"# synthetic bearer TOKENS", ""},
			{"/* mock bearer identities */", ""},
			{listing + "prefixsk-aB12cd34", "sk-aB12cd34"},
			{comment + "Bearer aB12cd34", "aB12cd34"},
			{"/build/sk-clippy-7.log", "sk-clippy-7"},
			{"prefixxtask-compile-8.log", "sk-compile-8"},
			{"xtask-aB12cd34.log", "sk-aB12cd34"},
			{"task-aB12cd34-8.log", "sk-aB12cd34-8"},
			{"task-abcdefghijklmnop-2.log", "sk-abcdefghijklmnop-2"},
			{"xtask-package-12.log/next", "sk-package-12"},
			{"xtask-compile-1234.log", "sk-compile-1234"},
			{"xtask-clippy-7", "sk-clippy-7"},
			{"xtask-clippy-7.log.extra", "sk-clippy-7"},
			{"api_key=xtask-compile-8.log", "xtask-compile-8.log"},
			{"Authorization: Bearer identities\n", "identities"},
			{"X-Auth: bearer identities\n", "identities"},
			{"curl --oauth2-bearer identities\n", "identities"},
			{"bearer identities\n", "identities"},
			{"mock bearer credentials\n", "credentials"},
			{"(test bearer alphabetic)", "alphabetic"},
			{"(test bearer tokens=abc)", "tokens=abc"},
			{"X-Header: mock bearer tokens\n", "tokens"},
			{"curl --oauth2-bearer credentials", "credentials"},
			{"(synthetic bearer identities42\n", "identities42"},
		} {
			p := e.Match(1, "m")
			checkCredentialDisplay(t, p, pad+tc.text, tc.value, "")
			if tc.text != "Authorization: Bearer identities\n" {
				checkCredentialRequestUnchanged(t, p, contextPayload(t, pad+tc.text))
			} else {
				inspect(t, p, string(contextPayload(t, pad+tc.text)))
				if p.Counts["TOKEN"] != 1 || p.copies[tc.value].tag == "" {
					t.Fatal("missing parsed Authorization header")
				}
			}
		}
	}
}

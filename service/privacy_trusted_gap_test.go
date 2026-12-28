package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/atopos31/llmio/internal/testdb"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
)

func TestTrustedGapDestinationBinding(t *testing.T) {
	c := privacy.Default()
	c.Policies[0].AllowUnchecked = []string{"reference"}
	c.Policies[0].UncheckedDomains = []string{"local", "other"}
	c.Destinations = []privacy.Destination{{Domain: "local", Protocol: "count_tokens", BaseURL: "https://example.org"}}
	if err := validateBindings(nil, c); err == nil {
		t.Fatal("unknown unchecked domain accepted")
	}
	c.Policies[0].UncheckedDomains = []string{"local"}
	if err := validateBindings(nil, c); err != nil {
		t.Fatal(err)
	}
}

func TestTrustedGapInvalidFormat(t *testing.T) {
	const plain = `{"policies":[{"name":"test","mode":"off"}],"retention_days":30}`
	const restricted = `{"policies":[{"name":"test","mode":"off","unchecked_domains":["local"]}],"retention_days":30}`
	for _, raw := range []string{
		restricted,
		domainPolicyPrefix + plain,
		domainPolicyPrefix + restricted + `{}`,
		"LLMIO-PRIVACY/3\n" + restricted,
		domainPolicyPrefix + `{"policies":[{"unchecked_domains":["local"],"future":true}]}`,
	} {
		if _, err := decodePolicy([]byte(raw)); err == nil {
			t.Errorf("accepted invalid format %q", raw)
		}
	}
}

func TestPrivacyStoredDisplayOptions(t *testing.T) {
	const raw = `{"policies":[{"name":"test","mode":"enforce","secrets":true,"retention":"sanitized","rules":[{"kind":"PROJECT","word":"example"}],"omit_names":true,"ner":"required","threshold":0.8,"unchecked_domains":["local"]}],"retention_days":30}`
	cfg, err := decodePolicy([]byte(domainPolicyPrefix + raw))
	if err != nil || !cfg.Policies[0].Secrets || cfg.Policies[0].Mode != "enforce" || len(cfg.Policies[0].UncheckedDomains) != 1 || cfg.Policies[0].UncheckedDomains[0] != "local" {
		t.Fatal("lost active policy when reading retired options", err)
	}
}

func TestTrustedGapRevisionCompatibility(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, make([]byte, 32), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LLMIO_PRIVACY_KEY_FILE", key)
	db := testdb.Open(t, filepath.Join(dir, "revisions.db"))
	if err := db.AutoMigrate(&models.PrivacyRevision{}, &models.Config{}, &models.Provider{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&models.Config{Key: models.KeyAnthropicCountTokens, Value: `{"base_url":"https://example.org"}`}).Error; err != nil {
		t.Fatal(err)
	}
	old := PrivacyEngine()
	defer engine.Store(old)
	c := privacy.Default()
	c.Policies[0].Mode = "enforce"
	c.Policies[0].CredentialScope = ""
	c.Policies[0].AllowUnchecked = []string{"reference"}
	c.Destinations = []privacy.Destination{{Domain: "local", Protocol: "count_tokens", BaseURL: "https://example.org"}}
	for i, rollback := range []uint{0, 0, 1, 2} {
		if i == 1 {
			c.Policies[0].UncheckedDomains = []string{"local"}
		}
		v, err := PublishPrivacy(db, c, uint(i), rollback)
		if err != nil {
			t.Fatal(err)
		}
		got, current, err := PublicPrivacy(db)
		restricted := i%2 == 1
		if err != nil || current != v || got.Policies[0].CredentialScope != "" || (len(got.Policies[0].UncheckedDomains) != 0) != restricted {
			t.Fatalf("revision %d: incorrect public config: %v", v, err)
		}
		var row models.PrivacyRevision
		if err := db.Where("version = ?", v).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		a, err := policyCipher(false)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := a.Open(nil, nil, row.Payload, []byte(strconv.Itoa(int(v))))
		if err != nil {
			t.Fatal(err)
		}
		// Simulate the previous reader, which ignores unknown policy fields.
		var legacy struct {
			Policies []struct {
				AllowUnchecked []string `json:"allow_unchecked"`
			} `json:"policies"`
		}
		readable := json.Unmarshal(raw, &legacy) == nil && len(legacy.Policies) != 0
		if readable == restricted {
			t.Errorf("revision %d: legacy readable=%t", v, readable)
		}
	}
}

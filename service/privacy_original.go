package service

import (
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"gorm.io/gorm"
)

// Separate the AEAD domain from policy revisions and bind the payload to its
// trace and expiry. Moving the ciphertext or extending the TTL invalidates it.
func originalAAD(ev *models.PrivacyEvent) []byte {
	return []byte("audit-original:v1:" + ev.Trace + ":" + strconv.FormatInt(ev.OriginalUntil.UnixNano(), 10))
}

func sealOriginals(ev *models.PrivacyEvent, items []privacy.OriginalMatch, ttl time.Duration) error {
	a, err := policyCipher(false)
	if err != nil {
		return err
	}
	data, err := json.Marshal(items)
	if err != nil {
		return err
	}
	defer clear(data)
	until := ev.CreatedAt.Add(ttl)
	if ev.DetailsUntil.Before(until) {
		until = *ev.DetailsUntil
	}
	ev.OriginalUntil = &until
	ev.OriginalCipher = a.Seal(nil, nil, data, originalAAD(ev))
	ev.OriginalCount = len(items)
	return nil
}

// PrivacyOriginal reads a single entry for an explicit management request.
func PrivacyOriginal(db *gorm.DB, trace string, index int) (privacy.OriginalMatch, error) {
	items, err := PrivacyOriginals(db, trace, []int{index})
	if err != nil {
		return privacy.OriginalMatch{}, err
	}
	return items[0], nil
}

// PrivacyOriginals returns only the requested entries, in request order, or none on error.
func PrivacyOriginals(db *gorm.DB, trace string, indices []int) ([]privacy.OriginalMatch, error) {
	var ev models.PrivacyEvent
	err := db.Select("trace", "original_cipher", "original_until", "details_until").Where("trace = ?", trace).Take(&ev).Error
	if err != nil {
		return nil, err
	}
	now := time.Now()
	if len(ev.OriginalCipher) == 0 || ev.OriginalUntil == nil || ev.DetailsUntil == nil || !now.Before(*ev.OriginalUntil) || !now.Before(*ev.DetailsUntil) {
		return nil, gorm.ErrRecordNotFound
	}
	a, err := policyCipher(false)
	if err != nil {
		return nil, err
	}
	if len(ev.OriginalCipher) < a.Overhead() {
		return nil, errors.New("invalid audit ciphertext")
	}
	raw, err := a.Open(nil, nil, ev.OriginalCipher, originalAAD(&ev))
	if err != nil {
		return nil, err
	}
	defer clear(raw)
	var items []json.RawMessage
	if err = json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	selected := make([]privacy.OriginalMatch, len(indices))
	for i, index := range indices {
		if index < 0 || index >= len(items) {
			return nil, gorm.ErrRecordNotFound
		}
		if err := json.Unmarshal(items[index], &selected[i]); err != nil {
			return nil, err
		}
		if selected[i].Match == "" {
			return nil, gorm.ErrRecordNotFound
		}
	}
	return selected, nil
}

package models

import (
	"encoding/json"
	"time"
)

// Policy revisions are immutable. No policy material goes through Config.
type PrivacyRevision struct {
	Version      uint      `gorm:"primaryKey;autoIncrement:false" json:"version"`
	CreatedAt    time.Time `json:"created_at"`
	Policies     int       `json:"policies"`
	Destinations int       `json:"destinations"`
	Rollback     uint      `json:"rollback,omitempty"`
	Payload      []byte    `json:"-"`
}

// PrivacyEvent is a projection, never a request, a header or an error string.
type PrivacyEvent struct {
	FalsePositives json.RawMessage `gorm:"type:blob" json:"false_positives,omitempty"`
	Profile        json.RawMessage `gorm:"type:blob" json:"profile,omitempty"`
	Issues         json.RawMessage `gorm:"type:blob" json:"issues,omitempty"`
	OriginalCipher []byte          `json:"-"`
	OriginalUntil  *time.Time      `gorm:"index" json:"original_until,omitempty"`
	OriginalCount  int             `json:"original_count,omitempty"`
	Details        json.RawMessage `gorm:"type:blob" json:"details,omitempty"`
	DetailsUntil   *time.Time      `gorm:"index" json:"details_until,omitempty"`
	Trace          string          `gorm:"primaryKey" json:"trace"`
	CreatedAt      time.Time       `gorm:"index" json:"created_at"`
	Version        uint            `json:"version"`
	KeyID          uint            `json:"key_id"`
	ProviderID     uint            `json:"provider_id,omitempty"`
	AssociationID  uint            `json:"association_id,omitempty"`
	Model          string          `json:"model"`
	Protocol       string          `json:"protocol"`
	Domain         string          `json:"domain"`
	Enforced       bool            `json:"enforced"`
	Counts         string          `json:"counts"`
	Masked         int             `json:"masked"`
	Warned         int             `json:"warned"`
	Restored       int             `json:"restored"`
	Missing        int             `json:"missing"`
	Attempts       int             `json:"attempts"`
	Partial        bool            `json:"partial"`
	Outcome        string          `json:"outcome"`
	InspectUS      int64           `json:"inspect_us"`
}

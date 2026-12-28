package handler

import (
	"database/sql"
	"slices"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// Keep the original array response for trace lookups. Dashboard requests
// use a fixed cutoff and keyset pagination, including timestamp ties.
func auditQuery(c *gin.Context, stats bool) (*gorm.DB, time.Time, int) {
	db := models.DB.WithContext(c.Request.Context()).Model(&models.PrivacyEvent{})
	for _, field := range []string{"key_id", "model", "domain", "trace", "outcome", "protocol", "provider_id", "association_id"} {
		if v := c.Query(field); v != "" {
			db = db.Where(field+" = ?", v)
		}
	}
	if c.Query("feedback") == "1" {
		db = db.Where("false_positives IS NOT NULL AND details_until > ?", time.Now())
	}
	if c.Query("partial") == "1" {
		db = db.Where("partial = ?", true)
	}
	if c.Query("slow") == "1" {
		db = db.Where("inspect_us >= ?", 1000)
	}
	days := 7
	end := time.Now()
	if stats || c.Query("days") != "" {
		if c.Query("days") == "30" {
			days = 30
		}
		if cutoff, err := time.Parse(time.RFC3339Nano, c.Query("until")); err == nil && cutoff.Before(end) {
			end = cutoff.Local()
		}
		db = db.Where("created_at BETWEEN ? AND ?", end.AddDate(0, 0, -days), end)
	}
	return db.Session(&gorm.Session{}), end, days
}

func privacyEvents(c *gin.Context) {
	db, _, _ := auditQuery(c, false)
	if trace := c.Query("before"); trace != "" {
		db = db.Where("(created_at,rowid) < (SELECT created_at,rowid FROM privacy_events WHERE trace = ?)", trace)
	}
	if c.Query("trace") == "" {
		db = db.Omit("profile", "false_positives", "details", "original_cipher", "original_count", "original_until")
	} else {
		db = db.Omit("original_cipher")
	}
	var rows []models.PrivacyEvent
	if db.Order("created_at DESC, rowid DESC").Limit(100).Find(&rows).Error != nil {
		c.AbortWithStatus(503)
		return
	}
	now := time.Now()
	for i := range rows {
		if rows[i].DetailsUntil == nil || !now.Before(*rows[i].DetailsUntil) {
			rows[i].Details = nil
			rows[i].FalsePositives = nil
			rows[i].DetailsUntil = nil
		}
		if rows[i].DetailsUntil == nil || rows[i].OriginalUntil == nil || !now.Before(*rows[i].OriginalUntil) {
			rows[i].OriginalUntil = nil
			rows[i].OriginalCount = 0
		}
	}
	common.Success(c, rows)
}

type auditBucket struct {
	Uninspectable int64  `json:"uninspectable"`
	Label         string `json:"label"`
	Checked       int64  `json:"checked"`
	Sensitive     int64  `json:"sensitive"`
	Masked        int64  `json:"masked"`
	Blocked       int64  `json:"blocked"`
	Partial       int64  `json:"partial"`
	Restored      int64  `json:"restored"`
	InspectTotal  int64  `json:"inspect_total"`
	Peak          int64  `json:"peak"`
	Fast          int64  `json:"fast"`
	Medium        int64  `json:"medium"`
	Slow          int64  `json:"slow"`
}

func (b *auditBucket) add(v auditBucket) {
	b.Checked += v.Checked
	b.Sensitive += v.Sensitive
	b.Masked += v.Masked
	b.Blocked += v.Blocked
	b.Uninspectable += v.Uninspectable
	b.Partial += v.Partial
	b.Restored += v.Restored
	b.InspectTotal += v.InspectTotal
	b.Peak = max(b.Peak, v.Peak)
	b.Fast += v.Fast
	b.Medium += v.Medium
	b.Slow += v.Slow
}

const rankMetrics = `COUNT(*) checked,
 SUM(CASE WHEN counts NOT IN ('','null','{}') THEN 1 ELSE 0 END) sensitive,
 COALESCE(SUM(masked),0) masked, COALESCE(SUM(outcome='privacy_blocked'),0) blocked, COALESCE(SUM(outcome='privacy_uninspectable'),0) uninspectable, COALESCE(SUM(inspect_us),0) inspect_total`

const auditMetrics = rankMetrics + `, COALESCE(SUM(partial),0) partial, COALESCE(SUM(restored),0) restored,
 COALESCE(MAX(inspect_us),0) peak,
 COALESCE(SUM(inspect_us<100),0) fast, COALESCE(SUM(inspect_us>=100 AND inspect_us<1000),0) medium,
 COALESCE(SUM(inspect_us>=1000),0) slow`

type auditKind struct {
	Kind string `json:"kind"`
	Hits int64  `json:"hits"`
}

type auditStats struct {
	auditBucket
	Until      time.Time     `json:"until"`
	Daily      []auditBucket `json:"daily,omitempty"`
	Ranking    []auditBucket `json:"ranking,omitempty"`
	Kinds      []auditKind   `json:"kinds,omitempty"`
	AuditLost  uint64        `json:"audit_lost"`
	LogDropped uint64        `json:"log_queue_drops"`
	LogFailed  uint64        `json:"log_write_failures"`
	Samples    int           `json:"inspect_samples"`
	P50        *int64        `json:"inspect_p50_us,omitempty"`
	P95        *int64        `json:"inspect_p95_us,omitempty"`
	P99        *int64        `json:"inspect_p99_us,omitempty"`
}

func privacyStats(c *gin.Context) {
	group := c.Query("group")
	switch group {
	case "", "model", "key_id", "provider_id", "association_id":
	default:
		c.AbortWithStatus(400)
		return
	}
	db, end, days := auditQuery(c, true)
	out := auditStats{Until: end}
	rankOnly := group != "" && c.Query("only") == "ranking"
	// ReadOnly makes the SQLite driver use BEGIN instead of BEGIN IMMEDIATE.
	// Daily totals, ranks and latency samples must see the same audit rows.
	err := db.Transaction(func(tx *gorm.DB) error {
		return out.query(tx, group, rankOnly)
	}, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	if rankOnly {
		common.Success(c, out.Ranking)
		return
	}
	if group != "" {
		byDate := make(map[string]auditBucket, len(out.Daily))
		for _, d := range out.Daily {
			byDate[d.Label] = d
			out.add(d)
		}
		out.Daily = make([]auditBucket, days+1)
		for i := range out.Daily {
			date := end.AddDate(0, 0, i-days).Format(time.DateOnly)
			out.Daily[i] = byDate[date]
			out.Daily[i].Label = date
		}
	}
	out.AuditLost = service.AuditLost()
	out.LogDropped = service.LogQueueDrops()
	out.LogFailed = service.LogWriteFailures()
	common.Success(c, out)
}

// privacyStats validates the group identifier before interpolation.
func (out *auditStats) query(db *gorm.DB, group string, rankOnly bool) error {
	if group == "" {
		if err := db.Select(auditMetrics).Scan(&out.auditBucket).Error; err != nil {
			return err
		}
	} else {
		if err := db.Select("CAST(" + group + " AS TEXT) AS label," + rankMetrics).
			Group(group).Order("checked DESC,label").Limit(20).Scan(&out.Ranking).Error; err != nil || rankOnly {
			return err
		}
		if err := db.Select("substr(created_at,1,10) AS label," + auditMetrics).Group("label").Scan(&out.Daily).Error; err != nil {
			return err
		}
		if err := db.Where("counts NOT IN ('','null','{}')").
			Joins("JOIN json_each(CASE WHEN json_valid(counts) THEN counts ELSE '{}' END) AS j").
			Select("j.key AS kind, SUM(j.value) AS hits").Where("j.type='integer' AND j.value>0").
			Group("j.key").Order("hits DESC,kind").Scan(&out.Kinds).Error; err != nil {
			return err
		}
	}
	var recent []int64
	if err := db.Order("created_at DESC, rowid DESC").Limit(4096).Pluck("inspect_us", &recent).Error; err != nil {
		return err
	}
	out.Samples = len(recent)
	if len(recent) > 0 {
		slices.Sort(recent)
		quantile := func(p int) *int64 { return new(recent[(p*len(recent)-1)/100]) }
		out.P50, out.P95, out.P99 = quantile(50), quantile(95), quantile(99)
	}
	return nil
}

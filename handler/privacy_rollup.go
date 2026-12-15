package handler

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"time"

	"github.com/atopos31/llmio/models"
)

// One rollup per dashboard window. No request bodies, per-event rows, or
// per-key request state. The forwarding path never touches these objects.
type auditRollup struct {
	daily   map[string]*auditBucket
	ranks   [4]map[string]*auditBucket
	kinds   map[string]int64
	entries int
}

var dimensions = [...]string{"model", "key_id", "provider_id", "association_id"}
var errUseSQL = errors.New("use direct audit query")

func newRollup() *auditRollup {
	r := &auditRollup{daily: make(map[string]*auditBucket), kinds: make(map[string]int64)}
	for i := range r.ranks {
		r.ranks[i] = make(map[string]*auditBucket)
	}
	return r
}

func (r *auditRollup) bucket(m map[string]*auditBucket, label string) *auditBucket {
	b := m[label]
	if b == nil {
		b = &auditBucket{Label: label}
		m[label] = b
		r.entries++
	}
	return b
}

func (b *auditBucket) add(v *auditBucket) {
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

// Read only the columns used by the dashboard. A single sequential pass
// updates all four rankings; working memory is bounded independently of
// event count. Fall back to SQL for unusual legacy values.
func (r *auditRollup) read(ctx context.Context, conn *sql.Conn, source string, args ...any) error {
	rows, err := conn.QueryContext(ctx, `SELECT substr(created_at,1,10),model,key_id,provider_id,association_id,
 counts,masked,outcome='privacy_blocked',outcome='privacy_uninspectable',CAST(partial AS INTEGER),restored,inspect_us FROM privacy_events `+source, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var day, model, counts string
	var key, provider, link int64
	var v auditBucket
	var prev string
	var hits map[string]int64
	for rows.Next() {
		v = auditBucket{Checked: 1}
		if err := rows.Scan(&day, &model, &key, &provider, &link, &counts, &v.Masked, &v.Blocked, &v.Uninspectable, &v.Partial, &v.Restored, &v.InspectTotal); err != nil {
			return errUseSQL
		}
		if len(model) > 512 || len(day) != 10 {
			return errUseSQL
		}
		if counts != "" && counts != "null" && counts != "{}" {
			v.Sensitive = 1
			if counts != prev {
				clear(hits)
				if len(counts) > 65536 || json.Unmarshal([]byte(counts), &hits) != nil {
					return errUseSQL
				}
				prev = counts
			}
			for k, n := range hits {
				if len(k) > 48 {
					return errUseSQL
				}
				if n > 0 {
					r.kinds[k] += n
				}
			}
		}
		for i, label := range [...]string{model, strconv.FormatInt(key, 10), strconv.FormatInt(provider, 10), strconv.FormatInt(link, 10)} {
			b := r.bucket(r.ranks[i], label)
			b.Checked++
			b.Sensitive += v.Sensitive
			b.Masked += v.Masked
			b.Uninspectable += v.Uninspectable
			b.Blocked += v.Blocked
			b.InspectTotal += v.InspectTotal
		}
		v.Peak = v.InspectTotal
		switch {
		case v.Peak < 100:
			v.Fast = 1
		case v.Peak < 1000:
			v.Medium = 1
		default:
			v.Slow = 1
		}
		r.bucket(r.daily, day).add(&v)
		if r.entries+len(r.kinds) > 8192 {
			return errUseSQL
		}
	}
	return rows.Err()
}

func (r *auditRollup) result(dimension int, rankOnly bool, out *auditStats) {
	if dimension < 0 {
		for _, d := range r.daily {
			out.add(d)
		}
		return
	}
	if !rankOnly {
		for _, d := range r.daily {
			out.Daily = append(out.Daily, *d)
		}
		for k, n := range r.kinds {
			out.Kinds = append(out.Kinds, auditKind{k, n})
		}
		slices.SortFunc(out.Kinds, func(a, b auditKind) int { return cmp.Or(cmp.Compare(b.Hits, a.Hits), cmp.Compare(a.Kind, b.Kind)) })
	}
	out.Ranking = make([]auditBucket, 0, len(r.ranks[dimension]))
	for _, b := range r.ranks[dimension] {
		out.Ranking = append(out.Ranking, *b)
	}
	slices.SortFunc(out.Ranking, func(a, b auditBucket) int {
		return cmp.Or(cmp.Compare(b.Checked, a.Checked), cmp.Compare(a.Label, b.Label))
	})
	out.Ranking = out.Ranking[:min(len(out.Ranking), 20)]
}

// The table is append-only except for chronological prefix deletion
// (retention or clear). Losing the oldest trace invalidates the rollup;
// the rowid/trace pair also detects renumbering on VACUUM. A late audit
// with an older timestamp is still picked up by the rowid delta.
type rollupWindow struct {
	db          *sql.DB
	start, end  time.Time
	first, last string
	high        int64
	future      bool
	data        *auditRollup
	latency     *auditLatency
}

type auditCache struct {
	gate    chan struct{}
	windows [2]rollupWindow
}

func (cache *auditCache) overview(ctx context.Context, days, dimension int, rankOnly bool, out *auditStats) error {
	select {
	case cache.gate <- struct{}{}:
		defer func() { <-cache.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	pool, err := models.DB.DB()
	if err != nil {
		return err
	}
	w := &cache.windows[0]
	if days == 30 {
		w = &cache.windows[1]
	}
	end := out.Until
	start := end.AddDate(0, 0, -days)
	// Keep the moving partial hour outside the reusable aggregate.
	boundary := start.Truncate(time.Hour).Add(time.Hour)
	conn, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	// DSN defaults to BEGIN IMMEDIATE. Take only a read snapshot.
	if _, err := conn.ExecContext(ctx, "BEGIN DEFERRED"); err != nil {
		return err
	}
	defer func() {
		if _, err := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err != nil {
			// Never return an open transaction to the pool after interruption.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	return w.collect(ctx, conn, pool, start, boundary, end, dimension, rankOnly, out)
}

func (w *rollupWindow) collect(ctx context.Context, conn *sql.Conn, pool *sql.DB, start, boundary, end time.Time, dimension int, rankOnly bool, out *auditStats) error {
	var first, last, anchor string
	var high int64
	var future bool
	if err := conn.QueryRowContext(ctx, `SELECT
 COALESCE((SELECT trace FROM privacy_events ORDER BY created_at,rowid LIMIT 1),''),
 COALESCE((SELECT trace FROM privacy_events WHERE rowid=?),''),
 COALESCE((SELECT max(rowid) FROM privacy_events),0),
 COALESCE((SELECT trace FROM privacy_events ORDER BY rowid DESC LIMIT 1),''),
 EXISTS(SELECT 1 FROM privacy_events WHERE created_at>?)`, w.high, end).Scan(&first, &anchor, &high, &last, &future); err != nil {
		return err
	}
	reuse := w.data != nil && pool == w.db && first == w.first && anchor == w.last && high >= w.high && boundary.Equal(w.start) && !end.Before(w.end)
	if !reuse && (dimension < 0 || rankOnly) {
		return errUseSQL
	}
	var latency *auditLatency
	if reuse && high == w.high {
		latency = w.latency
	}
	data := w.data
	if !reuse {
		data = newRollup()
		if err := data.read(ctx, conn, `WHERE created_at BETWEEN ? AND ?`, boundary, end); err != nil {
			return err
		}
	} else if high > w.high || w.future && end.After(w.end) {
		// Never publish a partially consumed delta after cancellation or error.
		w.data = nil
		latency = nil
		if w.future && end.After(w.end) {
			if err := data.read(ctx, conn, `WHERE created_at>? AND created_at<=? AND rowid<=?`, w.end, end, w.high); err != nil {
				return err
			}
		}
		if err := data.read(ctx, conn, `NOT INDEXED WHERE rowid>? AND created_at BETWEEN ? AND ?`, w.high, boundary, end); err != nil {
			return err
		}
	}
	*w = rollupWindow{db: pool, start: boundary, end: end, first: first, last: last, high: high, future: future, data: data, latency: latency}
	// Only copy aggregates when the leading partial hour has records.
	var edge bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM privacy_events WHERE created_at>=? AND created_at<?)`, start, boundary).Scan(&edge); err != nil {
		return err
	}
	if edge {
		merged := newRollup()
		if err := merged.read(ctx, conn, `WHERE created_at>=? AND created_at<?`, start, boundary); err != nil {
			return err
		}
		for k, b := range data.daily {
			merged.bucket(merged.daily, k).add(b)
		}
		for i, m := range data.ranks {
			for k, b := range m {
				merged.bucket(merged.ranks[i], k).add(b)
			}
		}
		for k, n := range data.kinds {
			merged.kinds[k] += n
		}
		data = merged
	}
	if !rankOnly {
		if !edge && w.latency != nil {
			out.auditLatency = *w.latency
		} else {
			// The percentile sample belongs to the same read snapshot.
			var raw string
			if err := conn.QueryRowContext(ctx, `SELECT json_group_array(inspect_us) FROM
 (SELECT inspect_us FROM privacy_events WHERE created_at BETWEEN ? AND ?
 ORDER BY created_at DESC, rowid DESC LIMIT 4096)`, start, end).Scan(&raw); err != nil {
				return err
			}
			var recent []int64
			if err := json.Unmarshal([]byte(raw), &recent); err != nil {
				return errUseSQL
			}
			out.measure(recent)
			if !edge {
				w.latency = new(out.auditLatency)
			}
		}
	}
	data.result(dimension, rankOnly, out)
	return nil
}

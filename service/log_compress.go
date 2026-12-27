package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/sqlitex"
	"gorm.io/gorm"
)

const (
	defaultCompressBatchRows  = 64
	defaultCompressBatchBytes = 32 << 20
	defaultCompressQuiesceSec = 60
	compressCheckInterval     = 30 * time.Second
	compressMaxAttempts       = 10

	compressIdle    = "idle"
	compressRunning = "running"
	compressPaused  = "paused"
	compressDone    = "done"
	compressFailed  = "failed"
)

var ErrMaintenanceBusy = errors.New("maintenance: 另一个维护任务正在跑")
var ErrCompressRunning = errors.New("log compress: 已经有一轮在跑")

// maintenanceMu 让所有"改数据形态/删数据"的维护任务互斥。
var maintenanceMu sync.Mutex
var compressInFlight atomic.Bool
var compressPauseRequested atomic.Bool
var deferPackHotPath atomic.Bool

func loadLogConfig[T any](ctx context.Context, key, name string, value *T) (*T, error) {
	config, err := gorm.G[models.Config](models.DB).Where("key = ?", key).First(ctx)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && config.Value == "") {
		return value, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(config.Value), value); err != nil {
		return nil, fmt.Errorf("unmarshal log %s: %w", name, err)
	}
	return value, nil
}

func saveLogConfig(ctx context.Context, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return models.SaveConfigValue(ctx, key, string(raw))
}

func DefaultLogCompressPolicy() *models.LogCompressPolicy {
	return &models.LogCompressPolicy{
		BatchRows:  defaultCompressBatchRows,
		BatchBytes: defaultCompressBatchBytes,
		QuiesceSec: defaultCompressQuiesceSec,
	}
}

func GetLogCompressPolicy(ctx context.Context) (*models.LogCompressPolicy, error) {
	policy, err := loadLogConfig(ctx, models.KeyLogCompressPolicy, "compress policy", DefaultLogCompressPolicy())
	if err == nil {
		clampLogCompressPolicy(policy)
	}
	return policy, err
}

func clampLogCompressPolicy(p *models.LogCompressPolicy) {
	if p.BatchRows <= 0 {
		p.BatchRows = defaultCompressBatchRows
	}
	if p.BatchBytes <= 0 {
		p.BatchBytes = defaultCompressBatchBytes
	}
	p.BatchRows = min(p.BatchRows, 4096)
	p.BatchBytes = min(p.BatchBytes, 1<<30)
	p.QuiesceSec = min(max(p.QuiesceSec, 0), 86400)
	p.BatchIntervalMs = min(max(p.BatchIntervalMs, 0), 5000)
}

func SaveLogCompressPolicy(ctx context.Context, policy *models.LogCompressPolicy) error {
	clampLogCompressPolicy(policy)
	if err := saveLogConfig(ctx, models.KeyLogCompressPolicy, policy); err != nil {
		return err
	}
	deferPackHotPath.Store(policy.Enabled)
	return nil
}

func EnsureLogCompressPolicyConfig(ctx context.Context) error {
	return models.EnsureConfigIfMissing(ctx, models.KeyLogCompressPolicy, DefaultLogCompressPolicy())
}

// chatIOColumns 是参与压缩的三列，顺序即 SELECT / UPDATE 里的顺序。
var chatIOColumns = [...]string{"input", "of_string", "of_string_array"}

const colInput = 0
const colCount = len(chatIOColumns)

type compressMode struct {
	name, key     string
	filter, query string
}

func (m *compressMode) String() string { return m.name }

func newCompressMode(name, key, storage string) *compressMode {
	var matches []string
	for _, col := range chatIOColumns {
		matches = append(matches, fmt.Sprintf("typeof(%s) = '%s'", col, storage))
	}
	filter := "(" + strings.Join(matches, " OR ") + ")"
	query := fmt.Sprintf(`SELECT id, %s, %s FROM chat_ios
		WHERE deleted_at IS NULL AND id > ? AND id <= ? AND %s AND updated_at <= ?
		ORDER BY id LIMIT ?`, strings.Join(chatIOColumns[:], ", "), strings.Join(matches, ", "), filter)
	return &compressMode{name: name, key: key, filter: filter, query: query}
}

var (
	modePack        = newCompressMode("compress", models.KeyLogCompressState, "text")
	modeUnpack      = newCompressMode("decompress", models.KeyLogDecompressState, "blob")
	plaintextFilter = modePack.filter
	framedFilter    = modeUnpack.filter
)

// plaintextBytesExpr 是一行**还没压的那些列**的原文字节合计，逐列判形态。
var plaintextBytesExpr = func() string {
	var terms []string
	for _, col := range chatIOColumns {
		terms = append(terms, fmt.Sprintf("CASE WHEN typeof(%[1]s) = 'text' THEN length(CAST(%[1]s AS BLOB)) ELSE 0 END", col))
	}
	return strings.Join(terms, " + ")
}()

func DefaultLogCompressState() *models.LogCompressState {
	return &models.LogCompressState{Status: compressIdle}
}

func GetLogCompressState(ctx context.Context) (*models.LogCompressState, error) {
	return getCompressState(ctx, modePack)
}

func GetLogDecompressState(ctx context.Context) (*models.LogCompressState, error) {
	return getCompressState(ctx, modeUnpack)
}

func getCompressState(ctx context.Context, mode *compressMode) (*models.LogCompressState, error) {
	state, err := loadLogConfig(ctx, mode.key, mode.name+" state", DefaultLogCompressState())
	if err != nil {
		return nil, err
	}
	if state.Status == "" {
		state.Status = compressIdle
	}
	if mode == modePack && state.Status == compressDone {
		backfillCompressTotal(state)
	}
	return state, nil
}

func backfillCompressTotal(state *models.LogCompressState) {
	if state.BytesTotal == 0 && state.BytesBefore > 0 {
		state.BytesTotal = state.BytesBefore
	}
}

// saveCompressStateTx 把状态写进**迁移批次自己的事务**。
func saveCompressStateTx(tx *gorm.DB, mode *compressMode, state *models.LogCompressState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	db := tx.Session(&gorm.Session{NewDB: true})
	var row models.Config
	switch err := db.Where("key = ?", mode.key).First(&row).Error; {
	case err == nil:
		row.Value = string(raw)
		return db.Save(&row).Error
	case errors.Is(err, gorm.ErrRecordNotFound):
		return db.Create(&models.Config{Key: mode.key, Value: string(raw)}).Error
	default:
		return err
	}
}

func ShouldRescanFromZero(ctx context.Context) bool {
	state, err := GetLogCompressState(ctx)
	return err == nil && state.Status == compressDone
}

func RunLogCompress(ctx context.Context, full bool) (*models.LogCompressState, error) {
	return modePack.run(ctx, full, false)
}

func RunLogDecompress(ctx context.Context, full bool) (*models.LogCompressState, error) {
	return modeUnpack.run(ctx, full, false)
}

func StartLogCompress(ctx context.Context, full bool) error {
	_, err := modePack.run(ctx, full, true)
	return err
}

func StartLogDecompress(ctx context.Context, full bool) error {
	_, err := modeUnpack.run(ctx, full, true)
	return err
}

func (mode *compressMode) run(ctx context.Context, full, background bool) (*models.LogCompressState, error) {
	if !compressInFlight.CompareAndSwap(false, true) {
		return nil, fmt.Errorf("%w（%s）", ErrCompressRunning, mode)
	}
	compressPauseRequested.Store(false)
	run := func(ctx context.Context) (*models.LogCompressState, error) {
		defer compressInFlight.Store(false)
		state, err := runCompressMode(ctx, mode, full)
		if background && err != nil {
			slog.Error("log compress run failed", "error", err, "mode", mode)
		}
		return state, err
	}
	if !background {
		return run(ctx)
	}
	go run(context.WithoutCancel(ctx))
	return nil, nil
}

func startCompressState(ctx context.Context, mode *compressMode, full bool) (*models.LogCompressState, error) {
	state, err := getCompressState(ctx, mode)
	if err != nil {
		return nil, err
	}
	if full {
		state = &models.LogCompressState{BytesTotal: state.BytesTotal}
	} else if state.LastID > 0 {
		backfillCompressTotal(state)
	}
	db := models.DB.WithContext(ctx)
	if err := db.Raw(`SELECT COALESCE(MAX(id), 0) FROM chat_ios`).Row().Scan(&state.MaxID); err != nil {
		return nil, fmt.Errorf("read max id: %w", err)
	}
	query := fmt.Sprintf(`SELECT count(*), COALESCE(sum(%s), 0) FROM chat_ios
		WHERE deleted_at IS NULL AND id > ? AND id <= ? AND %s`, plaintextBytesExpr, mode.filter)
	var plainBytes int64
	if err := db.Raw(query, state.LastID, state.MaxID).Row().Scan(&state.TotalRows, &plainBytes); err != nil {
		return nil, fmt.Errorf("count candidates: %w", err)
	}
	state.TotalRows += state.Scanned
	if mode == modePack && state.LastID == 0 {
		state.BytesTotal = plainBytes
	}
	if state.StartedAt == "" {
		state.StartedAt = time.Now().Format(time.RFC3339)
	}
	state.FinishedAt = ""
	state.Status = compressRunning
	if err := saveLogConfig(ctx, mode.key, state); err != nil {
		return nil, err
	}
	slog.Info("log compress run started", "mode", mode.name, "full", full,
		"last_id", state.LastID, "max_id", state.MaxID, "total_rows", state.TotalRows, "bytes_total", state.BytesTotal)
	return state, nil
}

func runCompressMode(ctx context.Context, mode *compressMode, full bool) (*models.LogCompressState, error) {
	policy, err := GetLogCompressPolicy(ctx)
	if err != nil {
		return nil, err
	}
	state, err := startCompressState(ctx, mode, full)
	if err != nil {
		return nil, err
	}
	for !compressPauseRequested.Load() {
		rows, err := fetchCompressCandidates(ctx, mode, *policy, state.LastID, state.MaxID)
		if err != nil {
			return state, err
		}
		if len(rows) == 0 {
			state.Status = compressDone
			state.Attempts = 0
			state.LastError = ""
			state.FinishedAt = time.Now().Format(time.RFC3339)
			if err := saveLogConfig(ctx, mode.key, state); err != nil {
				return state, err
			}
			if mode == modeUnpack && full {
				if err := saveLogConfig(ctx, modePack.key, DefaultLogCompressState()); err != nil {
					return nil, err
				}
				slog.Info("log compress 水位随回滚复位", "mode", modePack.name)
			}
			slog.Info("log compress done", "mode", mode.name, "scanned", state.Scanned, "packed", state.Packed,
				"bytes_before", state.BytesBefore, "bytes_after", state.BytesAfter)
			return state, nil
		}
		if err := applyCompressBatch(ctx, mode, rows, state); err != nil {
			state.Attempts++
			state.LastError = err.Error()
			if state.Attempts >= compressMaxAttempts {
				state.Status = compressFailed
			}
			if saveErr := saveLogConfig(ctx, mode.key, state); saveErr != nil {
				slog.Error("save compress failure state failed", "error", saveErr)
			}
			slog.Error("log compress batch failed", "mode", mode.name, "attempts", state.Attempts,
				"last_id", state.LastID, "error", err)
			return state, err
		}
		sleepBetweenBatches(ctx, time.Duration(policy.BatchIntervalMs)*time.Millisecond, &compressPauseRequested)
	}
	paused, err := pauseCompressState(ctx, mode, state)
	if err == nil {
		slog.Info("log compress paused", "mode", mode.name, "last_id", state.LastID)
	}
	return paused, err
}

func sleepBetweenBatches(ctx context.Context, d time.Duration, stop *atomic.Bool) bool {
	if d <= 0 {
		return true
	}
	deadline := time.Now().Add(d)
	for !stop.Load() {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(remaining, 50*time.Millisecond)):
		}
	}
	return false
}

type compressRow struct {
	id     uint
	stored [colCount][]byte
	todo   [colCount]bool
	bytes  int64
}

func fetchCompressCandidates(ctx context.Context, mode *compressMode, policy models.LogCompressPolicy, lastID, maxID uint) ([]compressRow, error) {
	if pool, err := models.DB.DB(); err == nil && (sqlitex.Waiting(pool) || theLogWriter.pending.Load() > 0) {
		policy.BatchRows = min(policy.BatchRows, 16)
		policy.BatchBytes = min(policy.BatchBytes, 4<<20)
	}
	cutoff := time.Now().Add(-time.Duration(policy.QuiesceSec) * time.Second)
	rows, err := models.DB.WithContext(ctx).Raw(mode.query, lastID, maxID, cutoff, policy.BatchRows).Rows()
	if err != nil {
		return nil, fmt.Errorf("fetch candidates: %w", err)
	}
	defer rows.Close()
	var out []compressRow
	var total int64
	var r compressRow
	var dest [1 + 2*colCount]any
	dest[0] = &r.id
	for i := range chatIOColumns {
		dest[1+i] = &r.stored[i]
		dest[1+colCount+i] = &r.todo[i]
	}
	for rows.Next() {
		r.bytes = 0
		if err := rows.Scan(dest[:]...); err != nil {
			return nil, fmt.Errorf("scan candidate: %w", err)
		}
		for c, todo := range r.todo {
			if todo {
				r.bytes += int64(len(r.stored[c]))
			}
		}
		total += r.bytes
		if len(out) > 0 && total > policy.BatchBytes {
			break
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate candidates: %w", err)
	}
	return out, nil
}

type columnValue struct {
	value []byte
	set   bool
}

type columnPatch [colCount]columnValue

func packColumn(r compressRow, c int, packed []byte) columnValue {
	if len(r.stored[c]) == 0 {
		return columnValue{set: r.todo[c]} // 空的 TEXT → NULL
	}
	return columnValue{value: packed, set: r.todo[c] && packed != nil}
}

func unpackColumns(ctx context.Context, tx *gorm.DB, rows []compressRow, patches []columnPatch) error {
	for i, r := range rows {
		for c, todo := range r.todo {
			if !todo {
				continue
			}
			var plain []byte
			var err error
			if c == colInput {
				plain, err = models.UnpackBody(ctx, tx, r.stored[c])
			} else {
				plain, err = models.UnpackColumnValue(r.stored[c])
			}
			if err != nil {
				return fmt.Errorf("unpack chat_io %d %s: %w", r.id, chatIOColumns[c], err)
			}
			if plain != nil && !bytes.Equal(plain, r.stored[c]) {
				patches[i][c] = columnValue{value: plain, set: true}
			}
		}
	}
	return nil
}

func applyCompressBatch(ctx context.Context, mode *compressMode, rows []compressRow, state *models.LogCompressState) error {
	patches := make([]columnPatch, len(rows))
	var prepared *models.PreparedBodies
	if mode == modePack {
		inputs := make([][]byte, len(rows))
		for i, r := range rows {
			inputs[i] = r.stored[colInput]
		}
		var err error
		prepared, err = models.PrepareBodies(ctx, models.DB, inputs)
		if err != nil {
			return err
		}
		for i, r := range rows {
			for c := colInput + 1; c < colCount; c++ {
				patches[i][c] = packColumn(r, c, models.PackColumnValue(r.stored[c]))
			}
		}
	}

	// 锁必须在**事务之外、之前**取。
	maintenanceMu.Lock()
	defer maintenanceMu.Unlock()
	next := *state // 值拷贝：提交成功才生效
	err := models.DB.WithContext(sqlitex.Maintenance(ctx)).Transaction(func(tx *gorm.DB) error {
		if mode == modePack {
			packed, err := prepared.Commit(ctx, tx)
			if err != nil {
				return err
			}
			for i, r := range rows {
				patches[i][colInput] = packColumn(r, colInput, packed[i])
			}
		} else if err := unpackColumns(ctx, tx, rows, patches); err != nil {
			return err
		}
		for i, r := range rows {
			if err := r.apply(ctx, tx, patches[i], &next); err != nil {
				return err
			}
		}
		next.Attempts = 0
		next.LastError = ""
		return saveCompressStateTx(tx, mode, &next)
	})
	if err == nil {
		*state = next
	}
	return err
}

func (r compressRow) apply(ctx context.Context, tx *gorm.DB, patches columnPatch, next *models.LogCompressState) error {
	changed := false
	next.LastID = r.id
	next.Scanned++
	next.BytesBefore += r.bytes
	next.BytesAfter += r.bytes
	for c, patch := range patches {
		if !patch.set {
			continue
		}
		q := fmt.Sprintf(`UPDATE chat_ios SET %s = ? WHERE id = ?`, chatIOColumns[c])
		if err := tx.WithContext(ctx).Exec(q, models.BodyBytes(patch.value), r.id).Error; err != nil {
			return fmt.Errorf("rewrite chat_io %d %s: %w", r.id, chatIOColumns[c], err)
		}
		changed = true
		next.BytesAfter += int64(len(patch.value) - len(r.stored[c]))
	}
	if changed {
		next.Packed++
	} else {
		next.Skipped++
	}
	return nil
}

func CompressRunning() bool { return compressInFlight.Load() }

func RecordBackup(ctx context.Context, rec models.LogCompressBackup) error {
	return saveLogConfig(ctx, models.KeyLogCompressBackup, rec)
}

func pauseCompressState(ctx context.Context, mode *compressMode, state *models.LogCompressState) (*models.LogCompressState, error) {
	state.Status = compressPaused
	if err := saveLogConfig(ctx, mode.key, state); err != nil {
		return nil, err
	}
	return state, nil
}

func PauseLogCompress(ctx context.Context) (*models.LogCompressState, error) {
	compressPauseRequested.Store(true)
	state, err := GetLogCompressState(ctx)
	if err != nil {
		return nil, err
	}
	if !CompressRunning() && state.Status == compressRunning {
		return pauseCompressState(ctx, modePack, state)
	}
	return state, nil
}

func VerifyBackup(path string, dbSize int64) models.LogCompressBackup {
	rec := models.LogCompressBackup{Path: path, At: time.Now().Format(time.RFC3339), Source: "manual"}
	info, err := os.Stat(path)
	if err != nil {
		rec.Source = "missing"
		return rec
	}
	rec.Size = info.Size()
	rec.MTime = info.ModTime().Format(time.RFC3339)
	if rec.Size < dbSize {
		rec.Source = "stale"
	}
	return rec
}

func StartLogCompressScheduler(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(compressCheckInterval)
		defer ticker.Stop()
		for {
			scheduleCompress(ctx)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func scheduleCompress(ctx context.Context) {
	policy, err := GetLogCompressPolicy(ctx)
	if err != nil {
		slog.Error("load log compress policy failed", "error", err)
		return
	}
	deferPackHotPath.Store(policy.Enabled)
	if !policy.Enabled {
		return
	}
	state, err := GetLogCompressState(ctx)
	if err != nil {
		slog.Error("load log compress state failed", "error", err)
		return
	}
	if state.Status == compressPaused || state.Status == compressFailed {
		return
	}
	if _, err := RunLogCompress(ctx, false); err != nil && !errors.Is(err, ErrCompressRunning) {
		slog.Error("scheduled log compress failed", "error", err)
	}
}

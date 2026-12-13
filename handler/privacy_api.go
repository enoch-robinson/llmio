package handler

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/privacy"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
	"golang.org/x/time/rate"
)

func RegisterPrivacy(api *gin.RouterGroup, authenticated bool) {
	r := api.Group("/privacy", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if !authenticated {
			c.AbortWithStatusJSON(403, gin.H{"message": "TOKEN required"})
			return
		}
	})
	r.GET("/coverage", privacyCoverage)
	r.GET("/policies", privacyPolicies)
	r.PUT("/policies/current", savePrivacy)
	r.POST("/preview", previewPrivacy)
	r.POST("/validate", func(c *gin.Context) {
		var req struct {
			Config privacy.Config `json:"config"`
		}
		if !privacyPayload(c, &req) {
			return
		}
		// Validate a private copy so masked fields never get expanded in the reply.
		raw, _ := json.Marshal(req.Config)
		var cfg privacy.Config
		if json.Unmarshal(raw, &cfg) != nil {
			c.AbortWithStatus(400)
			return
		}
		if _, err := service.PreviewEngine(models.DB.WithContext(c.Request.Context()), cfg); err != nil {
			c.AbortWithStatus(400)
			return
		}
		common.Success(c, req)
	})
	r.GET("/events", privacyEvents)
	r.GET("/stats", privacyStats)
	r.DELETE("/events", func(c *gin.Context) {
		if err := models.DB.WithContext(c.Request.Context()).Where("created_at <= ?", time.Now()).Delete(&models.PrivacyEvent{}).Error; err != nil {
			c.AbortWithStatus(500)
			return
		}
		common.Success(c, true)
	})
	r.GET("/health", func(c *gin.Context) {
		ner, ocr := privacy.DetectorHealth(c.Request.Context())
		common.Success(c, gin.H{"enabled": service.PrivacyEngine().Active(), "detector_socket": ner || ocr, "ner": ner, "ocr": ocr, "audit_lost": service.AuditLost()})
	})
}

func privacyCoverage(c *gin.Context) {
	scope := c.Query("scope")
	if scope != "models" && scope != "provider_ids" && scope != "auth_key_ids" && scope != "association_ids" {
		c.AbortWithStatus(400)
		return
	}
	db := models.DB.WithContext(c.Request.Context())
	engine := service.PrivacyEngine()
	routes, err := service.PrivacyRoutes(db)
	if err != nil || engine == nil {
		c.AbortWithStatus(503)
		return
	}
	result := map[uint]privacy.Coverage{}
	if scope == "auth_key_ids" {
		var keys []models.AuthKey
		if db.Select("id", "allow_all", "models").Find(&keys).Error != nil {
			c.AbortWithStatus(503)
			return
		}
		result = service.KeyCoverage(engine, routes, keys)
	} else {
		for _, route := range routes {
			if !route.Enabled {
				continue
			}
			id := route.ModelID
			if scope == "provider_ids" {
				id = route.ProviderID
			} else if scope == "association_ids" {
				id = route.ID
			}
			summary := result[id]
			engine.AddRoute(&summary, scope, 0, route.Model, route.ProviderID, route.ID)
			result[id] = summary
		}
	}
	common.Success(c, gin.H{"version": engine.Version, "items": result})
}

func privacyPolicies(c *gin.Context) {
	db := models.DB.WithContext(c.Request.Context())
	cfg, v, err := service.PublicPrivacy(db)
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	destinations, err := service.PrivacyDestinations(db)
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	routes, err := service.PrivacyRoutes(db)
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	var rows []models.PrivacyRevision
	if db.Select("version", "created_at", "policies", "destinations", "rollback").Order("version desc").Limit(20).Find(&rows).Error != nil {
		c.AbortWithStatus(503)
		return
	}
	c.Header("ETag", `"`+strconv.Itoa(int(v))+`"`)
	common.Success(c, gin.H{"version": v, "config": cfg, "destinations": destinations, "routes": routes, "history": rows})
}
func privacyPayload(c *gin.Context, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 512<<10))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil || dec.Decode(new(any)) != io.EOF {
		c.AbortWithStatusJSON(400, gin.H{"message": "Invalid privacy configuration"})
		return false
	}
	return true
}
func savePrivacy(c *gin.Context) {
	version, err := strconv.ParseUint(strings.Trim(c.GetHeader("If-Match"), `"`), 10, 64)
	if err != nil {
		c.AbortWithStatus(428)
		return
	}
	var req struct {
		Config   privacy.Config `json:"config"`
		Rollback uint           `json:"rollback"`
	}
	if !privacyPayload(c, &req) {
		return
	}
	v, err := service.PublishPrivacy(models.DB.WithContext(c.Request.Context()), req.Config, uint(version), req.Rollback)
	if errors.Is(err, service.ErrRevision) {
		c.AbortWithStatus(409)
		return
	}
	if err != nil {
		common.Error(c, 400, "Unable to publish: check rules, destinations and key storage")
		return
	}
	common.Success(c, gin.H{"version": v})
}

var previewLimit = rate.NewLimiter(5, 10)
var previewSlots = make(chan struct{}, 2)

func previewPrivacy(c *gin.Context) {
	if !previewLimit.Allow() {
		c.AbortWithStatus(429)
		return
	}
	select {
	case previewSlots <- struct{}{}:
		defer func() { <-previewSlots }()
	default:
		c.AbortWithStatus(429)
		return
	}
	var req struct {
		Config       privacy.Config `json:"config"`
		Key          uint           `json:"key_id"`
		Model        string         `json:"model"`
		Sample       string         `json:"sample"`
		Document     bool           `json:"document"`
		SettingsOnly bool           `json:"settings_only"`
		Association  uint           `json:"association_id"`
	}
	if !privacyPayload(c, &req) {
		return
	}
	ctx := c.Request.Context()
	db := models.DB.WithContext(ctx)
	e, err := service.PreviewEngine(db, req.Config)
	if err != nil {
		common.Error(c, 400, "Invalid preview policy")
		return
	}
	p := e.MatchRequest(req.Key, req.Model)
	if p == nil {
		common.Success(c, gin.H{"action": "off"})
		return
	}
	// Resolve the draft without scanning content. Do not infer authorization
	// or content-dependent routing from these settings.
	if req.SettingsOnly {
		if req.Model == "" {
			c.AbortWithStatus(400)
			return
		}
		if req.Association != 0 {
			routes, err := service.PrivacyRoutes(db)
			if err != nil {
				c.AbortWithStatus(503)
				return
			}
			i := slices.IndexFunc(routes, func(r service.PrivacyRoute) bool {
				return r.Enabled && r.ID == req.Association && r.Model == req.Model
			})
			if i < 0 {
				c.AbortWithStatus(400)
				return
			}
			p = p.ForRoute(routes[i].ProviderID, req.Association)
		} else if p.HasRoutes() {
			common.Success(c, gin.H{"action": "select_route"})
			return
		}
		if !p.HasBaseline() {
			common.Success(c, gin.H{"action": "off"})
			return
		}
		mode := "observe"
		if p.Enforce {
			mode = "enforce"
		}
		common.Success(c, gin.H{"action": mode, "policies": p.Sources(), "restore_allowed": p.RestoreText, "sanitized_log_allowed": p.Store})
		return
	}
	inspect := func(plan *privacy.Plan) (string, error) {
		if req.Document {
			safe, err := plan.PreviewDocument(ctx, []byte(req.Sample))
			return string(safe), err
		}
		return plan.Preview(ctx, req.Sample)
	}
	var out string
	if !p.HasRoutes() || p.NeedsPreflight() {
		out, err = inspect(p)
	}
	target := req.Model
	if p.Route != "" {
		target = p.Route
	}
	eligible := []uint{}
	if err == nil && (target != "" || p.HasRoutes() || req.Association != 0) {
		links, queryErr := service.PrivacyRoutes(db)
		if queryErr != nil {
			c.AbortWithStatus(503)
			return
		}
		endpoints, queryErr := service.PrivacyDestinations(db)
		if queryErr != nil {
			c.AbortWithStatus(503)
			return
		}
		domains := map[uint]string{}
		for _, d := range endpoints {
			domains[d.Provider] = p.Domain(d.Provider, d.Protocol, d.BaseURL, d.ProxyHash)
		}
		for _, link := range links {
			domain, ok := domains[link.ProviderID]
			if !ok || !link.Enabled || link.Model != target || req.Association != 0 && req.Association != link.ID ||
				!p.PermitsCandidate(domain, link.ProviderID, link.ID) {
				continue
			}
			if req.Association != 0 && p.HasRoutes() {
				p = p.ForRoute(link.ProviderID, link.ID)
				if !p.HasBaseline() {
					common.Success(c, gin.H{"action": "off", "eligible": []uint{link.ID}})
					return
				}
				out, err = inspect(p)
				if err != nil {
					break
				}
				if !p.Permits(domain, link.ID) {
					err = privacy.Unavailable
					break
				}
			}
			eligible = append(eligible, link.ID)
		}
		if p.HasRoutes() && req.Association == 0 {
			// Do not echo a sample under an incomplete set of masking rules.
			common.Success(c, gin.H{"action": "select_route", "eligible": eligible, "route_to": p.Route})
			return
		}
		if req.Association != 0 && len(eligible) == 0 && err == nil {
			err = privacy.Unavailable
		}
	}
	decision := "pass"
	switch {
	case errors.Is(err, privacy.Blocked):
		decision = "block"
		out = ""
	case err != nil:
		decision = "unavailable"
		out = ""
	case !p.Enforce:
		decision = "observe"
	case p.Masked > 0:
		decision = "mask"
	case p.Restricted():
		decision = "trusted_only"
	case p.Warned > 0:
		decision = "warn"
	}
	result := gin.H{"policies": p.Sources(), "action": decision, "masked": out, "counts": p.Counts, "route_to": p.Route, "partial": p.Partial, "restricted": p.Restricted(), "eligible": eligible}
	if err == nil {
		result["restore_allowed"] = p.RestoreText
		result["sanitized_log_allowed"] = p.Store
		result["masked_credentials"] = p.MaskedCredentialCounts()
	}
	common.Success(c, result)
}
func privacyEvents(c *gin.Context) {
	var rows []models.PrivacyEvent
	db := models.DB.WithContext(c.Request.Context())
	for _, field := range []string{"key_id", "model", "domain", "trace", "outcome", "protocol", "provider_id", "association_id"} {
		if v := c.Query(field); v != "" {
			db = db.Where(field+" = ?", v)
		}
	}
	if db.Order("created_at desc").Limit(100).Find(&rows).Error != nil {
		c.AbortWithStatus(503)
		return
	}
	common.Success(c, rows)
}
func privacyStats(c *gin.Context) {
	var out struct {
		Checked    int64  `json:"checked"`
		Masked     int64  `json:"masked"`
		Blocked    int64  `json:"blocked"`
		Partial    int64  `json:"partial"`
		Restored   int64  `json:"restored"`
		AuditLost  uint64 `json:"audit_lost"`
		LogDropped uint64 `json:"log_queue_drops"`
		LogFailed  uint64 `json:"log_write_failures"`
		Samples    int    `json:"inspect_samples"`
		P50        *int64 `json:"inspect_p50_us,omitempty"`
		P95        *int64 `json:"inspect_p95_us,omitempty"`
		P99        *int64 `json:"inspect_p99_us,omitempty"`
	}
	days := 7
	if c.Query("days") == "30" {
		days = 30
	}
	db := models.DB.WithContext(c.Request.Context())
	since := time.Now().AddDate(0, 0, -days)
	err := db.Model(&models.PrivacyEvent{}).
		Select(`COUNT(*) checked, COALESCE(SUM(masked),0) masked, COALESCE(SUM(outcome='privacy_blocked'),0) blocked, COALESCE(SUM(partial),0) partial, COALESCE(SUM(restored),0) restored`).
		Where("created_at >= ?", since).Scan(&out).Error
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	// Bound the percentile sample and sort on the management request only.
	// No extra synchronization or allocations on the forwarding path.
	var recent []int64
	if err := db.Model(&models.PrivacyEvent{}).Where("created_at >= ?", since).
		Order("created_at DESC, rowid DESC").Limit(4096).Pluck("inspect_us", &recent).Error; err != nil {
		c.AbortWithStatus(503)
		return
	}
	out.AuditLost = service.AuditLost()
	out.LogDropped = service.LogQueueDrops()
	out.LogFailed = service.LogWriteFailures()
	out.Samples = len(recent)
	if len(recent) > 0 {
		slices.Sort(recent)
		quantile := func(p int) *int64 { return new(recent[(p*len(recent)-1)/100]) }
		out.P50, out.P95, out.P99 = quantile(50), quantile(95), quantile(99)
	}
	common.Success(c, out)
}

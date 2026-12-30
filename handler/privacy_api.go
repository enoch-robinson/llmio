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
	"gorm.io/gorm"
)

func RegisterPrivacy(api *gin.RouterGroup, authenticated bool) {
	r := api.Group("/privacy", func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		if !authenticated {
			c.AbortWithStatusJSON(403, gin.H{"message": "TOKEN required"})
			return
		}
	})
	r.GET("/status", func(c *gin.Context) {
		engine := service.PrivacyEngine()
		if engine == nil {
			c.AbortWithStatus(503)
			return
		}
		common.Success(c, gin.H{"version": engine.Version})
	})
	analysis := make(chan struct{}, 1)
	r.POST("/analyze/:id", func(c *gin.Context) {
		select {
		case analysis <- struct{}{}:
			defer func() { <-analysis }()
		default:
			c.AbortWithStatus(429)
			return
		}
		analyzeStoredInput(c)
	})
	r.GET("/coverage", privacyCoverage)
	r.GET("/policies", privacyPolicies)
	r.GET("/policies/:version/limits", privacyRevisionLimits)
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
	r.PUT("/events/:trace/feedback/:index", privacyFeedback)
	r.GET("/events/:trace/original/:index", func(c *gin.Context) {
		index, err := strconv.Atoi(c.Param("index"))
		if err != nil || index < 0 || index >= 100 {
			c.AbortWithStatus(400)
			return
		}
		item, err := service.PrivacyOriginal(models.DB.WithContext(c.Request.Context()), c.Param("trace"), index)
		privacyOriginalResponse(c, item, err)
	})
	r.POST("/events/:trace/originals", privacyOriginals)
	// Keep concurrent dashboard scans from occupying the SQLite pool.
	stats := make(chan struct{}, 1)
	r.GET("/stats", func(c *gin.Context) {
		select {
		case stats <- struct{}{}:
			defer func() { <-stats }()
			privacyStats(c)
		case <-c.Request.Context().Done():
			c.AbortWithStatus(503)
		}
	})
	r.DELETE("/events", func(c *gin.Context) {
		if err := service.DeletePrivacyEvents(c.Request.Context(), models.DB, time.Now(), true); err != nil {
			c.AbortWithStatus(500)
			return
		}
		common.Success(c, true)
	})
	r.GET("/health", func(c *gin.Context) {
		ocr := privacy.DetectorHealth(c.Request.Context())
		common.Success(c, gin.H{"enabled": service.PrivacyEngine().Active(), "ocr": ocr, "audit_lost": service.AuditLost()})
	})
}

func analyzeStoredInput(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, strconv.IntSize)
	if err != nil || id == 0 {
		c.AbortWithStatus(400)
		return
	}
	ctx := c.Request.Context()
	db := models.DB.WithContext(ctx)
	logs := db.Model(&models.ChatLog{}).Select("id").Where("id = ? AND chat_io = ?", id, true)
	var row models.ChatIO
	err = db.Select("input").Where("log_id IN (?)", logs).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && len(row.Input) == 0 {
		c.AbortWithStatus(404)
		return
	}
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	result, err := privacy.Analyze(ctx, row.Input)
	if err != nil {
		switch {
		case errors.Is(err, privacy.Limit):
			c.AbortWithStatus(413)
		case errors.Is(err, privacy.Invalid), errors.Is(err, privacy.Opaque):
			c.AbortWithStatus(422)
		default:
			c.AbortWithStatus(503)
		}
		return
	}
	common.Success(c, result)
}

func privacyOriginalResponse(c *gin.Context, data any, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.AbortWithStatus(404)
		return
	}
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	common.Success(c, data)
}

func privacyOriginals(c *gin.Context) {
	var req struct {
		Indices []*int `json:"indices"` // Reject null rather than treating it as index zero.
	}
	dec := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4<<10))
	dec.DisallowUnknownFields()
	var seen [100]bool
	if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || len(req.Indices) == 0 || len(req.Indices) > len(seen) {
		c.AbortWithStatus(400)
		return
	}
	indices := make([]int, len(req.Indices))
	for i, index := range req.Indices {
		if index == nil || *index < 0 || *index >= len(seen) || seen[*index] {
			c.AbortWithStatus(400)
			return
		}
		seen[*index] = true
		indices[i] = *index
	}
	items, err := service.PrivacyOriginals(models.DB.WithContext(c.Request.Context()), c.Param("trace"), indices)
	privacyOriginalResponse(c, items, err)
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

func privacyRevisionLimits(c *gin.Context) {
	version, err := strconv.ParseUint(c.Param("version"), 10, strconv.IntSize-1)
	if err != nil || version == 0 {
		c.AbortWithStatus(400)
		return
	}
	limits, err := service.PrivacyRevisionLimits(models.DB.WithContext(c.Request.Context()), uint(version))
	if errors.Is(err, service.ErrRevision) {
		c.AbortWithStatus(404)
		return
	}
	if err != nil {
		c.AbortWithStatus(503)
		return
	}
	common.Success(c, limits)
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

// Feedback stores only indices into immutable, expiring masked detail rows.
// It never changes policy actions or requests the encrypted originals.
func privacyFeedback(c *gin.Context) {
	i, err := strconv.Atoi(c.Param("index"))
	if err != nil || i < 0 || i >= 100 {
		c.AbortWithStatus(400)
		return
	}
	var req struct {
		FalsePositive *bool `json:"false_positive"`
	}
	if !privacyPayload(c, &req) {
		return
	}
	if req.FalsePositive == nil {
		c.AbortWithStatus(400)
		return
	}
	db := models.DB.WithContext(c.Request.Context())
	var ev models.PrivacyEvent
	err = db.Select("trace", "details", "false_positives").Where("trace = ? AND details_until > ?", c.Param("trace"), time.Now()).Take(&ev).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.AbortWithStatus(404)
		return
	}
	var hits []json.RawMessage
	var marks []int
	if err != nil || json.Unmarshal(ev.Details, &hits) != nil || len(ev.FalsePositives) > 0 && json.Unmarshal(ev.FalsePositives, &marks) != nil {
		c.AbortWithStatus(503)
		return
	}
	if i >= len(hits) {
		c.AbortWithStatus(400)
		return
	}
	pos, found := slices.BinarySearch(marks, i)
	if found != *req.FalsePositive {
		if found {
			marks = slices.Delete(marks, pos, pos+1)
		} else {
			marks = slices.Insert(marks, pos, i)
		}
		var next any
		if len(marks) > 0 {
			next, _ = json.Marshal(marks)
		}
		q := db.Model(&ev).Where("details_until > ?", time.Now())
		if ev.FalsePositives == nil {
			q = q.Where("false_positives IS NULL")
		} else {
			q = q.Where("false_positives = ?", []byte(ev.FalsePositives))
		}
		result := q.Update("false_positives", next)
		if result.Error != nil {
			c.AbortWithStatus(503)
			return
		}
		if result.RowsAffected != 1 {
			c.AbortWithStatus(409)
			return
		}
	}
	common.Success(c, gin.H{"false_positive": *req.FalsePositive})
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
		Config                   privacy.Config `json:"config"`
		Rollback                 uint           `json:"rollback"`
		SupportsUncheckedDomains bool           `json:"supports_unchecked_domains"`
	}
	if !privacyPayload(c, &req) {
		return
	}
	v, err := service.PublishPrivacyForClient(models.DB.WithContext(c.Request.Context()), req.Config, uint(version), req.Rollback, req.SupportsUncheckedDomains)
	if errors.Is(err, service.ErrRevision) {
		c.AbortWithStatus(409)
		return
	}
	if errors.Is(err, service.ErrUncheckedDomainsRequired) {
		c.AbortWithStatusJSON(http.StatusPreconditionRequired, gin.H{"message": service.ErrUncheckedDomainsRequired.Error()})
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
		common.Success(c, gin.H{"action": mode, "policies": p.Sources(), "restore_allowed": p.RestoreText})
		return
	}
	inspect := func(plan *privacy.Plan) error {
		if req.Document {
			return plan.PreviewDocument(ctx, []byte(req.Sample))
		}
		return plan.Preview(ctx, req.Sample)
	}
	if !p.HasRoutes() || p.NeedsPreflight() {
		err = inspect(p)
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
				err = inspect(p)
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
	case err != nil:
		decision = "unavailable"
	case !p.Enforce:
		decision = "observe"
	case p.Masked > 0:
		decision = "mask"
	case p.Restricted():
		decision = "trusted_only"
	case p.Warned > 0:
		decision = "warn"
	}
	result := gin.H{"policies": p.Sources(), "action": decision, "counts": p.Counts, "route_to": p.Route, "partial": p.Partial, "restricted": p.Restricted(), "eligible": eligible}
	if len(p.Issues) > 0 {
		result["issues"] = p.Issues
	}
	var failure *privacy.Failure
	if errors.As(err, &failure) {
		result["error_code"] = failure.Code
		result["http_status"] = failure.Status
	}
	result["replacements"] = p.Masked
	if err == nil {
		changes, omitted := p.PreviewChanges()
		if len(changes) > 0 {
			result["changes"] = changes
		}
		if omitted > 0 {
			result["changes_omitted"] = omitted
		}
		result["restore_allowed"] = p.RestoreText
		result["masked_credentials"] = p.MaskedCredentialCounts()
		if !p.Partial {
			result["decisions"] = p.PreviewDecisions()
		}
	}
	common.Success(c, result)
}

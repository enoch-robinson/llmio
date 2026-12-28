package handler

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/atopos31/llmio/common"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/service"
	"github.com/gin-gonic/gin"
)

func GetPeakCalendar(c *gin.Context) {
	common.Success(c, service.GetPeakCalendar(c.Request.Context()))
}

func bindPeak[T any](c *gin.Context, req *T, validate func(T) error) bool {
	if err := c.ShouldBindJSON(req); err != nil {
		common.BadRequest(c, "Invalid request: "+err.Error())
		return false
	}
	if err := validate(*req); err != nil {
		common.BadRequest(c, err.Error())
		return false
	}
	return true
}

func UpdatePeakCalendar(c *gin.Context) {
	var req models.PeakCalendar
	if !bindPeak(c, &req, validatePeakCalendar) {
		return
	}
	if err := service.SavePeakCalendar(c.Request.Context(), req); err != nil {
		common.InternalServerError(c, "Failed to save peak calendar: "+err.Error())
		return
	}
	GetPeakCalendar(c)
}

func peakQueryInt(c *gin.Context, key string, fallback, low, high int) (int, bool) {
	raw := strings.TrimSpace(c.Query(key))
	if raw == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < low || n > high {
		common.BadRequest(c, fmt.Sprintf("%s must be between %d and %d", key, low, high))
		return 0, false
	}
	return n, true
}

func PreviewPeakTerms(c *gin.Context) {
	var req models.PeakTerms
	if !bindPeak(c, &req, validatePeakTerms) {
		return
	}
	days, ok := peakQueryInt(c, "days", 7, 1, 31)
	if !ok {
		return
	}
	cal := service.GetPeakCalendar(c.Request.Context())
	resolver := service.NewPeakResolver(req, cal)
	common.Success(c, gin.H{
		"timezone": cal.Timezone,
		"points":   service.PreviewSchedule(resolver, time.Now(), days),
	})
}

func SyncPeakHolidays(c *gin.Context) {
	year, ok := peakQueryInt(c, "year", time.Now().Year(), 2000, 2100)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 30*time.Second)
	defer cancel()

	cfg, count, err := service.SyncHolidays(ctx, year, nil)
	if err != nil {
		// 用 502 而非 500：失败来自外部数据源，不是本服务的内部错误
		c.JSON(http.StatusBadGateway, common.Response{
			Code:    http.StatusBadGateway,
			Message: "Failed to sync holidays: " + err.Error(),
		})
		return
	}

	common.SuccessWithMessage(c, "synced", gin.H{
		"year":     year,
		"count":    count,
		"source":   cfg.HolidaySource,
		"syncedAt": cfg.HolidaySyncedAt,
		"calendar": cfg,
	})
}

// validatePeakTerms 校验峰谷条款，尽量在写入前拦下会静默出错的配置。
func validatePeakTerms(terms models.PeakTerms) error {
	for i, p := range terms.Periods {
		start, err := service.ParseClock(p.Start)
		if err != nil {
			return fmt.Errorf("period %d (%s): start %w", i+1, p.Name, err)
		}
		end, err := service.ParseClock(p.End)
		if err != nil {
			return fmt.Errorf("period %d (%s): end %w", i+1, p.Name, err)
		}
		if start == end {
			return fmt.Errorf("period %d (%s): start and end are the same, which would cover the whole day", i+1, p.Name)
		}
		if err := validateWeekdays(p.Days); err != nil {
			return fmt.Errorf("period %d (%s): %w", i+1, p.Name, err)
		}
	}
	return nil
}

func validateWeekdays(days []int) error {
	for _, d := range days {
		if d < 0 || d > 6 {
			return fmt.Errorf("weekday %d out of range (0=Sunday, 6=Saturday)", d)
		}
	}
	return nil
}

func validatePeakCalendar(cal models.PeakCalendar) error {
	if err := validateWeekdays(cal.Weekdays); err != nil {
		return err
	}
	for date, v := range cal.DateOverrides {
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return fmt.Errorf("invalid date override key %q: expected YYYY-MM-DD", date)
		}
		if v != models.DateOverrideWork && v != models.DateOverrideRest {
			return fmt.Errorf("invalid date override for %s: %q (expected %q or %q)",
				date, v, models.DateOverrideWork, models.DateOverrideRest)
		}
	}
	if cal.Timezone != "" {
		if _, err := time.LoadLocation(cal.Timezone); err != nil {
			return fmt.Errorf("invalid timezone %q", cal.Timezone)
		}
	}
	return nil
}

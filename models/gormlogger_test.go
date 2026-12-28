package models

import (
	"errors"
	"log"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestGormLogger(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		age  time.Duration
		want string
	}{
		{"正常未命中", gorm.ErrRecordNotFound, 0, ""},
		{"慢查询未命中", gorm.ErrRecordNotFound, time.Second, "SLOW SQL"},
		{"其他错误", errors.New("no such table"), 0, "no such table"},
		{"慢查询", nil, time.Second, "SLOW SQL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf strings.Builder
			logger := newGormLoggerWith(log.New(&buf, "", 0))
			logger.Trace(t.Context(), time.Now().Add(-tc.age), func() (string, int64) {
				return "SELECT * FROM chat_ios WHERE log_id = ?", 0
			}, tc.err)
			got := buf.String()
			if tc.want == "" && got != "" || tc.want != "" && (!strings.Contains(got, tc.want) || !strings.Contains(got, "chat_ios")) {
				t.Errorf("日志应包含 %q，实得 %q", tc.want, got)
			}
		})
	}
}

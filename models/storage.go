package models

import (
	"github.com/atopos31/llmio/pkg/env"
	"gorm.io/gorm"
)

const (
	AutoVacuumNone        = 0
	AutoVacuumIncremental = 2
	StorageRebuildEnv     = "DB_AUTO_VACUUM_REBUILD"
	DBVacuumEnv           = "DB_VACUUM"
)

// 只有显式 on 才允许重建已有库；默认仅在建库时启用增量回收。
func StorageRebuildMode() string {
	switch v := env.GetWithDefault(StorageRebuildEnv, "auto"); v {
	case "off", "on":
		return v
	default:
		return "auto"
	}
}

func ReadAutoVacuum(db *gorm.DB) (int64, error) {
	var mode int64
	err := db.Raw("PRAGMA auto_vacuum").Row().Scan(&mode)
	return mode, err
}

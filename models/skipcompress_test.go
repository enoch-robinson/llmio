package models

import (
	"bytes"
	"testing"

	"gorm.io/gorm"
)

func writeClassicInput(t *testing.T, db *gorm.DB, row ChatIO, kind string) uint {
	t.Helper()
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("写 IO 失败：%v", err)
	}
	checkInputType(t, db, row.ID, kind)
	return row.ID
}

func TestChatIO_SkipCompressStoresPlaintext(t *testing.T) {
	db := openCompressDB(t)
	before := blockCount(t, db)
	raw := BodyBytes(bigText(2000))
	id := writeClassicInput(t, db, ChatIO{LogId: 1, Input: raw, SkipCompress: true}, "text")
	if got := blockCount(t, db); got != before {
		t.Fatalf("降级后不应新增块，%d → %d", before, got)
	}
	var back ChatIO
	if err := db.First(&back, id).Error; err != nil {
		t.Fatalf("读回失败：%v", err)
	}
	if !bytes.Equal(back.Input, raw) {
		t.Fatalf("降级后正文不一致：%d vs %d 字节", len(back.Input), len(raw))
	}
}

func TestChatIO_DefaultPathUsesBlocks(t *testing.T) {
	db := openCompressDB(t)
	before := blockCount(t, db)
	writeClassicInput(t, db, ChatIO{LogId: 2, Input: BodyBytes(bigText(2000))}, "blob")
	if got := blockCount(t, db); got <= before {
		t.Fatalf("默认路径应写入块表，块数没有增加：%d → %d", before, got)
	}
}

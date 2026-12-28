package models

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/atopos31/llmio/pkg/compress"
	"gorm.io/gorm/schema"
)

const serializerCompress = "compress"

func init() {
	schema.RegisterSerializer(serializerCompress, compressSerializer{})
}

type compressSerializer struct{}

// GORM 日志可能再次取值，已是帧的内容必须原样写回。
func (compressSerializer) Value(_ context.Context, field *schema.Field, _ reflect.Value, fieldValue any) (any, error) {
	plain, err := plainBytes(fieldValue)
	if err != nil {
		return nil, fmt.Errorf("compress: %s 列无法序列化: %w", field.DBName, err)
	}
	if frame := PackColumnValue(plain); frame != nil {
		return frame, nil
	}
	return BodyBytes(plain).Value()
}

func isPlainBody(b []byte) bool {
	return len(b) > 0 && !compress.LooksLikeFrame(b)
}

// PackColumnValue 只返回通过自检且比原文小的逐行帧。nil 表示迁移不动该列，写入保留原值。
func PackColumnValue(plain []byte) []byte {
	if !isPlainBody(plain) {
		return nil
	}
	frame, ok := compress.EncodeVerified(plain, compress.TypeRowFrame, compress.LevelWrite)
	if !ok || len(frame) >= len(plain) {
		return nil
	}
	return frame
}

// UnpackColumnValue 回滚时用 nil 表示历史明文无需改写，坏帧必须报错。
func UnpackColumnValue(stored []byte) ([]byte, error) {
	plain, wasFrame, err := compress.DecompressBytes(stored)
	if !wasFrame {
		return nil, err
	}
	return plain, err
}

func (compressSerializer) Scan(ctx context.Context, field *schema.Field, dst reflect.Value, dbValue any) error {
	stored, err := storedBytes(dbValue)
	if err != nil {
		return err
	}
	if stored == nil {
		field.ReflectValueOf(ctx, dst).SetZero()
		return nil
	}
	plain, _, err := compress.DecompressBytes(stored)
	if err != nil {
		return fmt.Errorf("compress: %s 列解压失败: %w", field.DBName, err)
	}
	target := field.ReflectValueOf(ctx, dst)
	switch field.FieldType.Kind() {
	case reflect.String:
		target.SetString(string(plain))
	case reflect.Slice:
		out := reflect.New(field.FieldType)
		if len(plain) > 0 {
			if err := json.Unmarshal(plain, out.Interface()); err != nil {
				return fmt.Errorf("compress: %s 列不是合法 JSON: %w", field.DBName, err)
			}
		}
		target.Set(out.Elem())
	default:
		return fmt.Errorf("compress: %s 列的类型 %s 不受支持", field.DBName, field.FieldType)
	}
	return nil
}

func plainBytes(value any) ([]byte, error) {
	switch v := value.(type) {
	case string:
		return []byte(v), nil
	case []string:
		if v == nil {
			return nil, nil
		}
		return json.Marshal(v)
	default:
		return nil, fmt.Errorf("不支持的类型 %T", value)
	}
}

// 与 GORM 的 JSON 序列化器一致，其他驱动类型先转成 JSON 文本。
func storedBytes(value any) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case []byte:
		return v, nil
	case string:
		return []byte(v), nil
	default:
		return json.Marshal(v)
	}
}

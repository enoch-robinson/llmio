package token

import (
	"crypto/rand"
)

const keyChars = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"

// keyCharsLen 是 keyChars 的长度（62）。取 4 的倍数作为拒绝阈值，
// 保证按字节取模的分布仍然均匀：248 = 4*62，>=248 的字节直接丢弃。
const keyCharsLen = 62
const keyRejectAbove = byte(256 - 256%keyCharsLen)

// GenerateRandomChars 生成由 [0-9a-zA-Z] 组成的随机串。
//
// 旧实现对每一位调一次 crypto/rand.Int(rand.Reader, big.NewInt(62))：
// 生成 10 位 traceID 就要 10 次大整数运算、31 次分配和 1.6µs（本机实测）。
// 现在一次 rand.Read 取一段随机字节，再用拒绝采样映射到字符集：
// 仍然均匀、仍然使用 CSPRNG，但只需 1~2 次分配。拒绝率约 3%，可以忽略。
func GenerateRandomChars(length int) (string, error) {
	if length <= 0 {
		return "", nil
	}
	out := make([]byte, length)
	var block [64]byte
	for i := 0; i < length; {
		if _, err := rand.Read(block[:]); err != nil {
			return "", err
		}
		for _, b := range block {
			if b >= keyRejectAbove {
				continue
			}
			out[i] = keyChars[b%keyCharsLen]
			i++
			if i == length {
				break
			}
		}
	}
	return string(out), nil
}

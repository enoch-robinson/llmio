package service

import "unsafe"

// bytesToString 把 []byte 零拷贝地看成 string，供 gjson.Parse 使用。
//
// 存在的唯一理由：gjson.ParseBytes 的实现是 `Parse(string(json))`——它无法确认
// 调用方会不会在解析期间改字节，所以**每次都把整段 body 复制一遍**。请求体动辄
// 几十 KB，这一步在解析成本里占了一半以上（64KB 实测 24µs vs 12µs、1 alloc vs 0）。
//
// 安全前提（调用方必须保证）：
//   - s 的使用期内 b 不被修改。gjson.Result 的 Raw/Str 是指向传入字符串内部的
//     子串，解析结果与被解析的字节共享内存。
//   - s 的生命周期不超过 b。
//
// 现有调用点都满足：请求体在解析后、转发前是只读的，早于 b 释放的是解析结果本身。
func bytesToString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(b), len(b))
}

// stringToBytes 是 bytesToString 的逆向零拷贝视图，供**只读、立即消费**的调用方使用。
//
// 安全前提与 bytesToString 对称：
//   - 调用方不得修改返回的切片；
//   - 切片的使用期不超过 s 的生命周期。
//
// 现有调用点只有会话键哈希：hash.Hash.Write 只读入参并把字节拷进内部块缓冲，
// 不会保留切片，因此把 string 直接喂给它不会产生额外拷贝。
func stringToBytes(s string) []byte {
	if len(s) == 0 {
		return nil
	}
	return unsafe.Slice(unsafe.StringData(s), len(s))
}

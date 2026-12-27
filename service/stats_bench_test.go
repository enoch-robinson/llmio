package service

import (
	"fmt"
	"testing"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
)

// benchmarkRows 与真机 30 天窗口同一量级（实测约 9 万行，取 ~5 万折中）。
const benchmarkRows = 50_000

func benchLogs(n int, customize func(*models.ChatLog, int)) []models.ChatLog {
	base := statsBaseTime()
	logs := make([]models.ChatLog, n)
	for i := range logs {
		logs[i] = logAt(uint(i+1), base.Add(time.Duration(i)*time.Second), consts.StatusSuccess)
		customize(&logs[i], i)
	}
	return logs
}

// buildBenchLogs 构造覆盖聚合全分支的合成日志（状态混合、多维度基数、大并列组）。
func buildBenchLogs(n int) []models.ChatLog {
	return benchLogs(n, func(l *models.ChatLog, i int) {
		switch i % 20 {
		case 3, 7:
			l.Status = consts.StatusError
		case 11:
			l.Status = consts.StatusRunning
		}
		l.ProviderName = fmt.Sprintf("prov-%d", i%5)
		l.ProviderModel = fmt.Sprintf("model-%d", i%25)
		l.Name = fmt.Sprintf("alias-%d", i%10)
		l.UserAgent = fmt.Sprintf("ua-%d", i%4)
		l.AuthKeyID = uint(i % 8) // 含 0 覆盖 admin 标签
		l.Error = "status: 500, body: upstream exploded"
		l.Retry = i % 3
		l.ProxyTime = time.Duration(i%900) * time.Millisecond
		l.FirstChunkTime = time.Duration(i%1500) * time.Millisecond
		l.Tps = float64(i % 97)
		l.Usage = statsUsage(int64(200+i%1000), int64(i%100), int64(100+i%500))
		setStatsRates(l, 2.5, 1.25, 10)
	})
}

// BenchmarkGroupP95 50k 条成功样本挤进同一分组（最坏基数）。
func BenchmarkGroupP95(b *testing.B) {
	logs := benchLogs(benchmarkRows, func(l *models.ChatLog, i int) {
		l.FirstChunkTime = time.Duration(i%3000) * time.Millisecond
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		var a groupAcc
		for i := range logs {
			l := &logs[i]
			a.item("hot-group").add(statsRow{ChatLog: l, firstMs: durationToMs(l.FirstChunkTime)})
		}
		_ = a.result()
	}
}

// BenchmarkAggregateHighCardinality 模拟高基数分组：大量请求名/UA 只有 1-4 条样本。
// 用来衡量每个分组无条件预分配满蓄水池（K×8B）的固定内存开销。
func BenchmarkAggregateHighCardinality(b *testing.B) {
	const n = 2_000
	logs := benchLogs(n, func(l *models.ChatLog, i int) {
		l.ProviderName = fmt.Sprintf("prov-%d", i%5)
		l.ProviderModel = fmt.Sprintf("model-%d", i%500)
		l.Name = fmt.Sprintf("alias-%d", i)
		l.UserAgent = fmt.Sprintf("ua-%d", i)
		l.AuthKeyID = uint(i % 8)
		l.FirstChunkTime = time.Duration(i%1500) * time.Millisecond
		l.Usage = statsUsage(int64(200+i%1000), 0, int64(100+i%500))
	})
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := AggregateWithBucket(logs, StatsFilter{}, time.Hour)
		if res.KPI.Total != n {
			b.Fatalf("聚合行数不符：%d != %d", res.KPI.Total, n)
		}
		if len(res.ByName) != n || len(res.ByUserAgent) != n {
			b.Fatalf("高基数分组行数不符：byName=%d byUa=%d", len(res.ByName), len(res.ByUserAgent))
		}
	}
}

// BenchmarkAggregateWithBucket 排行榜有界化前后的内存对照基准。
func BenchmarkAggregateWithBucket(b *testing.B) {
	logs := buildBenchLogs(benchmarkRows)
	bucket := time.Hour
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		res := AggregateWithBucket(logs, StatsFilter{}, bucket)
		if res.KPI.Total != benchmarkRows {
			b.Fatalf("聚合行数不符：%d != %d", res.KPI.Total, benchmarkRows)
		}
		if len(res.TopTps) != leaderboardLimit || len(res.Slowest) != leaderboardLimit {
			b.Fatalf("榜单行数不符：topTps=%d slowest=%d", len(res.TopTps), len(res.Slowest))
		}
	}
}

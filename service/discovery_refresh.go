package service

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/env"
	"github.com/atopos31/llmio/service/modelmeta"
)

// 与关联表单共用来源顺序，但发现只自动下载两个聚合目录。策略不可读时
// 仍可使用人工声明和路由能力，不因配置损坏而擅自开启后台联网。
func discoveryPolicy(ctx context.Context) models.ModelAutofillPolicy {
	if !env.GetWithDefault("LLMIO_DISCOVERY_AUTO", true) {
		return models.ModelAutofillPolicy{}
	}
	var config models.Config
	err := models.DB.WithContext(ctx).Where("key = ?", models.KeyModelAutofillPolicy).Limit(1).Find(&config).Error
	var p models.ModelAutofillPolicy
	if err != nil || config.Value == "" || json.Unmarshal([]byte(config.Value), &p) != nil || !p.Enabled {
		return models.ModelAutofillPolicy{}
	}
	sources := p.Sources
	if len(sources) == 0 {
		sources = modelmeta.DefaultSources
	}
	p.Sources = p.Sources[:0]
	for _, source := range sources {
		switch name := strings.TrimSpace(source); name {
		case modelmeta.SourceModelsDev, modelmeta.SourceLiteLLM:
			p.Sources = append(p.Sources, name)
		}
	}
	if len(p.Sources) == 0 {
		p.Sources = nil
		p.Enabled = false
	}
	return p
}

// RunDiscoveryRefresh 只从固定的公共地址下载完整目录，不上传任何内部 ID。
// Catalog 复用 24h 缓存、并发去重和过期回退；失败时等下个周期，客户端
// 请求既不会阻塞在下载上，也不能触发重试。
func RunDiscoveryRefresh(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		warmDiscovery(ctx, modelmeta.Default())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func warmDiscovery(ctx context.Context, manager *modelmeta.Manager) {
	policy := discoveryPolicy(ctx)
	if !policy.Enabled {
		return
	}
	var id uint
	if err := models.DB.WithContext(ctx).Model(&models.ModelWithProvider{}).
		Where("status = ?", true).Limit(1).Pluck("id", &id).Error; err != nil || id == 0 {
		return
	}
	for _, source := range policy.Sources {
		_, _ = manager.Catalog(ctx, source)
	}
}

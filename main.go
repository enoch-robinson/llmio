package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/atopos31/llmio/handler"
	"github.com/atopos31/llmio/internal/chatgpt"
	"github.com/atopos31/llmio/middleware"
	"github.com/atopos31/llmio/models"
	"github.com/atopos31/llmio/pkg/env"
	"github.com/atopos31/llmio/quota"
	"github.com/atopos31/llmio/service"
	"github.com/gin-contrib/gzip"
	"github.com/gin-gonic/gin"
	_ "golang.org/x/crypto/x509roots/fallback"
)

func main() {
	// 沙箱子进程必须在任何数据库、网络和调度器初始化之前退出。
	for _, a := range os.Args[1:] {
		if a == quota.SandboxCommand {
			os.Exit(quota.SandboxMain())
		}
	}

	// 日志级别走环境变量（默认 info）。热路径的每请求明细（request /
	// using provider 等）已降到 Debug：生产默认看不见，排查路由问题时设
	// LOG_LEVEL=debug 临时打开，不必改代码重编。
	// 用 SetLogLoggerLevel 而不是换 handler：默认 logger 的输出格式保持原样。
	slog.SetLogLoggerLevel(logLevelFromEnv(env.GetWithDefault("LOG_LEVEL", "")))

	ctx := context.Background()
	models.Init(ctx, demoDBPath())
	if demoSeedEnabled() {
		demoSeed(ctx)
	}
	slog.Info("TZ", "time.Local", time.Local.String())

	// 上一次进程留下的"在途"日志收尾。进程重启后那些请求的 goroutine 已经不在，
	// 它们的日志不可能再被更新——不清理的话界面会永远显示"一直有请求在跑"。
	// 只在启动路径做：此刻没有任何在途请求，判"被中断"是事实而不是猜测。
	if n, err := models.ReconcileInterruptedLogs(context.Background()); err != nil {
		slog.Error("收尾上次中断的日志失败", "error", err)
	} else if n > 0 {
		slog.Info("已收尾上次进程中断的日志", "rows", n)
	}

	// 存储层维护（启动期 VACUUM / auto_vacuum 转换）**放在监听端口之前**：
	// 这两件事都持排他写锁、要 2 倍库大小的空闲磁盘，放在监听之后就意味着
	// 在途请求会撞 busy_timeout 吃到 500；放在之前则请求永远看不到它。
	// 默认两个开关都是关的，所以常态下这一句只是读一次 pragma。
	service.PrepareStorage(context.Background())

	// 日志 ID 分配器对齐到库里的 MAX(id)。**必须在监听之前**：ID 在请求开始时
	// 由进程内分配器预分配（见 service/recorder.go），晚于第一批请求播种就会撞主键。
	if err := service.InitLogRecorder(context.Background()); err != nil {
		slog.Error("初始化日志 ID 分配器失败", "error", err)
	}

	// 策略类配置的种子：缺行时落默认值。**必须排在三个调度器之前**——
	// 它们第一次读策略时如果还没有那一行，就要打一条 `record not found`，
	// 而这三个调度是按周期读的，噪音会一直刷。见 models.EnsureConfigIfMissing。
	//
	// 失败只记日志：一个装饰性配置没落库不影响服务，读了照样回默认值。
	seedPolicyConfigs(context.Background())

	service.StartLogCleanupScheduler(context.Background())
	// 历史行的形态迁移。默认策略 Enabled=false，所以它平时只是每 30 秒
	// 空看一眼（水位≈maxID 时那两条查询扫到 0 行就返回）。
	service.StartLogCompressScheduler(context.Background())
	// 空间回收的定时推进。默认策略 Enabled=false，此时它每个周期只读一次
	// freelist 计数（一次 pragma，不带锁）。
	service.StartLogReclaimScheduler(context.Background())
	go service.RunDiscoveryRefresh(context.Background())

	token := env.GetWithDefault("TOKEN", "")
	if token == "" {
		slog.Warn("TOKEN is not set; management and inference endpoints are unauthenticated")
	} else {
		service.WarnIfAdminTokenRegisteredAsAuthKey(context.Background(), token)
	}
	keyDir := filepath.Dir(models.DBPath)
	if demoSeedEnabled() {
		keyDir = ""
	}
	account, err := chatgpt.OpenManaged(models.DB, chatGPTAdmin(token), keyDir)
	if err != nil {
		slog.Error("ChatGPT OAuth disabled", "error", err)
	}
	if err == nil && account != nil {
		chatgpt.Default = account
		go account.Run(context.Background())
	}
	if err := service.InitPrivacy(models.DB, token != ""); err != nil {
		panic(err)
	}
	go service.ExpirePrivacy(context.Background())
	// 退出时关掉日志记录器的入队口：在途注册表随之清空（那些请求的中断见
	// service.ShutdownLogRecorder 的说明——不写库，留空比写一条来历不明的
	// error 更诚实）。这里没有、也刻意没有优雅退出：见那条注释。
	defer service.ShutdownLogRecorder()
	srv := newHTTPServer(listenHost+":"+listenerPort(), newRouter(token))
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("http server stopped", "error", err)
	}
}

func chatGPTAdmin(token string) bool {
	return strings.TrimSpace(token) != "" && token != "<YOUR_TOKEN>"
}

func newRouter(token string) *gin.Engine {
	router := gin.New()
	router.Use(middleware.AccessLog())
	proxies := middleware.LoadTrustedProxies()
	if err := router.SetTrustedProxies(proxies); err != nil {
		panic("cannot configure trusted proxies")
	}
	router.Use(middleware.MergeClientIPHeaders())
	// gzip压缩
	router.Use(gzip.Gzip(gzip.DefaultCompression, gzip.WithExcludedPaths([]string{"/openai", "/anthropic", "/gemini", "/v1"})))
	// 跨域
	router.Use(middleware.Cors())
	// webui
	setwebui(router)

	config := middleware.AuthConfig{
		AdminToken:               token,
		AllowAdminTokenInference: middleware.LoadAllowAdminTokenInference(),
	}
	slog.Info("admin token inference policy", "allowed", config.AllowAdminTokenInference)
	authOpenAI := middleware.AuthOpenAI(config)
	authAnthropic := middleware.AuthAnthropic(config)
	authGemini := middleware.AuthGemini(config)

	// OpenAI、OpenRouter 和 LiteLLM 共用网关凭据和逻辑模型 ID。
	for _, prefix := range []string{"/openai/v1", "/v1"} {
		v1 := router.Group(prefix, authOpenAI)
		v1.GET("/models", handler.OpenAIModelsHandler)
		v1.GET("/models/*id", handler.OpenAIModelsHandler)
		v1.GET("/model/info", handler.LiteLLMModelInfoHandler)
		v1.GET("/discovery/responses/model/info", handler.OpenCodeDiscovery(true))
		v1.GET("/discovery/chat/model/info", handler.OpenCodeDiscovery(false))
		v1.GET("/model/:author/*id", handler.OpenRouterModelHandler)
		v1.POST("/chat/completions", handler.ChatCompletionsHandler)
		v1.POST("/responses", handler.ResponsesHandler)
		v1.POST("/decisions", handler.DecisionsHandler)
	}
	// OpenRouter 的原生发现路径，不经过管理台 /api 的管理员鉴权。
	router.GET("/api/v1/models", authOpenAI, handler.OpenAIModelsHandler)
	router.GET("/api/v1/model/*id", authOpenAI, handler.OpenRouterModelHandler)

	// anthropic
	anthropic := router.Group("/anthropic")
	{
		// claude code logging
		anthropic.POST("/api/event_logging/batch", handler.EventLogging)

		v1 := anthropic.Group("/v1", authAnthropic)
		{
			v1.GET("/models", handler.AnthropicModelsHandler)
			v1.GET("/models/*id", handler.AnthropicModelsHandler)
			v1.POST("/messages", handler.Messages)
			v1.POST("/messages/count_tokens", handler.CountTokens)
		}
	}

	// gemini
	gemini := router.Group("/gemini")
	{
		v1beta := gemini.Group("/v1beta", authGemini)
		{
			v1beta.GET("/models", handler.GeminiModelsHandler)
			v1beta.GET("/models/*id", handler.GeminiModelsHandler)
			v1beta.POST("/models/*modelAction", handler.GeminiGenerateContentHandler)
		}
	}

	// 兼容性保留
	v1 := router.Group("/v1")
	{
		v1.POST("/messages", authAnthropic, handler.Messages)
		v1.POST("/messages/count_tokens", authAnthropic, handler.CountTokens)
	}

	limits := middleware.LoadAuthRateLimitConfig()
	if token == "" {
		limits.Limit = 0
	}
	slog.Info("admin authentication policy", "limit", limits.Limit, "window", limits.Window,
		"trusted_proxies", middleware.FormatTrustedProxies(proxies))
	api := router.Group("/api", middleware.AdminAuthRateLimit(limits.Limit, limits.Window), middleware.Auth(token))
	handler.RegisterChatGPT(router, api, chatGPTAdmin(token))
	handler.RegisterPrivacy(api, token != "")
	{
		// Analytics aggregation. 单端点覆盖时间序列、多维下钻、延迟分布与错误分析，
		// 保证一次请求对应一个时间切片（见 handler/stats.go 的说明）。
		api.GET("/metrics/stats", handler.Stats)
		api.GET("/metrics/granularities", handler.StatsGranularities)
		// Provider management
		api.GET("/providers/template", handler.GetProviderTemplates)
		api.GET("/providers", handler.GetProviders)
		api.GET("/providers/models/:id", handler.GetProviderModels)
		api.POST("/providers", handler.CreateProvider)
		api.PUT("/providers/:id", handler.UpdateProvider)
		api.DELETE("/providers/:id", handler.DeleteProvider)

		// Model management
		api.GET("/models", handler.GetModels)
		api.GET("/models/select", handler.GetModelList)
		api.GET("/models/opencode/:id", handler.GetOpenCodeModels)
		api.GET("/models/quickstart/:id", handler.GetQuickstartModels)
		api.POST("/models", handler.CreateModel)
		api.POST("/model-meta/resolve", handler.ResolveModelMetadata)
		api.PATCH("/models/order", handler.UpdateModelOrder)
		api.PUT("/models/:id", handler.UpdateModel)
		api.DELETE("/models/:id", handler.DeleteModel)

		// Model-provider association management
		api.GET("/model-providers", handler.GetModelProviders)
		api.GET("/model-providers/status", handler.GetModelProviderStatus)
		// 只读建议端点：自动填写用，不参与写入路径（见 handler.GetModelProviderMetadata）
		api.GET("/model-providers/metadata", handler.GetModelProviderMetadata)
		api.POST("/model-providers", handler.CreateModelProvider)
		api.PUT("/model-providers/:id", handler.UpdateModelProvider)
		api.PATCH("/model-providers/:id/status", handler.UpdateModelProviderStatus)
		api.DELETE("/model-providers/:id", handler.DeleteModelProvider)

		// System status and monitoring
		api.GET("/version", handler.GetVersion)
		api.GET("/logs", handler.GetRequestLogs)
		api.GET("/logs/:id/chat-io", handler.GetChatIO)
		api.GET("/user-agents", handler.GetUserAgents)
		// 上游模型名候选（日志页"模型"筛选的下拉来源）
		api.GET("/provider-models", handler.GetProviderModelList)
		api.POST("/logs/cleanup", handler.CleanLogs)
		api.GET("/logs/cleanup/history", handler.GetCleanupHistory)

		// 历史行的形态迁移（数据库压缩）。
		//
		// 与 /logs/cleanup 不同，跑一轮是**分钟级**的，所以 run / rollback
		// 都是"起一个后台任务就返回"，进度看状态接口。回滚单独一个端点、
		// 还要求字面量确认：它会把整库**变大**（帧 → 明文），不该被误触。
		api.GET("/logs/compression", handler.GetCompressionStatus)
		api.PUT("/logs/compression/policy", handler.UpdateCompressionPolicy)
		api.POST("/logs/compression/run", handler.RunCompression)
		api.POST("/logs/compression/pause", handler.PauseCompression)
		api.GET("/logs/compression/decompress", handler.GetDecompressStatus)
		api.POST("/logs/compression/decompress", handler.RollbackCompression)
		// 空间回收：把 freelist 里的页还给文件系统。不是迁移的一部分
		// （它不动数据），但和迁移是同一件事的两半——见 service/storage.go。
		//
		// 回收有两档：跑一轮（默认）与持续跑到放完（body 里 continuous=true）。
		// 持续那档是"点一次就把活干完"，stop 是它的刹车——批间生效，
		// 所以停止之后可能还有一批在跑完的路上。
		api.POST("/logs/compression/reclaim", handler.ReclaimStorage)
		api.POST("/logs/compression/reclaim/stop", handler.StopReclaim)
		api.PUT("/logs/compression/reclaim/policy", handler.UpdateReclaimPolicy)
		// 重整（VACUUM）：与增量回收平级的另一条路，大空洞用它。
		api.POST("/logs/compression/vacuum", handler.VacuumStorage)

		// Auth key management
		api.GET("/auth-keys", handler.GetAuthKeys)
		api.GET("/auth-keys/list", handler.GetAuthKeysList)
		api.POST("/auth-keys", handler.CreateAuthKey)
		api.PUT("/auth-keys/:id", handler.UpdateAuthKey)
		api.PATCH("/auth-keys/:id/status", handler.ToggleAuthKeyStatus)
		api.DELETE("/auth-keys/:id", handler.DeleteAuthKey)

		// Config management
		api.GET("/config/:key", handler.GetConfigByKey)
		api.PUT("/config/:key", handler.UpdateConfigByKey)

		// Peak (time-of-day / workday) pricing.
		// 独立成一组而非并入通用 config 端点：需要结构化校验、默认值补齐，
		// 以及节假日同步这个带外网调用的动作。
		// 峰谷条款本身挂在「模型 × 上游」关联上（随 model-providers 的增改走），
		// 这里只有全局的工作日日历与"保存前预览条款"这两件事。
		api.GET("/peak-calendar", handler.GetPeakCalendar)
		api.PUT("/peak-calendar", handler.UpdatePeakCalendar)
		api.POST("/peak-calendar/preview", handler.PreviewPeakTerms)
		api.POST("/peak-calendar/holidays/sync", handler.SyncPeakHolidays)

		// 配额与余量。
		// 读端点与外层一致（TOKEN 之后）；写端点另受 LLMIO_QUOTA_ALLOW_WRITE 控制，
		// 关掉即只读（计划 §3.3）。
		api.GET("/quota/config", handler.GetQuotaConfig)
		api.PUT("/quota/config", handler.UpdateQuotaConfig)
		api.POST("/quota/sources", handler.UpsertQuotaSource)
		api.PUT("/quota/sources", handler.UpsertQuotaSource)
		api.DELETE("/quota/sources/:id", handler.DeleteQuotaSource)
		api.POST("/quota/run", handler.RunQuotaSources)
		api.POST("/quota/sources/:id/refresh", handler.RefreshQuotaSource)
		// 试跑不改变任何状态，因此只读模式下也开放
		api.POST("/quota/test", handler.TestQuotaSource)

		// Provider connectivity test
		api.GET("/test/:id", handler.ProviderTestHandler)
		api.GET("/test/react/:id", handler.TestReactHandler)
		api.GET("/test/count_tokens", handler.TestCountTokens)
	}

	return router
}

// newHTTPServer 给代理服务补上读超时。
//
// 默认 http.Server 的读超时全是 0：慢客户端可以把请求头/请求体无限拖长，
// 而 chat handler 在 Content-Length 已知时会按声明值预分配（最大 32 MB），
// 慢速上传因此可以把内存和 goroutine 占用放大很久。
//
// WriteTimeout 刻意保持 0：SSE 流式响应可能持续数分钟，不能拿固定写超时砍断。
func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       5 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
}

// seedPolicyConfigs 把几个策略类配置的默认值落成库里的显式行。
//
// 它们共同的毛病是同一个：读侧对缺行有正确的回退（回默认值继续服务），
// 但 GORM 默认 logger 会把 `record not found` 当**错误**打出来
// （IgnoreRecordNotFoundError=false），而这几条读是按周期或按请求重复的，
// 于是日志里长期刷同一条「record not found」+ 一行慢 SQL 提示。
//
// 落一行默认值之后，同一句话变成正常命中，噪音没有出处了。这不是把错误
// 藏起来：真正读不到**表**、读不通库的错误照样从 getter 里返回并被打出来。
//
// 只种策略（policy），不种状态（state）：状态是运行时产物，缺行本身
// 就是"从没跑过"这个事实，伪造一条"发生过"的记录是错的。
func seedPolicyConfigs(ctx context.Context) {
	for _, seed := range []struct {
		name string
		fn   func(context.Context) error
	}{
		{"log_compress_policy", service.EnsureLogCompressPolicyConfig},
		{"log_reclaim_policy", service.EnsureLogReclaimPolicyConfig},
		{"self_heal_policy", service.EnsureSelfHealPolicyConfig},
	} {
		if err := seed.fn(ctx); err != nil {
			slog.Error("策略配置种子写失败（读侧会回默认值，服务不受影响）",
				"key", seed.name, "error", err)
		}
	}
}

// logLevelFromEnv 解析 LOG_LEVEL，认不出的值回 info 并打一条警告。
// 空值（未设置）也是 info：默认行为与升级前完全一致。
func logLevelFromEnv(value string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "debug":
		return slog.LevelDebug
	case "", "info":
		return slog.LevelInfo
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		slog.Warn("LOG_LEVEL 不认识，按 info 处理", "LOG_LEVEL", value)
		return slog.LevelInfo
	}
}

func setwebui(r *gin.Engine) {
	mountAssets(r)

	r.NoRoute(func(c *gin.Context) {
		if c.Request.Method == http.MethodGet && !strings.HasPrefix(c.Request.URL.Path, "/api/") && !strings.HasPrefix(c.Request.URL.Path, "/v1/") {
			c.Data(http.StatusOK, "text/html; charset=utf-8", indexHTML)
			return
		}
		c.Data(http.StatusNotFound, "text/html; charset=utf-8", []byte("404 Not Found"))
	})
}

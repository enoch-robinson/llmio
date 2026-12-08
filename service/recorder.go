package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/atopos31/llmio/consts"
	"github.com/atopos31/llmio/models"
	"gorm.io/gorm"
)

// 请求日志的落库路径。
//
// ---------------------------------------------------------------------------
// 为什么不是"先 INSERT running、再 UPDATE 结论"
// ---------------------------------------------------------------------------
//
// 旧路径每个请求要写 2~4 次，而且第一条 INSERT 就在**客户端等待路径**上：日志写不
// 进去，聊天请求就 500（哪怕上游已经跑完了）。分散的多次写还会让 chat_ios 的大
// body 与 chat_logs 的状态更新互相抢同一个 SQLite 单写者锁，撞到 busy_timeout 时
// 那条日志就永久停在 running。
//
// 现在把语义收拢成一句话：**数据库只存"已经发生完的事实"，在途状态只活在内存里。**
//
//   - BeginLog：分配 ID、登记在途。**不碰数据库**，客户端零等待。
//   - FinishLog：请求结束时把 chat_logs + chat_ios **放进同一个事务**一次写完，
//     状态直接是终态，中间没有 running 这一行。
//
// 好处是三重的：
//  1. 性能：每请求 1 个事务、客户端路径 0 次写、写锁只在请求结束时短暂持有一瞬。
//  2. 一致性：一行要么完整存在、要么不存在——"状态与用量对不上""永远卡 running"
//     这两类 bug 从结构上不再可能。
//  3. 可恢复：ID 在请求开始时就定下来，"什么时候写"不再影响 id 排序、分页对象与
//     前端把 ID 当行身份的行为。因此后面可以再加 journal 做崩溃重放（见 recorder 的
//     设计说明），接口不用变。
//
// 在途视图（RunningLogs）供 /api/logs 第一页把正在跑的请求并进去：进程死掉，内存
// 注册表随之消失，running 条目自动消失，不需要再做"启动时把残留 running 改成
// error"那一步（ReconcileInterruptedLogs 仍保留，只用于收拾升级前遗留的历史行）。

// ErrRecorderClosed 表示记录器已停止接收新请求（正常关闭流程中）。
var ErrRecorderClosed = errors.New("log recorder closed")

// logRecorder 是请求日志的唯一写入入口。
type logRecorder struct {
	mu       sync.RWMutex
	inflight map[uint]models.ChatLog
	closed   bool
}

var theRecorder = &logRecorder{inflight: make(map[uint]models.ChatLog)}

// BeginLog 登记一条在途请求并返回它的日志 ID。
//
// **不做任何数据库写**：旧实现这里是一次同步 INSERT，是整个请求路径上唯一
// "日志写失败就 500"的地方。现在只在内存里占一个位置，进程活着就能在
// /api/logs 的第一页看到它。
//
// 返回 error 只有一种情况：记录器已关闭（进程正在退出）。
func BeginLog(log models.ChatLog) (uint, error) {
	id, ok := theRecorder.begin(log)
	if !ok {
		return 0, ErrRecorderClosed
	}
	return id, nil
}

// BeginLogAt 用调用方预分配的 ID 登记在途请求。ID 必须来自 allocLogID。
func BeginLogAt(id uint, log models.ChatLog) error {
	log.ID = id
	if _, ok := theRecorder.begin(log); !ok {
		return ErrRecorderClosed
	}
	return nil
}

func (r *logRecorder) begin(log models.ChatLog) (uint, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return 0, false
	}
	// ID 由调用方用 allocLogID 预分配后带进来；这里只在缺失时兜底（测试路径）。
	if log.ID == 0 {
		log.ID = uint(nextLogID.Add(1))
	}
	// CreatedAt 必须在请求开始时定下来：落库推迟到请求结束，若不显式赋值，
	// GORM 会用**结束时刻**，列表的 id/时间排序就会与实际发起顺序错位。
	log.CreatedAt = time.Now()
	log.Status = consts.StatusRunning
	r.inflight[log.ID] = log
	return log.ID, true
}

// FinishLog 把一条请求的终态原子地写进数据库。
//
// chat_logs 与 chat_ios 在**同一个事务**里写：要么都成功，要么都不写。撞锁时整笔
// 重试；重试的那几轮把 IO 退回明文（SkipCompress），与旧 createChatIO 的策略一致——
// "压缩是优化，IO 记录是观测"，不该因为压缩失败把整条记录拖挂。
func FinishLog(ctx context.Context, log models.ChatLog, ioStored bool, ioInput []byte, ioOutput *models.OutputUnion) error {
	return finishLogWithDB(ctx, models.DB, log, ioStored, ioInput, ioOutput)
}

// finishLogWithDB 是 FinishLog 的显式库句柄版本。异步写入器持有一个入队时的
// 库快照：批次真正落库时，包级 models.DB 可能已经指向另一个库（测试换库），
// 不能拿它兜底。
func finishLogWithDB(ctx context.Context, db *gorm.DB, log models.ChatLog, ioStored bool, ioInput []byte, ioOutput *models.OutputUnion) error {
	defer theRecorder.finish(log.ID)
	if db == nil {
		return errors.New("log recorder: no database")
	}

	log.Status = terminalStatus(log.Status)

	// 压缩是纯 CPU 的活：在事务外先算好，写事务里只做 Commit（SQL）。这样
	// 32 MB 的 input 不会把 SQLite 的唯一写锁占住上百毫秒。deferPackHotPath
	// 在这一刻取一次，后续准备与 SkipCompress 用同一个决定，避免策略在请求中途
	// 翻转造成"准备了却不用"或"没准备却让钩子又压一遍"。
	deferPack := deferPackHotPath.Load()
	var prepared *models.PreparedBodies
	if ioStored && !deferPack {
		p, err := models.PrepareHotPathBody(ctx, db, ioInput)
		if err != nil {
			// 预处理失败不应让日志整条丢失：退回原来的事务内压缩路径。
			// 这里的错误多半是读块表撞锁，重试/明文兜底由下面的事务与重试轮次处理。
			slog.Warn("chat_io 预处理失败，退回事务内处理", "log_id", log.ID, "error", err)
		} else {
			prepared = p
		}
	}

	var lastErr error
	for attempt := 0; attempt < logUpdateAttempts; attempt++ {
		if attempt > 0 {
			sleepBackoff(ctx, attempt)
		}
		err := db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// ID 由 BeginLog 预分配，这里显式带上。Create 在 ID 已被使用时不会
			// 失败（SQLite 直接报主键冲突）——这正是我们想要的：重复提交可见，
			// 也保证了 id 与内存里那条在途记录是同一个。
			if err := tx.Create(&log).Error; err != nil {
				return err
			}
			if !ioStored {
				return nil
			}
			rec := &models.ChatIO{
				LogId: log.ID,
				Input: models.BodyBytes(ioInput),
				// 撞锁重试轮次退回明文；压缩迁移开启时热路径也先落明文
				// （压缩离开客户端首包路径，由迁移逐行压好）。与旧 createChatIO
				// 的策略一致：压缩是优化，IO 记录是观测。
				SkipCompress: attempt > 0 || deferPack,
			}
			// 首轮使用事务外算好的结果：Commit 只做 SQL，并会在事务内重新查
			// 一次块表（并发写者插入同一批块也不会写坏，见 block.PrepareBatch）。
			// SkipCompress 置 true 是必须的——否则 BeforeCreate 钩子会拿明文
			// 再压一遍，既重复 CPU 又可能写回不同的形态。packed[0] 为 nil
			// 表示"压不动、按明文存"，此时同样不让钩子重试。
			if attempt == 0 && prepared != nil {
				packed, err := prepared.Commit(ctx, tx)
				if err != nil {
					return err
				}
				if len(packed) == 1 && packed[0] != nil {
					rec.Input = packed[0]
				}
				rec.SkipCompress = true
			}
			if ioOutput != nil {
				rec.OutputUnion = *ioOutput
			}
			return tx.Create(rec).Error
		})
		if err == nil {
			return nil
		}
		lastErr = err
		if !IsBusyErr(err) {
			return err
		}
		slog.Warn("chat log 写入撞锁，重试", "attempt", attempt+1, "log_id", log.ID, "error", err)
	}
	return lastErr
}

// terminalStatus 把意外为空的终态归到 error：一行落库时如果状态仍空着，
// 列表页会显示成未知状态，不如明确标成失败。
func terminalStatus(status consts.Status) consts.Status {
	switch status {
	case consts.StatusSuccess, consts.StatusError, consts.StatusRunning:
		return status
	default:
		return consts.StatusError
	}
}

// FailLog 是 FinishLog 的失败专用包装：落一条 error 记录，不写 IO。
//
// "没进入转发就失败"（模型不存在、没有可用上游、能力不匹配）走这里：
// 这些请求没有响应体，也没有上游交互，只留结论。
func FailLog(ctx context.Context, log models.ChatLog, errMsg string) error {
	log.Status = consts.StatusError
	log.Error = errMsg
	return FinishLog(ctx, log, false, nil, nil)
}

// AbandonLog 从在途注册表里移除一条请求，**不写数据库**。
//
// 用于"已经决定不记录这次请求"的情况（例如响应无法交给记录协程）。它与 FailLog
// 的区别是：FailLog 表示"请求失败了，但值得留一条 error 记录"；AbandonLog 表示
// "这次不值得留记录"。在途条目必须显式移除，否则会一直出现在 /api/logs 里。
func AbandonLog(id uint) {
	theRecorder.finish(id)
}

// RunningLogs 返回此刻仍在处理中的请求（快照）。
//
// 供 /api/logs 把在途请求并进第一页。返回的是副本：调用方随后会补 KeyName 之类的
// 展示字段，不能让它改到注册表里的原始记录。
func RunningLogs() []models.ChatLog {
	theRecorder.mu.RLock()
	defer theRecorder.mu.RUnlock()
	if len(theRecorder.inflight) == 0 {
		return nil
	}
	out := make([]models.ChatLog, 0, len(theRecorder.inflight))
	for _, log := range theRecorder.inflight {
		out = append(out, log)
	}
	return out
}

func (r *logRecorder) finish(id uint) {
	r.mu.Lock()
	delete(r.inflight, id)
	r.mu.Unlock()
}

// finishAll 在进程退出时清空在途注册表。它**不写库**：那些请求的中断是事实，
// 但把它们写成 error 需要知道"进程被杀了"，而这恰恰是运行的进程自己给不出的。
// 留空比写一条来历不明的 error 更诚实。
func (r *logRecorder) finishAll() {
	r.mu.Lock()
	r.inflight = make(map[uint]models.ChatLog)
	r.closed = true
	r.mu.Unlock()
}

// ---------------------------------------------------------------------------
// 日志 ID 预分配
// ---------------------------------------------------------------------------

var (
	logIDSeed struct {
		mu     sync.Mutex
		seeded bool
	}
	nextLogID atomic.Uint64
)

// seedLogID 把分配器的起点对齐到库里的 MAX(id)。幂等。
//
// 必须在开始监听端口之前成功执行一次：否则第一批请求可能拿到与历史行冲突的 ID。
func seedLogID(ctx context.Context) error {
	logIDSeed.mu.Lock()
	defer logIDSeed.mu.Unlock()
	if logIDSeed.seeded {
		return nil
	}
	// MAX(id) 在空表上是 NULL，用 COALESCE 落成 0，分配器就从 1 开始。
	var maxID uint
	if err := models.DB.WithContext(ctx).Model(&models.ChatLog{}).
		Select("COALESCE(MAX(id), 0)").Scan(&maxID).Error; err != nil {
		return fmt.Errorf("seed log id allocator: %w", err)
	}
	nextLogID.Store(uint64(maxID))
	logIDSeed.seeded = true
	return nil
}

// allocLogID 取下一个日志 ID（分配器未播种时先播种）。
//
// 分配必须发生在请求开始：客户端把 ID 当行身份（React key、对比勾选、详情抽屉），
// 而落库时机被推迟到了请求结束。单实例部署下"进程内单调分配"与库自增等价；多实例
// 需要换成库段号，见文件顶部说明。
func allocLogID(ctx context.Context) (uint, error) {
	if err := seedLogID(ctx); err != nil {
		return 0, err
	}
	return uint(nextLogID.Add(1)), nil
}

// InitLogRecorder 在启动时把 ID 分配器对齐到库里的 MAX(id)。
//
// 只播种、不消费 ID。失败直接返回错误让 main 决定是否退出——带着一个会撞主键的
// 分配器继续跑，只会制造静默丢日志。
func InitLogRecorder(ctx context.Context) error {
	if err := seedLogID(ctx); err != nil {
		return err
	}
	theLogWriter.ensureStarted()
	return nil
}

// ShutdownLogRecorder 停止接收新请求、排空异步写入器，并清空在途注册表。
//
// 排空有上限：进程退出时不能为了几行观测把整个退出流程挂住。超时后仍未写完
// 的日志随进程消失——这是"日志是观测"这条总原则的一部分。
func ShutdownLogRecorder() {
	theRecorder.finishAll()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := theLogWriter.shutdown(ctx); err != nil {
		slog.Warn("日志写入器排空超时", "error", err)
	}
}

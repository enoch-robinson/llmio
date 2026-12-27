import { apiRequest, sendJson } from "./request";

// 数据库压缩（历史行的形态迁移）
//
// 与日志清理不同，跑一轮是分钟级的：`runCompression` 与 `rollbackCompression`
// 都是"起个后台任务就返回"，进度只能从 `getCompression()` 轮询。
export interface CompressionPolicy {
  enabled: boolean;
  batch_rows: number;
  batch_bytes: number;
  quiesce_sec: number;
  /** 批与批之间的主动停顿（毫秒），0 表示不停。它调的是迁移的**占用率**，不是快慢。 */
  batch_interval_ms: number;
}

export interface CompressionState {
  status: "idle" | "running" | "paused" | "done" | "failed";
  last_id: number;
  max_id: number;
  total_rows: number;
  scanned: number;
  packed: number;
  skipped: number;
  bytes_before: number;
  bytes_after: number;
  /**
   * 全表原文合计，**在「开始迁移」那一次从水位 0 起跑时量一次**。
   *
   * 它是压缩比的分子。`bytes_before` 不能当分子：那个数只覆盖扫过的行，
   * 而分母（真正落库）是全表——跑了一半时它算出来的比值恰好是真值的一半。
   *
   * 0 表示还没量过（从没跑过，或者盘上那份状态是本次改动之前落的）。
   */
  bytes_total: number;
  attempts: number;
  last_error: string;
  started_at: string;
  finished_at: string;
}

export interface CompressionBackup {
  path: string;
  size: number;
  mtime: string;
  at: string;
  // 取值语义见 models.LogCompressBackup。
  source: "manual" | "stale" | "missing" | "forced";
}

export interface CompressionDBStats {
  path: string;
  // file_size 是**库文件在磁盘上实际占用的大小**（os.Stat），也是界面上
  // 「实际占用」与压缩比的分母。
  //
  // 它取代了原先"三列字节相加 + 组表 + 块表索引"那个口径。那个口径要读载荷
  // （`sum(length(CAST(列 AS BLOB)))`），而这份状态在迁移期间每 2 秒被轮询一次；
  // 库跑在 `journal_mode=delete` 下读事务挡写，真机上一次 4.24 秒的长读就把
  // 聊天请求全打成了 500。文件大小更便宜，也更准——它连索引、freelist 与别的
  // 表一起算进去了。
  file_size: number;
  page_size: number;
  page_count: number;
  freelist_count: number;
  /**
   * disk_free_bytes 是库所在卷的空闲字节数。给界面**提前算**重整（VACUUM）够不够：
   * 它要 2 倍库大小的可用空间（见 VACUUM_NEED_FACTOR），而这个数只有服务端问得到。
   *
   * 0 表示量不到（不是"满了"）。判"够不够"时它算不够——那个方向的错是"按钮禁用 +
   * 说明原因"，反过来把量不到当空间充足，用户就会白点一次、或者写盘写到一半满。
   */
  disk_free_bytes: number;
  auto_vacuum: number;
  rows: number;
  // pending_rows / framed_rows 数的是**行**，判据取三列（请求体 + 响应体两列）
  // 的并集：一行里只要还有一列是明文就算待迁。全表扫 typeof，只读记录头、
  // 不读载荷。按单列数会让"请求体迁完了、响应体还没"读成"待迁移 0 行"。
  //
  // 判据只靠 typeof 成立的前提是那条不变量：**这三列里 TEXT 只表示非空明文**
  // （空值一律 NULL），所以历史的空串会被迁移归一化掉，行数也就精确。
  pending_rows: number;
  framed_rows: number;
  block_rows: number;
  block_group_rows: number;
  block_group_bytes: number;
  // stats_at 是这组数**量出来的时刻**（unix 毫秒），stale 表示它是上一次的。
  // 后端给这一组数带 5 秒冷却：状态页在迁移期间每 2 秒轮询一次，而其中一项是
  // 全表聚合（真库 185 万页）——每次都真扫，等于自己给自己制造锁竞争。
  stats_at: number;
  stale: boolean;
}

export interface CompressionStatus {
  policy: CompressionPolicy;
  state: CompressionState;
  decompress_state: CompressionState;
  backup: CompressionBackup;
  // db 可能是 null：**量不到库的现状不是错误**。迁移正在写库时这一读会撞
  // SQLITE_BUSY，后端重试后仍失败就如实给 null，而不是把 500 甩给前端
  // （前端一 500 就整卡报错，用户得手动刷新）。进度 state 照常给。
  db: CompressionDBStats | null;
  // reclaim 是**上一次空间回收**的记录（启动期的转换/VACUUM，或手动点的那一下）。
  // 与迁移进度是两件事：迁移把页省出来，回收才把页还给文件系统。
  reclaim: ReclaimState;
  running: boolean;
  // reclaiming 是"此刻有一轮回收在跑"。与 running 分开——它们是两个任务，
  // 可以一个在跑另一个不在。
  reclaiming: boolean;
  /**
   * reclaiming_kind 是**此刻在跑的**是回收还是重整（reclaim / vacuum / 空串=没在跑）。
   *
   * 不能用 reclaim.kind 顶替：那是一份回执，写的是**上一次跑完**的那趟任务
   * （running 记录要等收工才落库），正在跑的时候它是张冠李戴的旧值。
   */
  reclaiming_kind: ReclaimKind;
  /**
   * reclaim_stopping 是"按了停止、但那批还没跑完"的中间态。
   *
   * 停止在批间生效，所以按下之后到真正退出之间有一段（最多一批，约 1–4 秒）。
   * 没有这个标志，界面只能继续显示"回收中"，用户会以为按钮没生效、然后再按一下，
   * 而后端会把第二下挡掉（已有一轮在跑）——那就成了"点了没反应"。
   */
  reclaim_stopping: boolean;
  sqlite?: {
    journal: string;
    wal_bytes: number;
    auto_checkpoint_pages: number;
    connections: number;
    waiting: number;
    billing_queue: number;
    audit_queue: number;
    samples: number;
    wait_p99_us: number;
    hold_p99_us: number;
    busy: number;
    retries: number;
    billing_retries: number;
    audit_retries: number;
    billing_failures: number;
    audit_lost: number;
  };
  /** reclaim_policy 是空间回收的**自动推进**策略（定时回收），与迁移策略分开。 */
  reclaim_policy: ReclaimPolicy;
}

/** 空间回收的自动推进策略。默认全关——它会占写锁，是个会被感知到的动作。 */
export interface ReclaimPolicy {
  enabled: boolean;
  /** 可回收空间小于它就不动手，免得为几 MiB 去占一次写锁。 */
  min_bytes: number;
  /** 多久看一次（秒）。看一次很便宜，它管的是"发现之后多久动手"。 */
  check_interval_sec: number;
}

/** 一次空间回收的记录。字段全是后端实测值，不是估算。 */
export interface ReclaimState {
  status: "idle" | "running" | "done" | "failed";
  /**
   * kind 是这一次**做的是什么**：
   *
   *   reclaim —— 增量回收：一条语句放一页，慢慢把洞收掉。不需要额外磁盘。
   *   vacuum  —— 重整：整库重写一遍，一次把 freelist 还干净。要 2 倍空闲磁盘。
   *   ""      —— 加这个字段之前写下的记录（那时只有增量回收这一条路），按 reclaim 看待。
   *
   * 与 source 正交：source 说"谁发起"，kind 说"做了什么"。同样是 startup 发起的，
   * 一次转换（VACUUM）和它之后接着跑的增量回收是两件事。
   */
  kind: ReclaimKind;
  /** startup = 启动期做的（转换/VACUUM），manual = 手动点的，scheduled = 定时回收起的 */
  source: "startup" | "manual" | "scheduled" | "";
  /**
   * continuous 记这一次是不是"持续到放完"。它与 rounds 一起构成回执：
   * `rounds=1` 的 done/budget 是"点了一下、跑满一段"，`rounds=37` 才是"一路放到底"。
   */
  continuous: boolean;
  /** 跑了几轮。单轮模式恒为 1；持续模式下一轮一批，所以它同时是"打了几批"。 */
  rounds: number;
  page_size: number;
  freed_pages: number;
  freed_bytes: number;
  file_size_before: number;
  file_size_after: number;
  freelist_before: number;
  freelist_after: number;
  calls: number;
  /**
   * batch_size 是这一趟**最后收敛到的**批量（一个事务里连打几条语句）。
   *
   * 它是诊断读数而不是配置：批量由后端按每批实测耗时自己走，落在 16–512 之间。
   * 记下来是因为"这台机器上一批能收多少"直接决定"收完这个洞要几轮"，而它随库的
   * 形态走，事先算不出来。
   */
  batch_size: number;
  duration_ms: number;
  started_at: string;
  finished_at: string;
  /**
   * 为什么停的。**这一栏不是日志，是给用户看的结论**：
   *
   *   empty / budget          —— 正常收工（放完了 / 到点收工，剩下的下次再放）
   *   no_auto_vacuum          —— 这个库没开 auto_vacuum，增量回收是**空操作**。
   *                              点了会"瞬间完成、什么都没变"，不说出来就是骗人。
   *   stalled                 —— 放了一批 freelist 却没少（引擎行为反常），主动收工。
   *                              唯一一个 status=done 却带 last_error 的收工。
   *   converted / vacuumed    —— 启动期做的（转换 / VACUUM）
   *   insufficient_space      —— 启动期预检发现磁盘不够，**跳过了**（服务照常起）
   *   failed                  —— 出错，看 last_error
   */
  stop_reason:
    | "empty"
    | "budget"
    | "no_auto_vacuum"
    | "stopped"
    | "busy"
    | "stalled"
    | "converted"
    | "vacuumed"
    | "insufficient_space"
    | "failed"
    | "";
  last_error: string;
}

/**
 * 空间回收的两条路。只在 Go 侧是常量，前端拿到的就是字符串——
 * 加一个没见过的取值不该让老前端崩掉（所以取值用 `| string` 兜住）。
 */
export type ReclaimKind = "reclaim" | "vacuum" | "" | (string & {});

export async function getCompression(): Promise<CompressionStatus> {
  return apiRequest("/logs/compression");
}

export async function updateCompressionPolicy(
  policy: CompressionPolicy
): Promise<CompressionPolicy> {
  return sendJson("/logs/compression/policy", "PUT", policy);
}

/**
 * 起一轮迁移。
 *
 * `full` 从水位 0 重扫全表（已迁过的行会被候选过滤跳过，所以它是
 * "水位不可信了，重扫确认"，不是"再压一遍"）。
 *
 * `acknowledge_no_backup` 是原地迁移的确认：没探到备份又不带它，后端**拒绝开跑**。
 * 别在界面上默认传 true——那道门是唯一的"出事能盖回去"的保证。
 */
export async function runCompression(params: {
  full?: boolean;
  acknowledge_no_backup?: boolean;
} = {}): Promise<{ started: boolean; full: boolean; backup: CompressionBackup }> {
  return sendJson("/logs/compression/run", "POST", {
    full: params.full ?? false,
    acknowledge_no_backup: params.acknowledge_no_backup ?? false,
  });
}

export async function pauseCompression(): Promise<CompressionState> {
  return apiRequest("/logs/compression/pause", { method: "POST" });
}

/**
 * L2 降级：把库里的帧全部还原成明文。
 *
 * 它会让整个库**变大**（帧 → 明文），所以后端要求 confirm 必须是字面量
 * "decompress"，且必须 full=true。调用前请确保有备份：这一趟跑完，
 * 迁移的收益就没了，得重跑一遍才能回来。
 */
export async function rollbackCompression(): Promise<{ started: boolean }> {
  return sendJson("/logs/compression/decompress", "POST", { full: true, confirm: "decompress" });
}

/**
 * 起一轮空间回收：把 freelist 里的页还给文件系统。
 *
 * 它**不动数据**，所以没有 confirm 那道门——但它会**占写锁**（读不受影响，
 * 写请求会排队并在 busy_timeout 后失败），所以界面上要标成维护动作、别让人
 * 随手点。
 *
 * 两档，差别不是快慢而是**写请求的待遇**：
 *
 *   - `continuous=false`（默认）：跑满一轮（90 秒）就收工，剩下的下次再放。
 *     这 90 秒里写请求的 5 秒耐心必然耗尽 ⇒ **会失败**。
 *   - `continuous=true`：一路放到没有空洞为止，但切成"一批一轮 + 批间松手 0.1 秒"
 *     ⇒ 一把写锁最多被握一批的时间 ⇒ 写请求**排队但成功**。代价是松手那点纯等待：
 *     真机那趟 2,628 批，约 4–5 分钟（在 15 分钟的搬运之上），不是数量级的变化。
 *
 * 那个"一批的时间"**不是某个常数**：库的形态一变，同样 512 条能从 1.1 秒变成 8.9 秒
 * （真机两份库的对照），而 8.9 秒越过了写请求 5 秒的耐心——线上就是这么成片 500 的。
 * 所以后端按每批实测耗时自己调批量（16–512），见 service.nextBatchSize。
 *
 * 库没开 auto_vacuum 时这是个空操作，后端会如实回 `no_auto_vacuum`。
 */
export async function reclaimStorage(
  continuous = false
): Promise<{ started: boolean; continuous: boolean }> {
  return sendJson("/logs/compression/reclaim", "POST", { continuous });
}

/** 请求停止持续回收。**批间生效**，返回成功不等于已经停了。 */
export async function stopReclaim(): Promise<{ stopping: boolean }> {
  return apiRequest("/logs/compression/reclaim/stop", { method: "POST" });
}

/**
 * 重整（VACUUM）：整库重写一遍，一次把 freelist 还干净。
 *
 * 它是增量回收的**对症版本**，两者不是快慢之分而是分工：
 *
 *   大空洞（迁移、回滚、批量删除之后）→ 重整，一次还干净
 *   小的、经常性的那部分            → 增量回收，不必额外磁盘、不必停服务
 *
 * 代价的形状与回收**不同**，界面上必须说清：回收是"写请求排队、多半成功"，
 * 而重整全程持 EXCLUSIVE —— 那几十秒里**连读都进不来**，写请求直接失败。
 * 换来的是一次到位：同一份 7 GiB 的库，实测重整 55–59 秒，增量回收要 881 秒。
 *
 * 后端在动手之前**同步**预检磁盘（要 2 倍库大小 + 余量），不够就拒。所以调用方
 * 应该用 `db.file_size` 与 `db.disk_free_bytes` 提前算出够不够、把按钮禁掉，
 * 而不是让用户点了才看到失败。
 */
export async function vacuumStorage(): Promise<{ started: boolean; plan: VacuumPlan }> {
  return apiRequest("/logs/compression/vacuum", { method: "POST" });
}

/** 重整动手之前能算出来的那几个数，也是拒绝时用来说明"差多少"的那三个。 */
export interface VacuumPlan {
  /** 库文件当前大小。 */
  file_size: number;
  /** 库所在卷的空闲字节数。 */
  free_bytes: number;
  /** 这一次重整要的空闲字节：2 × 库大小 + 余量。 */
  need_bytes: number;
}

export async function updateReclaimPolicy(policy: ReclaimPolicy): Promise<ReclaimPolicy> {
  return sendJson("/logs/compression/reclaim/policy", "PUT", policy);
}

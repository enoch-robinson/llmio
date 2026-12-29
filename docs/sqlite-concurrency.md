# SQLite 并发写入与运维

## 部署

`models.OpenSQLite` 为每个数据库池建立独立的写入调度器，沿用 `BEGIN IMMEDIATE`
和[提交失败回滚保护](db-busy-lock-fix.md)。无需迁表。`DB_WAL` 默认关闭，
不会把已有 WAL 库强制切回 DELETE。单机本地存储可显式设置 `DB_WAL=true`，
重启后在「系统配置 → 数据库压缩」核实实际日志模式。WAL 下采用 `synchronous=NORMAL`，
断电可能丢失最近提交；备份应使用 SQLite 一致性备份，或停服务并确认已完成检查点再复制。
跨主机共享文件系统、切换与回退条件见 [WAL 评估](db-wal-evaluation.md)。

## 调度边界

- 同一池内的 GORM 默认写事务、显式 `Transaction` 和 `database/sql.BeginTx` 统一排队。
  读查询和 `ReadOnly` 事务不取写入名额。池最多打开 32 个连接、保留 8 个空闲连接。
  写者在取得连接后才排队，因此调度器最多同时容纳 32 个连接；超出部分由 `database/sql`
  等待，受调用方上下文控制。不同进程、其他池和裸 SQL `BEGIN` 不在该调度器内。
- 管理、日志（计费与审计）、维护按 4:2:1 轮转，同类先进先出，空队列直接跳过。
  按事务数分配机会，不按毫秒抢占。事务内一律用 `tx`，不要通过根连接池再次发起写事务。
  新增非事务型维护写入时，先固定连接，再调用 `sqlitex.RunMaintenance`，内部不能再开事务。
- 可取消管理事务在开始前遇到外部锁时，最多尝试 4 个 20 ms 等待片，随后恢复原连接超时。
  这不限制同池排队、事务内 SQL、提交和磁盘同步耗时。禁止自动重放管理事务体。
  后台计费、审计分别提交，撞锁时各自最多尝试 3 次并退避；转发端仍按两条有界队列背压。
  请求取消不会丢弃已接收的后台记录。磁盘故障或外部长期占锁仍可能耗尽重试。
- 计量与 IO 明细默认同事务写入。批量插入遇到明细约束冲突时，确认回滚后逐条重试，
  不牺牲同批其他请求的 IO。仅当单条 `chat_ios` 插入返回 SQLite `SQLITE_CONSTRAINT`
  且回滚成功时，才用原 ID 在新事务中仅插入计量，保留状态与用量，`chat_io` 设为假。
  成功后告警 `chat_io 约束冲突，已仅保存计量`，只附 `log_id`，不计入 `billing_failures`。
  主表冲突、缺表、撞锁、磁盘错误不触发此降级。
- 计量提交失败时，仅当驱动直接返回 SQLite `SQLITE_BUSY`，且同一连接上的驱动回滚或
  兜底 SQL `ROLLBACK` 明确成功，才按原 ID 整批重试，共用上述 3 次尝试上限。
  “没有活动事务”只说明连接可复用，不能证明已回滚。其他提交错误或回滚未确认时，
  不重放、不拆批，需按原 ID 核对数据库。`FlushLogWriter` 只保证排空，不保证写入成功。
- 审计删除以固定时间点为界，每次最多 256 行；取消时已提交的批次保留。日志清理以
  15 ms 为自适应目标。增量回收执行 10 ms 后若有前台或日志写者等待，就在页边界让出。
  压缩迁移发现积压时下一批最多取 16 行、4 MiB，超大单行仍单独处理。上述目标不是硬上限。
  整库 `VACUUM` 必须连续执行，安排在低峰期。

## 观测

管理端 `GET /api/logs/compression` 的 `sqlite` 字段独立于缓存的空间统计。读取指标
不扫描业务表，不执行 `wal_checkpoint`。写入时只更新定长环形缓冲区；查询时复制后排序。

| 字段 | 口径 |
| --- | --- |
| `journal`、`auto_checkpoint_pages`、`wal_bytes` | 启动时实测模式及自动检查点页阈值、当前 WAL 文件字节数。文件可复用，大小不等于未合并页数 |
| `connections`、`pool_waits` | 正使用的连接数、池累计等待次数，包含读请求 |
| `active`、`waiting` | 写入名额是否占用、已取得连接而等待调度的数量 |
| `billing_queue`、`audit_queue` | 各自等待出队的记录数，不含正在落库的批次 |
| `writes`、`samples` | 已结束的写事务/维护操作数（含回滚），最近最多 512 次用于分位计算 |
| `wait_p99_us`、`hold_p50_us`、`hold_p95_us`、`hold_p99_us` | 从提交调度到 BEGIN 完成、从 BEGIN 完成到提交或回滚结束的微秒数。非事务维护按整个回调计时。未开始的事务不计时 |
| `busy`、`canceled` | BEGIN 或事务收尾等向上返回的 Busy/Locked 次数、调度队列中取消次数 |
| `retries`、`billing_retries`、`audit_retries` | 管理 BEGIN、计费、审计各自追加的尝试次数；一次最终成功也可能有多次重试 |
| `billing_failures`、`audit_lost` | 后台计费写入失败（含事务结果未确认）、审计损失记录数，审计包含重复 trace 冲突。两者按进程累计 |

## 复验

```sh
go test -tags=devui ./pkg/sqlitex ./service -run '^Test(CommitBusy|RollbackFallback|LogWriterRetriesCommitBusy|LogWriterDoesNotReplayUncertainTransaction)$'
go test -race ./pkg/sqlitex ./service -run '^Test(WriterAdmission|WriterExternalBusy|WriterFairness|SQLiteMixedWrites|PrivacyQueuedProjectionBusyRetry|PrivacyWriterSaturation)$'
go test ./handler -run '^TestPrivacyExitMatrix$'
go test -exec 'env TMPDIR=/dev/shm' ./pkg/sqlitex -run '^$' -bench BenchmarkWriterContention -benchtime=512x -count=3 -benchmem
```

最后一条使用 Linux tmpfs 隔离磁盘抖动。对照组和调度组均有提交失败保护、相同连接上限和
SQL，每组 8 个并发写者、512 次独立 1 KiB 写入，结束核对总行数。`p99-us` 是单次开始事务到
提交完成的墙钟耗时，不是接口耗时。三轮中位数：

| 模式 | P99 对照 → 调度 | 平均每笔时间（总耗时/笔数）对照 → 调度 |
| --- | ---: | ---: |
| DELETE | 34.844 → 2.151 ms | 382.536 → 193.029 µs |
| WAL | 10.536 → 1.703 ms | 220.075 → 89.267 µs |

可取消管理写事务的分配中位数由 18 增至 34 次/笔，包含超时读写和调度成本。后台日志批次不走
管理事务的超时切片。这组结果用于衡量锁竞争，不代表生产磁盘吞吐、网关端到端延迟或持久性。

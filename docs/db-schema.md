# SQLite 启动与结构检查

程序不自动备份或降级。升级前先停服，[备份完整数据目录和密钥](../wiki/Deployment.md#数据备份与恢复)，再用副本验证目标版本。回退须停服并用原程序恢复升级前的备份；备份后的写入不会随之恢复。

**V3 升级不可逆。** 新版首次成功升级旧库时，会在同一事务中删除 `privacy_events` 和 `privacy_revisions` 及其索引，清除全部历史和仍生效的隐私策略、审计记录、加密原文片段与误报反馈。升级后旧策略不再生效。普通日志、IO 正文、计量、密钥、订阅凭据和其他业务数据保留，即使与审计记录使用相同的追踪 ID。删表不等于安全擦除磁盘，也不会清理备份。仅换回旧程序无法恢复这些数据。

## 启动迁移

支持迁移的版本用 SQLite `PRAGMA user_version` 记录结构版本，在切换 WAL 前完成迁移和校验。

- 空库直接创建最新结构并标号，不逐个执行历史脚本。
- 未标版本的非空库（`user_version = 0`）支持 `v0.10.4-enoch.10`、V1（`a008398`）、V2（`5696c45`）和 V3。旧正式版的 `model_with_providers` 同时缺少档位和缓存三列时，先在事务内补 `tier_policy`（空字符串）和 `fast_fallback`（关闭），再按完整 V1 结构校验。不匹配则回滚，不能用来修复部分缺列的库。
- V1 自动升级到 V2，为 `model_with_providers` 添加 `cache_session_policy`，已有关联默认值为 `passthrough`。V2 不重复加列，校验旧结构后升级到 V3。未标版本且已有缓存列、两张隐私表均不存在时，按完整 V3 结构校验后标号；只缺一张则拒绝启动。
- 已标版本的库从记录的版本逐级升级。所有升级步骤、版本写入和最终结构校验在同一事务内完成，失败则回滚并停止启动。未知结构和高于程序支持范围的版本均拒绝启动。

校验覆盖列名、类型、主键及 `AUTOINCREMENT`、可空性、默认值和索引（含顺序与唯一性），不扫描业务行，不要求列顺序一致。可选的订阅凭据表存在时校验并保留，不存在时仍在首次启用订阅时创建。

日志正文的明文、压缩帧和块引用可混合读取。压缩、解压和空间回收独立于结构迁移。

## 迁移脚本与验证

`models/migrations/0001_baseline.sql` 是冻结的 V1 结构参照，仅用于识别和测试。迁移脚本从 `0002_cache_session_policy.sql` 起按四位连续编号追加，末号即最新版本，无需另设版本常量。已发布脚本不得修改。

仅 `0003_drop_privacy.sql` 例外，按顺序执行 `DROP TABLE privacy_events; DROP TABLE privacy_revisions;`，不允许其他语句。其余文件只写 `CREATE TABLE`、`CREATE [UNIQUE] INDEX` 或 `ALTER TABLE 表名 ADD COLUMN`，表名用普通标识符，语句以分号分隔，不加前置注释或在字面量中使用分号。事务和 `user_version` 由程序管理。新增列须兼容已有数据；大表建索引、重建表、数据回填或 `VACUUM` 等重操作应单独评估和实施。

修改 GORM 模型、索引或启动路径后，运行：

```sh
go test -tags=devui ./models
go test -tags=devui ./service -run 'TestStorage|TestLogCompress'
```

验证空库初始化、未标版本库识别、逐级升级、重启保留数据、异常库拒绝启动及失败回滚。CI 已通过 `make cover` 运行 `models` 测试。发布说明须列明受影响的表和恢复方式。

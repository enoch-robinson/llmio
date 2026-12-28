# SQLite 启动与结构检查

当前版本只支持空库和结构匹配的库。更换版本前停服并[备份整个数据目录](../wiki/Deployment.md#数据备份与恢复)，包括加密密钥。先用副本验证，保留原程序和原目录。

- 空库：`models.Init` 在一个事务内创建业务表及索引。凭据表在首次启用订阅时创建。
- 已有库：启动时检查业务表的列名、类型、主键及其 `AUTOINCREMENT` 属性、可空性、默认值和索引（包括顺序与唯一性）。凭据表存在时也要匹配。校验不扫描业务行，不要求建列顺序一致。
- 缺表、缺列、额外列或索引不匹配时，启动失败并指出表名。检查在切换 WAL、写配置、启动维护和监听端口前完成。程序不升级旧结构、不回填历史行。
- 遇到不兼容库，使用原版本配合原数据目录恢复服务；也可为新实例挂载独立空目录并重新配置。不要删除原库或仅补几个列名后强行启动。

`model_with_providers` 新增 `cache_session_policy`。已有列中的空串等同于 `passthrough`，但缺列的旧库会被拒绝启动。仅当停服备份后确认副本与目标结构的唯一区别是缺少此列时，可在副本上执行以下 SQL，再用新版本检查完整结构并核对关联。检查会比较 SQLite 记录的默认值文本，保留默认值的双引号。回退时使用原程序和未改动的原目录。

```sql
ALTER TABLE model_with_providers ADD COLUMN cache_session_policy TEXT NOT NULL DEFAULT "passthrough";
```

日志正文的明文、压缩帧和块引用都可能由当前版本写入，仍可混合读取。压缩、解压和空间回收独立于结构检查。

修改 GORM 模型、索引或启动路径后，运行：

```sh
go test -tags=devui ./models -run 'TestInit|TestHotPathIndexes'
go test -tags=devui ./service -run 'TestStorage|TestLogCompress'
```

确认新库可读写、重启保留用户配置、不匹配的库拒绝启动且原文件不变。结构变更会影响现有部署，在发布说明中明确受影响的表和恢复方式。

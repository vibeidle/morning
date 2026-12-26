[English](README.md) | [简体中文](README.zh-CN.md)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/morning-lockup-dark.svg" />
  <img src="docs/brand/morning-lockup-light.svg" alt="morning" width="220" />
</picture>

# morning

morning 是一个开源 Message Hub。

> [!WARNING]
> morning 正在积极开发中，当前协议与接口均不稳定且可能随时变更，**请勿用于生产环境**。

## 数据库升级与备份还原

在升级已有 SQLite 实例（`morning.db` 与 `workflow.db`）前，morning 会先检查记录的库结构版本：若数据库版本高于当前程序支持上限，则拒绝启动（`schema.database_too_new`）且不改动库文件；若需要升级，则会先在 `MORNING_HOME/backups/schema-v<from>-to-v<to>-<timestamp>/` 下原子生成包含 `morning.db`、`workflow.db` 和 `manifest.json` 的一致性备份。PostgreSQL 不会自动执行 `pg_dump`，请在升级前先使用 `pg_dump` 或 `scripts/upgrade` 备份。

如需从迁移前备份手动还原 SQLite 数据库，请按以下步骤操作：

1. 停止 `morning`。
2. 将当前的 `morning.db`、`workflow.db` 以及它们旁边的 `-wal`、`-shm` 文件全部移到别处。
3. 从 `MORNING_HOME/backups/` 下的同一个备份目录复制 `morning.db` 和 `workflow.db` 回原位置。
4. 启动 `manifest.json` 中 `fromAppVersion` 对应的 `morning` 版本（为空表示 `v0.0.1`）。

## 许可证

[GNU Affero General Public License v3](LICENSE)

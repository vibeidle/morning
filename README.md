[English](README.md) | [Chinese (Simplified)](README.zh-CN.md)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/brand/morning-lockup-dark.svg" />
  <img src="docs/brand/morning-lockup-light.svg" alt="morning" width="220" />
</picture>

# morning

morning is an open-source message hub.

> [!WARNING]
> morning is under active development. Protocols and APIs are unstable and subject to breaking changes — **do not use in production**.

## Database Upgrades and Backup Restore

Before upgrading an existing SQLite installation (`morning.db` and `workflow.db`), morning checks the recorded schema version, refuses to start if the database is newer than the running build (`schema.database_too_new`), and creates an atomic snapshot in `MORNING_HOME/backups/schema-v<from>-to-v<to>-<timestamp>/` containing `morning.db`, `workflow.db`, and `manifest.json`. PostgreSQL deployments are not backed up automatically; back up with `pg_dump` or `scripts/upgrade` before upgrading.

To manually restore SQLite databases from a pre-migration backup:

1. Stop `morning`.
2. Move the current `morning.db`, `workflow.db`, and any accompanying `-wal` and `-shm` files to another directory.
3. Copy `morning.db` and `workflow.db` from the same backup directory in `MORNING_HOME/backups/` back to their original locations.
4. Start the `morning` version recorded in `manifest.json` under `fromAppVersion` (an empty value means `v0.0.1`).

## License

[GNU Affero General Public License v3](LICENSE)

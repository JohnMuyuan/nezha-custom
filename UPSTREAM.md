# Upstream Baselines

本仓库为基于哪吒监控（Nezha Monitoring）V2 全家桶整合而成的单仓库（Monorepo）魔改项目。

| 本地目录 | 上游仓库 | 基线版本 | 上游 Commit | 开源协议 |
| :--- | :--- | :--- | :--- | :--- |
| `dashboard/` | [nezhahq/nezha](https://github.com/nezhahq/nezha) | `v2.12.1` | `7c97c3526e06da828837ec81884092b3ee8fa94e` | WTFPL v2 |
| `frontend-user/` | [hamster1963/nezha-dash-v2](https://github.com/hamster1963/nezha-dash-v2) | `v2.7.0` | `1dd038bea8f6c5143c3e8fb4077fead24994fe4e` | Apache-2.0 |
| `frontend-admin/` | [nezhahq/admin-frontend](https://github.com/nezhahq/admin-frontend) | `v2.10.0` | `fbd63f378072124ea8041cf38591bc2c3f782b82` | WTFPL v2 |
| `agent/` | [nezhahq/agent](https://github.com/nezhahq/agent) | `v2.12.0` | `bde97f2c79edae3c61c96800c5a902359ebacd39` | Apache-2.0 |

> 注：合并上游 `v2.12.1` / `v2.10.0` 时，因上游 S3 加密备份（`#1252`）与自研 `/dashboard/migration` Telegram 备份中心同名冲突且依赖密码二次验证，故按“魔改优先”跳过上游 S3 备份；同时保留单管理员纯 Passkey/2FA 登录、向导式告警/通知/设置页面。

各模块原有许可证文件均完整保留在对应子目录下。

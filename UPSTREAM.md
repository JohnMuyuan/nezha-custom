# Upstream Baselines

本仓库为基于哪吒监控（Nezha Monitoring）V2 全家桶整合而成的单仓库（Monorepo）魔改项目。

| 本地目录 | 上游仓库 | 基线版本 | 上游 Commit | 开源协议 |
| :--- | :--- | :--- | :--- | :--- |
| `dashboard/` | [nezhahq/nezha](https://github.com/nezhahq/nezha) | `v2.13.0` | `3bd7853e2f7fab299d63cbcc50ade764c88e9a55` | WTFPL v2 |
| `frontend-user/` | [hamster1963/nezha-dash-v2](https://github.com/hamster1963/nezha-dash-v2) | `v2.8.0` | `fd27ecfe2aa9ed5855599909dbc575eb8b76b1d8` | Apache-2.0 |
| `frontend-admin/` | [nezhahq/admin-frontend](https://github.com/nezhahq/admin-frontend) | `v2.13.0` | `71903bc82f92cc19383613cf71210f660eb9e3ad` | WTFPL v2 |
| `agent/` | [nezhahq/agent](https://github.com/nezhahq/agent) | `v2.12.3` | `4e2767b332c1b5a74df47a91c71b6238b30c2a09` | Apache-2.0 |

> 注：合并上游 `v2.12.1` / `v2.10.0` 时，因上游 S3 加密备份（`#1252`）与自研 `/dashboard/migration` Telegram 备份中心同名冲突且依赖密码二次验证，故按“魔改优先”跳过上游 S3 备份；同时保留单管理员纯 Passkey/2FA 登录、向导式告警/通知/设置页面。

## 合并记录

### 2026-12-24：nezha v2.13.0 / nezha-dash v2.8.0 / admin-frontend v2.13.0 / agent v2.12.3

取各上游最新稳定 tag。tag 之后只有依赖升级、CI 与贡献者列表提交，未合入。

**跳过项**

- 上游 S3 加密备份（`pkg/backup`、`restore_startup`、`minio-go`、`age` 依赖及对应前端）：与 `/dashboard/migration` 冲突，继续跳过。
- `.github/` 工作流：本仓库不使用 GitHub Actions。

**冲突处理**

| 模块 | 位置 | 决策 |
| :--- | :--- | :--- |
| agent | `connection_session.go` | 采用上游的会话预算、有界结果队列和 `drained` 通知；保留本仓库对 daemons 的限时等待 |
| agent | `connection_config.go` | 采用上游的头部/流窗口上限与 localhost 固定；保留 keepalive 与故障切换。备用地址必须携带同一份配置快照，否则会被上游的代际检查判为过期连接 |
| agent | `main.go` | 采用上游的配置代际检查与更新锁；保留多路切换。定制版（`-custom.`）不再接受上游 Release 覆盖，强制更新同样拒绝 |
| agent | `pkg/pty/pty.go` | 采用上游的 `stopTerminalJobs` 与单次关闭；保留子进程限时回收 |
| dashboard | `service.go` | 保留 TTL/SWR 缓存；覆盖判断改用上游 `ServiceCoversServer`，延迟总览同步支持按分组监控 |
| frontend-admin | `alert-rule.tsx` | 保留向导界面，移植上游的流量校准、规则校验与范围过滤 |
| frontend-admin | `notifier.tsx` / `service.tsx` / `main.tsx` | 保留向导与序号显示，加入任务模板说明与监控分组 |
| frontend-admin | `package-lock.json` | 按合并后的 `package.json` 重新生成（原锁文件缺少 `webauthn-polyfills` 等包，`npm ci` 会失败） |

各模块原有许可证文件均完整保留在对应子目录下。

# LoopForge platform

Preserve the platform architecture; keep deployment-specific adapters isolated. Detailed source synchronization records are maintained locally and are not required for community changes. The original local workflow runtime lives in `local/`; follow `local/AGENTS.md` there. Never copy private deployment files, credentials, staff data, or internal infrastructure into this repository.

# AGENTS.md

本文件面向所有在仓库内工作的 AI agent 与人类贡献者，约定 repo 层与 handler 层的结构规则。
新增代码必须遵守；发现历史偏差时先归位再继续。

## repo 层（internal/repo）

每个领域一个 Repo，文件与方法一一归属：

| 领域 Repo | 拥有 |
|---|---|
| `CatalogRepo` | agents/rules/skills/MCP servers/executors/sandboxes（docker 内嵌 Dockerfile，native 只有环境变量）/workflows/repositories/sync config/schedule jobs/definition revisions/generic templates |
| `ProjectsRepo` | projects、project members |
| `IssuesRepo` | issues、issue comments |
| `TasksRepo` | tasks（跨实例幂等记录） |
| `UsersRepo` | users、credentials（含平台共享 CodeBuddy Key）、platform admins |
| `TokensRepo` | API tokens |
| `AssistantRepo` | Studio 助手会话、定时 prompts |
| `RunsRepo` | runs 及其子资源、run leases、workflow metrics、run evals |
| `RunnersRepo` | CLI runner 注册表、runner tasks/events |
| `DeliveryRepo` | MR delivery 状态与锁 |
| `AnalyticsRepo` | 只读运营分析视图 |
| `PreviewsRepo` | run previews |
| `EngineInstancesRepo` | engine instances |
| `EvolutionRepo` | 资产进化：evo policies/findings/proposals/replays/signals/samples、asset versions、run asset pins |
| `ProjectCredentialsRepo` | 项目凭据（项目级环境变量密钥） |
| `BusinessDomainsRepo` | 业务域及项目归属 |
| `InsightsRepo` | 外部洞察数据源及其执行记录采集 |
| `RoomsRepo` | 项目群聊及消息 |
| `SpacesRepo` | 叠加在群聊上的会话空间：关联需求、成员、版本化产物、线程 |
| `KnowledgeRepo` | 按用户隔离的知识库连接器与设置 |
| `PlatformSettingsRepo` | 平台管理员维护的全局设置 |
| `SSHHostTrustRepo` | 平台级 Git SSH 主机公钥 |
| `HTTPSHostTrustRepo` | 平台授权的 Git HTTPS 端点 |
| `GitHTTPHostTrustRepo` | 管理员批准的明文 HTTP Git 端点 |
| `NotificationsRepo` | Bot 推送目标与通知投递 |
| `BotInteractionsRepo` | Bot 长连接租约与交互队列 |

规则：

1. **禁止在 `Store` 上新增领域方法。** `Store`（repo.go）只做两件事：
   - 组合各领域 Repo（匿名嵌入）与连接生命周期（`Open`/`Close`）；
   - 必须跨领域合并的视图（现已全部降级进领域 Repo，如
     `CatalogRepo.Workflow`/`Workflows` 合并 generic_templates）。
   - 合并视图的行为契约：`CatalogRepo.Workflows` 先按 `UpdatedAt` 排序
     workflows 表行，generic 模板恒追加在尾部（不得混入排序）；
     `Workflow(id)` generic 模板优先于同 ID 物理行；写路径
     （`PutWorkflow`/`DeleteWorkflow`）经 `storedWorkflow` 只看物理表。
2. 新实体先找所属领域 Repo；确实没有就新建一个 `XxxRepo`，并在 `newStore`
   中装配。领域间协作用 `newStore` 里的显式指针注入（如 `RunsRepo` 持有
   `issues`/`catalog`），不允许循环依赖。
3. 领域 Repo 的共享依赖只有 gorm 句柄（`deps`），不要往 `deps` 加别的。
4. 写一个文件挂多个领域 receiver 是坏味道；同一领域的方法可分布在多个文件
   （如 `runs.go`/`run_evals.go` 都属 `RunsRepo`），但文件不得为其他领域定义方法。
5. 只有 `Store` 匿名嵌入领域 Repo；领域 Repo 之间一律用具名指针字段。
6. 以上规则与本表由 `internal/archtest` 在 `go test` 中检查：新增领域 Repo
   时同步更新本表，新增 `Server` 方法需同时更新其中的服务级端点白名单。

## 迁移与 seed（migrations/）

1. **代码不做迁移、不做 seed。** `repo.Open()` 只负责连接和 gorm
   AutoMigrate 的增量 DDL（补缺失的表/列/索引）。基线 schema、数据迁移
   （改数据、删行、删列）和 seed 数据一律写成 `migrations/` 下的 SQL
   脚本。官方 Compose 安装与升级按部署文档执行指定的 SQL。迁移 041 由
   `./start.sh pull` 在确认目标镜像兼容且数据库仍有旧资产表后、启动新版前执行。
   其余需要运维处理的迁移按发布说明手动执行。数据库执行过哪些迁移记录在
   `loopforge_schema_migrations` 账本里，由运维显式运行的
   `loopforge-migrate`（`cmd/loopforge-migrate`，不在启动路径）维护。
2. 每个分支自带自己的迁移脚本，不做任何自动化生成（没有 seedgen 之类的
   工具）。脚本命名 `NNN_描述.sql`，按序号递增。053 及之前的重复序号已冻结；
   新脚本的序号必须唯一且大于现有最大序号，并按顺序登记到
   `migrations/manifest.json`，写明 mode：
   - `startup`：只加表/列/索引，且 gorm 增量 DDL 已能创建（只记账，不执行）；
   - `auto`：可无人值守、可重复执行（`up` 自动执行）；
   - `manual`：需要停机窗口或人工核对输出（`up` 在此停下，运维执行后 `mark`）；
   - `retired`：不得再用于当前 schema。
   `manual` 和 `retired` 必须写 note。`go test ./internal/migrate` 校验清单；
   CI 在真实 MySQL 上验证 `startup` 不改 schema、`auto` 可重复执行。
3. 禁止新增 `ensureXxx`/`migrateXxx`/`seedXxx` 之类的启动自愈逻辑写入
   生产路径。测试专用的默认数据只存在于 `internal/repo/opentest.go`
   （`OpenTest`，仅测试调用，生产代码不得引用）。`internal/archtest` 检查
   启动函数（`repo.Open`/`newStore`、`httpapi.New`/`newWithNotifications`）
   不直接调用 `ensure*`/`seed*`/`migrate*`/`backfill*`，且 `seed*` 只出现在
   `opentest.go`；新增启动函数时同步更新其中的 `startupFuncs`。

## handler 层（internal/httpapi）

1. 每个领域一个 handler struct（`authHandlers`、`usersHandlers`、
   `catalogHandlers`、`issuesHandlers`、`tasksHandlers`、`runsHandlers`、
   `previewsHandlers`、`streamHandlers`、`runnersHandlers`、
   `scheduleHandlers`、`tokenHandlers`、`syncHandlers`、
   `assistantHandlers`、`mcpHandlers`、
   `marketHandlers`、`evolutionHandlers`…），在 `server.go` 的 `Server` 中以指针装配。
2. **新领域必须新建自己的 handler struct**，不要把方法挂到现有领域 handler
   或 `Server` 上。
3. 同一领域的多个文件允许（`run_eval.go`/`run_workspace.go` 属
   `runsHandlers`），但一个文件不得为别的领域 handler 定义方法。
   纯共享的包级 helper（无 receiver）可以放独立 helper 文件。
4. `Server` 只保留服务级端点与入口装配（`health`、`capabilities`、
   `openAPI`、`bootstrap`、`observabilitySpec`、`otel` 等）。
5. 跨领域协作走显式注入（如 `issuesHandlers` 持有 `tasks`/`stream`），
   与 repo 层同构。

## 前端设计参考（chatbot/、web/）

1. 前端改动先读根目录 `design.md`，沿用其中的布局、图标、动效与交付约定。
2. 视觉结构与布局参考 Grasp（MIT，许可见 `chatbot/src/assets/provider-logos/LICENSE.grasp`）。
3. 图标、动效与组件设计语言参考 Harness UI（MIT，许可见 `web/app/harness-ui-LICENSE.txt`）。
4. 引入上游素材或代码时保留 MIT 许可与来源说明，许可文件位置见
   `design.md`「设计参考」。

## 历史整改记录

- 2026-09：`platform_admin.go` 全部并入 `UsersRepo`；`generic_store.go`
  模板 CRUD 并入 `CatalogRepo`；`run_preview.go` 拆出 `previewsHandlers`
  （runner 侧上传端点归还 `runners.go`）；`agent_tool_native.go` 的领域
  方法归还 `assistant.go`/`clarify_mcp.go`，只留包级 helper；
  `Workflow`/`Workflows` 合并视图降级进 `CatalogRepo`（写路径经
  `storedWorkflow` 只看物理表）；删除全部代码内 seed/数据迁移
  （`seed`/`ensureGenericDockerDefaults`/`ensurePlatformAdmins`/
  `migrateLegacyProjectTapd`），`Open` 只留连接 + gorm AutoMigrate，
  `migrations/` 清空为手动 SQL 脚本目录，测试默认数据移入
  `internal/repo/opentest.go`。
- 2026-12：删除启动时遍历全部项目安装默认市场 MCP 的
  `ensureDefaultMCPsForAllProjects`（公开版默认列表为空，实际为空转；
  新建项目、复制通用模板时的同名调用一并删除），tracker 同步配置改为启动时
  无条件加载；`internal/archtest` 增加启动函数与 seed 位置检查。

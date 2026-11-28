# 架构

## 1. 总图

```
 App（hachi_flutter）──┐                       ┌── 控制台（MyGo 原生 UI，Mac）
 App（sentry_flutter）─┤                       ├── CLI（hachi … --json，代理用）
 CI（sentry-cli）──────┤ Cloudflare → Caddy    │
 旧 App（pug_flutter）─┘   HTTPS               │
                        │                      │
                        ▼                      ▼
              ┌──────────────────────────────────────┐
              │ hachi（一个 Go 进程，127.0.0.1:18100）│
              │                                      │
              │  摄入 API ──► 磁盘队列 ──► 消费者     │
              │  查询 API ◄── 查询层                  │
              │  后台任务：保留、导出、告警、符号清理 │
              └───────┬───────────────┬──────────────┘
                      ▼               ▼
                 Postgres 16     ClickHouse 26
                 （会变的状态）  （只追加的事件）
                      │               │
                      └── 数据目录 ───┴──► 每天备份到 R2
                          符号文件、附件、磁盘队列、Parquet 导出 ──► data-lake
```

## 2. 进程和容器

| 容器 | 内容 | 对外端口 |
|---|---|---|
| `hachi` | 一个 Go 二进制，所有角色都在里面 | `127.0.0.1:18100` |
| `postgres` | Postgres 16 | 不映射 |
| `clickhouse` | ClickHouse 26.x，低内存配置 | 不映射 |

对比：pug 14 个容器，crashlite 2 个容器。hachi 用 3 个替掉这 16 个。


一个二进制里的子命令：`hachi serve`、`hachi migrate`、`hachi admin …`（配对码、项目、导入、按用户删除）、`hachi query …`（CLI 客户端）。

## 3. 模块边界

仓库布局：

```
cmd/hachi/            服务端 + CLI 入口
pkg/api/              线上类型和 HTTP 客户端（服务端、CLI、控制台共用）
internal/…            服务端内部包
console/              MyGo 控制台，独立 go.mod
sdk/hachi_flutter/    Flutter 插件
sdk/hachi_sentry/     和 sentry_flutter 的桥接包
third_party/dartsym/  从 crashlite 搬来，MIT
```

服务端内部包：

| 包 | 职责 | 可以依赖 | 不许依赖 |
|---|---|---|---|
| `pkg/api` | 请求和响应的结构体、错误码、客户端 | 标准库 | 任何 `internal` |
| `internal/httpd` | 路由、鉴权中间件、限流、解压 | `auth`、各 handler | 存储驱动 |
| `internal/auth` | key 和 token 的校验、角色、配对码 | `store/pg` | — |
| `internal/spool` | 磁盘队列：追加、组提交、检查点、重放 | 标准库 | 其他 `internal` |
| `internal/ingest/analytics` | 校验、补充属性、剥 IP、写队列 | `spool`、`auth` | ClickHouse |
| `internal/ingest/sentry` | envelope 解析、解压、剥 IP、写队列 | `spool`、`auth` | Postgres |
| ~~`internal/ingest/pugcompat`~~ | 不做（Q3 定 B） | — | — |
| `internal/sentrycli` | chunk-upload、assemble、releases | `debugfiles`、`auth` | — |
| `internal/pipeline/events` | 队列 → 攒批 → ClickHouse | `spool`、`store/ch` | Postgres |
| `internal/pipeline/people` | identify、set、setOnce → Postgres → ClickHouse 投影 | `spool`、`store/pg`、`store/ch` | — |
| `internal/pipeline/crash` | 队列 → 还原 → 分组 → 存事件 → 告警 | `symbolicate`、`grouping`、`store/pg` | — |
| `internal/symbolicate` | 帧改写、ProGuard；带上限的缓存 | `debugfiles`、`dartsym` | 存储驱动 |
| `internal/debugfiles` | 符号文件存取，契约同 crashlite | `store/pg`、磁盘 | — |
| `internal/grouping` | 指纹、版本比较、回归判定。纯函数 | 标准库 | 一切 I/O |
| `internal/query` | 趋势、漏斗、留存等的 SQL 生成 | `store/ch` | `httpd` |
| `internal/store/pg`、`store/ch` | 连接、迁移、读写 | 驱动 | 业务包 |
| `internal/jobs` | 保留、导出 Parquet、符号清理、告警扫描 | 各 store | `httpd` |
| `internal/alert` | webhook 发送、冷却 | 标准库 | — |

三条硬规则：

1. 摄入路径只碰磁盘队列，不碰数据库。数据库挂了照样收。
2. `grouping` 和 `symbolicate` 的核心是纯逻辑，能拿历史事件回放测试。
3. 控制台和 CLI 只通过 `pkg/api` 说话，不直接连数据库。

## 4. 两条摄入链路

### 分析事件

| 步骤 | 做什么 |
|---|---|
| 1 | `POST /v1/batch`，gzip 的 NDJSON，头里带 ingest key 和批次 id |
| 2 | 校验 key；逐条校验；坏的单独记原因 |
| 3 | 补充：接收时间、时钟校正（用 `sent_at`）；geo 开了才读 `CF-IPCountry` |
| 4 | 追加到磁盘队列，组提交（最多等 50ms） |
| 5 | 回 200：`{accepted, rejected:[{id, reason}]}`，带 `X-Hachi: 1` 头 |
| 6 | 消费者攒批（1 秒或 1000 条）写 ClickHouse，然后推进检查点 |
| 7 | 画像类记录（identify、set、setOnce）走另一个消费者，按用户哈希分片顺序应用 |

### 崩溃

| 步骤 | 做什么 |
|---|---|
| 1 | `POST /api/{project}/envelope/`，按 `X-Sentry-Auth` 或 `sentry_key` 认项目 |
| 2 | 解压（gzip、deflate、br、zstd），限大小，剥 IP |
| 3 | 原始 envelope 追加到磁盘队列，回 200 |
| 4 | 消费者解析 item：`event` 进流水线，`attachment` 落盘，其余计数 |
| 5 | 符号还原 → 算指纹 → 在一个 Postgres 事务里更新 issue、判回归、写事件 |
| 6 | 同时往 ClickHouse 写一条精简的 `$exception` 事件（供时间线和无崩溃率） |
| 7 | 触发告警 |

符号晚到：读事件时再还原一次；`hachi admin reprocess` 对标了 `missing` 的事件重新分组。

### 磁盘队列（代替 NATS）

| 项 | 设计 |
|---|---|
| 位置 | `/data/spool/{analytics,sentry}/` |
| 格式 | 16MB 一段；记录 = 长度 + CRC32 + 内容 |
| 持久性 | 组提交，`fsync` 之后才回 200 |
| 消费 | 每个消费者一个检查点文件；重启从检查点重放 |
| 语义 | 至少一次；下游靠 `event_id` 去重 |
| 上限 | 2GB；满了回 503 + `Retry-After`，SDK 自己留着 |
| 清理 | 所有消费者都过了的段，24 小时后删 |

## 5. 存储选型

### 候选方案

| 方案 | 组成 | 容器数 | 好处 | 问题 |
|---|---|---|---|---|
| pug 四件套 | Postgres + ClickHouse + NATS + Dragonfly | 4 + 进程 9 | 云上能横向扩 | 单机上是纯负担 |
| 只用 Postgres | Postgres | 1 | 最简单 | 行存。3000 万行 / 月时漏斗和留存要扫几十秒；一年几百 GB |
| **Postgres + ClickHouse** | 两个 | **2** | 分析快、压缩高；两半互不拖累；两边的旧数据都能直接导 | 比最简多一个容器 |
| SQLite + ClickHouse | 一个，SQLite 内嵌 | 1 | 再少一个容器 | crashlite 的 Postgres 数据要转格式；崩溃事件的大 JSON 放 SQLite 不合适 |
| SQLite + DuckDB 全内嵌 | 零个 | 0 | 单进程 | cgo；单写者；DuckDB 出问题会把摄入和崩溃一起带挂；没有增量物化视图；lake 不能同时读库文件 |
| Postgres + Parquet + DuckDB | 一个 | 1 | 和 lake 同构 | 实时尾部、去重、按用户删除都要自己写 |

### 结论：Postgres + ClickHouse，去掉 NATS 和 Dragonfly

| 取舍 | 说明 |
|---|---|
| 留 ClickHouse | 事件只追加、量在涨。列存压缩后 3000 万行 / 月约 2GB。pug 那套已经证明它在这台机器上空载只占 270–350MB |
| 留 Postgres | issue 要事务（去重、回归判定）；画像要读后改写。crashlite 的库本来就是 Postgres，迁移可以直接用 SQL |
| 两个而不是一个 | 崩溃监控不能因为分析库被一个大查询拖垮而瞎掉。ClickHouse 是更重、更容易出状况的那个，崩溃这半不依赖它 |
| 去掉 NATS | 它在 pug 里只是持久队列。一个进程内的磁盘队列就够，少一个存储、少一份备份问题 |
| 去掉 Dragonfly | 它服务于 cookieless 网页访客和缓存。v1 不做网页分析，缓存用进程内存 |
| 9 个进程合成 1 个 | worker 和 cron 都是同一个二进制里的 goroutine。量到每月上亿再拆 |

什么时候反悔：

| 信号 | 动作 |
|---|---|
| ClickHouse 常驻 > 2.5GB 或频繁 OOM | 先调保留期和查询上限；再考虑独立机器 |
| 事件量 > 3 亿 / 月 | 摄入和查询拆成两个进程 |
| 长期 < 500 万 / 月且想再省 | 这时再评估只用 Postgres |

### 表设计要点

ClickHouse（只追加）：

| 表 | 引擎 | 排序键 | 备注 |
|---|---|---|---|
| `events` | ReplacingMergeTree(received_at)，按月分区 | `(project_id, toDate(ts), name, event_id)` | 属性一列 JSON；提升列：platform、os、os_version、app_version、build、device_model、locale、environment、country、session_id、distinct_id |
| `profiles` | ReplacingMergeTree(updated_at) | `(project_id, distinct_id)` | Postgres 的投影，给 join 用 |
| `event_names`、`property_keys` | 增量物化视图 | — | 给控制台的下拉补全 |
| `daily_users` | AggregatingMergeTree，uniq 状态 | `(project_id, day, app_version)` | 活跃用户和无崩溃率的分母，幂等 |
| 字典 `dict_alias` | 来源是 Postgres 的 alias 表，60 秒刷新 | — | 查询时把匿名 id 解析成真人 |

事件的 `ts` 由 SDK 在创建时定下并随记录持久化，重试不会变，所以不会跨分区产生永久重复（pug 的教训）。

Postgres（会变的状态）：

| 表 | 内容 |
|---|---|
| `projects`、`ingest_keys`、`tokens`、`devices`、`pair_codes` | 项目和鉴权 |
| `profiles`、`aliases` | 画像真相、身份合并 |
| `issues`、`issue_fingerprints`、`issue_counters`、`issue_history` | 崩溃分组和状态 |
| `crash_events` | 按月分区；提升列 + JSONB 原文 |
| `releases`、`debug_files`、`attachments` | 版本、符号索引、附件索引 |
| `alert_rules`、`alert_firings`、`audit_log`、`job_state` | 告警和运维 |

### 身份模型

| 概念 | 规则 |
|---|---|
| `distinct_id` | 事件上的人。identify 之前是 SDK 生成的匿名 id |
| identify | 写一条 alias：匿名 id → 真 id。单跳，不改历史事件 |
| 查询 | 用 `dict_alias` 把两种 id 归到同一个人 |
| 匿名用户 | 不建 profile 行，读的时候从事件推出来 |
| set / setOnce | 单写者按顺序应用：`set` 覆盖，`setOnce` 只补缺 |
| 崩溃关联 | Sentry 事件的 `user.id` 就是 `distinct_id` |

## 6. API 和控制台连接

### 路径分区

| 前缀 | 谁用 | 鉴权 |
|---|---|---|
| `/v1/batch` | hachi_flutter | ingest key（公开，只写） |
| `/api/{project}/envelope/`、`/api/{project}/store/` | sentry_flutter | DSN 的 public key |
| `/api/0/…` | sentry-cli | 上传 token |
| ~~`/sdk.events.v1.…`、`/sdk.profiles.v1.…`~~ | 不做（Q3 定 B） | — |
| `/v1/console/pair` | 控制台首次连接 | 配对码 |
| `/v1/…` 其余 | 控制台、CLI | 设备 token 或 CLI token |
| `/healthz`、`/readyz` | 监控 | 无 |

Cloudflare 上的 WAF、Access、Bot Fight 不许挡前四行。

### 控制台怎么连

| 项 | 设计 |
|---|---|
| 链路 | 控制台 → `https://<域名>` → Cloudflare 隧道 → `127.0.0.1:18100`。局域网内可以直接填本机地址 |
| 协议 | HTTPS 上的 JSON，gzip。不用 WebSocket |
| 刷新 | 轮询：概览 30 秒，其余手动或进入页面时 |
| 类型 | `pkg/api` 的 Go 结构体，服务端和控制台 import 同一个包 |
| 时间 | 传输一律 UTC；请求里带 `tz`（默认 `Asia/Tokyo`）决定按天怎么切 |
| 分页 | keyset 游标，毫秒整数 + id |
| 错误 | `{"error":{"code","message"}}`，code 是稳定的枚举 |

### 控制台鉴权：配对码换设备 token

不做账号密码，不依赖邮件。

| 步骤 | 动作 |
|---|---|
| 1 | 管理员生成配对码：服务器上 `hachi admin pair --role admin --name "小明的 MacBook"`，或在已登录的控制台里「设置 → 设备 → 新增」 |
| 2 | 配对码：8 位、10 分钟过期、只能用一次 |
| 3 | 新控制台填服务器地址和配对码 → `POST /v1/console/pair` |
| 4 | 服务端发设备 token，只返回这一次；库里只存 SHA-256 |
| 5 | 控制台把 token 存进系统钥匙串（`mygo.Secrets`） |
| 6 | 之后每个请求带 `Authorization: Bearer hk_dev_…` |
| 7 | 设备可单独改名、吊销；记录最后使用时间 |

角色：`admin`（全部）、`member`（读 + 改 issue 状态）、`viewer`（只读）。可限定到某几个项目。多人共享 = 发一个 `viewer` 配对码。

防护：配对接口全局限流；鉴权失败按来源限流（只在内存里记哈希，不落盘）。

### token 种类

| 种类 | 前缀 | 谁用 | 能做什么 | 服务端怎么存 |
|---|---|---|---|---|
| ingest key | `hk_pub_` | App 里 | 只能写分析事件 | 明文（本来就公开） |
| DSN public key | 沿用 crashlite 原值 | App 里 | 只能写 envelope | 明文 |
| 上传 token | 沿用 crashlite 原值 | CI | 只能访问 `/api/0/` | SHA-256，哈希原样迁移 |
| 设备 token | `hk_dev_` | 控制台 | 按角色 | SHA-256 |
| CLI token | `hk_cli_` | CLI、代理、lake | 按项目只读或读写 | SHA-256 |
| ~~pug key~~ | — | 不做（Q3 定 B） | — | — |

### 查询 API 的形态

固定形状的查询为主，SQL 当逃生口。

| 接口 | 用途 |
|---|---|
| `POST /v1/query/trends` | 事件数、去重用户数、人均；可过滤、可按属性拆分 |
| `POST /v1/query/funnel` | 有序步骤、转化窗口 |
| `POST /v1/query/retention` | 起始事件 × 回访事件，按天或周 |
| `POST /v1/query/events` | 事件流，游标分页 |
| `POST /v1/query/persons`、`GET /v1/persons/{id}/timeline` | 用户列表；单个用户的事件 + 崩溃混排 |
| `POST /v1/query/sql` | 只读 SQL，仅 `admin`；30 秒超时、1GB 内存、10 万行上限 |
| `GET /v1/issues`、`GET/PATCH /v1/issues/{id 或 短ID}` | 崩溃列表、详情、解决（字段兼容 crashlite 的写法） |
| `GET /v1/issues/{id}/events`、`GET /v1/events/{id}` | 事件，已还原 |
| `GET /v1/releases`、`GET /v1/debug-files` | 版本、符号 |
| `GET/POST /v1/projects`、`/v1/keys`、`/v1/tokens`、`/v1/devices` | 管理 |
| `GET /v1/stats/ingest` | 队列积压、拒收数、SDK 上报的丢弃数 |

公共过滤模型（趋势、漏斗、留存、事件流共用）：项目、时间范围、时区、环境、`[{属性, 操作符, 值}]`、是否包含内部测试用户。

### 旧 issue 链接和深链

| 来源 | 处理 |
|---|---|
| 告警消息里的链接 | 直接用 `hachi://issue/<短ID>` |
| 旧的 `https://sentry.example.com/…` 网页链接 | 服务端回一个不含数据的跳转页，唤起深链；唤不起就显示短 ID。留不留这个页见 Q1 |
| CLI 输出 | 打印短 ID 和深链 |

## 7. 多项目、多 App

| 概念 | 规则 |
|---|---|
| 项目 | 唯一的隔离单位。一个项目 = 一个产品（如 ClipApp），分析和崩溃共用 |
| 平台 | iOS、Android 是同一个项目里的维度，不拆项目 |
| 环境 | `production` / `staging` / `debug`，两半共用的维度 |
| 项目标识 | 内部整数 id + slug + Sentry 用的项目段（迁移时保留原值；M0-8 核实现网是 **UUID**，`/api/{project}/envelope/` 按这段字符串匹配） |
| key | 每个项目可以有多把 ingest key，可单独停用 |
| 短 ID 前缀 | 每个项目一个，如 `CLIPAPP-` |
| 组织 | 不建模。sentry-cli 的 `{org}` 接受任意非空值 |
| 配置 | 每个项目：geo 开关、保留期、脱敏字段、告警规则 |


## 8. 内存预算（2–4GB 内存的小机器）

| 组件 | 上限 | 进程内上限 | 实测（同配置本机演练，小数据量） |
|---|---|---|---|
| `clickhouse` | 880MB | 服务端 800MiB；合并合计 440MiB 后不排新合并 | 空载 / 写完 82 / 90MiB（anon） |
| `hachi` | 256MB | `GOMEMLIMIT=200MiB` | 7 / 21MiB；加载 88.8MiB 的 R8 mapping 时峰值 132MiB，无 OOM |
| `postgres` | 160MB | `shared_buffers=48MB`、`max_connections=20` | 26 / 30MiB |

## 9. 数据保留

| 数据 | 默认 | 机制 |
|---|---|---|
| 分析事件 | 25 个月 | 按月删分区 |
| 画像 | 25 个月（事件保留期）没有变化、ClickHouse 里也没有它（含别名）的事件，就删 Postgres 行和 ClickHouse 投影 | 每天清理 |
| 崩溃事件 | 90 天（同 crashlite 现值） | 按月删分区 |
| issue 元数据 | 一直留（标题、计数，不含设备 ID） | — |
| issue_users | 首见早于崩溃保留期、且保留期内没有该用户在该 issue 的崩溃，就删；`user_count` 不回减 | 每天清理 |
| 符号文件 | 90 天没用过才可能删，且每个项目最近 10 个上传批次（≈ release）的符号整批保留；两条都不满足才删（可配置；压缩 + 按内容去重） | 每天清理 |
| 附件 | 90 天，单个 ≤1MB | 随事件删 |
| 磁盘队列 | 消费完 24 小时 | 删段 |
| Parquet 导出 | 随事件保留期：整天早于分区截止的 `raw_YYYY-MM-DD.parquet` 删掉，manifest 同步 | 每天清理 |
| 审计日志 | 1 年 | — |

每个项目可以改自己的保留期。

## 10. 备份

| 内容 | 方式 | 频率 |
|---|---|---|
| Postgres | `pg_dump -Fc`，校验 `pg_restore --list` | 每天 |
| ClickHouse | `BACKUP DATABASE … TO Disk`，超过 5GB 后改成每周全量 + 每天增量 | 每天 |
| 符号文件、附件 | tar | 每天 |
| 磁盘队列 | 不备份（在途数据） | — |
| Parquet 导出 | 不重复备份（lake 自己备） | — |


## 11. 隐私默认值

| 项 | 默认 |
|---|---|
| IP | 不存。不进表、不进磁盘队列、不进访问日志 |
| 地理位置 | 默认开（D33，项目级开关可关）。只存国家，来源只有 `CF-IPCountry`；XX、T1 存空 |
| Sentry 的 `user.ip_address` | 剥掉，`{{auto}}` 也剥 |
| Sentry 的 user | 剥掉 `username`、`email`，以及 `user.data` 里像邮箱的值；`user.id`（随机安装 ID）保留 |
| 打点里的个人字段 | 入队前剥掉（不分大小写，SDK 和 web 两条路都是）：事件和 people（set / setOnce）里的 `$email`、`email`、`$phone`、`phone`；people 另外剥 `$name`。普通 `name` 都保留（事件靠它记页面名、步骤名）；剥空的 people 记录不入队 |
| 限流用的来源标识 | 只在内存里放哈希（每进程随机盐） |
| Web 访客 ID | SHA-256(月盐, 网站, 主机名, IP, UA)；IP 只在内存里参与计算。月盐存 Postgres `web_salts`，只留当月和上月；不用 cookie，完整 UA 不存 |
| 设备属性 | 只有 SDK 自己采的：系统、版本、机型、语言、时区偏移 |
| 广告 ID | 不采 |
| 自动事件 | 全关 |
| 按用户删除 | 一条命令，删事件、画像、崩溃 |


## 13. 可观测性

| 项 | 做法 |
|---|---|
| 健康 | `/healthz`（进程活着）、`/readyz`（两个库可达、队列没满） |
| 摄入统计 | `/v1/stats/ingest`，控制台设置页显示 |
| 日志 | JSON 到 stdout，Docker 轮转 10MB × 5 |
| 自监控 | hachi 自己的 panic 报到它自己的一个项目里 |

## 14. 主要风险

| 风险 | 对策 |
|---|---|
| ClickHouse JSON 列在低内存下不稳 | M0-5 先压测；不行就退到 `Map(String, String)` + 提升列 |
| 重写的分组和 crashlite 不一致，老 issue 分裂 | 迁移指纹表；用历史事件回放比对（C4） |
| MyGo 原生 UI 的图表不好做 | M0-6 spike；退路是只把图表放进 `ui.WebView` |
| 磁盘队列自己写出 bug | 独立包、崩溃注入测试；上线前先影子流量 |
| 单机单盘 | 每天备份 + SDK 本地存 14 天 |

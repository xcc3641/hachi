# hachi CLI

一个二进制两种用法：

| 用法 | 命令 | 连什么 |
|---|---|---|
| 服务端 | `hachi serve`、`hachi migrate`、`hachi admin …`、`hachi version` | 直连 Postgres / ClickHouse（`HACHI_*` 环境变量，见 `internal/config`） |
| 客户端 | `hachi login`、`hachi whoami`、`hachi query …`（以后 `hachi issues …` 等续写在这里） | 走 HTTP `/v1`，用 CLI token（`hk_cli_…`）或设备 token |

本文只写客户端。服务端的 `hachi admin`

在实例之间搬一个项目的数据（`hachi admin export bundle` / `hachi admin import bundle`）见 [bundle.md](bundle.md)。

## 配置

优先级（高 → 低）：

| 项 | 命令行 | 环境变量 | 配置文件 `~/.config/hachi/cli.json` |
|---|---|---|---|
| 服务器 | `--url` | `HACHI_URL` | `url` |
| token | `--token` | `HACHI_TOKEN` | `token` |
| 默认项目（slug 或 id） | `--project` | `HACHI_PROJECT` | `project` |

- `hachi login --url https://hachi.example.com --token hk_cli_… [--project clipapp]`：先用 `GET /v1/me` 验证，通过才写配置文件（目录 0700、文件 0600，原子替换）。验证失败不覆盖旧配置。
- `http://` 只允许连本机（`localhost`、`127.0.0.1`、`::1`），其余地址必须 `https://`，不在明文里带 token。
- 每个客户端命令都有 `--json`、`--timeout`（默认 60s）。

## 命令

| 命令 | 接口 | 例子 |
|---|---|---|
| `hachi login` | `GET /v1/me` | `hachi login --url https://hachi.example.com --token hk_cli_… --project clipapp` |
| `hachi whoami` | `GET /v1/me` | `hachi whoami --json` |
| `hachi query trends` | `POST /v1/query/trends` | `hachi query trends --event app_open --measure users --from 30d --interval day --where 'app_version >= 1.5.0' --by platform` |
| `hachi query events` | `POST /v1/query/events` | `hachi query events --event export_done --user 8b1c5d0e-… --limit 50` |
| `hachi query sql` | `POST /v1/query/sql`（admin，全项目 token） | `hachi query sql 'SELECT name, count() FROM events GROUP BY name' --json`；或 `echo 'SELECT 1' \| hachi query sql` |
| `hachi query event-names` | `GET /v1/meta/event-names` | `hachi query event-names --search open --limit 20` |
| `hachi query property-keys` | `GET /v1/meta/property-keys` | `hachi query property-keys --event export_done --kind event` |
| `hachi query funnel` | `POST /v1/query/funnel` | `hachi query funnel --step app_open --step export_start --step export_done --window 7d --by platform --from 30d` |
| `hachi query retention` | `POST /v1/query/retention` | `hachi query retention --start app_open --return app_open --interval day --from 14d` |
| `hachi query persons` | `POST /v1/query/persons` | `hachi query persons --where 'person:plan = pro' --event export_done --limit 20` |
| `hachi query crash-free` | `POST /v1/query/crash-free` | `hachi query crash-free --from 30d --json` |
| `hachi query web` | `POST /v1/query/web` | `hachi query web --from 7d --where 'device = mobile' --top pages,referrers,utm_source --limit 10`（文本 = 汇总一行 + 各排行小表；`--interval hour\|day`、`--tz`、`--json`） |
| `hachi persons show <id>` | `GET /v1/persons/{id}` | `hachi persons show 8b1c5d0e-…`（id 也可以是归并进来的匿名 id） |
| `hachi persons timeline <id>` | `GET /v1/persons/{id}/timeline` | `hachi persons timeline 8b1c5d0e-… --limit 100` |

### `hachi query trends`

| 参数 | 默认 | 说明 |
|---|---|---|
| `--event` | 无 = 所有事件 | 可重复，每个事件一条序列 |
| `--measure` | `count` | `count` / `users`（= `unique_users`，匿名 id 已归并）/ `per_user` |
| `--from` / `--to` | `30d` / 当前桶的结束 | 见「时间」 |
| `--interval` | `day` | `hour` / `day` / `week`（周一开始）/ `month` |
| `--tz` | `Asia/Tokyo` | 按哪个时区切桶，也决定日期参数的解释 |
| `--where` | — | 可重复，全部 AND，见「过滤」 |
| `--by` | — | 按一个属性拆分，写法同过滤里的属性（`platform`、`plan`、`event:platform`） |
| `--limit` | 10 | 拆分保留前 N 个值（≤ 50），其余合成 `$other`；没值的是 `$not_set` |
| `--env` | 全部 | `production` / `staging` / `debug` |

文本输出：一行一个桶（按 `--tz` 显示），一列一条序列（`事件 / 拆分值`），最后一行 `total`。

### `hachi query events`

`--event`（可重复）、`--user <distinct_id>`（含归并进来的匿名 id）、`--where`、`--limit`（默认 50，≤ 1000）、`--cursor`（上一页的 `next_cursor`）、`--from`（默认 `30d`）、`--to`（默认现在 + 10 分钟）、`--tz`、`--env`。最新在前；文本输出最后一行给下一页的 `--cursor`。

### `hachi query sql`

SQL 作为一个参数，或者不给 / 给 `-` 时从 stdin 读（≤ 1MiB）。`--max-rows`（默认 1 万，≤ 10 万；超了截断并标 `truncated`）。只读：写语句、多语句、`SETTINGS`、`url()` / `file()` / `remote()` 被拒（403）。防护

### M4-1：漏斗、留存、用户、无崩溃率

这几个命令都有 `--where`（可重复）、`--from` / `--to`（`--to` 默认今天结束；留存按周时是本周结束）、`--tz`、`--env`、`--include-internal`（默认排除画像属性 `$internal = true` 的内部用户）。

| 命令 | 自己的参数 | 文本输出 |
|---|---|---|
| `query funnel` | `--step`（重复 2–10 次，按顺序）、`--window`（默认 `7d`；`24h`、`30m`、`90s`、`500ms`、`2w` 或毫秒）、`--by`（第 1 步事件上的属性，`person:plan` 取用户属性）、`--limit`（拆分前 N，默认 10） | 每组每步一行：人数、相对上一步 / 第一步的转化率、与上一步的中位间隔 |
| `query retention` | `--start`（必填）、`--return`（空 = 任意事件）、`--interval day\|week`、`--periods`（默认 7 天 / 8 周，≤ 60）、`--by platform`（可选，按平台拆分）、`--limit`（拆分前 N，默认 10）；`--from` 默认 `14d` | 一行一个批次：人数 + `d0…dN` 各列「人数 (百分比)」，未到期的格子空着；带 `--by` 时分平台列出 |
| `query persons` | `--search`（distinct_id / alias 前缀）、`--event`（范围内做过这个事件）、`--limit`、`--cursor` | distinct_id、是否 identified、范围内首末活跃、事件数、别名 |
| `query crash-free` | `--limit`（按活跃用户取前 N 个版本）、`--unhandled`（只算 `handled = false`） | 版本、build、release、活跃 / 崩溃用户、无崩溃率、崩溃事件数 |
| `query home` | `--projects a,b`（逗号分隔的项目 slug，空 = token 可见的全部启用项目）、`--tz` | 每个项目每个来源的 DAU / WAU / MAU、平台分布、近 7 天新 issue / 回归与最新无崩溃率 |
| `persons show <id>` | `--tz` | 字段表 + 画像属性 + 各匿名 id 自己的画像属性 |
| `persons timeline <id>` | `--limit`、`--cursor`、`--from`（默认 `--to` 前 7 天）、`--to`（默认现在 + 10 分钟）、`--tz` | 事件和崩溃按时间倒序混排；崩溃行是短 ID + 标题 + level + release；`partial` 时首行注明 |

用户属性过滤：`--where 'person:plan = pro'`（趋势、漏斗、留存、事件流、用户列表、无崩溃率都一样）；用户属性拆分：`--by person:plan`（趋势、漏斗）。

### 崩溃（M3-5）

`<ref>` = 短 ID（不分大小写，`demo-1`）或数字 id。不带 `--project` 时 `issues list` 用默认项目，`--all-projects` 看 token 能看的全部。时间按 Asia/Tokyo 显示。crashlite → hachi 对照

| 命令 | 接口 | 例子 |
|---|---|---|
| `hachi issues list` | `GET /v1/issues` | `--status unresolved\|regressed\|resolved\|ignored\|all`（默认 unresolved，含回归）`--level error --env production --release <r> --platform ios --unhandled-only --query <子串> --sort last_seen\|first_seen\|count\|users --from 7d --to … --limit 50 --cursor …` |
| `hachi issues show <ref>` | `GET /v1/issues/{ref}` + 最近事件 | `hachi issues show DEMO-1 --frames 5`：状态、次数、用户数、首末版本、最近事件的异常 + 前 N 个 in-app 帧、`hachi://issue/…` |
| `hachi issues history <ref>` | `GET /v1/issues/{ref}`（`history`） | 状态变化、回归、谁改的 |
| `hachi issues events <ref>` | `GET /v1/issues/{ref}/events` | `--env --release --limit --cursor` |
| `hachi issues tags <ref>` | `GET /v1/issues/{ref}/tags` | 最新 1000 条事件的标签分布，`--limit`（每键几个值，默认 10，≤ 50） |
| `hachi issues resolve <ref>…` | `PATCH /v1/issues/{ref}` | `--in-release com.acme.tide@1.5.0+24` / `--in-next-release`；多个 ref = 批量 |
| `hachi issues unresolve <ref>…` / `ignore <ref>…` | 同上 | `ignore --until 24h\|2026-12-01 --count 100` |
| `hachi events show <event_id\|ref>` | `GET /v1/events/{event_id}` | 给 ref 显示该 issue 最近一条；`--frames in-app\|all`、`--markdown`（可贴进 issue / 聊天） |
| `hachi attachments get <id> -o <文件>` | `GET /v1/attachments/{id}` | 不给 `-o` 写到 stdout |
| `hachi releases list` | `GET /v1/releases` | `--sort version`（默认）`\|created`；看事件数、issue 数、符号是否齐 |
| `hachi debug-files list` | `GET /v1/debug-files` | `--debug-id … --kind dart_elf\|dsym\|dart_symbol_map\|proguard` |

写操作带了 `--project` 时先核对 issue 属于它，不符就不写（同 crashlite）。`--json` 的稳定性由 `cmd/hachi/testdata/cli_issues_*.golden` 守着。

## 过滤 `--where`

`属性 操作符 值`：

| 属性写法 | 指什么 |
|---|---|
| `platform`、`app_version`、`build`、`environment`、`country`、`name`、`distinct_id` …（`api.Columns`） | 提升列 |
| 其他名字：`plan`、`utm.source` | 事件属性（点 = 嵌套路径） |
| `person:locale` | 用户属性 |
| `event:platform` / `column:platform` | 显式指定（事件属性和列重名时） |

| 操作符 | 例子 |
|---|---|
| `=` `==` `eq`，`!=` `neq` | `plan = pro`、`app_version != 1.5.2` |
| `>` `>=` `<` `<=`（`gt` `gte` `lt` `lte`） | `duration_ms > 1000`、`app_version >= 1.5.0`（版本列按点分段数字比） |
| `in`、`not in` | `plan in pro,trial`、`plan in ('a,b', "c")`、`n not in [1,2]` |
| `~`、`contains` | `screen ~ edit`（不分大小写的子串） |
| `is set`、`is not set` | `coupon is not set` |

值的类型：`'…'` / `"…"` → 字符串（`\'` 转义）；`true` / `false` → 布尔；JSON 数字（`10`、`-1.5e3`）→ 数字；其余 → 字符串（`1.5.2`、`ios`）。要把数字当文本就加引号：`build = '27'`。空串写 `''`。属性名里不能有空格。

## 时间 `--from` / `--to`

| 写法 | 含义（按 `--tz`） |
|---|---|
| `30d`、`24h`、`4w` | 含今天（这个小时）在内往回数 N 天（小时、7N 天）的起点：`30d` = 最近 30 个本地日 |
| `today` | 今天 0 点；作 `--to` 时 = 明天 0 点 |
| `2026-11-01` | 那天 0 点；作 `--to` 时**含**那一整天（= 次日 0 点） |
| `2026-11-01T10:30`、`2026-11-01 10:30:00` | 本地时刻 |
| RFC 3339（`2026-11-01T10:30:00Z`）、Unix 毫秒 | 绝对时刻 |
| `now` | 现在 |

区间一律左闭右开 `[from, to)`。`trends` 的 `--to` 默认是当前桶的结束（按天就是明天 0 点），所以同一天里重复跑，请求的区间不变。

## 输出和退出码

| 情况 | stdout | stderr | 退出码 |
|---|---|---|---|
| 成功，`--json` | 服务端响应体（按 `pkg/api` 结构体重新编码：字段顺序固定、两格缩进、无额外字段） | — | 0 |
| 成功，无 `--json` | 对齐的文本表格 | — | 0 |
| 请求 / 服务端错误（400 `invalid_request`、`query_failed`、`query_timeout`、`query_too_large`、5xx、连不上） | `--json` 时 `{"error":{"code","message"}}` | 无 `--json` 时 `hachi: code: message` | 1 |
| 用法错误（参数不对、没配服务器 / 项目、明文 http 连外网）——什么都没发 | 同上，`code` = `invalid_request` | 同上 | 2 |
| 鉴权（401 `unauthorized`、403 `forbidden`、没有 token） | 同上 | 同上 | 3 |

`--json` 的稳定性由 `cmd/hachi/testdata/query_*.golden`、`people_*.golden` 守着（对着假服务端，同一命令跑两遍逐字节相同）。`query sql` 的 `elapsed_ms`、`rows_read`、`bytes_read` 是契约字段，本身会随每次执行变化。

# hachi 线协议（wire contract）

服务端、CLI、控制台、Flutter 插件共用的契约。Go 类型在 `pkg/api`，客户端在 `pkg/api/client`。**只增不改**（见第 10 节）。

本文所有带 `<!-- sample: … -->` 标记的代码块就是 `pkg/api/testdata/<名字>.json` 里对应键的内容，`go test ./pkg/api` 会校验两者一致；改样例要两边一起改。

## 0. 总则

| 项 | 规则 |
|---|---|
| 地址 | `https://hachi.example.com`；切换后 `sentry.example.com` 也指过来。按路径路由，不按域名 |
| 编码 | JSON，UTF-8。`/v1/batch` 是 NDJSON |
| 压缩 | 响应：客户端带 `Accept-Encoding: gzip`，服务端可以 gzip。请求：`/v1/…` 的 JSON 请求体可以带 `Content-Encoding: gzip`，服务端必须接受（Go 客户端对 ≥ 4KB 的请求体自动 gzip） |
| 源站标记 | 所有源站响应带 `X-Hachi: 1`。没有这个头的 4xx / 5xx 是边缘（Cloudflare、代理）回的，客户端不能当成服务端的判决 |
| 字段名 | snake_case。唯一例外：`PATCH /v1/issues/{ref}` 为兼容 Sentry / crashlite 接受 `statusDetails`、`inRelease`、`inNextRelease`、`resolvedInRelease` |
| 时间 | 一律 UTC Unix 毫秒整数。时间点和时长字段以 `_ms` 结尾；事件时间沿用 D3 的 `ts`。请求里的 `tz`（IANA 名，默认 `Asia/Tokyo`）只决定按天 / 周 / 月怎么切 |
| id | 项目、issue、key、token、设备、告警规则、附件、release：整数。分析事件 id：UUID。崩溃事件 id：32 位小写 hex（Sentry `event_id`）。短 ID：`<前缀>-<号>`，如 `CLIPAPP-26` |
| 项目引用 | 请求和响应里用 slug（`"project":"clipapp"`）；路径里 `{project}` 收 slug 或整数 id |
| 分页 | 请求 `cursor` + `limit`；响应 `next_cursor`，空或缺省 = 没有更多。游标是不透明字符串（服务端内部是 `<毫秒>_<id>`），客户端原样回传。`limit` 默认 50，上限 1000 |
| 可选字段 | 缺省 = 零值。服务端不保证输出零值字段 |
| 属性值 | 原样保存的 JSON（`json.RawMessage`），大整数不经过 float64，不会丢精度 |
| 枚举 | 具名字符串。见第 10 节对未知值的处理 |
| GET 参数 | 参数名 = Go 请求结构体的 json 字段名（`api.EncodeQuery` / `api.DecodeQuery`），零值不发 |

## 1. 错误模型

所有非 2xx 的源站响应：

<!-- sample: error.response -->
```json
{
  "error": {
    "code": "forbidden",
    "message": "role viewer cannot PATCH /v1/issues/{ref}"
  }
}
```

| code | HTTP | 含义 |
|---|---|---|
| `bad_batch` | 400 | `/v1/batch` 整批读不了 |
| `invalid_key` | 401 | ingest key / DSN key 不存在 |
| `project_disabled` | 403 | 项目或 key 已停用 |
| `too_large` | 413 | 请求超过大小 / 行数上限 |
| `rate_limited` | 429 | 限流，带 `Retry-After`（秒） |
| `spool_full` | 503 | 磁盘队列满，带 `Retry-After` |
| `unauthorized` | 401 | 没带 token、token 不存在、已吊销或过期 |
| `forbidden` | 403 | 角色不够，或 token 不含这个项目 |
| `not_found` | 404 | 路由或对象不存在 |
| `method_not_allowed` | 405 | 路径对，方法不对 |
| `invalid_request` | 400 | JSON 坏、参数坏、枚举值不认识、组合不合法 |
| `conflict` | 409 | slug / 短 ID 前缀已被占用；崩溃事件 id 在多个项目里重复且没给 `project` |
| `pair_code_invalid` | 401 | 配对码不存在、已用或过期 |
| `query_failed` | 400 | 查询引擎拒绝（SQL 语法错、列不存在） |
| `query_timeout` | 504 | 查询超过 30 秒 |
| `query_too_large` | 422 | 查询超过内存（1GB）或扫描上限 |
| `internal` | 500 | 服务端 bug |
| `unavailable` | 503 | Postgres / ClickHouse 暂时不可用 |

`message` 给人看，不许程序解析。Go 客户端把错误解码成 `*api.Error`（`Code`、`Message`、`Status`、`RetryAfter`、`Edge`）；没有 `X-Hachi: 1` 或没有错误体的响应 `Edge = true`，code 按状态码推断。

## 2. 鉴权和角色

| 凭据 | 形态（D8） | 怎么带 | 用于 |
|---|---|---|---|
| ingest key | `hk_pub_` + 32 hex | `Authorization: Bearer …` | `/v1/batch` |
| DSN public key | 32 hex | `X-Sentry-Auth: Sentry sentry_key=…` 或 `?sentry_key=` | `/api/{project}/envelope/`、`/store/` |
| 上传 token | `hk_up_` / `tindra_` + 64 hex | `Authorization: Bearer …` | `/api/0/…` |
| 设备 token | `hk_dev_` + 64 hex | `Authorization: Bearer …` | `/v1/…`，按角色 |
| CLI token | `hk_cli_` + 64 hex | `Authorization: Bearer …` | `/v1/…`，按角色 |
| 配对码 | 8 位，10 分钟，一次性 | 请求体 `code` | `/v1/console/pair` |

角色：`admin`（全部）⊃ `member`（读 + 改 issue 状态）⊃ `viewer`（只读）。设备和 CLI token 可以限定项目（`projects` 为空 = 全部项目）：带 `project` 的请求，项目不在范围内回 403 `forbidden`；不带 `project` 的列表只返回范围内的项目。

下表与 `api.Routes` 一致（测试校验），M1-5 的中间件直接读 `api.Routes`：

| 接口 | 凭据 | 最低角色 |
|---|---|---|
| `GET /healthz` | `none` | — |
| `GET /readyz` | `none` | — |
| `POST /v1/batch` | `ingest_key` | — |
| `POST /v1/query/trends` | `token` | `viewer` |
| `POST /v1/query/funnel` | `token` | `viewer` |
| `POST /v1/query/retention` | `token` | `viewer` |
| `POST /v1/query/events` | `token` | `viewer` |
| `POST /v1/query/persons` | `token` | `viewer` |
| `POST /v1/query/sql` | `token` | `admin` |
| `POST /v1/query/crash-free` | `token` | `viewer` |
| `POST /v1/query/web` | `token` | `viewer` |
| `GET /v1/home/summary` | `token` | `viewer` |
| `GET /v1/persons/{id}` | `token` | `viewer` |
| `GET /v1/persons/{id}/timeline` | `token` | `viewer` |
| `GET /v1/meta/event-names` | `token` | `viewer` |
| `GET /v1/meta/property-keys` | `token` | `viewer` |
| `GET /v1/issues` | `token` | `viewer` |
| `GET /v1/issues/{ref}` | `token` | `viewer` |
| `PATCH /v1/issues/{ref}` | `token` | `member` |
| `GET /v1/issues/{ref}/events` | `token` | `viewer` |
| `GET /v1/issues/{ref}/tags` | `token` | `viewer` |
| `GET /v1/events/{event_id}` | `token` | `viewer` |
| `GET /v1/attachments/{id}` | `token` | `viewer` |
| `GET /v1/releases` | `token` | `viewer` |
| `GET /v1/debug-files` | `token` | `viewer` |
| `GET /v1/projects` | `token` | `viewer` |
| `POST /v1/projects` | `token` | `admin` |
| `GET /v1/projects/{project}` | `token` | `viewer` |
| `PATCH /v1/projects/{project}` | `token` | `admin` |
| `GET /v1/projects/{project}/icon` | `token` | `viewer` |
| `GET /v1/keys` | `token` | `admin` |
| `POST /v1/keys` | `token` | `admin` |
| `PATCH /v1/keys/{id}` | `token` | `admin` |
| `GET /v1/tokens` | `token` | `admin` |
| `POST /v1/tokens` | `token` | `admin` |
| `DELETE /v1/tokens/{id}` | `token` | `admin` |
| `GET /v1/devices` | `token` | `admin` |
| `PATCH /v1/devices/{id}` | `token` | `admin` |
| `DELETE /v1/devices/{id}` | `token` | `admin` |
| `POST /v1/pair-codes` | `token` | `admin` |
| `POST /v1/console/pair` | `pair_code` | — |
| `GET /v1/me` | `token` | `viewer` |
| `GET /v1/alert-rules` | `token` | `admin` |
| `POST /v1/alert-rules` | `token` | `admin` |
| `PATCH /v1/alert-rules/{id}` | `token` | `admin` |
| `DELETE /v1/alert-rules/{id}` | `token` | `admin` |
| `GET /v1/stats/ingest` | `token` | `viewer` |
| `GET /v1/server` | `token` | `viewer` |
| `POST /v1/debug/panic` | `token` | `admin` |
| `POST /api/{project}/envelope/` | `dsn_key` | — |
| `POST /api/{project}/store/` | `dsn_key` | — |
| `GET /api/0/` | `upload_token` | — |
| `GET /api/0/organizations/{org}/chunk-upload/` | `upload_token` | — |
| `POST /api/0/organizations/{org}/chunk-upload/` | `upload_token` | — |
| `POST /api/0/projects/{org}/{project}/files/difs/assemble/` | `upload_token` | — |
| `POST /api/0/organizations/{org}/releases/` | `upload_token` | — |
| `POST /api/0/projects/{org}/{project}/releases/` | `upload_token` | — |
| `PUT /api/0/projects/{org}/{project}/releases/{version}/` | `upload_token` | — |
| `POST /api/send` | `website_id` | — |
| `OPTIONS /api/send` | `none` | — |
| `GET /script.js` | `none` | — |

## 3. `POST /v1/batch`（分析事件摄入，D3）

| 项 | 值 |
|---|---|
| 鉴权 | `Authorization: Bearer hk_pub_…` |
| `X-Hachi-Batch-Id` | 段的 UUID，必填；缺了或不是 UUID 回 400 `bad_batch` |
| `X-Hachi-Sent-At` | 发送时刻，Unix 毫秒；缺了不做时钟校正 |
| `Content-Type` | `application/x-ndjson` |
| `Content-Encoding` | `gzip` 或不带 |
| 整批上限 | ≤ 2000 行；压缩后 ≤ 1MB；解压后 ≤ 8MB。超了 413 `too_large` |
| 单行上限 | ≤ 64KB。超了**只拒这一行**（`too_large`），不是整批 413，见第 11 节疑点 1 |

正文一行一条 JSON 记录，`t` 是类型。空行跳过（不计数，但占行号）。未知字段忽略。

| `t` | 必填 | 可选 | 说明 |
|---|---|---|---|
| `ctx` | — | `platform`、`os`、`os_version`、`app_version`、`build`、`device_model`、`locale`、`tz_offset`（分钟，UTC 偏移，0 有意义）、`sdk`、`env` | 设备上下文。对它**之后**的记录生效，直到下一条 `ctx`。没有 `ctx` 时提升列留空。不需要 `id`、`ts` |
| `track` | `id`、`ts`、`n`、`d` | `s`、`p` | 事件。`n` 事件名，`d` distinct_id，`s` session_id，`p` 属性对象 |
| `identify` | `id`、`ts`、`d`、`a` | — | 匿名 id `a` → 真 id `d` |
| `people_set` | `id`、`ts`、`d`、`p`（非空） | — | 覆盖属性 |
| `people_set_once` | `id`、`ts`、`d`、`p`（非空） | — | 只补没有的 |
| `people_unset` | `id`、`ts`、`d`、`k`（非空字符串数组） | — | 删属性 |
| `sdk_stats` | `id`、`ts`、`dropped`（非空，原因 → 条数） | — | SDK 自己丢了多少。原因：`expired`、`over_capacity`、`dead_letter`、`corrupt_line`、`truncated`、`state_reset`，服务端照收任何键 |

`id` 是 UUID（8-4-4-4-12，大小写不限），`ts` 是 Unix 毫秒。

请求样例（8 行，最后一行 id 不合法）：

<!-- sample: batch.request -->
```ndjson
{"t":"ctx","platform":"ios","os":"iOS","os_version":"18.1","app_version":"1.5.1","build":"27","device_model":"iPhone16,2","locale":"ja_JP","tz_offset":540,"sdk":"hachi_flutter/0.1.0","env":"production"}
{"t":"identify","id":"3e1d2c4b-5a69-4f87-9e0d-1c2b3a4f5e6d","ts":1795748400000,"d":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11","a":"a7f3e2d1-0000-4000-8000-00000000abcd"}
{"t":"track","id":"0f8fad5b-d9cb-469f-a165-70867728950e","ts":1795748400123,"n":"export_done","d":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11","s":"6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4","p":{"duration_ms":1200,"vip_active":true,"order_id":12345678901234567890}}
{"t":"people_set","id":"7c9e6679-7425-40de-944b-e07fc1f90ae7","ts":1795748400200,"d":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11","p":{"locale":"ja","vip_active":true}}
{"t":"people_set_once","id":"16fd2706-8baf-433b-82eb-8c7fada847da","ts":1795748400201,"d":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11","p":{"first_app_version":"1.4.1"}}
{"t":"people_unset","id":"886313e1-3b8a-4372-9b90-0c9aee199e5d","ts":1795748400202,"d":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11","k":["notif_channel"]}
{"t":"sdk_stats","id":"e4eaaaf2-d142-11e1-b3e4-080027620cdd","ts":1795748400300,"dropped":{"expired":12,"over_capacity":3}}
{"t":"track","id":"not-a-uuid","ts":1795748400400,"n":"app_open","d":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11"}
```

响应 200（含部分拒收）；`accepted + len(rejected)` = 非空行数，`ctx` 行也算进 `accepted`：

<!-- sample: batch.response -->
```json
{
  "accepted": 7,
  "rejected": [
    {
      "id": "not-a-uuid",
      "line": 8,
      "reason": "bad_id"
    }
  ]
}
```

逐条拒收原因（稳定枚举，`api.RejectReason`）。按下面的顺序检查，一条记录违反多条时永远报第一条：

| 顺序 | `reason` | 条件 |
|---|---|---|
| 1 | `too_large` | 这一行 > 64KB |
| 2 | `invalid_json` | 不是 JSON 对象，或字段类型不对（如 `ts` 是字符串或小数，`p` 不是对象） |
| 3 | `missing_field` | 没有 `t` |
| 4 | `unknown_type` | `t` 不认识 |
| 5 | `missing_field` | 缺上表的必填字段（`ctx` 到这里就通过了） |
| 6 | `bad_id` | `id` 不是 UUID（D3 之外新增，见第 11 节疑点 2） |
| 7 | `bad_timestamp` | 校正后的 `ts` 不在 `[收到时刻 − 31 天, 收到时刻 + 1 天]` |
| 8 | `name_too_long` | `track` 的 `n` 超过 128 个 Unicode 码点 |
| 9 | `too_many_props` | `p` 超过 255 个键 |
| 10 | `too_large` | `p` 的紧凑 JSON（不转义 HTML 字符）超过 32KB（32768 字节） |

`rejected[].line` 是解压后正文里的行号（从 1 起）；`id` 读得出来才有。

整批错误：

| 情况 | 状态 | code |
|---|---|---|
| gzip 坏、批次头缺失或不合法 | 400 | `bad_batch` |
| key 无效 | 401 | `invalid_key` |
| 项目或 key 停用 | 403 | `project_disabled` |
| 超整批上限 | 413 | `too_large` |
| 限流 | 429 + `Retry-After` | `rate_limited` |
| 队列满 | 503 + `Retry-After` | `spool_full` |

<!-- sample: batch.error -->
```json
{
  "error": {
    "code": "spool_full",
    "message": "disk queue is full, retry later"
  }
}
```

时钟校正：`skew = 收到时刻 − X-Hachi-Sent-At`。`|skew| ≥ 10 分钟` 才校正，校正量四舍五入到分钟（`api.ClockCorrection`），加到这一批每条记录的 `ts` 上，原值存进 `client_ts`。校验（`api.ValidateLine`）在校正之后做。

幂等：所有记录按 `id` 幂等。事件靠 ClickHouse 按 `event_id` 去重；画像操作按属性「时间戳大的赢」，乱序重放结果相同。

SDK 怎么解读响应见 `docs/flutter-sdk.md` 第 5 节：只认带 `X-Hachi: 1` 的 4xx 是源站判决。

完整 `curl` 例子（多行 NDJSON + gzip；样例里的 `ts` 是 2026-11-27，过了 31 天会被拒成 `bad_timestamp`，自己试时换成当前毫秒）：

```bash
cat > /tmp/batch.ndjson <<'EOF'
{"t":"ctx","platform":"ios","os":"iOS","os_version":"18.1","app_version":"1.5.1","build":"27","device_model":"iPhone16,2","locale":"ja_JP","tz_offset":540,"sdk":"hachi_flutter/0.1.0","env":"production"}
{"t":"track","id":"0f8fad5b-d9cb-469f-a165-70867728950e","ts":1795748400123,"n":"export_done","d":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11","s":"6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4","p":{"duration_ms":1200,"vip_active":true}}
{"t":"people_set","id":"7c9e6679-7425-40de-944b-e07fc1f90ae7","ts":1795748400200,"d":"8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11","p":{"locale":"ja"}}
EOF
gzip -c /tmp/batch.ndjson > /tmp/batch.ndjson.gz
curl -sS -i -X POST https://hachi.example.com/v1/batch \
  -H "Authorization: Bearer hk_pub_9f86d081884c7d659a2feaa0c55ad015" \
  -H "X-Hachi-Batch-Id: $(uuidgen | tr 'A-Z' 'a-z')" \
  -H "X-Hachi-Sent-At: $(($(date +%s) * 1000))" \
  -H "Content-Type: application/x-ndjson" \
  -H "Content-Encoding: gzip" \
  --data-binary @/tmp/batch.ndjson.gz
```

## 4. 公共过滤模型

趋势、漏斗、留存、事件流、用户列表、无崩溃率都带 `filter`：

| 字段 | 类型 | 说明 |
|---|---|---|
| `project` | string | slug，必填 |
| `from_ms`、`to_ms` | int | 左闭右开 `[from_ms, to_ms)`，必填，`0 < from_ms < to_ms` |
| `tz` | string | IANA 时区，默认 `Asia/Tokyo` |
| `environment` | string | `production` / `staging` / `debug`；空 = 全部 |
| `where` | 数组 | `{prop, op, value}`，全部 AND |
| `include_internal` | bool | 默认 false = 排除内部测试用户 |

补充（D34，只增）：`filter.variant`（App 变体 key，如 `ja`）、虚拟以外的真列 `{"kind":"column","name":"variant"}`；`Project.variants`（`[{key,label,bundles}]`）；`IngestKey.variant`；`IssueListRequest.variant`（GET `/v1/issues?variant=`）。

补充（D33，只增）：`filter.source` = `app`（`platform ≠ web`）/ `web`（`platform = web`）/ 空（全部）；同一个东西也是虚拟列 `{"kind":"column","name":"source"}`，能过滤、能分组，走活跃用户的快速路径。`Project.sources`（`["app"]`、`["web"]`、`["app","web"]`，旧服务端不给 = 只有 app）；`ProjectCreate.sources`、`ProjectPatch.sources`。`IngestKey.kind`（`analytics` / `sentry` / `umami`）和 `IngestKey.source`；`GET /v1/keys?kind=all` 列所有种类（不带 = 只有 analytics，同以前）。`geo_enabled` 缺省改为 true。崩溃事件带 tag `country`（`CF-IPCountry`）。

补充（M4-1，只增）：内部测试用户 = 画像属性 `$internal` 为 JSON `true` 的人（匿名 id 自己的画像行上有也算到它归并进的人）。`include_internal = false`（默认）时趋势、漏斗、留存、事件流（不限定一个人时）、用户列表、无崩溃率都不计他们；单个用户和时间线不受影响。

`prop` 是属性引用 `{"kind","name"}`：

| `kind` | 指什么 | `name` |
|---|---|---|
| `event` | 事件的 `p` 里的键 | 任意 |
| `column` | 提升列 | `name`、`distinct_id`、`session_id`、`platform`、`os`、`os_version`、`app_version`、`build`、`device_model`、`locale`、`environment`、`country`、`sdk`（`api.Columns`） |
| `person` | 用户画像属性 | 任意 |

`op`：`eq`、`neq`、`in`、`not_in`（`value` 是数组）、`contains`（子串）、`gt`、`gte`、`lt`、`lte`、`is_set`、`is_not_set`（这两个不带 `value`）。`value` 是原样 JSON。服务端用 `Filter.Validate()` 做无库校验，不合法回 400 `invalid_request`。

## 5. 分析查询

所有查询接口：鉴权 = 设备 / CLI token，最低 `viewer`（SQL 是 `admin`）；单个查询上限 30 秒、1GB 内存，超了 504 `query_timeout` / 422 `query_too_large`。通用错误：400 `invalid_request`、401、403、503 `unavailable`。

### 5.1 `POST /v1/query/trends`

度量 `measure`：`count`（事件数）、`unique_users`（去重用户，匿名 id 已合并）、`per_user`（人均 = count / unique_users）。粒度 `interval`：`hour`、`day`、`week`（周一开始）、`month`。`series` 1–10 条，每条一个事件，可带额外条件。`breakdown` 按一个属性拆分，取前 `limit`（默认 10，上限 50）个值；属性缺失的行归到 `$not_set`。`values` 与 `buckets_ms` 一一对应；`total` 是整个范围的值（`unique_users` 的 total 不是各桶之和）。

补充（M1-6，只增）：`series[].event` 为空 = 所有事件。前 `limit` 之外的拆分值合成一条 `breakdown = "$other"`（排在前 N 之后；`unique_users` 在 `$other` 里按人去重，不是各值之和）；拆分了但没有数据的序列不输出。`buckets_ms` 覆盖整个范围、空桶为 0，第一个桶的起点可以早于 `from_ms`（周、月）。按 `person` 属性拆分暂不支持（400 `invalid_request`，M4-1）；`person` 属性过滤支持。区间上限 400 天、最多 1000 个桶。

<!-- sample: trends.request -->
```json
{
  "filter": {
    "project": "clipapp",
    "from_ms": 1795186800000,
    "to_ms": 1795791600000,
    "tz": "Asia/Tokyo",
    "environment": "production",
    "where": [
      {
        "prop": {
          "kind": "column",
          "name": "platform"
        },
        "op": "eq",
        "value": "ios"
      },
      {
        "prop": {
          "kind": "event",
          "name": "vip_active"
        },
        "op": "eq",
        "value": true
      },
      {
        "prop": {
          "kind": "person",
          "name": "locale"
        },
        "op": "in",
        "value": [
          "ja",
          "zh-Hans"
        ]
      },
      {
        "prop": {
          "kind": "event",
          "name": "coupon"
        },
        "op": "is_not_set"
      }
    ]
  },
  "series": [
    {
      "event": "export_done"
    },
    {
      "event": "app_open",
      "where": [
        {
          "prop": {
            "kind": "column",
            "name": "app_version"
          },
          "op": "gte",
          "value": "1.5.0"
        }
      ]
    }
  ],
  "measure": "unique_users",
  "interval": "day",
  "breakdown": {
    "kind": "column",
    "name": "app_version"
  },
  "limit": 5
}
```

<!-- sample: trends.response -->
```json
{
  "interval": "day",
  "buckets_ms": [
    1795186800000,
    1795273200000,
    1795359600000,
    1795446000000,
    1795532400000,
    1795618800000,
    1795705200000
  ],
  "series": [
    {
      "event": "export_done",
      "breakdown": "1.5.1",
      "values": [
        120,
        131,
        98,
        140,
        152,
        149,
        87
      ],
      "total": 611
    },
    {
      "event": "export_done",
      "breakdown": "$not_set",
      "values": [
        3,
        0,
        1,
        0,
        2,
        0,
        0
      ],
      "total": 6
    },
    {
      "event": "app_open",
      "breakdown": "1.5.1",
      "values": [
        410,
        422,
        397,
        455,
        470,
        468,
        300
      ],
      "total": 1520
    }
  ]
}
```

### 5.2 `POST /v1/query/funnel`

`steps` 2–10 步，按顺序；转化窗口 `window_ms` 从第 1 步算到最后一步，默认 7 天。计数单位是人。`breakdown` 取第 1 步事件上的属性。`median_ms_from_prev` 是与上一步的中位间隔，第 1 步没有。

补充（M4-1，只增）：时间范围只约束第 1 步，后续步骤可以落在 `to_ms + window_ms` 之前。同一个事件不能同时算两步；步骤按 `(ts, 事件 id)` 排序，后一步的 `ts` 可以等于前一步；窗口从第 1 步算起、含边界（`≤ window_ms`）；一个人多次进入只算一次，取走得最远的那条链（同样远取开始最晚的）。`breakdown` 是那条链第 1 步事件上的值，前 `limit` 之外合成 `$other`；可以按 `person` 属性拆分（取当前画像值）。`window_ms` 上限 400 天。

<!-- sample: funnel.request -->
```json
{
  "filter": {
    "project": "clipapp",
    "from_ms": 1795186800000,
    "to_ms": 1795791600000,
    "tz": "Asia/Tokyo"
  },
  "steps": [
    {
      "event": "app_open"
    },
    {
      "event": "studio_open"
    },
    {
      "event": "export_done",
      "where": [
        {
          "prop": {
            "kind": "event",
            "name": "duration_ms"
          },
          "op": "lt",
          "value": 60000
        }
      ]
    }
  ],
  "window_ms": 86400000,
  "breakdown": {
    "kind": "column",
    "name": "platform"
  },
  "limit": 3
}
```

<!-- sample: funnel.response -->
```json
{
  "overall": {
    "steps": [
      {
        "event": "app_open",
        "users": 1520
      },
      {
        "event": "studio_open",
        "users": 902,
        "median_ms_from_prev": 41000
      },
      {
        "event": "export_done",
        "users": 611,
        "median_ms_from_prev": 312000
      }
    ]
  },
  "breakdowns": [
    {
      "breakdown": "ios",
      "steps": [
        {
          "event": "app_open",
          "users": 1210
        },
        {
          "event": "studio_open",
          "users": 744,
          "median_ms_from_prev": 39000
        },
        {
          "event": "export_done",
          "users": 520,
          "median_ms_from_prev": 300000
        }
      ]
    },
    {
      "breakdown": "android",
      "steps": [
        {
          "event": "app_open",
          "users": 310
        },
        {
          "event": "studio_open",
          "users": 158,
          "median_ms_from_prev": 52000
        },
        {
          "event": "export_done",
          "users": 91,
          "median_ms_from_prev": 355000
        }
      ]
    }
  ]
}
```

### 5.3 `POST /v1/query/retention`

起始事件 × 回访事件（`return_event` 空 = 任意事件），`interval` 是 `day` 或 `week`，`periods` 默认 7（天）/ 8（周），上限 60。`retained[k]` = 这一批人在起始桶之后第 k 个周期做了回访事件的人数，`k = 0` 是起始桶本身；越新的批次数组越短。

补充（M4-1，只增）：一个人在每个做过起始事件的桶里都进该桶的批次（不是「首次」）。只扫 `[from_ms, to_ms)`：超出范围最后一个桶、或桶起点晚于服务端当前时间的格子不出现（不是 0）；起点晚于当前时间的批次也不出现。

补充（只增）：可选 `breakdown` 与 `limit`（默认 10，上限 50），目前支持 `{"kind":"column","name":"platform"}`（其他属性回 400 `invalid_request`）。传入 `breakdown` 时，响应仍保留总体 `cohorts`，并在 `breakdowns` 里按人数降序返回各分组的 `{breakdown, cohorts}`（空值归为 `$not_set`，超出 `limit` 的归为 `$other`）。

<!-- sample: retention.request -->
```json
{
  "filter": {
    "project": "clipapp",
    "from_ms": 1795186800000,
    "to_ms": 1795791600000,
    "tz": "Asia/Tokyo"
  },
  "start_event": "app_open",
  "return_event": "export_done",
  "interval": "day",
  "periods": 3
}
```

<!-- sample: retention.response -->
```json
{
  "interval": "day",
  "cohorts": [
    {
      "start_ms": 1795186800000,
      "users": 300,
      "retained": [
        120,
        64,
        51,
        40
      ]
    },
    {
      "start_ms": 1795273200000,
      "users": 280,
      "retained": [
        101,
        60,
        44
      ]
    },
    {
      "start_ms": 1795359600000,
      "users": 310,
      "retained": [
        130,
        70
      ]
    }
  ]
}
```

### 5.4 `POST /v1/query/events`

事件流，按 `ts` 倒序，keyset 游标（毫秒 + id）。`events` 空 = 所有事件名；`distinct_id` 限定一个人（含合并进来的匿名 id）。`client_ts` 只在做过时钟校正时出现。

<!-- sample: events.request -->
```json
{
  "filter": {
    "project": "clipapp",
    "from_ms": 1795186800000,
    "to_ms": 1795791600000,
    "tz": "Asia/Tokyo"
  },
  "events": [
    "export_done",
    "app_open"
  ],
  "distinct_id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11",
  "cursor": "1795748500000_9b2e6d4a-1111-4c3b-8a7e-2f6d5c4b3a21",
  "limit": 100
}
```

<!-- sample: events.response -->
```json
{
  "events": [
    {
      "id": "0f8fad5b-d9cb-469f-a165-70867728950e",
      "ts": 1795748400123,
      "received_at_ms": 1795748401002,
      "name": "export_done",
      "distinct_id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11",
      "session_id": "6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4",
      "platform": "ios",
      "os": "iOS",
      "os_version": "18.1",
      "app_version": "1.5.1",
      "build": "27",
      "device_model": "iPhone16,2",
      "locale": "ja_JP",
      "tz_offset": 540,
      "sdk": "hachi_flutter/0.1.0",
      "environment": "production",
      "props": {
        "duration_ms": 1200,
        "vip_active": true,
        "order_id": 12345678901234567890,
        "tags": [
          "4k",
          "hdr"
        ]
      }
    }
  ],
  "next_cursor": "1795748400123_0f8fad5b-d9cb-469f-a165-70867728950e"
}
```

### 5.5 `POST /v1/query/persons`

时间范围选「这段时间里活跃过的人」；画像条件写在 `filter.where` 里用 `kind: person`。`search` 匹配 distinct_id 前缀或 alias。按 `last_seen_ms` 倒序。匿名用户没有画像行，由事件推出（`props` 空，`identified` 缺省）。

补充（M4-1，只增）：`identified` = 有画像行。已 identify 的匿名 id 并进真人，只出现在 `aliases` 里。`first_seen_ms` / `last_seen_ms` / `event_count` 是范围内的值（`event_count` 不含 `$exception`）。`search` 是 distinct_id 或 alias 的前缀。可选 `event`：只要范围内做过这个事件的人。

<!-- sample: persons.request -->
```json
{
  "filter": {
    "project": "clipapp",
    "from_ms": 1795186800000,
    "to_ms": 1795791600000,
    "where": [
      {
        "prop": {
          "kind": "person",
          "name": "vip_active"
        },
        "op": "eq",
        "value": true
      }
    ]
  },
  "search": "8b1c",
  "limit": 50
}
```

<!-- sample: persons.response -->
```json
{
  "persons": [
    {
      "distinct_id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11",
      "aliases": [
        "a7f3e2d1-0000-4000-8000-00000000abcd"
      ],
      "identified": true,
      "props": {
        "locale": "ja",
        "first_app_version": "1.4.1",
        "vip_active": true
      },
      "first_seen_ms": 1795272300000,
      "last_seen_ms": 1795748400123
    }
  ],
  "next_cursor": "1795748400123_8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11"
}
```

### 5.6 `GET /v1/persons/{id}`

`{id}` 是 distinct_id 或它的某个 alias。参数：`project`（必填）。不存在回 404。

补充（M4-1，只增）：`first_seen_ms` / `last_seen_ms` 是全部历史；`event_count`（不含 `$exception`）、`crash_count`（`$exception` 数）；`alias_props` = 归并进来的匿名 id 自己画像行上的属性，按匿名 id 分开列（D19 不合并）。

<!-- sample: person.query -->
```http
GET /v1/persons/8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11?project=clipapp
```

<!-- sample: person.response -->
```json
{
  "distinct_id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11",
  "aliases": [
    "a7f3e2d1-0000-4000-8000-00000000abcd"
  ],
  "identified": true,
  "props": {
    "locale": "ja",
    "first_app_version": "1.4.1",
    "vip_active": true
  },
  "first_seen_ms": 1795272300000,
  "last_seen_ms": 1795748400123,
  "event_count": 1225,
  "crash_count": 2,
  "alias_props": {
    "a7f3e2d1-0000-4000-8000-00000000abcd": {
      "utm_source": "ad"
    }
  }
}
```

### 5.7 `GET /v1/persons/{id}/timeline`

一个人的分析事件和崩溃混排，按 `ts` 倒序。每项 `kind` 是 `event`（带 `event`）或 `crash`（带 `crash`）。崩溃在 ClickHouse 里镜像的 `$exception` 事件不再单独列出。参数：`project`（必填）、`from_ms`、`to_ms`、`cursor`、`limit`。

补充（M4-1，只增）：默认 `to_ms` = 现在 + 10 分钟、`from_ms` = `to_ms` − 7 天，更早的页传 `from_ms`。包含此人所有 alias 下的事件；崩溃项的 id（游标里）是它的 `$exception` 镜像的 id。ClickHouse 不可用时只返回 Postgres 里 distinct_id 恰好是 `{id}` 的崩溃，`partial: true`；崩溃摘要读 Postgres 失败时崩溃项只有 ClickHouse 里的字段（没有 `title`），也标 `partial`。

<!-- sample: timeline.query -->
```http
GET /v1/persons/8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11/timeline?project=clipapp&from_ms=1795186800000&to_ms=1795791600000&limit=50
```

<!-- sample: timeline.response -->
```json
{
  "person": {
    "distinct_id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11",
    "aliases": [
      "a7f3e2d1-0000-4000-8000-00000000abcd"
    ],
    "identified": true,
    "props": {
      "locale": "ja",
      "first_app_version": "1.4.1",
      "vip_active": true
    },
    "first_seen_ms": 1795272300000,
    "last_seen_ms": 1795748400123
  },
  "items": [
    {
      "kind": "crash",
      "ts": 1795748460000,
      "crash": {
        "event_id": "fc6d8c0c43fc4630ad850ee518f1b9d0",
        "issue_id": 26,
        "short_id": "CLIPAPP-26",
        "title": "StateError: Bad state: encoder already closed",
        "level": "error",
        "release": "com.acme.tide@1.5.1+27",
        "environment": "production"
      }
    },
    {
      "kind": "event",
      "ts": 1795748400123,
      "event": {
        "id": "0f8fad5b-d9cb-469f-a165-70867728950e",
        "ts": 1795748400123,
        "received_at_ms": 1795748401002,
        "name": "export_done",
        "distinct_id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11",
        "session_id": "6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4",
        "platform": "ios",
        "os": "iOS",
        "os_version": "18.1",
        "app_version": "1.5.1",
        "build": "27",
        "device_model": "iPhone16,2",
        "locale": "ja_JP",
        "tz_offset": 540,
        "sdk": "hachi_flutter/0.1.0",
        "environment": "production",
        "props": {
          "duration_ms": 1200,
          "vip_active": true,
          "order_id": 12345678901234567890,
          "tags": [
            "4k",
            "hdr"
          ]
        }
      }
    }
  ],
  "next_cursor": "1795748400123_0f8fad5b-d9cb-469f-a165-70867728950e"
}
```

### 5.8 `POST /v1/query/sql`

只读 SQL 逃生口，最低 `admin`。一条只读 ClickHouse 语句；30 秒超时、1GB 内存、最多 10 万行（`max_rows` 默认 1 万，超过 10 万按 10 万）。超出行数时截断并标 `truncated: true`，不报错。`rows` 里是原样 JSON 值，64 位整数是字符串。写语句、多语句回 403 `forbidden`；语法错、列不存在回 400 `query_failed`。

<!-- sample: sql.request -->
```json
{
  "sql": "SELECT name, count() AS n FROM events WHERE project_id = 1 AND ts >= now() - INTERVAL 1 DAY GROUP BY name ORDER BY n DESC LIMIT 2",
  "max_rows": 1000
}
```

<!-- sample: sql.response -->
```json
{
  "columns": [
    {
      "name": "name",
      "type": "String"
    },
    {
      "name": "n",
      "type": "UInt64"
    }
  ],
  "rows": [
    [
      "app_open",
      "1520"
    ],
    [
      "export_done",
      "611"
    ]
  ],
  "elapsed_ms": 38,
  "rows_read": 912345,
  "bytes_read": 18246900
}
```

<!-- sample: sql.error -->
```json
{
  "error": {
    "code": "query_timeout",
    "message": "query exceeded 30s"
  }
}
```

### 5.9 `GET /v1/meta/event-names`

控制台下拉补全。参数：`project`（必填）、`search`（子串，不分大小写）、`limit`。按近 30 天次数倒序。

<!-- sample: event_names.query -->
```http
GET /v1/meta/event-names?project=clipapp&search=open&limit=20
```

<!-- sample: event_names.response -->
```json
{
  "names": [
    {
      "name": "app_open",
      "count_30d": 45210,
      "last_seen_ms": 1795748400123
    },
    {
      "name": "studio_open",
      "count_30d": 20877,
      "last_seen_ms": 1795748300000
    }
  ]
}
```

### 5.10 `GET /v1/meta/property-keys`

参数：`project`（必填）、`kind`（`event` / `person`，空 = 两种都要；提升列是固定的，见 `api.Columns`）、`event`（只要这个事件上见过的键）、`search`、`limit`。`types` 是见过的 JSON 类型：`string`、`number`、`bool`、`array`、`object`。

<!-- sample: property_keys.query -->
```http
GET /v1/meta/property-keys?project=clipapp&kind=event&event=export_done&limit=100
```

<!-- sample: property_keys.response -->
```json
{
  "keys": [
    {
      "kind": "event",
      "name": "duration_ms",
      "types": [
        "number"
      ]
    },
    {
      "kind": "event",
      "name": "vip_active",
      "types": [
        "bool"
      ]
    },
    {
      "kind": "event",
      "name": "resolution",
      "types": [
        "string",
        "number"
      ]
    }
  ]
}
```

### 5.11 `POST /v1/query/crash-free`

按 App 版本的无崩溃用户率。`users` 来自分析事件的活跃用户，`crashed_users` 是同一时间范围内崩溃事件 `user.id` 的去重数；`crash_free_rate = 1 − crashed_users / users`，`users = 0` 时为 `null`。按 `users` 取前 `limit`（默认 10）个版本。`release` 是匹配上的 Sentry release 名（匹配规则见第 11 节疑点 4）。

补充（M4-1，只增）：一行 = 分析侧的（`app_version`, `build`）。`users` = 该版本有任何事件（含 `$exception`）且有 distinct_id 的人；`crashed_users` = 其中有匹配崩溃的人：release 带 `+build` 按（版本, build）匹配，不带只按版本匹配（D17）；没有 `user.id` 的崩溃不进分子，但计入可选的 `crash_events`（该行的 `$exception` 数）。可选 `unhandled_only`：只算 `handled = false` 的崩溃。前 `limit`（上限 1000）按 `users` 取，输出按版本从新到旧。`release` = 该行崩溃里见到的 release 名，没有崩溃时缺省。

补充（只增）：请求可选 `interval`（`day` / `week`；缺省时范围 ≤ 60 天取 `day`，否则 `week`）。响应新增聚合与趋势字段（均为可选）：`current`（当前范围全版本聚合的 `users` / `crashed_users` / `crash_events` / `crash_free_rate`）、`previous`（紧邻前一段 `[previous_from_ms, from_ms)` 的同口径聚合，用于环比）、`previous_from_ms`、`interval`、`buckets_ms`（按 `tz` 切的桶起点）、`rates`（与 `buckets_ms` 平行的桶内无崩溃率，该桶无活跃用户时为 `null`）。

<!-- sample: crash_free.request -->
```json
{
  "filter": {
    "project": "clipapp",
    "from_ms": 1795186800000,
    "to_ms": 1795791600000,
    "tz": "Asia/Tokyo"
  },
  "limit": 3
}
```

<!-- sample: crash_free.response -->
```json
{
  "rows": [
    {
      "app_version": "1.5.1",
      "build": "27",
      "release": "com.acme.tide@1.5.1+27",
      "users": 1520,
      "crashed_users": 17,
      "crash_free_rate": 0.9888157894736842,
      "crash_events": 23
    },
    {
      "app_version": "1.5.0",
      "build": "27",
      "release": "com.acme.tide@1.5.0+27",
      "users": 210,
      "crashed_users": 5,
      "crash_free_rate": 0.9761904761904762,
      "crash_events": 6
    },
    {
      "app_version": "1.4.0",
      "build": "21",
      "users": 0,
      "crashed_users": 0,
      "crash_free_rate": null
    }
  ]
}
```

### 5.12 `GET /v1/home/summary`

总览聚合接口：一次返回多个项目的今日 / 7 天 / 30 天去重活跃（DAU / WAU / MAU）、近 15 天日活序列（`days_ms` 与 `daily` 一一对应，今日在最后）、App 平台分布（按平台 DAU / WAU / MAU，不含 Web）、近 7 天新 issue / 回归数与最新版本无崩溃率。参数：`projects`（逗号分隔的项目 slug；空 = token 可见的全部启用项目，含范围外项目回 403）、`tz`（IANA 时区，默认 `Asia/Tokyo`）。默认排除内部测试用户（`$internal = true`）。

<!-- sample: home_summary.query -->
```http
GET /v1/home/summary?projects=clipapp&tz=Asia%2FTokyo
```

<!-- sample: home_summary.response -->
```json
{
  "tz": "Asia/Tokyo",
  "now_ms": 1795748400000,
  "days_ms": [
    1794505200000,
    1794591600000,
    1794678000000,
    1794764400000,
    1794850800000,
    1794937200000,
    1795023600000,
    1795110000000,
    1795196400000,
    1795282800000,
    1795369200000,
    1795455600000,
    1795542000000,
    1795628400000,
    1795714800000
  ],
  "projects": [
    {
      "project": "clipapp",
      "sources": [
        {
          "source": "app",
          "dau": 420,
          "wau": 1520,
          "mau": 4810,
          "daily": [
            390,
            405,
            412,
            398,
            410,
            425,
            430,
            415,
            408,
            418,
            422,
            435,
            440,
            438,
            420
          ],
          "platforms": [
            {
              "platform": "ios",
              "dau": 280,
              "wau": 980,
              "mau": 3100
            },
            {
              "platform": "android",
              "dau": 140,
              "wau": 540,
              "mau": 1710
            }
          ]
        }
      ],
      "crash": {
        "new_7d": 3,
        "new_24h": 1,
        "regressed_7d": 1,
        "regressed_24h": 0,
        "latest_version": "1.5.1 (27)",
        "crash_free_rate": 0.996
      }
    }
  ]
}
```

## 6. 崩溃

鉴权：设备 / CLI token。读 `viewer`，改状态 `member`。

issue 状态 `status`：`unresolved`、`resolved`、`ignored`、`regressed`（crashlite 的 `open` = `unresolved`）。级别 `level`：`fatal`、`error`、`warning`、`info`、`debug`。

### 6.1 `GET /v1/issues`

参数：`project`（空 = token 能看的所有项目）、`status`（某个状态或 `all`；默认 `unresolved`，含 `regressed`）、`sort`（`last_seen` 默认 / `first_seen` / `count` / `user_count`）、`query`（标题 / culprit 子串，或一个完整短 ID）、`environment`、`release`（这个版本里出现过）、`variant`、`platform`（按平台或 OS 筛选，如 `ios` / `android` / `macos` / `flutter`，大小写不敏感，匹配 issue 平台或事件 `os` / `platform`）、`unhandled_only`（布尔，`true` 时仅返回含未捕获异常 `mechanism.handled = false` 事件的 issue）、`level`（这一级及更严重）、`from_ms` / `to_ms`（`last_seen` 落在 `[from_ms, to_ms)`）、`cursor`、`limit`。`query` 也匹配短 ID 子串。

<!-- sample: issues.query -->
```http
GET /v1/issues?project=clipapp&status=unresolved&sort=last_seen&environment=production&level=error&limit=25
```

<!-- sample: issues.response -->
```json
{
  "issues": [
    {
      "id": 31,
      "short_id": "CLIPAPP-31",
      "project": "clipapp",
      "title": "PlatformException(record_failed, AVAssetWriter failed)",
      "culprit": "capture_controller in CaptureController.stop",
      "level": "fatal",
      "status": "regressed",
      "platform": "cocoa",
      "count": 9,
      "user_count": 6,
      "first_seen_ms": 1795359600000,
      "last_seen_ms": 1795740000000,
      "first_release": "com.acme.tide@1.5.0+27",
      "last_release": "com.acme.tide@1.5.1+27",
      "regressed_at_ms": 1795740000000,
      "regressed_release": "com.acme.tide@1.5.1+27"
    }
  ],
  "next_cursor": "1795740000000_31"
}
```

### 6.2 `GET /v1/issues/{ref}`

`{ref}` 是整数 id 或短 ID（不分大小写，`clipapp-26` 也行；`api.ParseIssueRef`）。迁来的 issue 带 `legacy_id`（crashlite 的 UUID）。深链：`hachi://issue/<短ID>`（`api.IssueDeepLink`）。token 的项目范围之外的 issue 一律 404（不泄露存在性）。

只有详情带的可选字段：`regression_count`、`fingerprint_count`（登记在这个 issue 上的指纹数）、`latest_event`（最近一条事件的摘要，同 6.4 的行）、`history[]`（`issue_history` 最近 50 条，旧的在前；`kind` = `created` / `status_changed` / `regressed` / `merged`；回归的 `to_status` 是 `regressed`；`actor` 是改状态的 token，如 `cli:lake`，流水线写的为空；`details` 原样）。

<!-- sample: issue.query -->
```http
GET /v1/issues/CLIPAPP-26
```

<!-- sample: issue.response -->
```json
{
  "id": 26,
  "short_id": "CLIPAPP-26",
  "project": "clipapp",
  "title": "StateError: Bad state: encoder already closed",
  "culprit": "video_encoder in VideoEncoder.close",
  "level": "error",
  "status": "resolved",
  "platform": "other",
  "count": 41,
  "user_count": 17,
  "first_seen_ms": 1795272300000,
  "last_seen_ms": 1795748400123,
  "first_release": "com.acme.tide@1.4.1+22",
  "last_release": "com.acme.tide@1.5.1+27",
  "resolved_in_release": "com.acme.tide@1.5.2+29",
  "resolved_at_ms": 1795749165123,
  "legacy_id": "5d3f6c2e-8a8e-4a1f-9c2b-0b6f4d8e7a10",
  "regression_count": 1,
  "fingerprint_count": 2,
  "latest_event": {
    "event_id": "fc6d8c0c43fc4630ad850ee518f1b9d0",
    "ts": 1795748460000,
    "level": "error",
    "title": "StateError: Bad state: encoder already closed",
    "release": "com.acme.tide@1.5.1+27",
    "environment": "production",
    "user_id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11",
    "platform": "other"
  },
  "history": [
    {
      "id": 101,
      "kind": "created",
      "to_status": "unresolved",
      "at_ms": 1795272300000
    },
    {
      "id": 140,
      "kind": "status_changed",
      "from_status": "unresolved",
      "to_status": "resolved",
      "release": "com.acme.tide@1.5.2+29",
      "actor": "cli:lake",
      "at_ms": 1795749165123,
      "details": {
        "from": "unresolved",
        "resolved_in_release": "com.acme.tide@1.5.2+29",
        "to": "resolved"
      }
    }
  ]
}
```

### 6.3 `PATCH /v1/issues/{ref}`

最低 `member`。改状态，响应是改后的 issue。语义同 crashlite `docs/resolve-in-release.md`：

| 写法 | 含义 |
|---|---|
| `{"status":"resolved"}` | 普通解决：任何新事件都判回归 |
| `{"status":"resolved","resolved_in_release":"…"}` | 在指定版本解决：更旧（或空）版本的新事件只计数；相同或更新的版本判回归 |
| `{"status":"resolved","in_next_release":true}` | 在下个版本解决：服务端快照当前已知最新 release 到 `resolved_in_release`，并标 `resolved_in_next_release`；只有严格更新的版本判回归 |
| `{"status":"ignored","ignore_until_ms":…,"ignore_count":…}` | 忽略；可选到某时刻为止，或再来 N 个事件后自动恢复 |
| `{"status":"unresolved"}` | 重开（`open` 也接受） |

兼容别名（Sentry / crashlite 习惯，驼峰保留）：`statusDetails.inRelease` 和 `resolvedInRelease` = `resolved_in_release`；`statusDetails.inNextRelease` 和 `inNextRelease` = `in_next_release`。只给版本字段不给 `status` 时视为 `resolved`。以下回 400 `invalid_request`：同时给版本和「下个版本」、版本字段配非 `resolved`、忽略字段配非 `ignored`、`status` 是 `regressed` 或不认识。服务端调用 `IssuePatch.Normalize()` 统一处理。

<!-- sample: issue_patch.request -->
```json
{
  "status": "resolved",
  "resolved_in_release": "com.acme.tide@1.5.2+29"
}
```

<!-- sample: issue_patch.request_sentry -->
```json
{
  "status": "resolved",
  "statusDetails": {
    "inRelease": "com.acme.tide@1.5.2+29"
  }
}
```

<!-- sample: issue_patch.request_crashlite -->
```json
{
  "status": "resolved",
  "resolvedInRelease": "com.acme.tide@1.5.2+29"
}
```

<!-- sample: issue_patch.request_next_release -->
```json
{
  "inNextRelease": true
}
```

<!-- sample: issue_patch.request_ignore -->
```json
{
  "status": "ignored",
  "ignore_until_ms": 1796353965123,
  "ignore_count": 100
}
```

<!-- sample: issue_patch.response -->
```json
{
  "id": 26,
  "short_id": "CLIPAPP-26",
  "project": "clipapp",
  "title": "StateError: Bad state: encoder already closed",
  "culprit": "video_encoder in VideoEncoder.close",
  "level": "error",
  "status": "resolved",
  "platform": "other",
  "count": 41,
  "user_count": 17,
  "first_seen_ms": 1795272300000,
  "last_seen_ms": 1795748400123,
  "first_release": "com.acme.tide@1.4.1+22",
  "last_release": "com.acme.tide@1.5.1+27",
  "resolved_in_release": "com.acme.tide@1.5.2+29",
  "resolved_at_ms": 1795749165123,
  "legacy_id": "5d3f6c2e-8a8e-4a1f-9c2b-0b6f4d8e7a10"
}
```

<!-- sample: issue_patch.error -->
```json
{
  "error": {
    "code": "invalid_request",
    "message": "resolved_in_release and in_next_release are exclusive"
  }
}
```

### 6.4 `GET /v1/issues/{ref}/events`

这个 issue 的崩溃事件摘要，按 `ts` 倒序。参数：`environment`、`release`、`cursor`、`limit`。

<!-- sample: issue_events.query -->
```http
GET /v1/issues/CLIPAPP-26/events?release=com.acme.tide%403.1.1%2B149&limit=20
```

<!-- sample: issue_events.response -->
```json
{
  "events": [
    {
      "event_id": "fc6d8c0c43fc4630ad850ee518f1b9d0",
      "ts": 1795748460000,
      "level": "error",
      "title": "StateError: Bad state: encoder already closed",
      "release": "com.acme.tide@1.5.1+27",
      "environment": "production",
      "user_id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11",
      "platform": "other"
    }
  ],
  "next_cursor": "1795748460000_fc6d8c0c43fc4630ad850ee518f1b9d0"
}
```

### 6.4.1 `GET /v1/issues/{ref}/tags`

这个 issue 最新 1000 条事件的标签分布（crashlite `issues tags` 的对应，切换前加的，只增）。键 = 事件自带的 `tags` + 存储列派生的 `release`、`environment`、`level`、`os`（`名字 版本`）、`device`（机型）；事件 `tags` 里有同名键时以它为准。`total` = 带这个键的事件数；`values` 按次数降序、同次数按值升序，每键最多 `limit` 个（默认 10，≤ 50）。`tags` 按键升序。

<!-- sample: issue_tags.query -->
```http
GET /v1/issues/CLIPAPP-26/tags?limit=3
```

<!-- sample: issue_tags.response -->
```json
{
  "events": 84,
  "tags": [
    {
      "key": "device",
      "total": 84,
      "values": [
        {"value": "iPhone15,2", "count": 50},
        {"value": "iPhone16,1", "count": 30},
        {"value": "iPhone14,7", "count": 4}
      ]
    },
    {
      "key": "os",
      "total": 84,
      "values": [
        {"value": "iOS 18.4", "count": 84}
      ]
    },
    {
      "key": "writer_status",
      "total": 21,
      "values": [
        {"value": "failed", "count": 21}
      ]
    }
  ]
}
```

### 6.5 `GET /v1/events/{event_id}`

一条完整的、已还原的崩溃事件（注意：不是分析事件；分析事件走 `/v1/query/events`）。参数：`project`（可选；同一个 `event_id` 在多个项目里都有时不给就回 409 `conflict`）。存的事件符号状态是 `missing` / `partial` 时，服务端读的时候再还原一次（符号晚到也能直接看到还原后的帧），结果不写回库。可选字段 `distinct_id`（= `user.id`，用户时间线的键）、`session_id`（tag `hachi.session_id`）。

| 结构 | 说明 |
|---|---|
| `exceptions[]` | 异常链，Sentry 顺序（最后一个是最后抛出的）；每个带 `type`、`value`、`module`、`mechanism`、`stacktrace` |
| `stacktrace.frames[]` | Sentry 顺序：最早的调用在前，崩溃点在最后。帧字段：`function`、`module`、`package`、`filename`、`abs_path`、`lineno`、`colno`、`in_app`、`platform`、`instruction_addr`、`symbol_addr`、`image_addr`（原始地址，`0x…` 原样）、`raw_function`（还原前的值，改过才有）、`symbolication` |
| `symbolication` | 帧级：`symbolicated`、`missing`（没传符号）、`failed`、`skipped`（本来就是符号）；事件级多一个 `partial` |
| `missing_debug_ids` | 补上这些符号文件就能还原完整 |
| `threads[]` | 原生崩溃的线程栈（有才给） |
| `breadcrumbs[]` | `ts` 是毫秒 |
| `tags` | 键值对 |
| `contexts`、`extra`、`breadcrumbs[].data`、`user.data` | 原样 JSON |
| `user` | `id`（= 分析的 distinct_id）、`username`、`email`；`ip_address` 永远剥掉 |
| `sdk`、`release`、`dist`、`environment`、`fingerprint`（SDK 发来的原始数组） | 原样 |
| `attachments[]` | 元数据；内容用 `GET /v1/attachments/{id}` 取 |

<!-- sample: crash_event.query -->
```http
GET /v1/events/fc6d8c0c43fc4630ad850ee518f1b9d0?project=clipapp
```

<!-- sample: crash_event.response -->
```json
{
  "event_id": "fc6d8c0c43fc4630ad850ee518f1b9d0",
  "issue_id": 26,
  "short_id": "CLIPAPP-26",
  "project": "clipapp",
  "ts": 1795748460000,
  "received_at_ms": 1795748461210,
  "level": "error",
  "platform": "other",
  "title": "StateError: Bad state: encoder already closed",
  "culprit": "video_encoder in VideoEncoder.close",
  "release": "com.acme.tide@1.5.1+27",
  "dist": "27",
  "environment": "production",
  "exceptions": [
    {
      "type": "StateError",
      "value": "Bad state: encoder already closed",
      "mechanism": {
        "type": "FlutterError",
        "handled": false
      },
      "stacktrace": {
        "frames": [
          {
            "function": "main",
            "package": "Runner",
            "in_app": true,
            "platform": "native",
            "instruction_addr": "0x1000a1f20",
            "image_addr": "0x100000000",
            "symbolication": "symbolicated"
          },
          {
            "function": "ExportPipeline._finish",
            "module": "package:clipapp/features/export/export_pipeline.dart",
            "filename": "export_pipeline.dart",
            "abs_path": "package:clipapp/features/export/export_pipeline.dart",
            "lineno": 214,
            "colno": 7,
            "in_app": true,
            "platform": "dart",
            "instruction_addr": "0x6f2c1a4",
            "raw_function": "_kDartIsolateSnapshotInstructions+0x3a21c4",
            "symbolication": "symbolicated"
          },
          {
            "function": "VideoEncoder.close",
            "module": "package:clipapp/media/video_encoder.dart",
            "filename": "video_encoder.dart",
            "lineno": 88,
            "in_app": true,
            "platform": "dart",
            "instruction_addr": "0x6f2b9e0",
            "symbolication": "missing"
          }
        ]
      }
    }
  ],
  "breadcrumbs": [
    {
      "ts": 1795748455000,
      "type": "navigation",
      "category": "navigation",
      "level": "info",
      "message": "/studio -> /export",
      "data": {
        "from": "/studio",
        "to": "/export"
      }
    },
    {
      "ts": 1795748459000,
      "category": "export",
      "level": "warning",
      "message": "encoder retry 1/3"
    }
  ],
  "tags": {
    "hachi.session_id": "6d1f0c1a-0d0b-4a8e-8d43-c1f0e2a7b9d4",
    "os": "iOS 18.1"
  },
  "contexts": {
    "device": {
      "model": "iPhone16,2",
      "memory_size": 8589934592
    },
    "os": {
      "name": "iOS",
      "version": "18.1"
    }
  },
  "extra": {
    "export_preset": "4k60"
  },
  "user": {
    "id": "8b1c5d0e-4c55-4a51-9a0a-3a3c0b9d2f11"
  },
  "sdk": {
    "name": "sentry.dart.flutter",
    "version": "9.30.1",
    "packages": [
      {
        "name": "pub:sentry_flutter",
        "version": "9.30.1"
      },
      {
        "name": "cocoapods:sentry-cocoa",
        "version": "8.58.4"
      }
    ]
  },
  "fingerprint": [
    "{{ default }}",
    "encoder_closed"
  ],
  "attachments": [
    {
      "id": 20,
      "filename": "export_log.txt",
      "content_type": "text/plain",
      "attachment_type": "event.attachment",
      "size": 5338
    }
  ],
  "symbolication": "partial",
  "missing_debug_ids": [
    "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea"
  ]
}
```

### 6.6 `GET /v1/attachments/{id}`

返回附件原始字节（≤ 1MB），不是 JSON。响应头：`Content-Type`（上传时的类型，缺省 `application/octet-stream`）、`Content-Disposition: attachment; filename="…"`。不存在回 404 JSON 错误。

```http
GET /v1/attachments/20

HTTP/1.1 200 OK
X-Hachi: 1
Content-Type: text/plain
Content-Disposition: attachment; filename="export_log.txt"
```

## 7. 版本和符号

鉴权：设备 / CLI token，`viewer`。

### 7.1 `GET /v1/releases`

参数：`project`（必填）、`sort`（`created` 默认 / `version`：版本新的在前，semver + build，比不了按时间）、`cursor`、`limit`。默认按 `created_ms` 倒序。可选字段 `issue_count`（有事件落在这个版本的 issue 数）。`symbols`：`complete`（事件里出现过的 debug id 都有文件）、`partial`、`missing`、`unknown`（还没有事件，没法判断）。`crash_free_rate` 是占位，算不出来时为 `null`。`released_ms` 来自 `sentry-cli releases finalize`。

<!-- sample: releases.query -->
```http
GET /v1/releases?project=clipapp&limit=20
```

<!-- sample: releases.response -->
```json
{
  "releases": [
    {
      "id": 3,
      "project": "clipapp",
      "version": "com.acme.tide@1.5.1+27",
      "package": "com.acme.tide",
      "version_name": "1.5.1",
      "build": "27",
      "created_ms": 1795359600000,
      "released_ms": 1795359660000,
      "first_event_ms": 1795400000000,
      "last_event_ms": 1795748460000,
      "event_count": 52,
      "new_issues": 4,
      "symbols": "partial",
      "missing_debug_ids": [
        "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea"
      ],
      "crash_free_rate": 0.9888157894736842
    },
    {
      "id": 4,
      "project": "clipapp",
      "version": "com.acme.tide@1.5.2+29",
      "package": "com.acme.tide",
      "version_name": "1.5.2",
      "build": "29",
      "created_ms": 1795749000000,
      "event_count": 0,
      "new_issues": 0,
      "symbols": "unknown",
      "crash_free_rate": null
    }
  ],
  "next_cursor": "1795359600000_3"
}
```

### 7.2 `GET /v1/debug-files`

参数：`project`（必填）、`debug_id`、`kind`（`dart_elf`、`dsym`、`dart_symbol_map`、`proguard`）、`cursor`、`limit`。键是（项目、`debug_id`、`kind`）。

<!-- sample: debug_files.query -->
```http
GET /v1/debug-files?project=clipapp&kind=dsym&limit=50
```

<!-- sample: debug_files.response -->
```json
{
  "debug_files": [
    {
      "project": "clipapp",
      "debug_id": "0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea",
      "kind": "dsym",
      "name": "Runner",
      "size": 4194304,
      "sha1": "2fd4e1c67a2d28fced849ee1bb76e7391b93eb12",
      "created_ms": 1795359600000,
      "last_used_ms": 1795748461210
    }
  ],
  "next_cursor": "1795359600000_0eb85352-5a3b-88e7-ef3f-c2cabd0b5fea_dsym"
}
```

## 8. 管理

鉴权：设备 / CLI token。写操作全是 `admin`；`GET /v1/projects`、`GET /v1/projects/{project}`、`/v1/me`、`/v1/server`、`/v1/stats/ingest` 是 `viewer`；key、token、设备、告警规则的列表也是 `admin`（含 webhook 地址等敏感值）。

### 8.1 项目

`GET /v1/projects`：

<!-- sample: projects.query -->
```http
GET /v1/projects
```

<!-- sample: projects.response -->
```json
{
  "projects": [
    {
      "id": 1,
      "slug": "clipapp",
      "name": "Clipapp",
      "short_prefix": "CLIPAPP",
      "sentry_project": "071a55d7-1bbb-425b-92b1-e128e53da411",
      "dsn_public_key": "0123456789abcdef0123456789abcdef",
      "dsn": "https://0123456789abcdef0123456789abcdef@sentry.example.com/071a55d7-1bbb-425b-92b1-e128e53da411",
      "created_ms": 1795272300000,
      "settings": {
        "geo_enabled": false,
        "event_retention_days": 760,
        "crash_retention_days": 90,
        "scrub_fields": [
          "email",
          "phone"
        ]
      }
    }
  ]
}
```

`GET /v1/projects/{project}`（slug 或整数 id）：

<!-- sample: project.query -->
```http
GET /v1/projects/clipapp
```

<!-- sample: project.response -->
```json
{
  "id": 1,
  "slug": "clipapp",
  "name": "Clipapp",
  "short_prefix": "CLIPAPP",
  "sentry_project": "071a55d7-1bbb-425b-92b1-e128e53da411",
  "dsn_public_key": "0123456789abcdef0123456789abcdef",
  "dsn": "https://0123456789abcdef0123456789abcdef@sentry.example.com/071a55d7-1bbb-425b-92b1-e128e53da411",
  "created_ms": 1795272300000,
  "settings": {
    "geo_enabled": false,
    "event_retention_days": 760,
    "crash_retention_days": 90,
    "scrub_fields": [
      "email",
      "phone"
    ]
  }
}
```

`POST /v1/projects` → 201。`sentry_project` 不给就生成 UUIDv4；`settings` 不给用默认（geo 关、分析保留 760 天、崩溃保留 90 天）。slug、`short_prefix`、`sentry_project` 被占用过（前缀永不复用，D1）回 409 `conflict`。

<!-- sample: project_create.request -->
```json
{
  "slug": "notepad",
  "name": "NotePad",
  "short_prefix": "NOTEPAD",
  "settings": {
    "geo_enabled": true,
    "event_retention_days": 760,
    "crash_retention_days": 90
  }
}
```

<!-- sample: project_create.response -->
```json
{
  "id": 3,
  "slug": "notepad",
  "name": "NotePad",
  "short_prefix": "NOTEPAD",
  "sentry_project": "22fe4282-9ab3-4043-9146-cf0b44818ba8",
  "dsn_public_key": "fedcba9876543210fedcba9876543210",
  "dsn": "https://fedcba9876543210fedcba9876543210@sentry.example.com/22fe4282-9ab3-4043-9146-cf0b44818ba8",
  "created_ms": 1795749165123,
  "settings": {
    "geo_enabled": true,
    "event_retention_days": 760,
    "crash_retention_days": 90
  }
}
```

<!-- sample: project_create.error -->
```json
{
  "error": {
    "code": "conflict",
    "message": "short_prefix NOTEPAD was used before"
  }
}
```

`PATCH /v1/projects/{project}`：只改给出的字段（`name`、`disabled`、`geo_enabled`、`event_retention_days`、`crash_retention_days`、`scrub_fields`）。slug、前缀、`sentry_project` 不能改。

<!-- sample: project_patch.request -->
```json
{
  "geo_enabled": true,
  "crash_retention_days": 120,
  "scrub_fields": [
    "email"
  ]
}
```

<!-- sample: project_patch.response -->
```json
{
  "id": 1,
  "slug": "clipapp",
  "name": "Clipapp",
  "short_prefix": "CLIPAPP",
  "sentry_project": "071a55d7-1bbb-425b-92b1-e128e53da411",
  "dsn_public_key": "0123456789abcdef0123456789abcdef",
  "dsn": "https://0123456789abcdef0123456789abcdef@sentry.example.com/071a55d7-1bbb-425b-92b1-e128e53da411",
  "created_ms": 1795272300000,
  "settings": {
    "geo_enabled": true,
    "event_retention_days": 760,
    "crash_retention_days": 120,
    "scrub_fields": [
      "email"
    ]
  }
}
```

#### 项目图标 `GET /v1/projects/{project}/icon`

返回项目图标原始字节（≤ 64KB），不是 JSON。项目对象带可选字段 `icon`：图标版本（字节的 SHA-256 前 12 位十六进制），没有图标时不出现；列表和详情只给版本，不带字节。

| 项 | 说明 |
|---|---|
| 响应头 | `Content-Type`（`image/png` 或 `image/svg+xml`）、`ETag: "<icon>"`、`X-Content-Type-Options: nosniff`、`Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'` |
| 缓存 | 带 `?v=<icon>` 且等于当前版本：`Cache-Control: private, max-age=31536000, immutable`；否则 `private, no-cache`，带 `If-None-Match` 命中回 304 |
| 没有图标 | 404 JSON 错误 |
| 设置 | 只有命令行：`hachi admin project icon set --project <slug> --file <path 或 ->`、`hachi admin project icon clear --project <slug>`。PNG / JPEG / GIF 等比缩进 128×128（不放大，居中透明补边）存成 PNG；SVG 原样存。存在 `projects.settings.icon`（`type`、`sha`、base64 `data`），`PATCH` 改设置不会动它 |

### 8.2 ingest key

`GET /v1/keys`（参数 `project` 可选）。ingest key 本来就公开，明文返回。

<!-- sample: keys.query -->
```http
GET /v1/keys?project=clipapp
```

<!-- sample: keys.response -->
```json
{
  "keys": [
    {
      "id": 1,
      "project": "clipapp",
      "key": "hk_pub_9f86d081884c7d659a2feaa0c55ad015",
      "name": "clipapp ios+android",
      "created_ms": 1795272300000,
      "last_used_ms": 1795749165123
    }
  ]
}
```

`POST /v1/keys` → 201：

<!-- sample: key_create.request -->
```json
{
  "project": "clipapp",
  "name": "clipapp ios+android"
}
```

<!-- sample: key_create.response -->
```json
{
  "id": 1,
  "project": "clipapp",
  "key": "hk_pub_9f86d081884c7d659a2feaa0c55ad015",
  "name": "clipapp ios+android",
  "created_ms": 1795272300000
}
```

`PATCH /v1/keys/{id}`（改名、停用 / 启用）：

<!-- sample: key_patch.request -->
```json
{
  "disabled": true
}
```

<!-- sample: key_patch.response -->
```json
{
  "id": 1,
  "project": "clipapp",
  "key": "hk_pub_9f86d081884c7d659a2feaa0c55ad015",
  "name": "clipapp ios+android",
  "created_ms": 1795272300000,
  "last_used_ms": 1795749165123,
  "disabled": true
}
```

### 8.3 token（上传 token、CLI token）

`GET /v1/tokens`：不返回明文，只有 `prefix`（前 12 个字符）。上传 token 没有角色，只能用 `/api/0/…`。

<!-- sample: tokens.query -->
```http
GET /v1/tokens
```

<!-- sample: tokens.response -->
```json
{
  "tokens": [
    {
      "id": 2,
      "kind": "upload",
      "name": "clipapp sentry-cli upload",
      "prefix": "tindra_8c1e4",
      "projects": [
        "clipapp"
      ],
      "created_ms": 1795272300000,
      "last_used_ms": 1795705200000,
      "expires_ms": 1826808300000
    },
    {
      "id": 7,
      "kind": "cli",
      "name": "daily triage",
      "prefix": "hk_cli_3f9a2",
      "role": "member",
      "projects": [
        "clipapp",
        "yak"
      ],
      "created_ms": 1795749165123,
      "expires_ms": 1827285165123
    }
  ]
}
```

`POST /v1/tokens` → 201：`kind` 是 `cli` 或 `upload`；`cli` 要 `role`；`upload` 要恰好一个项目。`secret` 只在这里出现一次。

<!-- sample: token_create.request -->
```json
{
  "kind": "cli",
  "name": "daily triage",
  "role": "member",
  "projects": [
    "clipapp",
    "yak"
  ],
  "expires_ms": 1827285165123
}
```

<!-- sample: token_create.response -->
```json
{
  "token": {
    "id": 7,
    "kind": "cli",
    "name": "daily triage",
    "prefix": "hk_cli_3f9a2",
    "role": "member",
    "projects": [
      "clipapp",
      "yak"
    ],
    "created_ms": 1795749165123,
    "expires_ms": 1827285165123
  },
  "secret": "hk_cli_3f9a200000000000000000000000000000000000000000000000c0ffee1234ab"
}
```

`DELETE /v1/tokens/{id}`：吊销（软删除），返回带 `revoked_ms` 的记录。重复吊销幂等。

<!-- sample: token_revoke.query -->
```http
DELETE /v1/tokens/7
```

<!-- sample: token_revoke.response -->
```json
{
  "id": 7,
  "kind": "cli",
  "name": "daily triage",
  "prefix": "hk_cli_3f9a2",
  "role": "member",
  "projects": [
    "clipapp",
    "yak"
  ],
  "created_ms": 1795749165123,
  "expires_ms": 1827285165123,
  "revoked_ms": 1795749165123
}
```

### 8.4 设备

`GET /v1/devices`（`current` 标出发请求的这台）：

<!-- sample: devices.query -->
```http
GET /v1/devices
```

<!-- sample: devices.response -->
```json
{
  "devices": [
    {
      "id": 3,
      "name": "MacBook Pro",
      "role": "admin",
      "created_ms": 1795749165123,
      "last_used_ms": 1795749165123,
      "current": true
    },
    {
      "id": 4,
      "name": "Design MacBook Air",
      "role": "viewer",
      "projects": [
        "clipapp"
      ],
      "created_ms": 1795705200000,
      "last_used_ms": 1795740000000
    }
  ]
}
```

`PATCH /v1/devices/{id}`（改名）：

<!-- sample: device_patch.request -->
```json
{
  "name": "Studio Mac mini"
}
```

<!-- sample: device_patch.response -->
```json
{
  "id": 3,
  "name": "Studio Mac mini",
  "role": "admin",
  "created_ms": 1795749165123,
  "last_used_ms": 1795749165123,
  "current": true
}
```

`DELETE /v1/devices/{id}`（吊销；之后这台的请求回 401 `unauthorized`，控制台回到配对页）：

<!-- sample: device_revoke.query -->
```http
DELETE /v1/devices/4
```

<!-- sample: device_revoke.response -->
```json
{
  "id": 4,
  "name": "Design MacBook Air",
  "role": "viewer",
  "projects": [
    "clipapp"
  ],
  "created_ms": 1795705200000,
  "last_used_ms": 1795740000000,
  "revoked_ms": 1795749165123
}
```

### 8.5 配对

`POST /v1/pair-codes` → 201，最低 `admin`。配对码 8 位（去掉易混字符）、10 分钟、一次性，只返回这一次。服务器上也可以 `hachi admin pair`。

<!-- sample: pair_code_create.request -->
```json
{
  "role": "viewer",
  "device_name": "Design MacBook Air",
  "projects": [
    "clipapp"
  ]
}
```

<!-- sample: pair_code_create.response -->
```json
{
  "code": "K7QX4M9P",
  "role": "viewer",
  "projects": [
    "clipapp"
  ],
  "expires_ms": 1795749765123
}
```

`POST /v1/console/pair`：**不带** `Authorization`，凭配对码。成功后配对码作废，响应里的设备 token 只此一次（库里只存 SHA-256），角色和项目范围取自配对码。全局限流（429 `rate_limited`）。

<!-- sample: pair.request -->
```json
{
  "code": "K7QX4M9P",
  "device_name": "MacBook Pro"
}
```

<!-- sample: pair.response -->
```json
{
  "token": "hk_dev_5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e",
  "device": {
    "id": 3,
    "name": "MacBook Pro",
    "role": "admin",
    "created_ms": 1795749165123
  },
  "server": {
    "version": "0.1.0",
    "commit": "b383aec",
    "time_ms": 1795749165123,
    "tz": "Asia/Tokyo"
  }
}
```

<!-- sample: pair.error -->
```json
{
  "error": {
    "code": "pair_code_invalid",
    "message": "pair code is unknown, used or expired"
  }
}
```

### 8.6 `GET /v1/me`

当前 token 的身份和角色；`projects` 空 = 全部项目。控制台启动时用它判断 token 是否还有效。

<!-- sample: me.query -->
```http
GET /v1/me
```

<!-- sample: me.response -->
```json
{
  "kind": "device",
  "id": 3,
  "name": "MacBook Pro",
  "role": "admin"
}
```

### 8.7 告警规则

`trigger`：`new_issue`、`regressed`、`new_or_regressed`、`spike`（同一个 issue 在 `spike_window_ms` 内 ≥ `spike_threshold` 个事件）。`projects` 空 = 所有项目；`min_level` 这一级及更严重；`environments` 空 = 全部；`cooldown_ms` 默认 300000（5 分钟）；`format`：`json`（hachi 通用 payload）或 `discord`。

`GET /v1/alert-rules`：

<!-- sample: alert_rules.query -->
```http
GET /v1/alert-rules
```

<!-- sample: alert_rules.response -->
```json
{
  "rules": [
    {
      "id": 1,
      "name": "Discord: new or regressed issues",
      "enabled": true,
      "trigger": "new_or_regressed",
      "min_level": "error",
      "cooldown_ms": 300000,
      "webhook_url": "https://discord.com/api/webhooks/000000/example",
      "format": "discord",
      "created_ms": 1795272300000,
      "last_fired_ms": 1795740000000
    }
  ]
}
```

`POST /v1/alert-rules` → 201：

<!-- sample: alert_rule_create.request -->
```json
{
  "name": "Spike: 50 events in 10 min",
  "enabled": true,
  "trigger": "spike",
  "projects": [
    "clipapp"
  ],
  "environments": [
    "production"
  ],
  "spike_threshold": 50,
  "spike_window_ms": 600000,
  "cooldown_ms": 1800000,
  "webhook_url": "https://example.com/hooks/hachi",
  "format": "json"
}
```

<!-- sample: alert_rule_create.response -->
```json
{
  "id": 2,
  "name": "Spike: 50 events in 10 min",
  "enabled": true,
  "trigger": "spike",
  "projects": [
    "clipapp"
  ],
  "environments": [
    "production"
  ],
  "spike_threshold": 50,
  "spike_window_ms": 600000,
  "cooldown_ms": 1800000,
  "webhook_url": "https://example.com/hooks/hachi",
  "format": "json",
  "created_ms": 1795749165123
}
```

`PATCH /v1/alert-rules/{id}`（只改给出的字段）：

<!-- sample: alert_rule_patch.request -->
```json
{
  "enabled": false,
  "cooldown_ms": 600000
}
```

<!-- sample: alert_rule_patch.response -->
```json
{
  "id": 1,
  "name": "Discord: new or regressed issues",
  "enabled": false,
  "trigger": "new_or_regressed",
  "min_level": "error",
  "cooldown_ms": 600000,
  "webhook_url": "https://discord.com/api/webhooks/000000/example",
  "format": "discord",
  "created_ms": 1795272300000,
  "last_fired_ms": 1795740000000
}
```

`DELETE /v1/alert-rules/{id}` → 204，无正文。

### 8.8 `GET /v1/stats/ingest`

参数：`project`（空 = 全部）、`since_ms`（默认 24 小时前）。`spool` 是磁盘队列积压；`batch_rejected` 是逐条拒收按原因计数；`batch_refused` 是整批拒绝按错误码计数；`sdk_dropped` 来自 `sdk_stats`；`sentry_items_dropped` 是按 D2 丢掉的 Sentry item 按类型计数。map 的键都是开放枚举。

M1-2 加的可选字段：`spool[].full`（队列满、正在回 503）；`spool[].consumers`（每个消费者的 `backlog` 条数、`backlog_bytes`、`oldest_pending_ms` = 它最旧未提交记录的接收时刻，没有积压时缺省；队列级的 `backlog_bytes` / `oldest_pending_ms` 取最慢的那个消费者）；`counters`（`ingest_counters` 原始行：项目 slug、UTC 日、种类、原因、条数，上面几个 map 就是它们按种类的合计；按 token 的项目范围过滤）；`events_consumer`（事件消费者本进程启动以来的 `written` / `failures` / `skipped` / `dropped`、`last_success_ms`、`retrying`、`backlog`）。队列和消费者是全服务器的，不按项目过滤。

M6 起 `batch_accepted`（`/v1/batch` 收进队列的记录条数）、`sentry_events` / `sentry_attachments`（envelope 里收进队列的 event / attachment item 个数）有了数据源：`ingest_counters` 的种类 `batch_accepted`（原因 `records`）和 `sentry_accepted`（原因 `event` / `attachment`），按项目范围过滤。M6 加的可选字段：`crash_pipeline`（崩溃消费者本进程启动以来的 `processed` / `duplicates` / `new_issues` / `regressions` / `poison` / `attachments` / `attachments_dropped` / `failures`、`last_success_ms`、`retrying`、`backlog`、`oldest_pending_ms`；消费者没跑时缺省），同样是全服务器的。

<!-- sample: stats_ingest.query -->
```http
GET /v1/stats/ingest?project=clipapp&since_ms=1795662765123
```

<!-- sample: stats_ingest.response -->
```json
{
  "since_ms": 1795662765123,
  "spool": [
    {
      "topic": "analytics",
      "backlog_bytes": 18432,
      "segments": 1,
      "oldest_pending_ms": 1795749164000,
      "capacity_bytes": 2147483648,
      "consumers": [
        {
          "name": "events",
          "backlog": 12,
          "backlog_bytes": 5040,
          "oldest_pending_ms": 1795749164900
        },
        {
          "name": "people",
          "backlog": 44,
          "backlog_bytes": 18432,
          "oldest_pending_ms": 1795749164000
        }
      ]
    },
    {
      "topic": "sentry",
      "backlog_bytes": 0,
      "segments": 1,
      "capacity_bytes": 2147483648,
      "consumers": [
        {
          "name": "crash",
          "backlog": 0,
          "backlog_bytes": 0
        }
      ]
    }
  ],
  "batch_accepted": 33120,
  "batch_rejected": {
    "bad_timestamp": 4,
    "name_too_long": 1
  },
  "batch_refused": {
    "rate_limited": 2
  },
  "sdk_dropped": {
    "expired": 12,
    "over_capacity": 3
  },
  "sentry_events": 39,
  "sentry_attachments": 6,
  "sentry_items_dropped": {
    "client_report": 41,
    "session": 7
  },
  "counters": [
    {
      "project": "clipapp",
      "day": "2026-11-26",
      "kind": "rejected",
      "reason": "bad_timestamp",
      "n": 3
    },
    {
      "project": "clipapp",
      "day": "2026-11-27",
      "kind": "rejected",
      "reason": "bad_timestamp",
      "n": 1
    },
    {
      "project": "clipapp",
      "day": "2026-11-27",
      "kind": "rejected",
      "reason": "name_too_long",
      "n": 1
    },
    {
      "project": "clipapp",
      "day": "2026-11-27",
      "kind": "sdk_dropped",
      "reason": "expired",
      "n": 12
    },
    {
      "project": "clipapp",
      "day": "2026-11-27",
      "kind": "sdk_dropped",
      "reason": "over_capacity",
      "n": 3
    },
    {
      "project": "clipapp",
      "day": "2026-11-27",
      "kind": "sentry_item_dropped",
      "reason": "client_report",
      "n": 41
    },
    {
      "project": "clipapp",
      "day": "2026-11-27",
      "kind": "sentry_item_dropped",
      "reason": "session",
      "n": 7
    }
  ],
  "events_consumer": {
    "written": 33108,
    "failures": 0,
    "skipped": 0,
    "dropped": 0,
    "last_success_ms": 1795749165050,
    "backlog": 12,
    "oldest_pending_ms": 1795749164900
  },
  "crash_pipeline": {
    "processed": 39,
    "duplicates": 2,
    "new_issues": 3,
    "regressions": 0,
    "poison": 0,
    "attachments": 6,
    "attachments_dropped": 0,
    "failures": 0,
    "last_success_ms": 1795749160200,
    "backlog": 0
  }
}
```

### 8.9 `GET /v1/server`

版本、提交、服务器时钟（控制台用来显示时钟偏差）、默认时区。

<!-- sample: server.query -->
```http
GET /v1/server
```

<!-- sample: server.response -->
```json
{
  "version": "0.1.0",
  "commit": "b383aec",
  "time_ms": 1795749165123,
  "tz": "Asia/Tokyo"
}
```

### 8.10 健康检查

`GET /healthz`（进程活着，200）、`GET /readyz`（两个库可达且队列没满才 200，否则 503）。无鉴权，正文不属于契约。

## 9. Sentry 兼容面

协议本身是 Sentry 的（envelope 格式、sentry-cli 的请求和响应），本文只列路径和 hachi 的行为。路径常量在 `api.PathSentry*`；尾部斜杠是必须的（ServeMux 模式里用 `{$}` 精确匹配）。

| 方法 和 路径 | 鉴权 | hachi 的行为 |
|---|---|---|
| `POST /api/{project}/envelope/` | DSN public key（`X-Sentry-Auth` 或 `?sentry_key=`） | `{project}` 按 `projects.sentry_project` 精确匹配（现网是 UUID，D1），再核对 key 属于这个项目。解压 gzip / deflate / br / zstd，限大小，剥 IP，整个 envelope 追加到 `sentry` 队列后回 200 `{"id":"<event_id>"}` |
| `POST /api/{project}/store/` | 同上 | 老的单事件接口，按一个 `event` item 处理 |
| `GET /api/0/` | 上传 token | sentry-cli 探测 / `sentry-cli info` |
| `GET /api/0/organizations/{org}/chunk-upload/` | 上传 token | 返回分片参数；`url` 是客户端可直连的绝对地址（按 `X-Forwarded-*` 或配置的公开地址拼） |
| `POST /api/0/organizations/{org}/chunk-upload/` | 上传 token | 收分片（multipart，gzip 或原始） |
| `POST /api/0/projects/{org}/{project}/files/difs/assemble/` | 上传 token | 探测缺哪些分片 / 组装；`debug-files upload`、`upload-proguard`、`dart-symbol-map upload` 都走这里 |
| `POST /api/0/organizations/{org}/releases/`、`POST /api/0/projects/{org}/{project}/releases/` | 上传 token | `releases new`，回 201；`projects` 必须是 `{"slug","name"}` 对象数组，必须有 `dateCreated` |
| `PUT /api/0/projects/{org}/{project}/releases/{version}/` | 上传 token | `releases finalize`，`{version}` 里的 `+` 会被编码成 `%2B` |

`{org}` 接受任意非空值；`{project}` 是项目 slug。上传 token 必须属于这个项目，否则 403。兼容目标是 sentry-cli 2.58.x（现网，M0-8）和 sentry_dart_plugin 3.4.0。

envelope 里各 item 的处理（D2）：

| item 类型 | 处理 |
|---|---|
| `event` | 进崩溃流水线：还原 → 分组 → issue → 存事件 → 往 ClickHouse 写一条 `$exception` |
| `attachment` | ≤ 1MB 落盘，挂到同一 envelope 的事件上；超限丢附件、留事件 |
| `transaction`、`span`、`log`、`session`、`sessions`、`client_report`、`profile`、`check_in`、`statsd`、`replay_*`、未知类型 | 回 200，按（项目, item 类型）计数（见 `/v1/stats/ingest` 的 `sentry_items_dropped`），丢弃 |

## 10. 兼容规则

| 规则 | 说明 |
|---|---|
| 只增不改 | 可以加接口、加可选字段、加枚举值、加错误码。不许改名、删字段、改类型、改语义、把可选变必填。要改：停下，找 lead |
| 未知字段必须忽略 | 双方都是。服务端解码请求不开 `DisallowUnknownFields`；客户端解码响应同样。测试对每个样例注入未知字段校验这一点 |
| 新字段必须可选 | 老客户端不发它，服务端按缺省值处理；老服务端不认它，客户端不能依赖它生效 |
| 枚举未知值 | 收到不认识的枚举值时：显示原文，不报错，不当成某个已知值。错误码按 HTTP 状态类别处理（`api.CodeForStatus`）。拒收原因、丢弃原因、item 类型这些计数键原样计数 |
| 请求里的未知枚举值 | 服务端回 400 `invalid_request`，不猜 |
| 零值 | 可选字段缺省 = 零值；需要区分「没给」和「给了零」的字段用指针（`tz_offset`、各 `*Patch`） |
| 路径 | 只加不改。改名就是新路径，旧路径保留 |

## 11. 待 lead 拍板的疑点

| # | 点 | 现在的写法 | 理由 |
|---|---|---|---|
| 1 | 单行 > 64KB | 只拒这一行（`too_large`），不是整批 413 | SDK 收到 413 会对半拆段；单行超限的段拆到最后还是 413，会死循环 |
| 2 | `bad_id` | D3 枚举之外新增 | `id` 不是 UUID 时写不进 ClickHouse 的 UUID 列；归到 `missing_field` 语义不对 |
| 3 | 时间戳窗口 | `[now − 31 天, now + 1 天]`（校正后） | SDK 本地最多留 14 天，加服务端停 3 天和余量 |
| 4 | 无崩溃率的版本匹配 | 分析侧按 `app_version` + `build`，崩溃侧是 `com.acme.tide@1.5.1+27`；`release` 字段匹配上才给 | 匹配规则由 M4-1 定 |
| 5 | 实体 id | key、token、设备、告警规则、附件、release 都用整数 id（同 D1 / D5 的 `BIGINT`） | M0-4 建表时要一致 |
| 6 | 时长字段 | 统一 `_ms`（`window_ms`、`cooldown_ms`、`spike_window_ms`） | 一条规则；crashlite 用分钟 |
| 7 | `/v1/events/{id}` | 是崩溃事件；分析事件只走 `POST /v1/query/events` | 卡片如此；名字容易混 |

## 12. 网页分析（M7，Umami 兼容，D29 / D30）

协议本身是 Umami tracker 的（`umami-software/umami` 的 `src/tracker/index.ts` 和 `src/app/api/send/route.ts`），本节只写 hachi 的行为。服务端说明

### 12.1 `POST /api/send`

请求体 JSON，`Content-Type` 是 `application/json`（官方 tracker）或 `text/plain`（`sendBeacon`、hachi 自带的 tracker），两种都收；≤ 64KB。

```json
{"type":"event","payload":{"website":"b14eb546-5c23-4a7e-85bc-fa7c6e865f57","hostname":"clipapp.example","screen":"393x852","language":"ja-JP","title":"ClipApp","url":"https://clipapp.example/en?utm_source=x.com","referrer":"https://www.google.com/","name":"signup","data":{"plan":"pro"}}}
```

| `type` | 处理 |
|---|---|
| `event` | 没有 `name` = 浏览（事件名 `$pageview`），有 = 自定义事件（名字截到 50 字）。进分析队列，`platform = web` |
| `identify` | 有 `id`：`identify`（访客 id → `id`）；有 `data`：`people_set`（落在 `id` 上，没有 `id` 落在访客上） |
| `performance` | 回 200，不存 |

| 情况 | 状态 | 正文 |
|---|---|---|
| 收了 | 200 | `{"sessionId":"w_…","visitId":"<uuid>"}`（不发 Umami 的 `cache` 令牌，tracker 于是不带 `x-umami-cache`） |
| 机器人 UA、没有 UA | 200 | `{"beep":"boop"}`（同 Umami），丢弃并计数 |
| JSON 坏、`type` 不认识、`website` 不是 UUID、`url` 坏、`data` 不是对象或超限 | 400 | `{"error":{"message":"…","code":"bad-request","status":400}}` |
| `website` 没登记 / 停用 | 400 | 同上，`message` = `Website not found.`（同 Umami） |
| 正文 > 64KB | 413 | `code` = `payload-too-large` |
| 超过该网站的令牌桶 | 429 + `Retry-After` | `code` = `too-many-requests` |
| 队列满、关闭中、key 缓存出错 | 503 + `Retry-After: 30` | `code` = `service-unavailable` |

CORS：所有响应带 `Access-Control-Allow-Origin: *`，不带凭据。`OPTIONS /api/send` 回 204：`Access-Control-Allow-Methods: POST, OPTIONS`、`Access-Control-Allow-Headers` = 请求的 `Access-Control-Request-Headers`（缺省 `Content-Type, x-umami-website-id, x-umami-hostname, x-umami-cache`）、`Access-Control-Max-Age: 86400`。

### 12.2 `GET /script.js`

hachi 自带的兼容 tracker（`Content-Type: application/javascript; charset=utf-8`，`Cache-Control: public, max-age=3600`）。网站把 `<script defer src="https://hachi.example.com/script.js" data-website-id="…">` 的地址换过来即可，属性含义同 Umami：`data-website-id`、`data-host-url`、`data-auto-track`、`data-domains`、`data-do-not-track`、`data-tag`、`data-exclude-search`、`data-exclude-hash`、`data-before-send`；`window.umami.track(…)` / `umami.identify(…)`；`data-umami-event` / `data-umami-event-*` 点击。

和 Umami 并跑：两个 `<script>` 都留，hachi 的加 `data-mirror-umami="true"`，`window.umami` 归 Umami，它的 `track` / `identify` 每次调用同时发给 hachi（D32）。

### 12.3 `POST /v1/query/web`（viewer）

网站概览。只统计 `platform = web` 的事件（`/api/send` 收的和导入的 Umami 历史 `import_source = umami` 一起）。请求 = 公共过滤（第 4 节：项目、`[from_ms, to_ms)`、`tz`、`environment`、`where`；网页的维度多是事件属性，如 `{"kind":"event","name":"path"}` / `referrer_domain` / `device`，国家是列 `country`）+ `interval`（`hour` / `day`，默认 `day`）+ `top`（要哪些排行，缺省 = 全部、各 10 条；`limit` ≤ 100）。

<!-- sample: web.request -->
```json
{
  "filter": {
    "project": "clipapp-web",
    "from_ms": 1795186800000,
    "to_ms": 1795359600000,
    "tz": "Asia/Tokyo",
    "where": [
      {
        "prop": {
          "kind": "event",
          "name": "device"
        },
        "op": "eq",
        "value": "mobile"
      }
    ]
  },
  "interval": "day",
  "top": [
    {
      "kind": "pages",
      "limit": 3
    },
    {
      "kind": "referrers"
    },
    {
      "kind": "events",
      "limit": 5
    }
  ]
}
```

| 口径 | 定义 |
|---|---|
| 访问（visit） | 一个 `session_id`（网页 = 30 分钟不活动换新；Umami 历史 = 导入时按同样规则切） |
| `pageviews` / `events` | `$pageview` 条数 / 其他事件条数 |
| `visitors` | 去重 `distinct_id` |
| `bounces` / `bounce_rate` | 只有 1 次 `$pageview` 的访问数 / 占访问数的比例（没有访问时 0） |
| `avg_visit_ms` | 每次访问「最后一条事件 − 第一条事件」的平均（只有一条事件的访问算 0） |
| `previous` | 紧挨在前面、同样长的一段（`previous_from_ms` 到 `from_ms`）的同一组数，给环比 |
| `pageviews[]` / `visitors[]` | 按 `tz` 切的桶，和 `buckets_ms` 平行；`visitors` 是桶内去重 |
| `visits[]` / `bounce_rate[]` / `avg_visit_ms[]`（只增可选） | 与 `buckets_ms` 平行的分桶访问次数、跳出率、平均访问时长（毫秒）；空桶均为 0 |
| 排行 `pages` | `$pageview` 的 `path`，按浏览量排 |
| 排行 `referrers`、`utm_source` / `utm_medium` / `utm_campaign` | 取每次访问**第一条** `$pageview` 上的值，算整次访问的浏览量和访客；`referrers` 的 `""` = 直接访问，utm 为空的访问不出行；按访客排 |
| 排行 `countries`、`browsers`、`os`、`devices` | 按事件分组（`""` = 未知），按访客排 |
| 排行 `events` | 自定义事件名，`events` = 条数，按条数排 |

同一 `event_id` 只算一次（重放、重导不会多算）。排行按 `top` 的顺序返回。

<!-- sample: web.response -->
```json
{
  "summary": {
    "pageviews": 412,
    "events": 236,
    "visitors": 187,
    "visits": 203,
    "bounces": 121,
    "bounce_rate": 0.5960591133004927,
    "avg_visit_ms": 48250
  },
  "previous": {
    "pageviews": 380,
    "events": 198,
    "visitors": 170,
    "visits": 188,
    "bounces": 117,
    "bounce_rate": 0.6223404255319149,
    "avg_visit_ms": 41010
  },
  "previous_from_ms": 1795014000000,
  "interval": "day",
  "buckets_ms": [
    1795186800000,
    1795273200000
  ],
  "pageviews": [
    198,
    214
  ],
  "visitors": [
    93,
    101
  ],
  "rankings": [
    {
      "kind": "pages",
      "rows": [
        {
          "value": "/",
          "pageviews": 251,
          "visitors": 160
        },
        {
          "value": "/download",
          "pageviews": 64,
          "visitors": 51
        },
        {
          "value": "/en/docs",
          "pageviews": 30,
          "visitors": 22
        }
      ]
    },
    {
      "kind": "referrers",
      "rows": [
        {
          "value": "",
          "pageviews": 170,
          "visitors": 96
        },
        {
          "value": "l.threads.com",
          "pageviews": 151,
          "visitors": 61
        },
        {
          "value": "google.com",
          "pageviews": 40,
          "visitors": 18
        }
      ]
    },
    {
      "kind": "events",
      "rows": [
        {
          "value": "hero-demo-play",
          "pageviews": 0,
          "visitors": 88,
          "events": 102
        },
        {
          "value": "store-click",
          "pageviews": 0,
          "visitors": 31,
          "events": 35
        }
      ]
    }
  ]
}
```


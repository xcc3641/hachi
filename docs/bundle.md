# 导出 / 导入：在实例之间搬一个项目的数据

`hachi admin export bundle` 把一个项目的事件（可按时间、`import_source`、来源过滤）打成**一个压缩文件**；`hachi admin import bundle` 在另一个实例上按 slug 把它写进对应项目，写完自动按周对数。代码在 `internal/bundle/`。

两条命令都是服务端命令：直连本实例的 Postgres / ClickHouse（`HACHI_PG_DSN`、`HACHI_CH_DSN`），只走 ClickHouse 原生协议，不需要 HTTP 端口或服务器上的文件权限。

## 文件

一个不压缩的 tar，里面三项，顺序固定：

| 项 | 内容 |
|---|---|
| `manifest.json` | 格式名 `hachi-bundle`、格式版本、导出时间和 hachi 版本、源项目 slug / id、过滤条件、行数、首末事件时间、**每周行数**（东京时间周一起）、各来源 / 各 `import_source` 行数、两个数据项的字节数和 SHA-256 |
| `events.jsonl.zst` | events 每行一个 JSON（`FINAL`，一个 event_id 一行），zstd 压缩 |
| `aliases.jsonl.zst` | 项目在 Postgres 里的 aliases（匿名 id → 真 id），zstd 压缩 |

- 事件保留原 `event_id`、`ts`、`received_at`、`variant`、`import_source` 和 props 的类型（Int64 还是 Int64，像日期的字符串还是字符串）。
- 不带 profiles：画像来自线上的画像更新，历史导入（Mixpanel、Umami）不产生画像。
- 文件权限 0600：里面有用户 id，按真实数据对待，别放进仓库。
- 导入方只读得懂不高于自己的格式版本；更高的版本会要求先升级 hachi。

## 导出

```sh
hachi admin export bundle --project clipapp --import-source mixpanel --out clipapp-mixpanel.hachi.tar
```

| 参数 | 作用 |
|---|---|
| `--project` | 项目 slug（必填） |
| `--out` | 输出文件（必填；已存在就拒绝） |
| `--from` / `--to` | 东京日 `YYYY-MM-DD`，含两端；不给 = 全部 |
| `--import-source` | 只要这个 `import_source` 的行（`mixpanel`、`umami`…；`live` = SDK 直接上报的） |
| `--source` | 只要一个来源：`app` 或 `web`（按 platform 算，同 D33） |
| `--no-aliases` | 不带 aliases |

导出时一边读一边算每周行数，读完再用同样的条件 `count() FINAL` 核一遍，对不上就不写文件。临时文件写在 `--out` 同目录，最后原子改名。

## 导入

```sh
hachi admin import bundle --file clipapp-mixpanel.hachi.tar --dry-run   # 先看
hachi admin import bundle --file clipapp-mixpanel.hachi.tar             # 写
hachi admin import bundle --file clipapp-mixpanel.hachi.tar --verify    # 事后再核
```

| 参数 | 作用 |
|---|---|
| `--file` | bundle 文件（必填） |
| `--project` | 目标项目 slug，默认用文件里的 slug。`slug:variant` 把所有行放进该 App 变体（D34），`slug:` 清空变体 |
| `--dry-run` | 读完整个文件校验，再和本实例比，什么都不写 |
| `--overwrite` | 本实例已有的行（同 event_id、同一 UTC 日）也写，替换掉本实例那份；默认跳过它们 |
| `--verify` | 同 `--dry-run`，但有任何一行不在本实例就退出码 1 |
| `--batch` / `--pause` | 每批行数（默认 10000）和每批之后的停顿（默认 200ms），给线上实例留余量 |
| `--json` | 输出 JSON |

导入分两遍读文件：

1. 先完整读一遍，核对字节数、SHA-256、行数（文件坏了在写任何东西之前就停），顺便收集 event_id；再查目标实例里已经有哪些（同一 UTC 日，即去重键的那一天）。
2. 不是 dry-run 才写：给目标项目补上文件里出现的来源（`settings.sources`），按批写 events（默认跳过第 1 遍查到目标已有的行），再写 aliases（和 identify 同一规则：ts 小的赢），最后重载别名字典。

为什么默认跳过：目标是线上实例，它那份是现行代码写的。版本列 `received_at` 相同时 ReplacingMergeTree 留**后写入**的那份，不跳过的话文件里的旧行会盖掉目标的行。

project_id 按 slug 换成目标实例的 id；`distinct_key` 是物化列，跟着新 id 重算。event_names、property_keys、daily_users 由物化视图在写入时自动补上。

### 按周对数

写完自动出表，`DIFF` 全是 0 才退出码 0：

| 列 | 意思 |
|---|---|
| `BUNDLE` | 文件里这一周的行数 |
| `BEFORE` / `AFTER` | 目标项目里**符合文件过滤条件**的行数（`FINAL`），导入前 / 后 |
| `FOUND` | 文件里的 event_id 在目标项目里找到几个 |
| `DIFF` | `FOUND − BUNDLE` |

`AFTER` 是给人和源实例比的数：源实例上用同样条件按 `toMonday(ts, 'Asia/Tokyo')` 数一遍，应当一周不差。目标原本就有同类行时 `AFTER` 会大于 `BUNDLE`，这不算错。

### 重复导入

安全：第二次全部是「已有」，一行不写。用 `--overwrite` 重写时，同一个 event_id 落在同一个去重键上，后台合并后只剩一行（`FINAL` 查询立刻就是一行），只有下拉用的计数（event_names / property_keys 的 events 列）会多算一次，不影响人数和事件数查询。

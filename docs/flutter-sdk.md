# Flutter 插件设计

## 1. 结论

| 问题 | 决定 |
|---|---|
| 一个包还是两个 | 两个，互不依赖、统一版本一起发版（pub.dev，git tag `sdk-vX.Y.Z`）：`hachi_flutter`（分析，必装）+ `hachi_sentry`（桥接，可选） |
| 和 sentry_flutter 的关系 | v1 **共存**。崩溃继续由 sentry_flutter 采集，hachi 服务端兼容它的协议 |
| 离线队列 | 追加写文件，一个文件就是一批。不再每次全量写 |
| 失败分类 | 默认都留着重试。只有我们自己的源站能宣布「永久」 |
| identify | 是队列里的一条记录，和事件同序 |
| 原生依赖 | 插件自己没有原生代码；只依赖 3 个常见插件 |

## 2. 包怎么组织

| 包 | 内容 | 依赖 |
|---|---|---|
| `hachi_flutter` | track、super props、people、identify、opt-out、flush、离线队列 | `path_provider`、`package_info_plus`、`device_info_plus` |
| `hachi_sentry` | 约 100 行的桥接；hachi 的 id 由 App 以函数传入 | 只有 `sentry_flutter` |

### 为什么不自己做崩溃采集

| 要自己做的 | sentry_flutter 已经有的 |
|---|---|
| iOS 的 Mach 异常和信号处理 | 有（sentry-cocoa） |
| Android 的 Java 崩溃、NDK 崩溃、ANR | 有（sentry-android） |
| 崩溃后下次启动补发 | 有 |
| 面包屑、scope、附件 | 有，ClipApp 都在用 |
| debug_meta（符号还原要用） | 有 |

重写这些是按月算的工作量，而协议兼容让它白送。所以 v1 不替换。

以后想减体积时的路：给 `hachi_flutter` 加一个「只抓 Dart 异常」的模式，用同样的 envelope 格式发。那时没有原生崩溃的 App 可以去掉 sentry_flutter。不在 v1。

### `hachi_sentry` 桥接做什么

| 功能 | 做法 |
|---|---|
| 同一个人 | 把 App 传入的 `userId()`（一般是 `Hachi.distinctId`）设成 Sentry 的 `user.id` |
| 同一个会话 | 给 Sentry 事件加 tag `hachi.session_id` |
| 事件当面包屑（可选） | App 把 `Hachi.trackedEvents` 接到 `HachiSentry.breadcrumb` |

ClipApp 已经自己把 `installId` 同时给了两边（`crash_reporting.dart` 的 `identify()`），**不装桥接也能关联**。桥接是给别的 App 省事用的。

## 3. 对外 API

```dart
await Hachi.init(HachiOptions(
  endpoint: 'https://hachi.example.com',
  apiKey: 'hk_pub_…',
  environment: 'production',
));

Hachi.track('export_done', {'duration_ms': 1200});

Hachi.registerSuperProperties({'vip_active': true});
Hachi.registerSuperPropertiesOnce({'first_app_version': '1.5.2'});
Hachi.unregisterSuperProperty('vip_active');

Hachi.identify(installId);
Hachi.reset();

Hachi.people.set({'locale': 'ja'});
Hachi.people.setOnce({'first_seen_at': now});
Hachi.people.unset(['notif_channel']);

Hachi.optOut();
Hachi.optIn();
bool off = Hachi.isOptedOut;

await Hachi.flush();
```

| 规则 | 说明 |
|---|---|
| 同步返回 | `track` 等不返回 Future，调用点不用 `await` |
| `init` 之前调用 | 进内存暂存（上限 100 条），`init` 完成后入队 |
| 自动事件 | 没有。ClipApp 自己打 `app_open` |
| 属性类型 | String、num、bool、DateTime、List、Map。List 和 Map 保持 JSON 结构 |
| 限制 | 事件名 ≤ 128 字符；每条 ≤ 255 个属性、≤ 32KB；超了截断并计数 |
| null 值 | 丢掉这个键（ClipApp 适配层现在自己在做） |

## 4. 离线队列

### 文件布局

```
<应用支持目录>/hachi/<key 的哈希>/
  state.json          distinct_id、匿名 id、会话、opt-out、super props
  q/00000042.open     正在写的段
  q/00000041.seg      写完待发的段
  q/00000040.seg
  dead/               服务端明确拒收的段，最多留 20 个
```

### 写入

| 项 | 设计 |
|---|---|
| 格式 | 一行一条 JSON（NDJSON） |
| 写法 | 文件保持打开，只追加，不读、不改已有内容。记录先进内存，同一轮事件循环里的合并成一次异步写（M0-7 基准测试后定，D16） |
| 代价 | 只和这一条的大小有关，和积压多少无关 |
| fsync | 不做。App 被杀时系统缓存还在；只有整机断电才可能丢最后几条 |
| 封段条件 | 满 50 条、或满 64KB、或第一条写入后 10 秒、或 `flush()`、或 App 退后台 |
| 封段 | 改名 `.open` → `.seg`，开新段 |

### 发送

| 项 | 设计 |
|---|---|
| 单位 | 一个段 = 一个请求。请求体就是段文件的 gzip |
| 顺序 | 从最旧的发，一次一个，串行 |
| 成功 | 删文件 |
| 批次 id | 段的 UUID，放在请求头里；服务端据此和 `event_id` 去重 |
| 触发 | 封段时、App 回前台时、退避计时到点时 |

### 崩溃恢复

| 情况 | 处理 |
|---|---|
| 启动时发现 `.open` | 丢掉末尾不完整的一行，封成 `.seg` |
| 某一行坏了 | 跳过这一行，计数 |
| `state.json` 坏了 | 重新生成匿名 id，计数 |

`state.json` 只在内容变化时写：先写临时文件再改名。

### 上限

| 上限 | 默认 | 超了怎么办 |
|---|---|---|
| 总大小 | 5MB | 删最旧的段，计数 |
| 最长保留 | 14 天 | 删过期的段，计数 |
| 死信 | 20 段 | 删最旧的 |

丢弃数随下一批上报（一条 `sdk_stats` 记录），服务端能看到丢了多少、为什么丢。pug_flutter 丢了只打本地日志。

### 性能目标

| 指标 | pug_flutter 0.1.1 | hachi 目标 |
|---|---|---|
| 积压 1000 条时入队一次 | 31.5ms（小明的实测） | < 1ms |
| 积压 1 万条时入队一次 | 更慢（全量序列化） | < 1ms，不变 |
| 一次 flush 的磁盘写 | 整条队列 2 次（`lock`、`commit`） | 一次改名 + 一次删除 |

这是目标，不是实测。M0-7 的基准卡负责验证。如果同步追加在低端机上超预算，退路是：记录先进内存，同一帧内合并成一次异步写。

## 5. 重试分类

**原则**：边缘和代理（WAF、隧道、Access）也会回 403 / 404，客户端分不出来。所以只认带 `X-Hachi: 1` 响应头的回复是「源站说的」。

| 响应 | 判定 | 动作 |
|---|---|---|
| 2xx | 成功 | 删段 |
| 2xx，带 `rejected` 列表 | 部分拒收 | 删段，按原因计数 |
| 网络错误、超时、408、425、429、5xx（含 Cloudflare 52x、530） | 临时 | 退避重试；尊重 `Retry-After` |
| 401 / 403 / 404，**没有** `X-Hachi` 头 | 边缘问题 | 当临时处理，退避上限 1 小时。**不丢** |
| 401 / 403，**有** `X-Hachi` 头 | key 无效或项目停用 | 暂停发送；每次冷启动试一次；段留到过期 |
| 400，有 `X-Hachi` 头 | 这一批坏了 | 段移进 `dead/`，计数 |
| 413 | 太大 | 段对半拆开再发 |
| 其他 4xx，没有头 | 当临时处理 | 退避 |
| 代码里没预料到的异常 | 当临时处理 | 退避。**不丢** |

退避：5 秒起，翻倍，上限 10 分钟，加随机抖动。成功一次就归零。

丢数据只有两个原因：过期、超容量。两个都计数上报。

## 6. 记录类型

所有操作都是队列里的记录，同一个文件、同一个顺序。

| `t` | 来自 | 服务端做什么 |
|---|---|---|
| `track` | `Hachi.track` | 写事件 |
| `identify` | `Hachi.identify` | 写 alias：匿名 id → 新 id |
| `people_set` | `people.set` | 覆盖属性 |
| `people_set_once` | `people.setOnce` | 只补没有的属性 |
| `people_unset` | `people.unset` | 删属性 |
| `sdk_stats` | SDK 自己 | 记丢弃数 |

`track` 记录的样子：

```json
{"t":"track","id":"<uuid>","ts":1764230400123,"n":"export_done","d":"<distinct_id>","s":"<session_id>","p":{"duration_ms":1200,"vip_active":true}}
```

| 点 | 说明 |
|---|---|
| super props | 在 `track` 那一刻合并进 `p`。之后改 super props 不影响已入队的事件 |
| 时间 | `ts` 在创建时定下并落盘，重试不变 |
| 时钟不准 | 请求头带发送时刻，服务端按差值校正 |
| setOnce | 服务端保证语义，SDK 不存本地标记（ClipApp 的 pug 适配层现在要自己存） |
| identify 的顺序 | 和事件在同一个文件里，服务端按序处理 |

线协议：`POST /v1/batch`，`Content-Type: application/x-ndjson`，`Content-Encoding: gzip`，JSON 不用 protobuf。好处：少一个依赖，`curl` 能直接调。

## 7. 身份和会话

| 项 | 规则 |
|---|---|
| 匿名 id | 首次启动生成 UUID，存 `state.json` |
| `identify(id)` | 之后的事件用新 id；入队一条 `identify` 记录 |
| `reset()` | 换新的匿名 id 和会话；super props 可选保留 |
| 会话 | 30 分钟没活动就换新的 `session_id` |
| 设备属性 | 系统、系统版本、App 版本、build、机型、语言、UTC 偏移、SDK 版本 |
| 不采 | 广告 ID、IP、精确位置 |

## 8. opt-out

| 动作 | 效果 |
|---|---|
| `optOut()` | 标记落盘；停止采集和发送；清空队列（可配置成保留） |
| `optIn()` | 标记落盘；恢复 |
| opt-out 期间的调用 | 直接丢，不计数 |
| 默认值 | 可配置：默认开 / 默认关 |

ClipApp 现在的 `ConsentGatedAnalytics` 不用改，照样包在外面。

## 9. 包体积和原生依赖

| 依赖 | pug_flutter | hachi_flutter | 说明 |
|---|---|---|---|
| `shared_preferences` | 要 | 不要 | 改用文件 |
| `connectivity_plus` | 要（原生插件） | 不要 | 失败就退避，回前台就重试 |
| `protobuf`、`fixnum` | 要 | 不要 | 改用 JSON |
| `flutter_timezone` | 要 | 不要 | 只发 UTC 偏移 |
| `http` | 要 | 不要 | 用 `dart:io` 的 `HttpClient` |
| `device_info_plus` | 要 | 要 | ClipApp 已有 |
| `package_info_plus` | 要 | 要 | ClipApp 已有 |
| `path_provider` | 不要 | 要 | 找应用支持目录；ClipApp 已有（`^2.1.6`） |

ClipApp 接入后**不新增任何插件**：三个依赖它都已经有了。

| 项 | 预计 |
|---|---|
| 插件自己的原生代码 | 无 |
| Dart 代码量 | 2000–3000 行 |
| 对 ClipApp 的净影响 | 去掉 `mixpanel_flutter` 和它的 iOS / Android 原生 SDK；不新增原生 SDK。预计持平或变小，没实测编译 |
| 平台 | iOS、Android。Web 上退化成纯内存队列（不持久化） |

## 10. 测试

| 测什么 | 怎么测 |
|---|---|
| 队列：追加、封段、恢复、上限、坏行 | 纯 Dart 单测，临时目录 |
| 重试分类 | 表驱动单测，覆盖第 5 节每一行 |
| super props、setOnce、identify 的记录顺序 | 纯 Dart 单测 |
| 入队耗时 | 基准脚本：积压 0 / 1000 / 1 万条 |
| 端到端 | 起一个本地 hachi，跑示例 App 的集成脚本 |

不写 Widget 测试和 UI 测试。

## 11. 从 pug_flutter 借什么（MIT）

| 借的东西 | 方式 |
|---|---|
| 「锁定 → 提交 / 回滚」的发送协议 | 借概念，重新实现 |
| 串行 flush 链 | 借概念 |
| 自动属性的清单 | 参考 |
| `proto/` 里的消息定义 | 服务端做 pug 兼容端点时用（条件） |

如果有文件是直接复制改的：文件头保留 `Copyright (c) 2026 pug.sh` 和 MIT 声明，并在仓库 `NOTICE` 里列出。

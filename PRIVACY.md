# Privacy

[English](#english) · [简体中文](#简体中文) · [日本語](#日本語)

<a id="english"></a>

hachi is the analytics and crash-reporting server behind our apps and
websites. We run it ourselves, and its code is public in this repository.
Each statement below links to the code that does what it says, so you can
check it yourself.

Our analytics are anonymous statistics that are not linked to your identity.

Last updated: 2026-11-28.

## What we collect

### In our apps: usage events

- **Events the app records**, such as "export finished", with the details
  the app attaches to them. On its own the SDK sends only counts of
  records it had to drop (for example, because the queue was full).
  ([core.dart](sdk/hachi_flutter/lib/src/core/core.dart),
  [state_store.dart](sdk/hachi_flutter/lib/src/queue/state_store.dart))
- **A random device ID.** On first launch the SDK creates a random ID (a
  UUID) and keeps it in the app's own storage. It is not derived from your
  device, your advertising ID or your account. Deleting the app deletes it,
  and a reinstall creates a new one. We cannot match it to a person.
  ([core.dart](sdk/hachi_flutter/lib/src/core/core.dart) `_load`,
  [deps.dart](sdk/hachi_flutter/lib/src/queue/deps.dart) `uuidV4`)
- **A session ID**: another random ID, replaced after 30 minutes without
  activity. ([options.dart](sdk/hachi_flutter/lib/src/core/options.dart),
  [core.dart](sdk/hachi_flutter/lib/src/core/core.dart) `_touchSession`)
- **Device details**: platform, operating system and version, app version
  and build, device model, language, time-zone offset, SDK version.
  ([platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart),
  [record.go](internal/ingest/analytics/record.go))
- **Country** (see [Country](#country)).

### In our apps: crash reports

- When the app crashes or hits an error, the Sentry SDK in the app sends a
  report: the error and stack trace, app version, operating system, device
  model and device state at that moment (such as free memory and screen
  size), and the last steps the app logged before the error.
- The report's user ID is the same random device ID, and the report carries
  the session ID, so a crash can be linked to the events of that session.
  ([hachi_sentry.dart](sdk/hachi_sentry/lib/src/hachi_sentry.dart))
- Files the app attaches to a report, up to 1 MB each.
  ([attachments/store.go](internal/attachments/store.go))
- Before the report is written to disk, the server removes IP address
  fields, the user name and e-mail fields, and any e-mail address inside the
  report's user data. ([scrub.go](internal/ingest/sentry/scrub.go))
- **Country**.

### On our websites: page views

- The page address (path and query string; `utm_` campaign values are kept,
  ad click IDs such as `gclid` are reduced to "present"), page title,
  referring page, screen size, browser language, and the browser, operating
  system and device type read from the user-agent. The full user-agent
  string is not stored. ([event.go](internal/ingest/web/event.go),
  [ua.go](internal/ingest/web/ua.go))
- Clicks on buttons and links the site has marked for counting.
  ([script.js](internal/ingest/web/script.js))
- **No cookies.** The script sends its requests without credentials. It
  reads one key from your browser's local storage, `umami.disabled`; when it
  is set, the script sends nothing from that browser.
  ([script.js](internal/ingest/web/script.js))
- **A visitor ID**: a SHA-256 hash of a secret monthly salt, the site, your
  IP address and your user-agent. The IP address is used only in memory to
  compute this hash. The salt changes every calendar month and old salts are
  deleted, so visits in different months cannot be linked. A visit ends
  after 30 minutes without activity.
  ([visits.go](internal/ingest/web/visits.go),
  [salt.go](internal/ingest/web/salt.go),
  [handler.go](internal/ingest/web/handler.go))
- **Country**.

<a id="country"></a>

### Country

Cloudflare, which carries traffic to our server, adds a two-letter country
code to each request based on your connection. We store only that code: no
IP address, region, city or coordinates. Unknown locations and Tor are
stored as empty. ([limit.go](internal/auth/limit.go) `Country`)

## What we don't collect

- **IP addresses.** They are not stored in any table, in the incoming-data
  queue or in the server's access log. The server reads the address in
  exactly two places, and both only turn it into a hash in memory: the
  website visitor ID above, and a counter that slows down repeated failed
  logins to the admin API (its salt is random per server process and the
  hashes are kept only in memory). IP keys that an app might put into event
  details are dropped.
  ([limit.go](internal/auth/limit.go) `ClientAddr`,
  [httpd.go](internal/httpd/httpd.go) `accessLog`,
  [record.go](internal/ingest/analytics/record.go) `StripPersonal`)
- **E-mail address and phone number.** Before anything is queued, the
  server drops details named `email` or `phone` (with or without a leading
  `$`, in any case) from app events, website events and profiles, and
  `$name` from profiles, so even an app version that sends them cannot store
  them. Events keep a plain `name` detail, which holds page and step names.
  ([record.go](internal/ingest/analytics/record.go) `StripPersonal`)
- **Advertising IDs** (IDFA, GAID), vendor IDs, precise location, contacts,
  photos. ([platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart))
- **Automatic tracking.** The SDK records no screens, taps or other events
  by itself; only events the app code asks for are sent.
- **Cookies** on our websites.

## How long we keep it

| Data | Kept for | Code |
|---|---|---|
| App and website events | 25 months, removed a whole month at a time | [retention.go](internal/jobs/retention.go) `DefaultAnalyticsMonths` |
| Crash reports | 90 days | [retention.go](internal/jobs/retention.go) `DefaultCrashDays` |
| Files attached to crash reports | 90 days | [retention.go](internal/jobs/retention.go) `DefaultAttachmentDays` |
| Which device IDs hit each crash group | 90 days after the device first hit it, unless it crashed there again within the last 90 days | [retention_exec.go](internal/jobs/retention_exec.go) `issueUsers` |
| Profile details an app sets on the random device ID (for example, the subscription plan) | deleted after 25 months with no change and no event | [retention_exec.go](internal/jobs/retention_exec.go) `profiles` |
| Daily export files (a copy of events and crash summaries for our own offline analysis) | 25 months, like the events | [retention.go](internal/jobs/retention.go) `PlanExportFiles` |
| Incoming-data queue | 24 hours after processing | [spool.go](internal/spool/spool.go) `Retention` |
| Website visitor salt | the current and the previous month | [salt.go](internal/ingest/web/salt.go) |

A job runs every day and deletes data past these limits automatically.
([builtin.go](internal/jobs/builtin.go) `RetentionJob`)

Kept without a time limit: each crash group's error title and counts, which
contain no device ID.

## Who can see the data

- We run hachi on our own server. Your data is not sent to any third-party
  analytics or crash-reporting service.
- We do not sell or share the data.
- Cloudflare carries the traffic between your device and our server. Like
  any network provider, it sees your IP address in transit; it passes us
  only the country code.
- Crash alerts sent to our team's chat contain the error title, the code
  location, counts, app version and operating system, and no device ID.
  ([payload.go](internal/alert/payload.go))

## How to check

The links above point to the code on the `main` branch of this repository.
The main places:

| Statement | Code |
|---|---|
| Random device ID and session ID | [core.dart](sdk/hachi_flutter/lib/src/core/core.dart) |
| Device details the app sends | [platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart) |
| IP is read only for in-memory hashes | [limit.go](internal/auth/limit.go) |
| Access log has no IP | [httpd.go](internal/httpd/httpd.go) |
| IP, name and e-mail removed from crash reports | [scrub.go](internal/ingest/sentry/scrub.go) |
| E-mail and phone dropped from events and profiles | [record.go](internal/ingest/analytics/record.go) |
| Website: no cookies, visitor hash | [script.js](internal/ingest/web/script.js), [visits.go](internal/ingest/web/visits.go), [salt.go](internal/ingest/web/salt.go) |
| Country code only | [limit.go](internal/auth/limit.go) |
| Retention periods | [retention.go](internal/jobs/retention.go), [retention_exec.go](internal/jobs/retention_exec.go) |

---

<a id="简体中文"></a>

# 隐私说明

hachi 是我们的 App 和网站使用的统计与崩溃上报服务。服务由我们自己运行，代码公开在本仓库。下面每一条都链接到实现它的代码，你可以自己核实。

我们做的是匿名统计，不与你的身份关联。

最后更新：2026-11-28。

## 我们收集什么

### App 内：使用事件

- **App 记录的事件**，例如「导出完成」，以及 App 附带的说明字段。SDK 自己只发送一种数据：因队列已满等原因丢弃的记录条数。（[core.dart](sdk/hachi_flutter/lib/src/core/core.dart)、[state_store.dart](sdk/hachi_flutter/lib/src/queue/state_store.dart)）
- **随机设备 ID。** 首次启动时 SDK 生成一个随机 ID（UUID），存在 App 自己的存储里。它不来自你的设备、广告 ID 或账号。删除 App 就会删掉它，重新安装会生成新的。我们无法把它对应到具体的人。（[core.dart](sdk/hachi_flutter/lib/src/core/core.dart) `_load`、[deps.dart](sdk/hachi_flutter/lib/src/queue/deps.dart) `uuidV4`）
- **会话 ID**：另一个随机 ID，30 分钟没有操作后换新。（[options.dart](sdk/hachi_flutter/lib/src/core/options.dart)、[core.dart](sdk/hachi_flutter/lib/src/core/core.dart) `_touchSession`）
- **设备信息**：平台、系统及版本、App 版本和构建号、机型、语言、时区偏移、SDK 版本。（[platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart)、[record.go](internal/ingest/analytics/record.go)）
- **国家**（见[国家](#国家)）。

### App 内：崩溃报告

- App 崩溃或出错时，App 里的 Sentry SDK 发送一份报告：错误和调用栈、App 版本、系统、机型和当时的设备状态（例如可用内存、屏幕尺寸），以及出错前 App 记下的最近几步操作。
- 报告的用户 ID 就是上面的随机设备 ID，报告还带有会话 ID，所以一次崩溃能和同一会话里的事件对应起来。（[hachi_sentry.dart](sdk/hachi_sentry/lib/src/hachi_sentry.dart)）
- App 附在报告上的文件，每个最大 1 MB。（[attachments/store.go](internal/attachments/store.go)）
- 报告写入磁盘前，服务器会删掉 IP 地址字段、用户名和邮箱字段，以及报告用户数据里出现的任何邮箱地址。（[scrub.go](internal/ingest/sentry/scrub.go)）
- **国家**。

### 网站：页面访问

- 页面地址（路径和查询参数；`utm_` 推广参数的值保留，`gclid` 等广告点击 ID 只记「有」）、页面标题、来源页面、屏幕尺寸、浏览器语言，以及从 user-agent 解析出的浏览器、系统和设备类型。完整的 user-agent 字符串不保存。（[event.go](internal/ingest/web/event.go)、[ua.go](internal/ingest/web/ua.go)）
- 网站标记为需要计数的按钮和链接的点击。（[script.js](internal/ingest/web/script.js)）
- **不用 cookie。** 脚本发请求时不带凭据。它只读浏览器本地存储里的一个键 `umami.disabled`；设置了这个键，这个浏览器就什么都不发。（[script.js](internal/ingest/web/script.js)）
- **访客 ID**：由每月一换的密钥盐、网站、你的 IP 地址和 user-agent 计算出的 SHA-256 哈希。IP 地址只在内存里用来算这个哈希。盐每个自然月更换，旧盐会被删除，所以不同月份的访问无法关联。30 分钟没有操作，一次访问结束。（[visits.go](internal/ingest/web/visits.go)、[salt.go](internal/ingest/web/salt.go)、[handler.go](internal/ingest/web/handler.go)）
- **国家**。

<a id="国家"></a>

### 国家

负责把流量送到我们服务器的 Cloudflare 会根据你的连接，在每个请求上加一个两位字母的国家代码。我们只存这个代码：不存 IP 地址、地区、城市或坐标。未知地区和 Tor 存为空。（[limit.go](internal/auth/limit.go) `Country`）

## 我们不收集什么

- **IP 地址。** 不存进任何表、不进待处理队列、不写进服务器访问日志。服务器只在两处读取地址，两处都只是在内存里把它变成哈希：上面的网站访客 ID，以及给管理接口登录失败限速的计数器（它的盐每个服务进程随机生成，哈希只存在内存里）。App 若在事件字段里放了 IP 键，也会被丢掉。（[limit.go](internal/auth/limit.go) `ClientAddr`、[httpd.go](internal/httpd/httpd.go) `accessLog`、[record.go](internal/ingest/analytics/record.go) `StripPersonal`）
- **邮箱和手机号。** 数据进入队列前，服务器从 App 事件、网站事件和画像里丢掉名为 `email`、`phone` 的字段（带不带 `$` 前缀、大小写都算），并从画像里丢掉 `$name`，所以即使某个 App 版本发来了也存不下来。事件里普通的 `name` 字段会保留，它记的是页面名和步骤名。（[record.go](internal/ingest/analytics/record.go) `StripPersonal`）
- **广告 ID**（IDFA、GAID）、厂商 ID、精确位置、通讯录、照片。（[platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart)）
- **自动采集。** SDK 不会自己记录页面、点击或其他事件，只发送 App 代码明确要求记录的事件。
- 网站上的 **cookie**。

## 数据存多久

| 数据 | 保留期 | 代码 |
|---|---|---|
| App 和网站事件 | 25 个月，按整月删除 | [retention.go](internal/jobs/retention.go) `DefaultAnalyticsMonths` |
| 崩溃报告 | 90 天 | [retention.go](internal/jobs/retention.go) `DefaultCrashDays` |
| 崩溃报告附带的文件 | 90 天 | [retention.go](internal/jobs/retention.go) `DefaultAttachmentDays` |
| 每个崩溃分组碰到过哪些设备 ID | 设备首次碰到后 90 天删除；最近 90 天内又在这里崩溃过的保留 | [retention_exec.go](internal/jobs/retention_exec.go) `issueUsers` |
| App 设置在随机设备 ID 上的画像字段（例如订阅方案） | 25 个月没有变化也没有事件就删除 | [retention_exec.go](internal/jobs/retention_exec.go) `profiles` |
| 每日导出文件（事件和崩溃摘要的副本，供我们自己离线分析） | 25 个月，与事件相同 | [retention.go](internal/jobs/retention.go) `PlanExportFiles` |
| 待处理队列 | 处理完后 24 小时 | [spool.go](internal/spool/spool.go) `Retention` |
| 网站访客盐 | 当月和上个月 | [salt.go](internal/ingest/web/salt.go) |

每天有一个任务自动删除超过保留期的数据。（[builtin.go](internal/jobs/builtin.go) `RetentionJob`）

没有保留期限的数据：每个崩溃分组的错误标题和次数，其中不含设备 ID。

## 谁能看到数据

- hachi 运行在我们自己的服务器上。你的数据不会发给任何第三方统计或崩溃上报服务。
- 我们不出售、不共享这些数据。
- Cloudflare 负责在你的设备和我们的服务器之间传输流量。和所有网络服务商一样，它在传输中能看到你的 IP 地址；它只把国家代码转给我们。
- 发到我们团队聊天里的崩溃告警只包含错误标题、代码位置、次数、App 版本和系统，不含设备 ID。（[payload.go](internal/alert/payload.go)）

## 怎么核实

上面的链接都指向本仓库 `main` 分支上的代码。主要位置：

| 说法 | 代码 |
|---|---|
| 随机设备 ID 和会话 ID | [core.dart](sdk/hachi_flutter/lib/src/core/core.dart) |
| App 发送的设备信息 | [platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart) |
| IP 只用于内存里的哈希 | [limit.go](internal/auth/limit.go) |
| 访问日志不含 IP | [httpd.go](internal/httpd/httpd.go) |
| 崩溃报告去掉 IP、用户名和邮箱 | [scrub.go](internal/ingest/sentry/scrub.go) |
| 事件和画像丢掉邮箱、手机号 | [record.go](internal/ingest/analytics/record.go) |
| 网站：不用 cookie、访客哈希 | [script.js](internal/ingest/web/script.js)、[visits.go](internal/ingest/web/visits.go)、[salt.go](internal/ingest/web/salt.go) |
| 只存国家代码 | [limit.go](internal/auth/limit.go) |
| 保留期 | [retention.go](internal/jobs/retention.go)、[retention_exec.go](internal/jobs/retention_exec.go) |

---

<a id="日本語"></a>

# プライバシー

hachi は、私たちのアプリとウェブサイトが使う分析・クラッシュレポートのサーバーです。私たち自身が運用しており、コードはこのリポジトリで公開しています。以下の各項目は、その内容を実装しているコードにリンクしているので、ご自身で確認できます。

私たちの分析は匿名の統計で、あなたの身元とは結びつきません。

最終更新：2026-11-28。

## 収集するもの

### アプリ内：利用イベント

- **アプリが記録するイベント**（例：「書き出し完了」）と、アプリが付ける詳細項目。SDK が自分から送るのは、キューが満杯だったなどの理由で捨てた記録の件数だけです。（[core.dart](sdk/hachi_flutter/lib/src/core/core.dart)、[state_store.dart](sdk/hachi_flutter/lib/src/queue/state_store.dart)）
- **ランダムな端末 ID。** 初回起動時に SDK がランダムな ID（UUID）を作り、アプリ自身の保存領域に置きます。端末、広告 ID、アカウントから作られたものではありません。アプリを削除すると消え、再インストールすると新しい ID になります。私たちはこの ID を特定の人に結びつけられません。（[core.dart](sdk/hachi_flutter/lib/src/core/core.dart) `_load`、[deps.dart](sdk/hachi_flutter/lib/src/queue/deps.dart) `uuidV4`）
- **セッション ID**：別のランダムな ID で、30 分操作がないと新しくなります。（[options.dart](sdk/hachi_flutter/lib/src/core/options.dart)、[core.dart](sdk/hachi_flutter/lib/src/core/core.dart) `_touchSession`）
- **端末情報**：プラットフォーム、OS とバージョン、アプリのバージョンとビルド番号、機種、言語、タイムゾーンの時差、SDK のバージョン。（[platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart)、[record.go](internal/ingest/analytics/record.go)）
- **国**（[国](#国)を参照）。

### アプリ内：クラッシュレポート

- アプリがクラッシュしたりエラーが起きたりすると、アプリ内の Sentry SDK がレポートを送ります：エラーとスタックトレース、アプリのバージョン、OS、機種とその時点の端末の状態（空きメモリや画面サイズなど）、エラー直前にアプリが記録した操作の履歴。
- レポートのユーザー ID は上記のランダムな端末 ID と同じで、セッション ID も付くため、クラッシュをそのセッションのイベントと対応づけられます。（[hachi_sentry.dart](sdk/hachi_sentry/lib/src/hachi_sentry.dart)）
- アプリがレポートに添付するファイル（1 件あたり最大 1 MB）。（[attachments/store.go](internal/attachments/store.go)）
- レポートをディスクに書き込む前に、サーバーは IP アドレスの項目、ユーザー名とメールアドレスの項目、レポートのユーザーデータ内にあるメールアドレスを削除します。（[scrub.go](internal/ingest/sentry/scrub.go)）
- **国**。

### ウェブサイト：ページ閲覧

- ページのアドレス（パスとクエリ文字列。`utm_` キャンペーンの値は残し、`gclid` などの広告クリック ID は「あり」とだけ記録）、ページタイトル、参照元ページ、画面サイズ、ブラウザの言語、user-agent から読み取ったブラウザ・OS・端末の種類。user-agent の文字列そのものは保存しません。（[event.go](internal/ingest/web/event.go)、[ua.go](internal/ingest/web/ua.go)）
- サイトが計測対象として指定したボタンやリンクのクリック。（[script.js](internal/ingest/web/script.js)）
- **Cookie は使いません。** スクリプトは認証情報なしでリクエストを送ります。ブラウザのローカルストレージからは `umami.disabled` という 1 つのキーだけを読み、これが設定されているとそのブラウザからは何も送りません。（[script.js](internal/ingest/web/script.js)）
- **訪問者 ID**：毎月変わる秘密のソルト、サイト、あなたの IP アドレス、user-agent から計算した SHA-256 ハッシュ。IP アドレスはこのハッシュの計算のためにメモリ上でだけ使います。ソルトは暦月ごとに変わり、古いソルトは削除されるため、別の月の訪問は結びつけられません。30 分操作がないと 1 回の訪問が終わります。（[visits.go](internal/ingest/web/visits.go)、[salt.go](internal/ingest/web/salt.go)、[handler.go](internal/ingest/web/handler.go)）
- **国**。

<a id="国"></a>

### 国

私たちのサーバーまで通信を運ぶ Cloudflare が、接続元にもとづいて各リクエストに 2 文字の国コードを付けます。私たちが保存するのはこのコードだけで、IP アドレス、地域、都市、座標は保存しません。不明な場所と Tor は空として保存します。（[limit.go](internal/auth/limit.go) `Country`）

## 収集しないもの

- **IP アドレス。** どのテーブルにも、受信データのキューにも、サーバーのアクセスログにも保存しません。サーバーがアドレスを読むのは 2 か所だけで、どちらもメモリ上でハッシュに変えるだけです：上記のウェブサイト訪問者 ID と、管理 API へのログイン失敗が続いたときに速度を落とすカウンター（そのソルトはサーバープロセスごとにランダムで、ハッシュはメモリ上にしかありません）。アプリがイベントの詳細項目に IP のキーを入れても削除されます。（[limit.go](internal/auth/limit.go) `ClientAddr`、[httpd.go](internal/httpd/httpd.go) `accessLog`、[record.go](internal/ingest/analytics/record.go) `StripPersonal`）
- **メールアドレス、電話番号。** キューに入れる前に、サーバーはアプリのイベント、ウェブサイトのイベント、プロフィールから `email`、`phone` という名前の項目（先頭の `$` の有無、大文字小文字を問わず）を、プロフィールからは `$name` も捨てます。そのため、これらを送ってくるアプリのバージョンがあっても保存されません。イベントの普通の `name` 項目は残します。ページ名やステップ名を記録しているためです。（[record.go](internal/ingest/analytics/record.go) `StripPersonal`）
- **広告 ID**（IDFA、GAID）、ベンダー ID、正確な位置情報、連絡先、写真。（[platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart)）
- **自動収集。** SDK が画面表示やタップなどのイベントを勝手に記録することはありません。アプリのコードが記録を指示したイベントだけを送ります。
- ウェブサイトでの **Cookie**。

## 保存期間

| データ | 保存期間 | コード |
|---|---|---|
| アプリとウェブサイトのイベント | 25 か月（月単位で削除） | [retention.go](internal/jobs/retention.go) `DefaultAnalyticsMonths` |
| クラッシュレポート | 90 日 | [retention.go](internal/jobs/retention.go) `DefaultCrashDays` |
| クラッシュレポートの添付ファイル | 90 日 | [retention.go](internal/jobs/retention.go) `DefaultAttachmentDays` |
| 各クラッシュグループに当たった端末 ID | 最初に当たってから 90 日で削除（直近 90 日以内に同じクラッシュが再発した端末は残す） | [retention_exec.go](internal/jobs/retention_exec.go) `issueUsers` |
| アプリがランダムな端末 ID に設定するプロフィール項目（例：サブスクリプションのプラン） | 25 か月変更もイベントもなければ削除 | [retention_exec.go](internal/jobs/retention_exec.go) `profiles` |
| 日次エクスポートファイル（イベントとクラッシュ概要のコピー、私たち自身のオフライン分析用） | 25 か月（イベントと同じ） | [retention.go](internal/jobs/retention.go) `PlanExportFiles` |
| 受信データのキュー | 処理後 24 時間 | [spool.go](internal/spool/spool.go) `Retention` |
| ウェブサイト訪問者のソルト | 当月と前月 | [salt.go](internal/ingest/web/salt.go) |

毎日動くジョブが、期間を過ぎたデータを自動で削除します。（[builtin.go](internal/jobs/builtin.go) `RetentionJob`）

期限なしで保存するもの：各クラッシュグループのエラーのタイトルと件数。端末 ID は含みません。

## データを見られる人

- hachi は私たち自身のサーバーで動いています。あなたのデータを第三者の分析サービスやクラッシュレポートサービスに送ることはありません。
- データを販売・共有することはありません。
- Cloudflare はあなたの端末と私たちのサーバーの間の通信を運びます。ほかのネットワーク事業者と同じく、通信中に IP アドレスを見ますが、私たちに渡すのは国コードだけです。
- チームのチャットに送るクラッシュ通知に含まれるのは、エラーのタイトル、コードの位置、件数、アプリのバージョン、OS だけで、端末 ID は含みません。（[payload.go](internal/alert/payload.go)）

## 確認のしかた

上のリンクはすべてこのリポジトリの `main` ブランチのコードを指しています。主な場所：

| 内容 | コード |
|---|---|
| ランダムな端末 ID とセッション ID | [core.dart](sdk/hachi_flutter/lib/src/core/core.dart) |
| アプリが送る端末情報 | [platform.dart](sdk/hachi_flutter/lib/src/flutter/platform.dart) |
| IP はメモリ上のハッシュにだけ使う | [limit.go](internal/auth/limit.go) |
| アクセスログに IP がない | [httpd.go](internal/httpd/httpd.go) |
| クラッシュレポートから IP、ユーザー名、メールアドレスを削除 | [scrub.go](internal/ingest/sentry/scrub.go) |
| イベントとプロフィールからメール、電話番号を捨てる | [record.go](internal/ingest/analytics/record.go) |
| ウェブサイト：Cookie なし、訪問者ハッシュ | [script.js](internal/ingest/web/script.js)、[visits.go](internal/ingest/web/visits.go)、[salt.go](internal/ingest/web/salt.go) |
| 国コードだけを保存 | [limit.go](internal/auth/limit.go) |
| 保存期間 | [retention.go](internal/jobs/retention.go)、[retention_exec.go](internal/jobs/retention_exec.go) |

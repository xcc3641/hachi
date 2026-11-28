# sdk/

| 目录 | 是什么 |
|---|---|
| `hachi_flutter/` | Flutter 分析插件（必装）：track、super props、people、identify、opt-out、离线队列。见它的 README |
| `hachi_sentry/` | 可选桥接，不依赖 `hachi_flutter`：把 App 传入的 hachi distinct id / 会话 id 带进 sentry_flutter 的事件 |

设计：`docs/flutter-sdk.md`。两个包各自版本、各自 tag：`hachi_flutter-vX.Y.Z`、`hachi_sentry-vX.Y.Z`。

测试（都不需要设备）：

```bash
cd sdk/hachi_flutter && flutter analyze && fbuild flutter test
cd sdk/hachi_sentry && flutter analyze && fbuild flutter test
```

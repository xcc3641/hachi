-- 回填 issues.platform：此前建 issue 时直接写了 Sentry 顶层 platform（Flutter Dart 层固定为 other，
-- 原生层为 cocoa / native / java），真正设备系统在 crash_events.os。
-- 按每个 issue 下非空 crash_events.os 归一化后出现次数最多者（平票取最新 ts）回填；
-- 仅更新空值或非系统兜底值，且结果未变时不写，保证幂等。

WITH normalized_events AS (
    SELECT e.issue_id,
           e.ts,
           CASE
               WHEN clean.os IN ('ios', 'iphoneos', 'iphone os', 'ipados', 'ipad os') THEN 'ios'
               WHEN clean.os IN ('android', 'android os') THEN 'android'
               WHEN clean.os IN ('macos', 'mac os', 'mac os x', 'os x', 'darwin') THEN 'macos'
               WHEN clean.os IN ('web', 'browser', 'javascript') THEN 'web'
               WHEN clean.os IN ('windows', 'win', 'win32', 'windows nt') THEN 'windows'
               WHEN clean.os IN ('linux', 'gnu/linux') THEN 'linux'
               ELSE clean.os
           END AS norm_os
    FROM crash_events e
    CROSS JOIN LATERAL (
        SELECT lower(btrim(regexp_replace(e.os, '[[:space:]]+', ' ', 'g'))) AS os
    ) clean
    WHERE e.issue_id IS NOT NULL
      AND e.os IS NOT NULL
      AND clean.os <> ''
),
ranked AS (
    SELECT issue_id,
           norm_os,
           row_number() OVER (
               PARTITION BY issue_id
               ORDER BY count(*) DESC, max(ts) DESC, norm_os ASC
           ) AS rn
    FROM normalized_events
    GROUP BY issue_id, norm_os
)
UPDATE issues i
SET platform = r.norm_os
FROM ranked r
WHERE i.id = r.issue_id
  AND r.rn = 1
  AND (
      i.platform IS NULL
      OR lower(btrim(i.platform)) IN ('', 'other', 'native', 'cocoa', 'java', 'dart')
  )
  AND i.platform IS DISTINCT FROM r.norm_os;

COMMENT ON COLUMN issues.platform IS '规范化后的平台名（优先 contexts.os.name：ios / android / macos …；无 OS 时退回小写 Sentry platform）';

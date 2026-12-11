-- 0045（b160）：界面主色（internal/brand 的 Accent）。从 0044 的库原地升级：brand 表加一列 accent，已有的那一行（有的话）是 ''，
-- 也就是"没设过"、用默认那一套颜色；没有那一行的照旧没有。不动已有的数据。
--
--   accent  '' = 没设过（界面用默认那一套）；否则是 # 加 6 位小写十六进制（brand.CheckAccent 存之前换成小写）。后端只认这两种
--           写法，预设的名字是前端的事（存的值等于某个预设的代表色时，前端套用那一套）
ALTER TABLE brand ADD COLUMN accent TEXT NOT NULL DEFAULT ''
    CHECK (accent = '' OR (length(accent) = 7 AND substr(accent, 1, 1) = '#' AND substr(accent, 2) NOT GLOB '*[^0-9a-f]*'));

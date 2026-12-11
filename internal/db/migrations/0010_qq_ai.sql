-- 0010：QQ 群机器人的模糊指令识别（internal/qqai）。从 0009 的库原地升级，只加一张表，不动已有的数据。
--
-- 管理员在通知设置里填一个 OpenAI 兼容的模型服务（服务地址、API 密钥、模型），字典认不出来的说法交给模型识别成"哪条指令
-- 加什么参数"，之后照字典指令同一条路校验权限、执行、用平台的模板回复。模型写的文字不进群。
--
-- qq_ai（单行，id 恒为 1；没有这一行 = 没配置过）
--   revision        配置的版本号：每次保存（改了东西的）加 1；保存时带着看到的版本号，对不上回 409
--   profile         模型配置的版本号：服务地址、API 密钥、模型、思考模式、输出上限的参数名和大小、超时改了才加 1（启停不加）。
--                   测试连接的结果按它对号：passed_profile = profile 才能启用
--   enabled         启用（全局一个开关；只有一个目标群）
--   base_url        规整后的基础地址（https、公网域名、443，不带查询串、片段；调用时只附加一次 /chat/completions）；'' = 还没填
--   model           模型 ID，原样（管理员填的字符串，不内置、不猜）；'' = 还没填
--   thinking        default 服务默认；deepseek_disabled 请求里加 "thinking":{"type":"disabled"}
--   token_param     输出上限用哪个参数名：max_tokens 或 max_completion_tokens（一次只传一个）
--   max_tokens      输出上限（token）
--   timeout_seconds 单次调用的超时（秒）
--   key_enc         API 密钥，secret.Box 加密（用途 qq-ai-key）：把规整后的基础地址和密钥一起封进去，解开后地址对不上就当没有
--                   密钥（防止密文被错配到别的地址）；NULL = 没设、清掉了或被 reset-encrypted 清掉了
--   test_*          最近一次测试连接：时刻、成败、结果代号（本地的固定代号，不存上游的原文）、上游的 HTTP 状态码（没有时 NULL）、
--                   耗时、当时的 revision 和 profile
--   passed_profile  最近一次测试通过时的 profile；NULL = 没通过过
--
-- 不建调用次数的表：不设每日上限；每分钟的防刷限次在指令层（内存里），同时在途的调用数、熔断、冷却、暂停在 qqai 的内存里。
CREATE TABLE qq_ai (
    id              INTEGER PRIMARY KEY CHECK (id = 1),
    revision        INTEGER NOT NULL CHECK (revision >= 1),
    profile         INTEGER NOT NULL CHECK (profile >= 1),
    enabled         INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    base_url        TEXT NOT NULL DEFAULT '',
    model           TEXT NOT NULL DEFAULT '',
    thinking        TEXT NOT NULL DEFAULT 'default' CHECK (thinking IN ('default', 'deepseek_disabled')),
    token_param     TEXT NOT NULL DEFAULT 'max_tokens' CHECK (token_param IN ('max_tokens', 'max_completion_tokens')),
    max_tokens      INTEGER NOT NULL DEFAULT 96 CHECK (max_tokens BETWEEN 64 AND 256),
    timeout_seconds INTEGER NOT NULL DEFAULT 4 CHECK (timeout_seconds BETWEEN 1 AND 8),
    key_enc         TEXT,
    test_at         INTEGER,
    test_ok         INTEGER CHECK (test_ok IN (0, 1)),
    test_code       TEXT,
    test_status     INTEGER,
    test_elapsed_ms INTEGER,
    test_revision   INTEGER,
    test_profile    INTEGER,
    passed_profile  INTEGER,
    updated_at      INTEGER NOT NULL,
    updated_by      INTEGER REFERENCES users(id) ON DELETE SET NULL,
    -- 启用必须有当前这份模型配置的一次测试通过，而且地址、模型、密钥都在。
    CHECK (enabled = 0 OR (base_url <> '' AND model <> '' AND key_enc IS NOT NULL AND passed_profile = profile))
) STRICT;

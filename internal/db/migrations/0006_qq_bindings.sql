-- 0006：QQ 群内查询的身份：群里的一个发送者（机器人给的匿名编号）是平台的哪个账号，以及绑定用的一次性码。从 0005 的库
-- 原地升级，只加表。
--
-- 官方机器人拿不到 QQ 号，只有这个机器人专属的匿名编号（群里是 member_openid）。成员登录平台生成一次性码，在群里 @机器人
-- 发"绑定 <码>"，这条消息的发送者就记到生成码的账号下（internal/qqcmd）。
--
-- qq_bindings
--   scene     场景：group 群；c2c（单聊）先留着，首版不用。单聊的 group_id 是空串
--   group_id  群的编号（group_openid）
--   openid    发送者的匿名编号。同一个"机器人 + 场景 + 群 + 匿名编号"只归一个账号；同一个账号在同一个"机器人 + 场景 + 群"
--             里只有一个匿名编号。冲突时拒绝，不覆盖
--   nickname  绑定那一刻的群内昵称，只作显示，不参与任何判断
--   编号出现在审计和解绑接口里，不复用（AUTOINCREMENT）。账号删除时连带删除；账号停用时行还在，查询时按账号此刻的状态拒绝
--
-- qq_bind_codes
--   每个账号同一时间最多一个码（主键是 user_id）：重新生成就替换掉旧的。只存带服务器密钥的摘要（digest），不存明文；
--   用过即删
CREATE TABLE qq_bindings (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    app_id     TEXT NOT NULL CHECK (app_id <> ''),
    scene      TEXT NOT NULL CHECK (scene IN ('group', 'c2c')),
    group_id   TEXT NOT NULL,
    openid     TEXT NOT NULL CHECK (openid <> ''),
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    nickname   TEXT NOT NULL DEFAULT '',
    created_at INTEGER NOT NULL,
    CHECK ((scene = 'group' AND group_id <> '') OR (scene = 'c2c' AND group_id = '')),
    UNIQUE (app_id, scene, group_id, openid),
    UNIQUE (app_id, scene, group_id, user_id)
) STRICT;
CREATE INDEX idx_qq_bindings_user ON qq_bindings(user_id);

CREATE TABLE qq_bind_codes (
    user_id    INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    digest     TEXT NOT NULL UNIQUE,
    created_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL,
    CHECK (expires_at > created_at)
) STRICT;
CREATE INDEX idx_qq_bind_codes_expiry ON qq_bind_codes(expires_at);

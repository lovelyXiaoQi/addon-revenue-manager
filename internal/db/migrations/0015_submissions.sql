-- 二期 2.1：平台内的提交与审批（internal/submissions）。从上一版的库原地升级，只加表和权限，不动已有的数据。
--
-- 两个词：审批是平台内管理员对成员提交的批准；审核是网易对作品的审核。这里只有审批。
--
-- 编号：提交（submissions）和提交的文件（submission_files）的编号会进审计、通知和详情 HTML 里的插图引用
-- （arris-file:<文件编号>），文件被替换、删除后编号不能复用，所以用 AUTOINCREMENT（约定见 0001 开头）。
-- 上传会话（upload_sessions）的主键是随机编号的摘要，不是自己发的整数编号。
--
-- submissions：一次提交（一份要传到网易的资料）。
--   kind          new 新建作品 / update 更新已有上架项（listing_id 指向它，且它属于 account_id、platform；new 没有）
--   title         作品名（列表里显示；和 form 里的 item_name 保持一致，由程序维护）
--   form          资料，JSON 文本（键见 internal/submissions 的 form.go；不认识的键原样保留）；form_schema 是它的格式版本
--   initial_form_digest  建草稿时资料的 SHA-256：update 的提交"资料有没有改过"拿它比
--   state         draft 草稿、pending 待审批、returned 已退回、approved 已批准、cancelled 已撤销；
--                 sending、sent、confirm_queue、unknown、failed 留给往网易传（2.4），这一版的程序不会进入它们
--   revision      每次改动加 1（乐观锁：改资料、提交审批、撤回、批准、退回、撤销都要带上看到的那一版）
--   content_digest  提交审批那一刻资料和全部文件 SHA-256 的摘要：批准时核对，批的就是看的那一版
--   created_by / submitted_at  提交人（建草稿的人）、最近一次提交审批的时刻
--   reviewed_by / reviewed_at / review_note  最近一次审批（批准、退回、由审批人撤销）的人、时刻、意见
--   ended_at      结束（撤销；以后的已传到网易）的时刻；files_purged_at 文件清掉的时刻（行和 SHA-256 留着）
-- 一个上架项同一时间只能有一份没结束的提交（ended_at 为空的）：部分唯一索引。
CREATE TABLE submissions (
    id                  INTEGER PRIMARY KEY AUTOINCREMENT,
    kind                TEXT NOT NULL CHECK (kind IN ('new', 'update')),
    account_id          INTEGER NOT NULL REFERENCES netease_accounts(id),
    platform            TEXT NOT NULL CHECK (platform IN ('pe', 'pc')),
    listing_id          INTEGER REFERENCES listings(id),
    title               TEXT NOT NULL DEFAULT '' CHECK (length(title) <= 60),
    form                TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(form) AND json_type(form) = 'object'),
    form_schema         INTEGER NOT NULL DEFAULT 1 CHECK (form_schema >= 1),
    initial_form_digest TEXT NOT NULL CHECK (length(initial_form_digest) = 64),
    state               TEXT NOT NULL CHECK (state IN ('draft', 'pending', 'returned', 'approved', 'cancelled',
                                                       'sending', 'sent', 'confirm_queue', 'unknown', 'failed')),
    revision            INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    content_digest      TEXT CHECK (content_digest IS NULL OR length(content_digest) = 64),
    created_by          INTEGER REFERENCES users(id) ON DELETE SET NULL,
    submitted_at        INTEGER,
    reviewed_by         INTEGER REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at         INTEGER,
    review_note         TEXT,
    created_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL,
    ended_at            INTEGER,
    files_purged_at     INTEGER,
    CHECK ((kind = 'update') = (listing_id IS NOT NULL)),
    CHECK (state NOT IN ('draft', 'pending', 'returned', 'approved') OR ended_at IS NULL),
    CHECK (state NOT IN ('cancelled', 'sent') OR ended_at IS NOT NULL),
    CHECK (state <> 'pending' OR content_digest IS NOT NULL),
    CHECK (files_purged_at IS NULL OR ended_at IS NOT NULL)
) STRICT;
CREATE UNIQUE INDEX idx_submissions_open_listing ON submissions(listing_id) WHERE listing_id IS NOT NULL AND ended_at IS NULL;
CREATE INDEX idx_submissions_state ON submissions(state);
CREATE INDEX idx_submissions_created_by ON submissions(created_by, state);
CREATE INDEX idx_submissions_ended ON submissions(ended_at) WHERE ended_at IS NOT NULL AND files_purged_at IS NULL;

-- submission_files：提交里的文件。文件放在数据目录下 uploads/<提交编号>/<文件编号>（path 是相对 uploads 的路径），
-- 文件名只用编号；name 是上传者给的原文件名，只用来显示。
--   role          package 资源包、image 宣传图（slot 是图位编号）、video 视频、video_cover 视频封面、proof 授权证明、
--                 detail_image 详情插图
--   content_type  检查时认出来的类型（不用上传者说的）；meta 是检查时读出来的东西（JSON：图片的宽高；视频的时长、编码、
--                 宽高；资源包的文件清单摘要）
--   receipt       往网易传过之后的回执原文（2.4 用，这一版不写）
--   purged_at     文件已经清掉（撤销满 14 天，或者启动时发现文件不在了）：行和 SHA-256 留着
-- 同一份提交里资源包、视频、视频封面、授权证明各最多一个，宣传图每个图位最多一个（部分唯一索引）；详情插图最多 20 个
-- （程序检查）。再传同一个位置是替换：旧的行删掉、旧文件删掉。
CREATE TABLE submission_files (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    submission_id INTEGER NOT NULL REFERENCES submissions(id),
    role          TEXT NOT NULL CHECK (role IN ('package', 'image', 'video', 'video_cover', 'proof', 'detail_image')),
    slot          INTEGER CHECK (slot IS NULL OR slot BETWEEN 0 AND 1000),
    name          TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    size          INTEGER NOT NULL CHECK (size > 0),
    sha256        TEXT NOT NULL CHECK (length(sha256) = 64),
    content_type  TEXT NOT NULL,
    meta          TEXT NOT NULL DEFAULT '{}' CHECK (json_valid(meta)),
    path          TEXT NOT NULL,
    uploaded_by   INTEGER REFERENCES users(id) ON DELETE SET NULL,
    uploaded_at   INTEGER NOT NULL,
    receipt       TEXT,
    purged_at     INTEGER,
    CHECK ((role = 'image') = (slot IS NOT NULL))
) STRICT;
CREATE INDEX idx_submission_files_submission ON submission_files(submission_id);
CREATE UNIQUE INDEX idx_submission_files_position ON submission_files(submission_id, role, COALESCE(slot, -1))
    WHERE role <> 'detail_image';

-- upload_sessions：进行中的分片上传，一个会话传一个文件。
--   id            随机编号（32 字节）的 SHA-256：原始编号只在接口里出现、不落库（同 sessions.token_hash）。临时文件就叫这个
--                 名字：uploads/tmp/<id>
--   role / slot   传到哪个位置；name 原文件名；size 声明的大小；sha256 可选的声明 SHA-256
--   received      已经收到、落了盘的字节数；hash_state 是收到这些字节之后 SHA-256 的中间状态（Go 的 MarshalBinary），
--                 进程重启后续传从它接着算；读不出来时结束那一步重算
--   expires_at    最近一次活动 + 24 小时，过了就作废，定期清理连同临时文件收走
CREATE TABLE upload_sessions (
    id            TEXT PRIMARY KEY CHECK (length(id) = 64),
    submission_id INTEGER NOT NULL REFERENCES submissions(id),
    role          TEXT NOT NULL CHECK (role IN ('package', 'image', 'video', 'video_cover', 'proof', 'detail_image')),
    slot          INTEGER CHECK (slot IS NULL OR slot BETWEEN 0 AND 1000),
    name          TEXT NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    size          INTEGER NOT NULL CHECK (size > 0),
    sha256        TEXT CHECK (sha256 IS NULL OR length(sha256) = 64),
    received      INTEGER NOT NULL DEFAULT 0 CHECK (received >= 0 AND received <= size),
    hash_state    BLOB,
    user_id       INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at    INTEGER NOT NULL,
    updated_at    INTEGER NOT NULL,
    expires_at    INTEGER NOT NULL,
    CHECK ((role = 'image') = (slot IS NOT NULL))
) STRICT, WITHOUT ROWID;
CREATE INDEX idx_upload_sessions_submission ON upload_sessions(submission_id);
CREATE INDEX idx_upload_sessions_expires ON upload_sessions(expires_at);

-- 权限：新节点 uploads.submit、uploads.view.own、uploads.view.all、uploads.review、works.operate（internal/perm）。
-- 管理员角色是 *，自动全有。默认的「成员」角色加上准备、提交和看自己的提交；别的角色（含管理员自己建的）不动，
-- 由管理员在后台按需加。
INSERT OR IGNORE INTO role_permissions (role_id, node)
SELECT r.id, n.column1 FROM roles r, (VALUES ('uploads.submit'), ('uploads.view.own')) n WHERE r.name = 'member';

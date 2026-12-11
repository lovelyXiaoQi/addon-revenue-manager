-- 0025：二期 2.4 把已批准的提交发往网易（internal/submissions 的 send*.go）。从上一版的库原地升级：只加两张表，不动已有的
-- 数据。submissions.state 的取值 0015 就留好了（sending、sent、confirm_queue、unknown、failed），不用改。
--
-- submission_sends：一份提交的发送任务（一份提交一行，再发一次沿用这一行；结束后留着给人看）。
--   phase         state 是 sending 时的阶段：uploading 传文件中、awaiting_commit 待确认（文件传完，等人确认再写作品）、
--                 committing 已确认、正在读最新详情 / 作品列表准备写、writing 写作品的请求已经（或正要）发出；别的 state 时为空。
--                 进程在 writing 时退出：重启后按结果不明（不知道网易收到没有）。
--   pause_before_commit  传完文件后停在 awaiting_commit（1），还是直接写作品（0）
--   writes        往网易发过几次写作品的请求（结果不明、排队确认之后再发都算）
--   check_apply   最近一次写带 is_check_apply: true（排队确认之后）
--   base_detail   更新：拼正文用的最新详情原文（传完文件时读一次给预览用；写之前再读一次换成那一份）
--   names_before  新建：写之前作品列表里同名作品的编号（JSON 数组），核对"结果不明"时排除它们
--   request       最近一次发出的写作品正文（原文；回执就在里面，只给有 works.operate 的人看）
--   sent_keys     更新：这一次改了的键和发出的值（JSON 对象），核对时和网易的最新详情逐项比
--   base_version  更新：写之前最新详情里的 item_version（成功更新一次网易会加 0.1，核对时看它）
--   result        最近一次写的结果：ok、rejected（网易明确拒绝）、no_login（没处理）、unknown（不知道生效没有）、
--                 queued（要排队确认，什么都没生效）、not_sent（没发出去）、failed（传文件、读详情这些准备步骤失败）
--   http_status、netease_status、netease_msg、netease_errors、reply  网易回复的原样（status、msg、errors 原文，回复截到 64 KiB）
--   reason、error_code  平台的说明、代号
--   queue_length  排队确认时网易给的排队长度
--   item_id、listing_id、item_status、item_version  成功之后：作品编号（新建拿到就先落库）、挂上的上架项、网易上的状态和版本
--   check_result、checked_at  结果不明时"核对"的结果（JSON）和时刻
--   finished_at   成功（或核对后算成功）的时刻
CREATE TABLE submission_sends (
    submission_id       INTEGER PRIMARY KEY REFERENCES submissions(id) ON DELETE CASCADE,
    phase               TEXT CHECK (phase IS NULL OR phase IN ('uploading', 'awaiting_commit', 'committing', 'writing')),
    pause_before_commit INTEGER NOT NULL DEFAULT 1 CHECK (pause_before_commit IN (0, 1)),
    started_by          INTEGER REFERENCES users(id) ON DELETE SET NULL,
    started_at          INTEGER NOT NULL,
    updated_at          INTEGER NOT NULL,
    writes              INTEGER NOT NULL DEFAULT 0 CHECK (writes >= 0),
    check_apply         INTEGER NOT NULL DEFAULT 0 CHECK (check_apply IN (0, 1)),
    base_detail         TEXT CHECK (base_detail IS NULL OR json_valid(base_detail)),
    names_before        TEXT CHECK (names_before IS NULL OR json_valid(names_before)),
    request             TEXT,
    sent_keys           TEXT CHECK (sent_keys IS NULL OR json_valid(sent_keys)),
    base_version        TEXT,
    result              TEXT CHECK (result IS NULL OR result IN ('ok', 'rejected', 'no_login', 'unknown', 'queued', 'not_sent', 'failed')),
    http_status         INTEGER,
    netease_status      TEXT,
    netease_msg         TEXT,
    netease_errors      TEXT,
    reply               TEXT CHECK (reply IS NULL OR length(reply) <= 65536),
    reason              TEXT,
    error_code          TEXT,
    queue_length        INTEGER,
    item_id             TEXT CHECK (item_id IS NULL OR (length(item_id) = 19 AND item_id NOT GLOB '*[^0-9]*')),
    listing_id          INTEGER REFERENCES listings(id) ON DELETE SET NULL,
    item_status         TEXT,
    item_version        TEXT,
    check_result        TEXT CHECK (check_result IS NULL OR json_valid(check_result)),
    checked_at          INTEGER,
    finished_at         INTEGER
) STRICT;

-- submission_receipts：文件传到网易文件服务器的回执（一个文件一行，同一个文件再传换成新的）。
--   sha256        传的时候文件的 SHA-256：文件换了（提交退回草稿后换了文件）就不再算传过
--   file_type、secure  要凭证时的 file_type、secure
--   body          回执正文原文（逐字，不解析再写出来：网易按原文验签）；sign 是响应头 x-ntes-signature
--   url、fsize    回执正文里的 url、fsize（详情插图的地址、视频的 size 用）
-- 回执有没有有效期不知道：先按不过期处理（写作品时被拒再重传）。
CREATE TABLE submission_receipts (
    file_id       INTEGER PRIMARY KEY REFERENCES submission_files(id) ON DELETE CASCADE,
    submission_id INTEGER NOT NULL REFERENCES submissions(id) ON DELETE CASCADE,
    sha256        TEXT NOT NULL CHECK (length(sha256) = 64),
    file_type     TEXT NOT NULL CHECK (length(file_type) BETWEEN 1 AND 32),
    secure        INTEGER NOT NULL CHECK (secure IN (0, 1)),
    body          TEXT NOT NULL CHECK (length(body) BETWEEN 2 AND 65536),
    sign          TEXT NOT NULL CHECK (length(sign) BETWEEN 1 AND 256),
    url           TEXT,
    fsize         INTEGER,
    uploaded_at   INTEGER NOT NULL
) STRICT;
CREATE INDEX idx_submission_receipts_submission ON submission_receipts(submission_id);

-- 二期：资料表单接上网易的配置；更新类的提交存一份网易上的现状（快照）。从上一版的库原地升级：表单配置加两列，加一张表。
--
-- netease_form_configs 多存两样公开配置（和 mc_consts 同一次后台读取读齐，见 internal/formconfig）：
--   price_raw   定价设置 setting/common/?name=item_price_setting 的 data 原文（里面的 setting.item_price_rank 是一段 JSON
--               字符串：定价档位，作品的 price_rank 是它的下标）
--   tags_raw    默认标签表 item-tag/ 的 data 原文（tag_list）
-- 两样要么都有、要么都没有；有的时候 raw（mc_consts）也有。sha256 从这一版起是三样合在一起的摘要（只拿来认缓存、认"内容
-- 变没变"，不从内容重算），上一版存的那一行在两列补齐之前照旧能给图位。上一版升上来的行这两列是空的：定时任务看到就当作
-- 到期，下一轮读齐。
ALTER TABLE netease_form_configs ADD COLUMN price_raw TEXT
    CHECK (price_raw IS NULL OR (json_valid(price_raw) AND json_type(price_raw) = 'object' AND raw IS NOT NULL));
ALTER TABLE netease_form_configs ADD COLUMN tags_raw TEXT
    CHECK (tags_raw IS NULL OR (json_valid(tags_raw) AND json_type(tags_raw) = 'object' AND price_raw IS NOT NULL));

-- submission_bases：更新类的提交（kind = update）在网易上的现状，建草稿之后由后台去读（internal/submissions 的 base.go：
-- GET items/categories/{段}/{作品ID}），提交人可以要求重读。只用来预填资料和给审批的人对照；往网易传（2.4）时会重新读最新的、
-- 在它上面合并，不用这一份。一份提交一行（提交不删，不用级联）。
--   status       pending 要读（还没读过、要求了重读）/ ready 最近一次读成功 / failed 最近一次读失败（error、error_at 是原因、时刻）
--   seed         建草稿时的资料（JSON 文本）：预填时"用户还没动过的键"拿它比；上一版升上来的提交没有，不预填
--   raw          最近一次读成功的详情 data 原文（≤ 1 MiB）；form 是从里面取出、规整过的资料（预填、对照用，info 过滤过）；
--                extra 是对照用的别的几样（图位、视频、资源包、网易的版本号和状态）；fetched_at 是那一次的时刻
--   info_images  现状正文里出现过的网易图片地址（JSON 数组，白名单主机上的）：资料的 info 里只认这些外部地址
--   requested_at 最近一次要求读的时刻（建草稿、重读）：重读限频
--   prefilled_at 预填做过的时刻（第一次读到时做一次；那时提交已经不能改了也记上，不再做）
CREATE TABLE submission_bases (
    submission_id INTEGER PRIMARY KEY REFERENCES submissions(id),
    status        TEXT NOT NULL CHECK (status IN ('pending', 'ready', 'failed')),
    seed          TEXT CHECK (seed IS NULL OR (json_valid(seed) AND json_type(seed) = 'object')),
    raw           TEXT CHECK (raw IS NULL OR (json_valid(raw) AND json_type(raw) = 'object')),
    form          TEXT CHECK (form IS NULL OR (json_valid(form) AND json_type(form) = 'object')),
    extra         TEXT CHECK (extra IS NULL OR (json_valid(extra) AND json_type(extra) = 'object')),
    info_images   TEXT NOT NULL DEFAULT '[]' CHECK (json_valid(info_images) AND json_type(info_images) = 'array'),
    fetched_at    INTEGER,
    requested_at  INTEGER NOT NULL,
    error         TEXT,
    error_at      INTEGER,
    prefilled_at  INTEGER,
    CHECK ((raw IS NULL) = (fetched_at IS NULL) AND (raw IS NULL) = (form IS NULL) AND (raw IS NULL) = (extra IS NULL)),
    CHECK (status <> 'ready' OR raw IS NOT NULL),
    CHECK ((status = 'failed') = (error IS NOT NULL)),
    CHECK ((error IS NULL) = (error_at IS NULL))
) STRICT;
CREATE INDEX idx_submission_bases_pending ON submission_bases(requested_at) WHERE status = 'pending';

-- 上一版建的、还没结束的更新类提交：补一行"要读"，升级后后台读到了给审批的人对照（没有 seed，不预填）。
INSERT INTO submission_bases (submission_id, status, requested_at)
SELECT id, 'pending', CAST(strftime('%s', 'now') AS INTEGER) FROM submissions
 WHERE kind = 'update' AND state IN ('draft', 'returned', 'pending');

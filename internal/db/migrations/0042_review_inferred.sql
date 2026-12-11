-- b115（r20 R1：同一轮的意见会被盖掉）。
--
-- review_rounds.inferred：这一轮的标识是推断的（1）。同一轮里的意见只会从空变成有：平台记的这一轮已经有了意见，又读到一条不同的
-- （意见或打包错误码不同）、op_time 更晚的反馈，就是网易上又提审了一轮、平台记的 apply_review_time 还没刷新（通知那条路用的是库里
-- 记的）——另开一行，apply_review_time 写这条反馈的 op_time 原文、inferred 记 1，上一轮的意见不动。之后按这一轮真正的提审时刻读到同一
-- 条反馈（op_time 原文相同、不早于那个提审时刻）时，这一行换成真正的提审时刻、inferred 记 0。
ALTER TABLE review_rounds ADD COLUMN inferred INTEGER NOT NULL DEFAULT 0 CHECK (inferred IN (0, 1));

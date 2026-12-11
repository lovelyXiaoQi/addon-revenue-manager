// Package netease 是网易我的世界开发者平台（mcdev.webapp.163.com）的客户端。
//
// 用的是网页版的非官方协议：照参考实现（MCDevManager、mcdev_income，见 NOTICE）和真机核实
// 整理而来，有分歧时跟线上验证过的写法。只做登录、查账号、作品列表、订单流水，以及只读地
// 取站内消息列表、作品审核反馈、首页新闻；不做上传、建/改作品、提审，不打开站内消息（打开会被网易标成已读），
// 也不碰已经取消的广告收益。
//
// # 登录
//
// 邮箱密码登录走网易通行证（dl.reg.163.com）的 mail 流程，见 LoginFlow：每个请求的参数用 SM4 加密，
// 密码用 RSA 加密，提交前要解一道工作量证明题（VDF，按 minTime 等够时间）。网易起疑时会要求易盾验证码，
// 验证码必须由人在浏览器里完成：CaptchaFrame 生成放在沙箱 iframe 里的验证码页，用户过了之后把
// validate 交给同一个 LoginFlow 的 Answer。也可以由管理员直接粘贴浏览器里的 Cookie（SessionFromCookieHeader）。
//
//	flow := client.NewLogin(email, password, savedSession) // savedSession 可为 nil：只用其中的设备 Cookie
//	sess, err := flow.Start(ctx)
//	var captcha *netease.CaptchaRequiredError
//	if errors.As(err, &captcha) {
//		// 保留 flow，让用户用 captcha.Kind、captcha.CaptchaID 打开 CaptchaFrame，拿到 validate 后：
//		sess, err = flow.Answer(ctx, validate)
//	}
//
// # 会话
//
// Session 是一个账号的 Cookie 罐：Client 本身不保存账号状态，每次调用都传入 Session，Client 按浏览器的规则
// 带出和收回 Cookie（Cookie 一律按网易的真实主机名匹配）。接口可能轮换 Cookie：Changed 为真时应把会话
// （MarshalJSON 的结果，加密后）重新存一次。会话失效时接口返回 ErrNotLoggedIn。
//
// # 业务接口
//
// UserInfo 检查会话、取账号信息；ListItems 列出作品；ItemOrders 取订单，AggregateDaily 按北京日期汇总
// 付费钻石流水。作品 ID 是 19 位数字，全程按字符串处理，不经过 float64；订单的 point 严格按整数解析，
// 格式不对整批报错，免得流水被悄悄少算。
//
// 作品的审核结果体现在作品列表的 status 上（取值和中文说法见 ItemStatus* 和 ItemStatusLabel），不通过的原因用
// ReviewFeedback 取。站内消息用 ListMail、MailUnreadCount 取（只有列表，没有正文）；首页新闻用 DeveloperNews。
// 这几个接口的回复格式只有参考实现和一次抓包作依据，还没对真实服务核对过（探测工具会核对）。
//
// # 安全
//
// 本包不打日志。错误信息里不出现密码、Cookie、登录票据和验证码答案；Session、LoginFlow 打印和写日志时
// 只显示概况。网络错误去掉了 *url.Error 的外壳（它的文字带着完整 URL，nextUrl 里有一次性票据）。
//
// 这是非官方接口，账号有被风控的可能：调用方应让同一账号的请求串行、有间隔，失败后退避，自动重登失败后至少等 30 分钟。
package netease

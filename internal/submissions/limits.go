package submissions

import (
	"time"

	"arris/internal/submissions/filecheck"
)

// 上限都集中在这里。文件大小的几项是网易客户端的规则加上负责人定的资源包上限；"声明的大小"不可信，
// 建会话时按声明的挡一次，收的时候按实际收到的字节再挡（见 upload.go）。
const (
	MaxPackageBytes = filecheck.MaxPackageBytes // 资源包（数值和下面几项都在 filecheck：命令行客户端用同一份）
	MaxVideoBytes   = filecheck.MaxVideoBytes   // 视频
	MaxImageBytes   = filecheck.MaxImageBytes   // 宣传图、视频封面、授权证明、详情插图，每个

	MaxSubmissionBytes int64 = 300 << 20 // 一份提交的全部文件合计
	MaxStorageBytes    int64 = 8 << 30   // 全站暂存合计（虚拟机盘 32 GB）：正式文件加进行中的上传会话声明的大小

	MaxDetailImages = 20 // 一份提交最多几个详情插图

	// 分片：一片最多 4 MiB，建议 2 MiB。服务的读超时是 30 秒、中转出口约 350 KB/s：2 MiB 约 6 秒，4 MiB 约 12 秒。
	ChunkSize    int64 = 2 << 20
	MaxChunkSize int64 = 4 << 20

	// SessionIdle：上传会话多久没有进度就作废（建会话、每收到一片都把过期时刻续到"现在 + SessionIdle"，之后由定期清理连同
	// 临时文件收走）。联调：刷新页面会丢下没删的会话，它按声明的大小占着每人的额度，原来最长 24 小时，改成一小时。
	SessionIdle = time.Hour
	// SessionMaxAge：一个上传会话最长活多久（从建会话算起，续期不超过它）。
	SessionMaxAge = 24 * time.Hour
	// PurgeAfter：撤销（以后还有已传到网易）满这么久，清掉文件，留着行和 SHA-256。
	PurgeAfter = 14 * 24 * time.Hour
)

// 资料（form）的上限。
const (
	MaxFormBytes          = 256 << 10 // 整份资料（存进库的 JSON 文本）
	MaxTitleRunes         = 60        // 作品名（网易的上限还不知道，先这样）
	MaxInfoRunes          = 20000     // 详情 HTML（过滤之后）
	MaxUpdateSummaryRunes = 200       // 更新纪要（网易客户端的规则：≤ 200 字、不能有空白字符）
	MaxReviewNoteRunes    = 500       // 提审时给网易的审核备注（2.5 用）
	MaxNoteRunes          = 1000      // 审批意见（批准、退回、撤销时写的）
	MaxFileNameRunes      = 200       // 上传者给的文件名（只用来显示）
)

// 文件进门检查的上限（见 inspect.go、mp4.go）。
const (
	MaxImageSide     = filecheck.MaxImageSide    // 图片的宽、高
	VideoCoverWidth  = filecheck.VideoCoverWidth // 视频封面的尺寸（网易客户端写死的）
	VideoCoverHeight = filecheck.VideoCoverHeight
	MaxVideoSeconds  = filecheck.MaxVideoSeconds // 视频最长（网易：≤ 90 秒）

	MaxZipEntries      = filecheck.MaxZipEntries    // 资源包里最多几个条目
	MaxZipUnpacked     = filecheck.MaxZipUnpacked   // 资源包目录里声明的解压后总大小（防压缩炸弹）
	ZipListedEntries   = filecheck.ZipListedEntries // meta 里列出前多少个路径（按路径排）
	MaxManifests       = filecheck.MaxManifests     // 最多读几个 manifest.json
	MaxManifestBytes   = filecheck.MaxManifestBytes // 每个 manifest.json 最多读多少
	MaxZipPathRunes    = filecheck.MaxZipPathRunes  // 条目路径的长度（再长的按不合格）
	maxSlotNumber      = 99999                      // 图位编号的范围 0–99999（库里的 CHECK 同；真机的轮播图是 1001–1005）
	maxDetailNesting   = 64                         // 详情 HTML 里允许的元素嵌套层数，再深的去掉标签、只留文字
	maxRecoverPerStart = 100000                     // 启动收拾时一次最多看多少个目录项（防止数据目录里被塞了别的东西时卡住）
)

// 资源包的目录和文件 meta 的上限（评审 H1、M1）。
const (
	// MaxZipDirectory：资源包的目录（中央目录）最大多少。每个条目在目录里是 46 字节的固定头加路径、扩展字段、注释：两万个
	// 条目、平均路径约 150 字节、扩展字段十几字节，约 4 MB。archive/zip 读目录时内存约是目录大小的四五倍，这个上限下
	// 不到 20 MiB；交给它之前还自己数过一遍（zipdir.go）。
	MaxZipDirectory = filecheck.MaxZipDirectory
	// meta 的上限（见 meta.go）：整段 JSON 不超过 MaxMetaBytes；资源包列出的每个路径、manifest 的路径截到 MaxMetaPathRunes
	// 个字，manifest 的名字、模块类型、模块个数也截断。
	MaxMetaBytes         = filecheck.MaxMetaBytes
	MaxMetaPathRunes     = filecheck.MaxMetaPathRunes
	maxManifestNameRunes = filecheck.MaxManifestNameRunes
	maxManifestModules   = filecheck.MaxManifestModules
	// maxManifestCompressed：manifest.json 压缩后大于这个的不读，读的时候读进去的压缩数据也不超过它（复查 N4：很长的
	// "空 deflate 块"不出一个字节、解起来却要几秒）。真的 manifest 只有几 KB。
	maxManifestCompressed = filecheck.MaxManifestCompressed
)

// personalStatesSQL 是算进按人上限的状态（复查 N1）：提交人自己还能动的——草稿、已退回、待审批（他能撤回）。已批准的
// （以及以后 2.4 的那些状态）不算个人的，照旧算全站的 MaxStorageBytes；撤销的文件由提交人撤销自己的时当场清掉（见
// Cancel），审批人撤销的留 PurgeAfter。
const personalStatesSQL = `('draft', 'returned', 'pending')`

// 按人、按并发的上限（评审 M2、L3、L4、H1；复查 N1–N3）。有 uploads.review 的人也一样，不豁免。
const (
	// 每人草稿、已退回、待审批的提交合计最多几份（personalStatesSQL；已批准的不算）。
	MaxOpenSubmissionsPerUser = 10
	// 每人进行中的上传会话最多几个（过期的在建新会话时先清掉，不算）。
	MaxUploadSessionsPerUser = 8
	// 每人的字节合计：他草稿、已退回、待审批的提交里还在盘上的文件，加上他进行中的会话声明的大小（过期还没清掉的按已收到的
	// 算）。已批准的提交里的文件不算个人的，算全站的。
	MaxBytesPerUser int64 = 1 << 30
	// 列表一页最多几份（评审 M1：一页的回答要有上限；默认也是这么多）。
	MaxListLimit = 50
	// 一份提交最多几张宣传图（不同图位各一张；图位配置没读到时编号不受限，靠它挡住一份提交塞成千上万张小图）。
	MaxImagesPerSubmission = 30

	// SessionPruneEvery：过期的上传会话多久收一次（定期清理里这一项按它跑，别的照旧每天）。
	SessionPruneEvery = time.Hour

	// 结束上传时的进门检查全站同时最多几个，多的排队（几个大包同时检查，内存会叠起来）。
	MaxConcurrentInspections = 2
	// 取大文件（资源包、视频：BigDownload）每人同时最多几个（多的 429 download_busy）。图片不占名额（复查 N2：审批页一次
	// 要显示几十张图），只靠写期限按最低速率续兜底。
	MaxDownloadsPerUser = 4

	// 传一片的读期限：每收到 ChunkIdleBytes 就把读期限续到"现在 + ChunkIdle"，即最低 32 KiB/s（复查 N3：原来是 6.4 KB/s，
	// 一片 4 MiB 能占着名额十一分钟）；10 秒里没收满一块就断（400 upload_interrupted，名额马上放掉）。两片同时传、每片约
	// 175 KB/s 的慢线路 10 秒能收 1.7 MB，是下限的五倍多，不会被误杀；一片 4 MiB 按下限最多占约 2 分钟。
	ChunkIdle      = 10 * time.Second
	ChunkIdleBytes = 320 << 10
	// 传一片的名额连续占用的上限（复查 N3）：一个人连续占着名额（放回之后 chunkHoldGap 内又占上也算连续）满 MaxChunkHold，
	// 而这时有别人在等名额，就 ChunkHoldCooldown 内不再给他（429 upload_busy，retry_after 是剩下的时间）。没人在等时不限：
	// 一个人传大文件、通道本来空着，停下来只是让它空着。规则见 Gate.Acquire。
	MaxChunkHold      = 10 * time.Minute
	ChunkHoldCooldown = time.Minute
	// 取文件的写期限：每写出 DownloadIdleBytes 续到"现在 + DownloadIdle"，即低于 16 KiB/s 持续 30 秒就断。
	DownloadIdle      = 30 * time.Second
	DownloadIdleBytes = 480 << 10 // 16 KiB × 30
)

// BigDownload：取这种用途的文件要不要占下载名额（每人 MaxDownloadsPerUser 个）。资源包、视频要；图片类（宣传图、视频
// 封面、授权证明、详情插图，每个 ≤ 10 MB）不要（复查 N2）。
func BigDownload(role string) bool { return role == RolePackage || role == RoleVideo }

// FileLimit 是一种用途的文件大小上限；不认识的用途返回 0。
func FileLimit(role string) int64 { return filecheck.FileLimit(role) }

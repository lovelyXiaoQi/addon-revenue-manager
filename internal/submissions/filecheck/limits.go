// Package filecheck 是文件进门的检查：扩展名和文件头、大小上限、图片的格式与宽高、视频（MP4、H.264、时长、16:9）、资源包
// （zip 的目录、条目、解压后的大小、路径、manifest 摘要）、宣传图对图位。不依赖数据库和平台的其他部分：平台收文件时用它
// （internal/submissions），命令行客户端在本地预查也用它，两边是同一份代码。上限的数值也在这里（internal/submissions 照引）。
package filecheck

import (
	"fmt"
	"net/http"

	"arris/internal/apperr"
)

// 文件的用途。
const (
	RolePackage     = "package"      // 资源包
	RoleImage       = "image"        // 宣传图（带图位编号）
	RoleVideo       = "video"        // 视频
	RoleVideoCover  = "video_cover"  // 视频封面
	RoleProof       = "proof"        // 授权证明
	RoleDetailImage = "detail_image" // 详情插图
	RolePCImage     = "pc_image"     // 电脑版宣传图（同步生成电脑版时；带图位编号，图位表是 channel.comp）
)

// 文件大小的上限：网易客户端的规则加上负责人定的资源包上限。
const (
	MaxPackageBytes int64 = 200 << 20 // 资源包（〔待负责人定〕的默认值，负责人说一般 10 MB）
	MaxVideoBytes   int64 = 50 << 20  // 视频（网易：≤ 50 MB）
	MaxImageBytes   int64 = 10 << 20  // 宣传图、视频封面、授权证明、详情插图，每个（网易：≤ 10 MB）
)

// 文件进门检查的上限（见 check.go、mp4.go）。
const (
	MaxImageSide     = 8192 // 图片的宽、高
	VideoCoverWidth  = 992  // 视频封面的尺寸（网易客户端写死的）
	VideoCoverHeight = 558
	MaxVideoSeconds  = 90 // 视频最长（网易：≤ 90 秒）

	MaxZipEntries    = 20000    // 资源包里最多几个条目
	MaxZipUnpacked   = 2 << 30  // 资源包目录里声明的解压后总大小（防压缩炸弹）
	ZipListedEntries = 100      // meta 里列出前多少个路径（按路径排）
	MaxManifests     = 8        // 最多读几个 manifest.json
	MaxManifestBytes = 64 << 10 // 每个 manifest.json 最多读多少
	MaxZipPathRunes  = 1024     // 条目路径的长度（再长的按不合格）
)

// 资源包的目录和文件 meta 的上限（评审 H1、M1）。
const (
	// MaxZipDirectory：资源包的目录（中央目录）最大多少。每个条目在目录里是 46 字节的固定头加路径、扩展字段、注释：两万个
	// 条目、平均路径约 150 字节、扩展字段十几字节，约 4 MB。archive/zip 读目录时内存约是目录大小的四五倍，这个上限下
	// 不到 20 MiB；交给它之前还自己数过一遍（zipdir.go）。
	MaxZipDirectory = 4 << 20
	// meta 的上限（见 internal/submissions 的 meta.go）：整段 JSON 不超过 MaxMetaBytes；资源包列出的每个路径、manifest 的
	// 路径截到 MaxMetaPathRunes 个字，manifest 的名字、模块类型、模块个数也截断。
	MaxMetaBytes         = 64 << 10
	MaxMetaPathRunes     = 256
	MaxManifestNameRunes = 100
	MaxManifestModules   = 8
	// MaxManifestCompressed：manifest.json 压缩后大于这个的不读，读的时候读进去的压缩数据也不超过它（复查 N4：很长的
	// "空 deflate 块"不出一个字节、解起来却要几秒）。真的 manifest 只有几 KB。
	MaxManifestCompressed = 1 << 20
)

// FileLimit 是一种用途的文件大小上限；不认识的用途返回 0。
func FileLimit(role string) int64 {
	switch role {
	case RolePackage:
		return MaxPackageBytes
	case RoleVideo:
		return MaxVideoBytes
	case RoleImage, RoleVideoCover, RoleProof, RoleDetailImage, RolePCImage:
		return MaxImageBytes
	}
	return 0
}

// RoleLabel 是用途的中文说法（错误信息用）。
func RoleLabel(role string) string {
	switch role {
	case RolePackage:
		return "资源包"
	case RoleImage:
		return "宣传图"
	case RoleVideo:
		return "视频"
	case RoleVideoCover:
		return "视频封面"
	case RoleProof:
		return "授权证明"
	case RoleDetailImage:
		return "详情插图"
	case RolePCImage:
		return "电脑版宣传图"
	}
	return role
}

// rejected 是进门检查不合格：422 file_rejected，说明给人看。
func rejected(format string, args ...any) error {
	return apperr.New(http.StatusUnprocessableEntity, "file_rejected", fmt.Sprintf(format, args...))
}

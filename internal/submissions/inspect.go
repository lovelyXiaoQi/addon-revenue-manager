package submissions

import (
	"context"
	"io"

	"arris/internal/submissions/filecheck"
)

// 文件进门时的检查在 filecheck（不依赖 Store、数据库，命令行客户端在本地预查用同一份代码）；这里只是按此刻的图位配置
// 给出宣传图要对的图位，再交给它。下面的别名让包里原来的写法照旧。

type (
	inspected    = filecheck.Result
	imageMeta    = filecheck.ImageMeta
	zipMeta      = filecheck.ZipMeta
	zipFile      = filecheck.ZipFile
	manifestInfo = filecheck.ManifestInfo
)

var (
	parseMP4    = filecheck.ParseMP4
	checkVideo  = filecheck.CheckVideo
	aspect16x9  = filecheck.Aspect16x9
	badZipPath  = filecheck.BadZipPath
	inspectZip  = filecheck.InspectZip
	limitRunes  = filecheck.LimitRunes
	sizeText    = filecheck.SizeText
	extension   = filecheck.Extension
	allowedExts = filecheck.AllowedExts
	extAllowed  = filecheck.ExtAllowed
	pngMagic    = filecheck.PNGMagic()
)

const (
	mp4MaxBoxes    = filecheck.MP4MaxBoxes
	mp4MaxRead     = filecheck.MP4MaxRead
	zip64EndLen    = filecheck.Zip64EndLen
	zip64EndSig    = filecheck.Zip64EndSig
	zip64LocLen    = filecheck.Zip64LocLen
	zip64LocSig    = filecheck.Zip64LocSig
	zipDirEntryLen = filecheck.ZipDirEntryLen
	zipDirEntrySig = filecheck.ZipDirEntrySig
	zipEndLen      = filecheck.ZipEndLen
	zipEndSig      = filecheck.ZipEndSig
)

// inspect 检查一个还在临时位置的文件。sub 是它要进的那份提交（图位尺寸按它的账号、平台查）。
func (s *Store) inspect(ctx context.Context, sub *Submission, role string, slot *int, name string, r io.ReaderAt, size int64) (inspected, error) {
	return filecheck.Inspect(role, name, r, size, func() (filecheck.SlotCheck, error) {
		if role == RolePCImage { // 电脑版宣传图按电脑版的图位表（channel.comp）查
			return s.pcSlotCheck(ctx, sub, *slot)
		}
		sl, known, found, available, err := s.findSlot(ctx, sub.AccountID, sub.Platform, *slot)
		if err != nil {
			return filecheck.SlotCheck{}, err
		}
		return filecheck.SlotCheck{Known: known, Found: found, Width: sl.Width, Height: sl.Height, Label: slotLabel(sl),
			Missing: noSlotText(sub.Platform, *slot, available)}, nil
	})
}

package filecheck

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
)

// 资源包的目录在交给 archive/zip 之前先自己核一遍（评审 H1）。
//
// archive/zip 的 NewReader 不受目录结束记录里写的条目数、目录大小约束：它从目录的起点一直往下读，读到第一个"不是目录项"
// 的地方为止，最后只核对条目数的低 16 位，读到的每个条目都留在内存里（约是目录大小的四五倍）。所以只看目录结束记录里的
// 两个数挡不住"条目数低 16 位凑对、实际有上百万个"的包。这里：
//
//  1. 照 archive/zip 的规则找目录结束记录（先在最后 1 KiB、再在最后 65 KiB 里从后往前找，注释长度要放得下；zip64 的定位
//     记录、"盘号 0、共 1 个盘"的要求也一样），两边看到的是同一个目录；
//  2. 要求"目录的起点 + 目录大小 == 目录结束记录（zip64 时是 zip64 目录结束记录）的位置"：目录后面紧接着就是结束记录，
//     archive/zip 读完声明的这么多字节就碰到结束记录的签名、停下。前面带别的数据的（自解压包）一律不收；
//  3. 目录大小不超过 MaxZipDirectory；
//  4. 顺着目录自己数一遍条目（只读每个条目的 46 字节固定头，名字、扩展字段、注释跳过去；数到 MaxZipEntries+1 就停），
//     数出来的和目录结束记录里写的要一样，目录要正好由这些条目填满。
//
// 都过了，archive/zip 读到的就正好是数过的这些条目。读的字节不超过目录大小加两个结束记录，内存只有一个 64 KiB 的缓冲。

const (
	ZipEndLen      = 22 // 目录结束记录的固定部分
	Zip64LocLen    = 20 // zip64 定位记录
	Zip64EndLen    = 56 // zip64 目录结束记录的固定部分
	ZipDirEntryLen = 46 // 目录里每个条目的固定头

	ZipEndSig      = 0x06054b50
	Zip64LocSig    = 0x07064b50
	Zip64EndSig    = 0x06064b50
	ZipDirEntrySig = 0x02014b50
)

// zipLayout 是目录结束记录说的目录。
type zipLayout struct {
	end     int64  // 目录结束记录的位置；zip64 时是 zip64 目录结束记录的位置
	offset  uint64 // 目录的起点
	size    uint64 // 目录的大小
	records uint64 // 条目数
}

var errZipFormat = errors.New("zip")

// findZipEnd 照 archive/zip（readDirectoryEnd、findSignatureInBlock、findDirectory64End、readDirectory64End）的规则找目录
// 结束记录、读出目录在哪。
func findZipEnd(r io.ReaderAt, size int64) (*zipLayout, error) {
	var buf []byte
	var endOff int64 = -1
	for i, n := range []int64{1024, 65 * 1024} {
		n = min(n, size)
		buf = make([]byte, n)
		if got, _ := r.ReadAt(buf, size-n); int64(got) != n {
			return nil, errZipFormat
		}
		if p := zipEndInBlock(buf); p >= 0 {
			buf = buf[p:]
			endOff = size - n + int64(p)
			break
		}
		if i == 1 || n == size {
			return nil, errZipFormat
		}
	}
	if endOff < 0 || len(buf) < ZipEndLen {
		return nil, errZipFormat
	}
	l := &zipLayout{
		end:     endOff,
		records: uint64(binary.LittleEndian.Uint16(buf[10:12])),
		size:    uint64(binary.LittleEndian.Uint32(buf[12:16])),
		offset:  uint64(binary.LittleEndian.Uint32(buf[16:20])),
	}
	if l.records == 0xffff || l.size == 0xffffffff || l.offset == 0xffffffff {
		p, err := findZip64End(r, endOff)
		if err != nil {
			return nil, err
		}
		if p >= 0 {
			if p > size-Zip64EndLen {
				return nil, errZipFormat
			}
			z := make([]byte, Zip64EndLen)
			if got, _ := r.ReadAt(z, p); got != Zip64EndLen || binary.LittleEndian.Uint32(z[0:4]) != Zip64EndSig {
				return nil, errZipFormat
			}
			l.end = p
			l.records = binary.LittleEndian.Uint64(z[32:40])
			l.size = binary.LittleEndian.Uint64(z[40:48])
			l.offset = binary.LittleEndian.Uint64(z[48:56])
		}
	}
	return l, nil
}

// zipEndInBlock 同 archive/zip 的 findSignatureInBlock：从后往前找，找到的第一个签名的注释放不下时整块算没找到。
func zipEndInBlock(b []byte) int {
	for i := len(b) - ZipEndLen; i >= 0; i-- {
		if binary.LittleEndian.Uint32(b[i:i+4]) == ZipEndSig {
			n := int(b[i+ZipEndLen-2]) | int(b[i+ZipEndLen-1])<<8
			if n+ZipEndLen+i > len(b) {
				return -1
			}
			return i
		}
	}
	return -1
}

// findZip64End 同 archive/zip 的 findDirectory64End：结束记录前面 20 字节是不是 zip64 定位记录（盘号 0、共 1 个盘），
// 是的话返回它指向的 zip64 目录结束记录的位置，不是返回 -1。
func findZip64End(r io.ReaderAt, endOff int64) (int64, error) {
	locOff := endOff - Zip64LocLen
	if locOff < 0 {
		return -1, nil
	}
	b := make([]byte, Zip64LocLen)
	if got, _ := r.ReadAt(b, locOff); got != Zip64LocLen {
		return -1, errZipFormat
	}
	if binary.LittleEndian.Uint32(b[0:4]) != Zip64LocSig || binary.LittleEndian.Uint32(b[4:8]) != 0 ||
		binary.LittleEndian.Uint32(b[16:20]) != 1 {
		return -1, nil
	}
	p := binary.LittleEndian.Uint64(b[8:16])
	if p > uint64(endOff) {
		return -1, errZipFormat
	}
	return int64(p), nil
}

// checkZipDirectory 核对目录（规则见文件开头），返回条目数。不合格的回 422 file_rejected。
func checkZipDirectory(r io.ReaderAt, size int64) (int, error) {
	l, err := findZipEnd(r, size)
	if err != nil {
		return 0, rejected("不是完整的 zip 文件（找不到目录）")
	}
	if l.size > MaxZipDirectory {
		return 0, rejected("资源包的目录太大（%s，上限 %s）", SizeText(int64(min(l.size, 1<<62))), SizeText(MaxZipDirectory))
	}
	if l.offset > uint64(l.end) || l.offset+l.size != uint64(l.end) {
		return 0, rejected("资源包的目录位置不对（目录和目录结束记录接不上）")
	}
	if l.records > MaxZipEntries {
		return 0, rejected("资源包里的条目太多（%d 个，上限 %d）", l.records, MaxZipEntries)
	}
	br := bufio.NewReaderSize(io.NewSectionReader(r, int64(l.offset), int64(l.size)), 64<<10)
	left := int64(l.size)
	var hdr [ZipDirEntryLen]byte
	count := 0
	for left > 0 {
		if left < ZipDirEntryLen {
			return 0, rejected("资源包的目录不完整")
		}
		if _, err := io.ReadFull(br, hdr[:]); err != nil {
			return 0, rejected("资源包的目录不完整")
		}
		if binary.LittleEndian.Uint32(hdr[0:4]) != ZipDirEntrySig {
			return 0, rejected("资源包的目录里有不是条目的内容")
		}
		rest := int64(binary.LittleEndian.Uint16(hdr[28:30])) + int64(binary.LittleEndian.Uint16(hdr[30:32])) +
			int64(binary.LittleEndian.Uint16(hdr[32:34]))
		left -= ZipDirEntryLen
		if rest > left {
			return 0, rejected("资源包的目录不完整")
		}
		if _, err := br.Discard(int(rest)); err != nil {
			return 0, rejected("资源包的目录不完整")
		}
		left -= rest
		count++
		if count > MaxZipEntries {
			return 0, rejected("资源包里的条目太多（超过 %d 个）", MaxZipEntries)
		}
	}
	if uint64(count) != l.records {
		return 0, rejected("资源包的目录里有 %d 个条目，目录结束记录写的是 %d 个", count, l.records)
	}
	if count == 0 {
		return 0, rejected("资源包是空的")
	}
	return count, nil
}

package main

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 读终端。负责人在 Windows 终端里、常开着中文输入法回答 y / n，所以这里尽量宽容，但只认得出明确的回答：
//   - 行尾 \n、\r\n、单独的 \r 都算一行结束（不同终端回车送的不一样）。
//   - 一行太长（粘贴了一大段）时只留前 maxLine 字节，余下的到行尾丢掉；读终端那条路不会因此断掉。
//   - 控制台是真的 Windows 控制台时 Go 按 UTF-16 读、交来 UTF-8；标准输入是管道（比如 Git Bash 里没走 winpty）时
//     交来的是终端当前代码页的字节（中文常是 GBK），不是合法的 UTF-8。这种行不会 panic，也不会被当成 y 或 n。
//   - 判断回答之前去掉首尾空白、回车、BOM、零宽字符，全角字母和空格换成半角，不分大小写。
//   - 提示打出来之前已经敲进去的行由 flow.waiting 丢掉（提示之后的才是对这条提示的回答）。

const maxLine = 1024

// readLines 把标准输入按行送进通道（原样，不去空白；判断回答时再规整）；读完（EOF）或出错时关闭。done 关闭后
// 不再往里送（读的那一行协程留到进程退出）。
func readLines(r io.Reader, done <-chan struct{}) <-chan string {
	ch := make(chan string, 16)
	go func() {
		defer close(ch)
		sc := bufio.NewScanner(r)
		sc.Split(splitLines())
		for sc.Scan() {
			select {
			case ch <- sc.Text():
			case <-done:
				return
			}
		}
	}()
	return ch
}

// splitLines 是 bufio.Scanner 的分行函数：\n、\r\n、单独的 \r 都算行尾（\r 一到就交出这一行，不等后面的字节；
// 紧跟着的 \n 算同一个行尾）；超过 maxLine 字节还没到行尾时先交出前 maxLine 字节，之后到行尾的部分丢掉。
func splitLines() bufio.SplitFunc {
	discarding, afterCR := false, false
	return func(data []byte, atEOF bool) (int, []byte, error) {
		if len(data) == 0 {
			return 0, nil, nil
		}
		if afterCR {
			afterCR = false
			if data[0] == '\n' {
				return 1, nil, nil // \r\n 的 \n
			}
		}
		i := bytes.IndexAny(data, "\r\n")
		if i < 0 {
			switch {
			case discarding:
				return len(data), nil, nil // 超长行的后半截：丢掉，接着读
			case len(data) >= maxLine:
				discarding = true
				return maxLine, data[:maxLine:maxLine], nil
			case atEOF:
				return len(data), data, nil // 最后一行没有行尾
			}
			return 0, nil, nil
		}
		afterCR = data[i] == '\r'
		if discarding {
			discarding = false
			return i + 1, nil, nil
		}
		n := min(i, maxLine)
		return i + 1, data[:n:n], nil
	}
}

// answer 是对“输入 y 回车确认”这类提示的回答。
type answer int

const (
	answerOther answer = iota // 认不出（包括空行、中文、乱码）
	answerYes
	answerNo
)

// answerOf 判断一行回答：y、yes 是确认，n、no 是否定（规整之后、不分大小写），别的都认不出。
func answerOf(line string) answer {
	switch normalizeAnswer(line) {
	case "y", "yes":
		return answerYes
	case "n", "no":
		return answerNo
	}
	return answerOther
}

func isYes(line string) bool { return answerOf(line) == answerYes }

// normalizeAnswer：不合法的 UTF-8 换成替换符；去掉 BOM、零宽字符这类格式字符；全角的 ASCII 字母、数字、符号和全角
// 空格换成半角；去掉首尾空白和控制字符（回车、制表符……）；转小写。
func normalizeAnswer(line string) string {
	line = strings.ToValidUTF8(line, string(utf8.RuneError))
	var b strings.Builder
	for _, r := range line {
		switch {
		case unicode.Is(unicode.Cf, r): // BOM（U+FEFF）、零宽空格和连接符、方向标记……
			continue
		case r >= 0xFF01 && r <= 0xFF5E: // 全角 ASCII
			r -= 0xFEE0
		case r == 0x3000: // 全角空格
			r = ' '
		}
		b.WriteRune(r)
	}
	return strings.ToLower(strings.TrimFunc(b.String(), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }))
}

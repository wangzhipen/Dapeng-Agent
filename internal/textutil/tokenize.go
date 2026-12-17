// Package textutil 提供中英文混合文本的分词，用于 BM25 关键词检索和本地哈希向量。
//
// 中文按字的 unigram + bigram 切分（无需词典，召回稳定），
// 英文和数字按单词切分并转小写。
package textutil

import (
	"strings"
	"unicode"
)

// IsCJK 判断是否为中日韩文字。
func IsCJK(r rune) bool {
	return unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r)
}

var stopwords = map[string]bool{
	"的": true, "了": true, "是": true, "在": true, "和": true, "与": true, "或": true, "吗": true, "呢": true, "啊": true,
	"我": true, "你": true, "他": true, "她": true, "它": true, "们": true, "这": true, "那": true, "有": true, "也": true,
	"就": true, "都": true, "要": true, "把": true, "被": true, "请": true, "一": true, "个": true, "怎": true, "么": true,
	"the": true, "a": true, "an": true, "of": true, "to": true, "is": true, "are": true, "and": true, "or": true, "in": true,
	"on": true, "for": true, "how": true, "what": true, "do": true, "i": true,
}

// Tokens 把文本切成检索用的词元。
func Tokens(text string) []string {
	var out []string
	var word strings.Builder
	var han []rune
	flushWord := func() {
		if word.Len() > 0 {
			w := strings.ToLower(word.String())
			if !stopwords[w] {
				out = append(out, w)
			}
			word.Reset()
		}
	}
	flushHan := func() {
		for i, r := range han {
			s := string(r)
			if !stopwords[s] {
				out = append(out, s)
			}
			if i+1 < len(han) {
				out = append(out, string(han[i:i+2]))
			}
		}
		han = han[:0]
	}
	for _, r := range text {
		switch {
		case IsCJK(r):
			flushWord()
			han = append(han, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_':
			flushHan()
			word.WriteRune(r)
		default:
			flushWord()
			flushHan()
		}
	}
	flushWord()
	flushHan()
	return out
}

// RuneLen 返回字符数（不是字节数）。
func RuneLen(s string) int { return len([]rune(s)) }

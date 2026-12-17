package rag

import (
	"regexp"
	"strings"
)

// 导入知识库前遮盖疑似密码和密钥。
//
// 知识库里的内容会被检索出来、作为引用原样展示给同一空间的所有人，也会发给大模型；
// 部署文档、运维手册里经常顺手写着仓库密码、数据库密码、API Key，一旦入库就等于公开。
// 这里只做保守的识别：「关键词 + 冒号/等号 + 值」、命令行的 --password 参数、URL 里的账号密码、
// 常见格式的令牌和私钥。值里有中文或明显是占位符（你的密码、<password>、${VAR}、xxx）时不遮盖，
// 避免把「密码：每 90 天修改一次」这类制度说明也遮掉。

// RedactMask 是遮盖后的占位文字。
const RedactMask = "******（已遮盖）"

var (
	// 「密码：abc」「password = abc」「POSTGRES_PASSWORD=root」「仓库密码：xxx」
	secretKV = regexp.MustCompile(`(?i)((?:[A-Z0-9_]*(?:PASSWORD|PASSWD|PASS|PWD|SECRET|TOKEN|API_?KEY|ACCESS_?KEY|PRIVATE_?KEY)[A-Z0-9_]*)|password|passwd|pwd|secret|token|api[ _-]?key|access[ _-]?key|口令|密码|密钥|私钥|令牌)(\s*[:：=]\s*)(["']?)([^\s"'，。；,;]{3,})`)
	// 命令行参数：--password 'abc'、--token=abc、-p'abc' 不处理（太容易误伤）
	secretFlag = regexp.MustCompile(`(?i)(--(?:password|passwd|pass|token|secret|api-key|access-key))(\s+|=)('[^']*'|"[^"]*"|\S+)`)
	// URL 里的账号密码：scheme://user:pass@host
	secretURL = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s:/@]+:)([^\s@/]+)(@)`)
	// 常见格式的令牌
	secretToken = regexp.MustCompile(`\b(sk-[A-Za-z0-9_-]{20,}|gh[pousr]_[A-Za-z0-9]{30,}|glpat-[A-Za-z0-9_-]{20,}|AKIA[0-9A-Z]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|spk_[A-Za-z0-9]{16,})\b`)
	// PEM 私钥
	secretPEM = regexp.MustCompile(`(?s)-----BEGIN [A-Z ]*PRIVATE KEY-----.*?-----END [A-Z ]*PRIVATE KEY-----`)

	hasCJK      = regexp.MustCompile(`\p{Han}`)
	plainValue  = regexp.MustCompile(`(?i)^(?:[0-9.]+[a-z]{0,2}|true|false|yes|no|on|off)$`) // max_tokens=4096、TOKEN_TTL=30m 这类配置
	placeholder = regexp.MustCompile(`(?i)^(?:<.*>|\$\{.*\}|\$[A-Z_]+|\{\{.*\}\}|x{3,}|\*{3,}|\.{3,}|…+|null|none|empty|changeme|your[_-]?\w*|example\w*|\w*placeholder\w*)$`)
)

// RedactSecrets 遮盖文本里疑似的密码和密钥，返回遮盖后的文本和遮盖的处数。
func RedactSecrets(text string) (string, int) {
	n := 0
	text = secretPEM.ReplaceAllStringFunc(text, func(string) string {
		n++
		return "-----PRIVATE KEY " + RedactMask + "-----"
	})
	text = secretToken.ReplaceAllStringFunc(text, func(string) string {
		n++
		return RedactMask
	})
	text = secretURL.ReplaceAllStringFunc(text, func(m string) string {
		p := secretURL.FindStringSubmatch(m)
		if skipValue(p[2]) {
			return m
		}
		n++
		return p[1] + "******" + p[3]
	})
	text = secretFlag.ReplaceAllStringFunc(text, func(m string) string {
		p := secretFlag.FindStringSubmatch(m)
		if skipValue(strings.Trim(p[3], `'"`)) {
			return m
		}
		n++
		return p[1] + p[2] + RedactMask
	})
	text = secretKV.ReplaceAllStringFunc(text, func(m string) string {
		p := secretKV.FindStringSubmatch(m)
		if skipValue(p[4]) {
			return m
		}
		n++
		return p[1] + p[2] + RedactMask
	})
	return text, n
}

// skipValue 判断一个值是不是不需要遮盖：已遮盖、含中文（多半是说明文字）、占位符。
func skipValue(v string) bool {
	v = strings.TrimSpace(v)
	return v == "" || strings.Contains(v, "已遮盖") || strings.Contains(v, "******") || hasCJK.MatchString(v) || placeholder.MatchString(v) || plainValue.MatchString(v)
}

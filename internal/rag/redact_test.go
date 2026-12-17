package rag

import (
	"strings"
	"testing"
)

func TestRedactSecrets(t *testing.T) {
	cases := []struct {
		in     string
		hidden string // 遮盖后不能再出现
		n      int
	}{
		{"仓库用户名：dapeng998\n仓库密码：0d4d7f84385103274b849598fef8a87e", "0d4d7f84385103274b849598fef8a87e", 1},
		{"用户名: admin\n密码: Admin@123456", "Admin@123456", 1},
		{"POSTGRES_PASSWORD=root #pgsql用户密码\nJWT_SECRET_KEY=dapeng #必须为字符串", "dapeng #", 2},
		{"python scripts/create_admin.py --username admin --password 'S3cret!x'", "S3cret!x", 1},
		{"DATABASE_URL=postgres://dapeng:pa55word@db:5432/dapeng", "pa55word", 1},
		{"key is sk-abcdefghijklmnopqrstuvwxyz123456 ok", "sk-abcdefghij", 1},
		{"-----BEGIN RSA PRIVATE KEY-----\nMIIEow\n-----END RSA PRIVATE KEY-----", "MIIEow", 1},
	}
	for _, c := range cases {
		out, n := RedactSecrets(c.in)
		if n != c.n || strings.Contains(out, c.hidden) {
			t.Errorf("RedactSecrets(%q) = %q, %d; 期望遮盖 %d 处且不含 %q", c.in, out, n, c.n, c.hidden)
		}
	}
}

func TestRedactSecretsKeepsPolicyText(t *testing.T) {
	keep := []string{
		"域账号密码长度至少 12 位，密码每 90 天强制修改一次。",
		"登录账号为企业邮箱前缀，密码为域账号密码。",
		"密码：每 90 天修改一次",
		"--password '你的密码'",
		"PASSWORD=${DB_PASSWORD}",
		"password: <your-password>",
		"连续输错 5 次账号会被锁定 30 分钟",
		"max_tokens=4096",
		"TOKEN_TTL=30m",
	}
	for _, s := range keep {
		if out, n := RedactSecrets(s); n != 0 || out != s {
			t.Errorf("不应遮盖 %q，得到 %q（%d 处）", s, out, n)
		}
	}
	// 已经遮盖过的再导入一次不会重复计数
	once, _ := RedactSecrets("密码: Admin@123456")
	if _, n := RedactSecrets(once); n != 0 {
		t.Errorf("重复遮盖：%q", once)
	}
}

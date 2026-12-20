package secret

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSealUnseal(t *testing.T) {
	k, _ := ParseKey(NewKey())
	b, err := New(k)
	if err != nil {
		t.Fatal(err)
	}
	ct, err := b.Seal("model.apiKey", "sk-test-123456")
	if err != nil || !strings.HasPrefix(ct, "v1:") || strings.Contains(ct, "sk-test") {
		t.Fatalf("seal: %q %v", ct, err)
	}
	ct2, _ := b.Seal("model.apiKey", "sk-test-123456")
	if ct == ct2 {
		t.Fatal("每次加密应使用不同 nonce")
	}
	if p, err := b.Unseal("model.apiKey", ct); err != nil || p != "sk-test-123456" {
		t.Fatalf("unseal: %q %v", p, err)
	}
	if _, err := b.Unseal("var.OTHER", ct); err != ErrWrongKey {
		t.Fatalf("换了用途应解不开: %v", err)
	}
	k2, _ := ParseKey(NewKey())
	other, _ := New(k2)
	if _, err := other.Unseal("model.apiKey", ct); err != ErrWrongKey {
		t.Fatalf("换了主密钥应解不开: %v", err)
	}
	if e, _ := b.Seal("x", ""); e != "" {
		t.Fatal("空值应保持为空")
	}
	if Hint("sk-abcdefgh1234") != "已设置（…1234）" || Hint("") != "" || Hint("short") != "已设置" {
		t.Fatal("hint")
	}
}

func TestParseKey(t *testing.T) {
	if _, err := ParseKey("too-short"); err == nil {
		t.Fatal("短密钥应报错")
	}
	hexKey := strings.Repeat("ab", 32)
	if k, err := ParseKey(hexKey); err != nil || len(k) != 32 || k[0] != 0xab {
		t.Fatalf("hex: %v", err)
	}
	if k, err := ParseKey(strings.Repeat("x", 40)); err != nil || len(k) != 32 {
		t.Fatalf("passphrase: %v", err)
	}
}

func TestOpenGeneratesAndReuses(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "sub", "secret.key")
	b1, err := Open("", f)
	if err != nil || b1.Source != "generated" {
		t.Fatalf("generate: %v %v", b1, err)
	}
	st, _ := os.Stat(f)
	if runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("权限应为 0600，实际 %v", st.Mode().Perm())
	}
	ct, _ := b1.Seal("l", "v")
	b2, err := Open("", f)
	if err != nil || b2.Source != "file" {
		t.Fatal(err)
	}
	if p, err := b2.Unseal("l", ct); err != nil || p != "v" {
		t.Fatal("重启后应能解密")
	}
	b3, err := Open(NewKey(), f)
	if err != nil || b3.Source != "env" {
		t.Fatal(err)
	}
	if _, err := b3.Unseal("l", ct); err == nil {
		t.Fatal("环境变量密钥优先，旧密文应解不开")
	}
}

// Package secret 加密保存在数据库里的敏感配置（模型 API Key、业务系统令牌等）。
//
// 使用 AES-256-GCM，每个值单独随机 nonce，并把记录名作为附加数据（AAD），
// 防止把一条密文挪到另一条记录上使用。主密钥来自环境变量 SECRET_KEY；
// 没有设置时在数据目录生成 secret.key 文件（权限 0600）。
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const prefix = "v1:"

// ErrWrongKey 表示密文无法用当前主密钥解开（主密钥换过或数据被改动）。
var ErrWrongKey = errors.New("无法解密：主密钥不正确或数据已损坏")

// Box 用主密钥加解密。
type Box struct {
	aead cipher.AEAD
	// Source 说明主密钥来自哪里（env / file / generated），用于启动日志。
	Source string
}

// ParseKey 解析主密钥：32 字节的 base64 或 hex；其他至少 32 个字符的字符串按 SHA-256 派生。
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	for _, dec := range []func(string) ([]byte, error){
		base64.StdEncoding.DecodeString, base64.RawStdEncoding.DecodeString,
		base64.URLEncoding.DecodeString, base64.RawURLEncoding.DecodeString, hex.DecodeString,
	} {
		if b, err := dec(s); err == nil && len(b) == 32 {
			return b, nil
		}
	}
	if len(s) >= 32 {
		sum := sha256.Sum256([]byte(s))
		return sum[:], nil
	}
	return nil, errors.New("SECRET_KEY 太短：请用 dapeng-agent gen-key 生成（32 字节随机值的 base64）")
}

// NewKey 生成一个新的主密钥（base64）。
func NewKey() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// New 用 32 字节密钥创建 Box。
func New(key []byte) (*Box, error) {
	if len(key) != 32 {
		return nil, errors.New("主密钥必须是 32 字节")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// Open 按优先级取得主密钥：环境变量值 envKey；否则读取 keyFile；文件不存在时生成并写入。
func Open(envKey, keyFile string) (*Box, error) {
	if strings.TrimSpace(envKey) != "" {
		k, err := ParseKey(envKey)
		if err != nil {
			return nil, err
		}
		b, err := New(k)
		if err == nil {
			b.Source = "env"
		}
		return b, err
	}
	data, err := os.ReadFile(keyFile)
	switch {
	case err == nil:
		k, err := ParseKey(string(data))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", keyFile, err)
		}
		b, err := New(k)
		if err == nil {
			b.Source = "file"
		}
		return b, err
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(filepath.Dir(keyFile), 0o700); err != nil {
			return nil, err
		}
		key := NewKey()
		f, err := os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, fmt.Errorf("生成主密钥文件失败: %w", err)
		}
		_, werr := f.WriteString(key + "\n")
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return nil, werr
		}
		k, _ := ParseKey(key)
		b, err := New(k)
		if err == nil {
			b.Source = "generated"
		}
		return b, err
	default:
		return nil, err
	}
}

// Seal 加密 plain；label 是这条密文的用途（例如记录名），解密时必须一致。空字符串加密后仍为空。
func (b *Box) Seal(label, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ct := b.aead.Seal(nonce, nonce, []byte(plain), []byte(label))
	return prefix + base64.StdEncoding.EncodeToString(ct), nil
}

// Unseal 解密。
func (b *Box) Unseal(label, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	if !strings.HasPrefix(sealed, prefix) {
		return "", errors.New("密文格式不正确")
	}
	raw, err := base64.StdEncoding.DecodeString(sealed[len(prefix):])
	if err != nil || len(raw) < b.aead.NonceSize() {
		return "", ErrWrongKey
	}
	n := b.aead.NonceSize()
	plain, err := b.aead.Open(nil, raw[:n], raw[n:], []byte(label))
	if err != nil {
		return "", ErrWrongKey
	}
	return string(plain), nil
}

// Hint 返回给界面展示的提示，例如“已设置（…a1b2）”，永远不返回明文。
func Hint(plain string) string {
	if plain == "" {
		return ""
	}
	r := []rune(plain)
	if len(r) <= 8 {
		return "已设置"
	}
	return "已设置（…" + string(r[len(r)-4:]) + "）"
}

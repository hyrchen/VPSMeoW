// Package secret 负责敏感配置（AI API Key、交易所令牌等）的加密保存。
//
// 密钥是数据目录里的 secret.key（32 字节随机数，base64 文本，权限 0600），首次启动自动生成；
// 密文格式为 "enc:v1:" + base64(nonce || AES-256-GCM 密文)。
// 这样数据库文件单独泄露（备份、拷贝、导出）时看不到明文；数据目录整体泄露则无法防护，
// 因为程序自己必须能解密。密钥文件丢失后已保存的密文无法恢复，只能重新填写。
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
)

const (
	prefix  = "enc:v1:"
	keySize = 32
)

// Box 用固定密钥加解密字符串。
type Box struct {
	aead cipher.AEAD
}

// New 用 32 字节密钥创建 Box。
func New(key []byte) (*Box, error) {
	if len(key) != keySize {
		return nil, fmt.Errorf("密钥长度必须为 %d 字节，实际 %d", keySize, len(key))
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

// LoadOrCreate 读取 path 处的密钥；文件不存在时生成新密钥并以 0600 写入。
func LoadOrCreate(path string) (*Box, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key := make([]byte, keySize)
		if _, err := rand.Read(key); err != nil {
			return nil, fmt.Errorf("生成加密密钥失败: %w", err)
		}
		// O_EXCL：并发启动时只有一个进程能写成功，另一个回退为读取。
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, os.ErrExist) {
			return LoadOrCreate(path)
		}
		if err != nil {
			return nil, fmt.Errorf("写入加密密钥失败: %w", err)
		}
		_, werr := f.WriteString(base64.StdEncoding.EncodeToString(key) + "\n")
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(path)
			return nil, fmt.Errorf("写入加密密钥失败: %w", werr)
		}
		return New(key)
	}
	if err != nil {
		return nil, fmt.Errorf("读取加密密钥失败: %w", err)
	}
	key, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil {
		return nil, fmt.Errorf("加密密钥文件 %s 内容无效: %w", path, err)
	}
	return New(key)
}

// IsSealed 表示字符串是否为本包生成的密文。
func IsSealed(s string) bool { return strings.HasPrefix(s, prefix) }

// Seal 加密明文；空串与已加密的字符串原样返回。
func (b *Box) Seal(plain string) (string, error) {
	if plain == "" || IsSealed(plain) {
		return plain, nil
	}
	nonce := make([]byte, b.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("生成随机数失败: %w", err)
	}
	out := b.aead.Seal(nonce, nonce, []byte(plain), nil)
	return prefix + base64.StdEncoding.EncodeToString(out), nil
}

// Open 解密密文；不带前缀的字符串视为旧版明文原样返回，由调用方决定是否重新加密保存。
func (b *Box) Open(s string) (string, error) {
	if !IsSealed(s) {
		return s, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(s, prefix))
	if err != nil {
		return "", fmt.Errorf("密文格式无效: %w", err)
	}
	n := b.aead.NonceSize()
	if len(raw) < n {
		return "", errors.New("密文长度无效")
	}
	plain, err := b.aead.Open(nil, raw[:n], raw[n:], nil)
	if err != nil {
		return "", errors.New("解密失败，加密密钥可能已更换或丢失")
	}
	return string(plain), nil
}

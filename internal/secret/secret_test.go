package secret

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSealOpenRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	box, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal("sk-real-key")
	if err != nil {
		t.Fatal(err)
	}
	if !IsSealed(sealed) || strings.Contains(sealed, "sk-real-key") {
		t.Fatalf("密文不应包含明文: %q", sealed)
	}
	// 同一明文每次加密结果不同（随机 nonce），避免从密文看出两个字段是否相同。
	again, _ := box.Seal("sk-real-key")
	if again == sealed {
		t.Error("相同明文的两次密文不应相同")
	}
	if got, err := box.Open(sealed); err != nil || got != "sk-real-key" {
		t.Fatalf("解密 = %q %v", got, err)
	}
	// 空串与已加密的值原样返回，旧版明文解密时原样返回。
	if s, _ := box.Seal(""); s != "" {
		t.Errorf("空串不应加密: %q", s)
	}
	if s, _ := box.Seal(sealed); s != sealed {
		t.Error("已加密的值不应二次加密")
	}
	if s, _ := box.Open("plain"); s != "plain" {
		t.Errorf("旧版明文应原样返回: %q", s)
	}

	// 重新加载同一个密钥文件仍能解密；密钥文件权限只给属主（Windows 不校验）。
	box2, err := LoadOrCreate(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := box2.Open(sealed); err != nil || got != "sk-real-key" {
		t.Fatalf("重新加载后解密 = %q %v", got, err)
	}
}

// 密钥换掉后无法解密，必须返回错误而不是返回乱码。
func TestOpenWithWrongKey(t *testing.T) {
	dir := t.TempDir()
	a, _ := LoadOrCreate(filepath.Join(dir, "a.key"))
	b, _ := LoadOrCreate(filepath.Join(dir, "b.key"))
	sealed, _ := a.Seal("tok")
	if _, err := b.Open(sealed); err == nil {
		t.Fatal("用别的密钥解密应报错")
	}
}

func TestLoadInvalidKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret.key")
	os.WriteFile(path, []byte("not-base64!!"), 0o600)
	if _, err := LoadOrCreate(path); err == nil {
		t.Fatal("密钥文件内容无效时应报错，而不是覆盖它")
	}
}

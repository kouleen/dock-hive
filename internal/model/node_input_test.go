package model

import (
	"encoding/json"
	"strings"
	"testing"
)

// 前端提交节点表单时的真实 JSON 形态（含 TLS 与 SSH 敏感字段）。
const nodeInputJSON = `{
  "name": "tls-node",
  "group": "生产组",
  "mode": "tls",
  "address": "aliyun.kouleen.cn:2376",
  "ssh_user": "root",
  "ssh_auth_type": "key",
  "ssh_password": "secret-pwd",
  "ssh_key": "-----BEGIN OPENSSH PRIVATE KEY-----\nkey\n-----END OPENSSH PRIVATE KEY-----",
  "host_key_insecure": true,
  "tls_ca": "-----BEGIN CERTIFICATE-----\nca\n-----END CERTIFICATE-----",
  "tls_cert": "-----BEGIN CERTIFICATE-----\ncert\n-----END CERTIFICATE-----",
  "tls_key": "-----BEGIN PRIVATE KEY-----\nkey\n-----END PRIVATE KEY-----"
}`

// TestNodeInputBindsSecrets 回归测试：NodeInput 必须能接收到敏感字段。
// 早期直接绑定 model.Node 时，因 json:"-" 双向忽略，这些字段恒为空，
// 导致 TLS/SSH 节点无论怎么填都报“必须上传证书/私钥”。
func TestNodeInputBindsSecrets(t *testing.T) {
	var in NodeInput
	if err := json.Unmarshal([]byte(nodeInputJSON), &in); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	if in.TLSCA == "" || in.TLSCert == "" || in.TLSKey == "" {
		t.Fatalf("TLS 三件套未被接收: ca=%v cert=%v key=%v", in.TLSCA != "", in.TLSCert != "", in.TLSKey != "")
	}
	if in.SSHPassword != "secret-pwd" || in.SSHKey == "" {
		t.Fatalf("SSH 凭证未被接收: pwd_set=%v key_set=%v", in.SSHPassword != "", in.SSHKey != "")
	}
	if !in.HostKeyInsecure || in.Address != "aliyun.kouleen.cn:2376" {
		t.Fatalf("普通字段绑定异常: %+v", in)
	}

	n := in.ToModel()
	if n.TLSCA != in.TLSCA || n.TLSKey != in.TLSKey || n.SSHKey != in.SSHKey {
		t.Fatal("ToModel 未完整透传敏感字段")
	}
}

// TestNodeResponseHidesSecrets 确保持久化模型对外序列化时仍然脱敏，
// 修复请求绑定问题不能以泄露密钥为代价。
func TestNodeResponseHidesSecrets(t *testing.T) {
	n := NodeInput{}.ToModel()
	n.TLSCA = "-----BEGIN CERTIFICATE-----\nca-body\n-----END CERTIFICATE-----"
	n.TLSCert = "-----BEGIN CERTIFICATE-----\ncert-body\n-----END CERTIFICATE-----"
	n.TLSKey = "-----BEGIN PRIVATE KEY-----\ntlskey-body\n-----END PRIVATE KEY-----"
	n.SSHPassword = "plain-password"
	n.SSHKey = "-----BEGIN OPENSSH PRIVATE KEY-----\nsshkey-body\n-----END OPENSSH PRIVATE KEY-----"

	raw, err := json.Marshal(n)
	if err != nil {
		t.Fatal(err)
	}
	body := string(raw)
	// json:"-" 应让敏感字段的 key 与明文值都不出现在响应里。
	for _, banned := range []string{
		`"tls_ca"`, `"tls_cert"`, `"tls_key"`, `"ssh_password"`, `"ssh_key"`,
		"BEGIN CERTIFICATE", "BEGIN PRIVATE KEY", "OPENSSH PRIVATE KEY",
		"ca-body", "cert-body", "tlskey-body", "sshkey-body", "plain-password",
	} {
		if strings.Contains(body, banned) {
			t.Fatalf("响应中泄露敏感内容 %q: %s", banned, body)
		}
	}

	// SafeNode 只应出现是否已配置的布尔标记。
	viewRaw, _ := json.Marshal(n.ToView())
	viewBody := string(viewRaw)
	for _, field := range []string{"tls_ca_set", "tls_cert_set", "tls_key_set", "ssh_password_set", "ssh_key_set"} {
		if !strings.Contains(viewBody, field) {
			t.Fatalf("脱敏视图缺少标记字段 %q: %s", field, viewBody)
		}
	}
}

package service

import (
	"testing"

	"github.com/kouleen/dock-hive/internal/model"
)

func TestValidateNode(t *testing.T) {
	cases := []struct {
		name    string
		node    model.Node
		wantErr bool
	}{
		{"名称为空", model.Node{Mode: model.NodeModeLocal}, true},
		{"本机模式合法", model.Node{Name: "n1", Mode: model.NodeModeLocal}, false},
		{"明文 TCP 缺地址", model.Node{Name: "n2", Mode: model.NodeModeTCP}, true},
		{"明文 TCP 合法", model.Node{Name: "n2", Mode: model.NodeModeTCP, Address: "10.0.0.5:2375"}, false},
		{"TLS 缺证书", model.Node{Name: "n3", Mode: model.NodeModeTLS, Address: "10.0.0.5:2376"}, true},
		{
			"TLS 三证齐全合法",
			model.Node{Name: "n3", Mode: model.NodeModeTLS, Address: "10.0.0.5:2376",
				TLSCA: "ca", TLSCert: "cert", TLSKey: "key"},
			false,
		},
		{"SSH 缺用户", model.Node{Name: "n4", Mode: model.NodeModeSSH, Address: "10.0.0.5:22"}, true},
		{
			"SSH 密钥认证合法",
			model.Node{Name: "n4", Mode: model.NodeModeSSH, Address: "10.0.0.5:22",
				SSHUser: "root", SSHAuthType: model.SSHAuthKey, SSHKey: "pem"},
			false,
		},
		{"未知模式", model.Node{Name: "n5", Mode: "wat"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateNode(&tc.node)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateNode() err = %v, wantErr = %v", err, tc.wantErr)
			}
		})
	}
}

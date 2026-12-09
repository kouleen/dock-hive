package dockclient

import (
	"testing"

	"github.com/docker/docker/api/types/network"
)

func TestToNetworkDTO(t *testing.T) {
	cases := []struct {
		name        string
		input       network.Summary
		wantBuiltIn bool
	}{
		{"默认 bridge 是内置网络", network.Summary{Name: "bridge", Driver: "bridge"}, true},
		{"host 是内置网络", network.Summary{Name: "host", Driver: "host"}, true},
		{"none 是内置网络", network.Summary{Name: "none", Driver: "null"}, true},
		{"用户自建 bridge 网络不是内置", network.Summary{Name: "app-net", Driver: "bridge"}, false},
		{"overlay 网络不是内置", network.Summary{Name: "swarm-net", Driver: "overlay"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.input.ID = "id-" + tc.input.Name
			tc.input.Scope = "local"
			tc.input.Internal = true
			got := ToNetworkDTO(tc.input)
			if got.BuiltIn != tc.wantBuiltIn {
				t.Fatalf("BuiltIn 期望 %v, got %v", tc.wantBuiltIn, got.BuiltIn)
			}
			if got.Name != tc.input.Name || got.Driver != tc.input.Driver ||
				got.ID != tc.input.ID || got.Scope != "local" || !got.Internal {
				t.Fatalf("字段映射错误: %+v", got)
			}
		})
	}
}

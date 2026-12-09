package dockclient

import (
	"testing"
	"time"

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

// TestToNetworkDTOContainers 列表摘要中的 Containers 映射为占用计数，Created 映射为创建时间。
func TestToNetworkDTOContainers(t *testing.T) {
	created := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	in := network.Summary{
		Name:   "app-net",
		Driver: "bridge",
		Containers: map[string]network.EndpointResource{
			"c1": {Name: "web"},
			"c2": {Name: "db"},
		},
		Created: created,
	}
	got := ToNetworkDTO(in)
	if got.Containers != 2 {
		t.Fatalf("占用容器数期望 2, got %d", got.Containers)
	}
	if !got.CreatedAt.Equal(created) {
		t.Fatalf("创建时间期望 %v, got %v", created, got.CreatedAt)
	}
}

// TestToNetworkDetailDTO 详情映射：接入容器按 ID 排序、子网过滤空值、计数与清单一致。
func TestToNetworkDetailDTO(t *testing.T) {
	in := network.Inspect{
		Name:       "app-net",
		ID:         "net-id-1",
		Driver:     "bridge",
		Scope:      "local",
		EnableIPv6: true,
		Attachable: true,
		IPAM: network.IPAM{
			Config: []network.IPAMConfig{
				{Subnet: "172.20.0.0/16", Gateway: "172.20.0.1"},
				{Subnet: ""}, // 空子网必须被过滤
			},
		},
		Containers: map[string]network.EndpointResource{
			"zzz-id": {Name: "web", IPv4Address: "172.20.0.2/16", MacAddress: "02:42:ac:14:00:02"},
			"aaa-id": {Name: "db", IPv4Address: "172.20.0.3/16"},
		},
		Labels: map[string]string{"env": "test"},
	}
	got := ToNetworkDetailDTO(in)

	if got.Containers != 2 || len(got.AttachedContainers) != 2 {
		t.Fatalf("占用计数与清单长度应为 2, got count=%d list=%d", got.Containers, len(got.AttachedContainers))
	}
	// map 遍历无序，映射后必须按容器 ID 升序，保证前端渲染稳定。
	if got.AttachedContainers[0].ID != "aaa-id" || got.AttachedContainers[1].ID != "zzz-id" {
		t.Fatalf("接入容器应按 ID 排序, got %+v", got.AttachedContainers)
	}
	first := got.AttachedContainers[0]
	if first.Name != "db" || first.IPv4Address != "172.20.0.3/16" || first.ShortID != "aaa-id" {
		t.Fatalf("首条容器映射错误: %+v", first)
	}
	if len(got.Subnets) != 1 || got.Subnets[0] != "172.20.0.0/16" {
		t.Fatalf("子网应过滤空值只剩 1 条, got %v", got.Subnets)
	}
	if !got.EnableIPv6 || !got.Attachable || got.Labels["env"] != "test" {
		t.Fatalf("网络级配置映射错误: %+v", got)
	}
}

// TestToNetworkDetailDTOEmpty 无容器/无子网时输出空数组而非 null，前端可直接遍历。
func TestToNetworkDetailDTOEmpty(t *testing.T) {
	got := ToNetworkDetailDTO(network.Inspect{Name: "empty-net", Driver: "bridge"})
	if got.AttachedContainers == nil || len(got.AttachedContainers) != 0 {
		t.Fatalf("空网络接入容器应为空数组, got %#v", got.AttachedContainers)
	}
	if got.Subnets == nil || len(got.Subnets) != 0 {
		t.Fatalf("空网络子网应为空数组, got %#v", got.Subnets)
	}
}

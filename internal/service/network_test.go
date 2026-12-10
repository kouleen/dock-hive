package service

import (
	"errors"
	"strings"
	"testing"

	"github.com/kouleen/dock-hive/internal/dockclient"
)

func TestSortNetworks(t *testing.T) {
	items := []dockclient.NetworkDTO{
		{Name: "zebra-net"},
		{Name: "none"},
		{Name: "app-net"},
		{Name: "host"},
		{Name: "bridge"},
		{Name: "alpha-net"},
	}
	sortNetworks(items)

	got := make([]string, len(items))
	for i, it := range items {
		got[i] = it.Name
	}
	// 内置网络按 bridge→host→none 固定置顶，自定义网络按名称升序。
	want := []string{"bridge", "host", "none", "alpha-net", "app-net", "zebra-net"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("排序结果期望 %v, got %v", want, got)
		}
	}
}

func TestSortNetworksOnlyCustom(t *testing.T) {
	items := []dockclient.NetworkDTO{{Name: "b-net"}, {Name: "a-net"}, {Name: "c-net"}}
	sortNetworks(items)
	if items[0].Name != "a-net" || items[1].Name != "b-net" || items[2].Name != "c-net" {
		t.Fatalf("自定义网络应按名称升序, got %v", items)
	}
}

// TestNormalizeCreateNetworkInput 名称 trim 后必填，驱动缺省回退 bridge。
func TestNormalizeCreateNetworkInput(t *testing.T) {
	t.Run("空名称报错", func(t *testing.T) {
		if _, err := normalizeCreateNetworkInput(CreateNetworkInput{Name: "   "}); !errors.Is(err, ErrNetworkNameRequired) {
			t.Fatalf("空名称应返回 ErrNetworkNameRequired, got %v", err)
		}
	})
	t.Run("名称去空白且驱动默认 bridge", func(t *testing.T) {
		got, err := normalizeCreateNetworkInput(CreateNetworkInput{Name: "  app-net  "})
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if got.Name != "app-net" {
			t.Fatalf("名称应 trim, got %q", got.Name)
		}
		if got.Driver != "bridge" {
			t.Fatalf("空驱动应默认 bridge, got %q", got.Driver)
		}
	})
	t.Run("显式驱动保留", func(t *testing.T) {
		got, err := normalizeCreateNetworkInput(CreateNetworkInput{Name: "swarm-net", Driver: "overlay"})
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if got.Driver != "overlay" {
			t.Fatalf("显式驱动应保留, got %q", got.Driver)
		}
	})
	t.Run("开启 IPv6 且子网合法时保留", func(t *testing.T) {
		got, err := normalizeCreateNetworkInput(CreateNetworkInput{
			Name: "v6-net", EnableIPv6: true, IPv6Subnet: "  fd00:1::/64  ",
		})
		if err != nil {
			t.Fatalf("合法 IPv6 子网不应报错: %v", err)
		}
		if !got.EnableIPv6 || got.IPv6Subnet != "fd00:1::/64" {
			t.Fatalf("IPv6 开关与 trim 后子网应保留, got %+v", got)
		}
	})
	t.Run("未开启 IPv6 时子网被清空", func(t *testing.T) {
		got, err := normalizeCreateNetworkInput(CreateNetworkInput{
			Name: "v4-net", IPv6Subnet: "fd00:1::/64",
		})
		if err != nil {
			t.Fatalf("不应报错: %v", err)
		}
		if got.IPv6Subnet != "" {
			t.Fatalf("未开 IPv6 时子网必须清空, got %q", got.IPv6Subnet)
		}
	})
	t.Run("开启 IPv6 但子网非法时报错", func(t *testing.T) {
		if _, err := normalizeCreateNetworkInput(CreateNetworkInput{
			Name: "bad-net", EnableIPv6: true, IPv6Subnet: "172.19.0.0/16",
		}); !errors.Is(err, ErrNetworkInvalidIPv6Subnet) {
			t.Fatalf("IPv4 网段应返回 ErrNetworkInvalidIPv6Subnet, got %v", err)
		}
	})
}

// TestValidateIPv6Subnet IPv6 CIDR 校验：ULA/公网 IPv6 放行，IPv4 段与畸形写法拒绝。
func TestValidateIPv6Subnet(t *testing.T) {
	accept := []string{
		"fd00:1::/64",   // ULA 私有地址段（多节点规划常用）
		"2001:db8::/32", // 文档保留公网段
		"fe80::/10",     // 链路本地
		"::/0",          // 默认路由写法，语法合法
	}
	for _, subnet := range accept {
		if err := validateIPv6Subnet(subnet); err != nil {
			t.Fatalf("IPv6 子网 %q 应放行, got %v", subnet, err)
		}
	}
	reject := []string{
		"172.19.0.0/16", // 误填 IPv4
		"10.0.0.0/8",    // 误填 IPv4
		"fd00:1::",      // 缺掩码
		"not-a-cidr",    // 完全非法
		"fd00:1::/129",  // 掩码越界
		"",              // 空串交给调用方判断，这里直接校验应报错
	}
	for _, subnet := range reject {
		if err := validateIPv6Subnet(subnet); !errors.Is(err, ErrNetworkInvalidIPv6Subnet) {
			t.Fatalf("非法子网 %q 应返回 ErrNetworkInvalidIPv6Subnet, got %v", subnet, err)
		}
	}
}

// TestValidateNetworkRemovalBuiltIn TR-8.1：三个内置网络删除必须全部被拒。
func TestValidateNetworkRemovalBuiltIn(t *testing.T) {
	for _, name := range []string{"bridge", "host", "none"} {
		detail := dockclient.NetworkDetailDTO{
			NetworkDTO: dockclient.NetworkDTO{Name: name, BuiltIn: true},
		}
		err := validateNetworkRemoval(detail)
		if !errors.Is(err, ErrNetworkBuiltIn) {
			t.Fatalf("内置网络 %s 应返回 ErrNetworkBuiltIn, got %v", name, err)
		}
	}
}

// TestValidateNetworkRemovalInUse TR-8.1：占用网络删除被拒，错误信息必须含占用数量。
func TestValidateNetworkRemovalInUse(t *testing.T) {
	detail := dockclient.NetworkDetailDTO{
		NetworkDTO: dockclient.NetworkDTO{Name: "app-net", BuiltIn: false},
		AttachedContainers: []dockclient.NetworkContainerDTO{
			{ID: "c1"}, {ID: "c2"}, {ID: "c3"},
		},
	}
	err := validateNetworkRemoval(detail)
	if !errors.Is(err, ErrNetworkInUse) {
		t.Fatalf("占用网络应返回 ErrNetworkInUse, got %v", err)
	}
	if !strings.Contains(err.Error(), "3") {
		t.Fatalf("错误信息应包含占用容器数 3, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "app-net") {
		t.Fatalf("错误信息应包含网络名, got %q", err.Error())
	}
}

// TestValidateNetworkRemovalFree 无占用的自定义网络允许删除。
func TestValidateNetworkRemovalFree(t *testing.T) {
	detail := dockclient.NetworkDetailDTO{
		NetworkDTO:         dockclient.NetworkDTO{Name: "app-net", BuiltIn: false},
		AttachedContainers: []dockclient.NetworkContainerDTO{},
	}
	if err := validateNetworkRemoval(detail); err != nil {
		t.Fatalf("无占用自定义网络应允许删除, got %v", err)
	}
}

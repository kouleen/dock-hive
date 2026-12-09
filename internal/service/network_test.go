package service

import (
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

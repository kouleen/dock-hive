package service

import (
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/go-connections/nat"
)

// TestBuildContainerConfigImageRequired 镜像为必填，空值必须在接触 Docker 客户端前拦截。
func TestBuildContainerConfigImageRequired(t *testing.T) {
	if _, _, err := buildContainerConfig(CreateContainerInput{Image: "  "}); err == nil {
		t.Fatal("空镜像应返回错误")
	}
}

// TestBuildContainerConfigPorts 锁定端口组装契约：同时声明 ExposedPorts 与 PortBindings，
// 协议缺省回退 tcp，主机 IP/端口原样透传。
func TestBuildContainerConfigPorts(t *testing.T) {
	in := CreateContainerInput{
		Image: "nginx:1.27",
		Ports: []PortInput{
			{HostIP: "0.0.0.0", HostPort: "8080", ContainerPort: "80"}, // 缺省协议
			{HostIP: "", HostPort: "53", ContainerPort: "53", Protocol: "udp"},
			{ContainerPort: ""}, // 空白占位行应被跳过
		},
	}
	cfg, hostCfg, err := buildContainerConfig(in)
	if err != nil {
		t.Fatalf("组装失败: %v", err)
	}
	tcp80, err := nat.NewPort("tcp", "80")
	if err != nil {
		t.Fatal(err)
	}
	udp53, err := nat.NewPort("udp", "53")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.ExposedPorts[tcp80]; !ok {
		t.Fatal("ExposedPorts 应包含 80/tcp")
	}
	if _, ok := cfg.ExposedPorts[udp53]; !ok {
		t.Fatal("ExposedPorts 应包含 53/udp")
	}
	bind := hostCfg.PortBindings[tcp80]
	if len(bind) != 1 || bind[0].HostPort != "8080" || bind[0].HostIP != "0.0.0.0" {
		t.Fatalf("80/tcp 绑定异常: %+v", bind)
	}
	if len(hostCfg.PortBindings) != 2 {
		t.Fatalf("空白行不应产生绑定，实际端口键数量=%d", len(hostCfg.PortBindings))
	}
}

// TestBuildContainerConfigBinds 卷挂载按 host:container[:ro] 组装，不完整的行跳过。
func TestBuildContainerConfigBinds(t *testing.T) {
	in := CreateContainerInput{
		Image: "redis:7",
		Binds: []BindInput{
			{HostPath: "/data", ContainerPath: "/var/lib/redis"},
			{HostPath: "/etc/redis.conf", ContainerPath: "/etc/redis.conf", ReadOnly: true},
			{HostPath: "/only-host"}, // 缺容器路径，跳过
		},
	}
	_, hostCfg, err := buildContainerConfig(in)
	if err != nil {
		t.Fatalf("组装失败: %v", err)
	}
	want := map[string]bool{
		"/data:/var/lib/redis":               false,
		"/etc/redis.conf:/etc/redis.conf:ro": true,
	}
	if len(hostCfg.Binds) != len(want) {
		t.Fatalf("binds 数量=%d, 内容=%v", len(hostCfg.Binds), hostCfg.Binds)
	}
	for _, b := range hostCfg.Binds {
		if _, ok := want[b]; !ok {
			t.Fatalf("意外的 bind: %s", b)
		}
	}
}

// TestResolveContainerNetworks 多网络归一化：数组优先、去空白去重保序、回退与默认值。
func TestResolveContainerNetworks(t *testing.T) {
	cases := []struct {
		name string
		in   CreateContainerInput
		want []string
	}{
		{"数组去重去空白并保序",
			CreateContainerInput{Networks: []string{" app-net ", "bridge", "app-net", ""}},
			[]string{"app-net", "bridge"}},
		{"数组为空回退单值 network_mode",
			CreateContainerInput{NetworkMode: "host"},
			[]string{"host"}},
		{"两者皆空默认 bridge",
			CreateContainerInput{},
			[]string{"bridge"}},
		{"数组存在时忽略 network_mode",
			CreateContainerInput{Networks: []string{"a", "b"}, NetworkMode: "host"},
			[]string{"a", "b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveContainerNetworks(tc.in)
			if err != nil {
				t.Fatalf("不应报错: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("期望 %v, got %v", tc.want, got)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("顺序/内容期望 %v, got %v", tc.want, got)
				}
			}
		})
	}
}

// TestResolveContainerNetworksExclusive host/none 独占网络不能与其他网络混用，但可单独使用。
func TestResolveContainerNetworksExclusive(t *testing.T) {
	if _, err := resolveContainerNetworks(CreateContainerInput{
		Networks: []string{"host", "app-net"},
	}); err == nil {
		t.Fatal("host 与其他网络混用应报错")
	}
	if _, err := resolveContainerNetworks(CreateContainerInput{
		Networks: []string{"bridge", "none"},
	}); err == nil {
		t.Fatal("none 与 bridge 混用应报错")
	}
	got, err := resolveContainerNetworks(CreateContainerInput{Networks: []string{"none"}})
	if err != nil || len(got) != 1 || got[0] != "none" {
		t.Fatalf("none 单独使用应合法, got %v err=%v", got, err)
	}
}

// TestBuildContainerConfigPrimaryNetwork 主网络取 networks 首个写入 NetworkMode。
func TestBuildContainerConfigPrimaryNetwork(t *testing.T) {
	_, hostCfg, err := buildContainerConfig(CreateContainerInput{
		Image:    "nginx",
		Networks: []string{"app-net", "bridge"},
	})
	if err != nil {
		t.Fatalf("组装失败: %v", err)
	}
	if string(hostCfg.NetworkMode) != "app-net" {
		t.Fatalf("主网络应为 networks 首个 app-net, got %s", hostCfg.NetworkMode)
	}
}

// TestParseRestartPolicy 白名单映射，空值默认 no，非法值报错而非静默吞掉。
func TestParseRestartPolicy(t *testing.T) {
	cases := map[string]container.RestartPolicyMode{
		"":               container.RestartPolicyDisabled,
		"no":             container.RestartPolicyDisabled,
		"always":         container.RestartPolicyAlways,
		"unless-stopped": container.RestartPolicyUnlessStopped,
		"on-failure":     container.RestartPolicyOnFailure,
	}
	for raw, want := range cases {
		got, err := parseRestartPolicy(raw)
		if err != nil {
			t.Fatalf("策略 %q 不应报错: %v", raw, err)
		}
		if got.Name != want {
			t.Fatalf("策略 %q 映射=%s, want %s", raw, got.Name, want)
		}
	}
	if _, err := parseRestartPolicy("bogus"); err == nil {
		t.Fatal("非法重启策略应报错")
	}
}

// TestBuildContainerConfigDefaultsAndCleaning 网络缺省 bridge，多行输入丢弃空行，开关字段透传。
func TestBuildContainerConfigDefaultsAndCleaning(t *testing.T) {
	in := CreateContainerInput{
		Image:      "alpine",
		Env:        []string{"A=1", "  ", "B=2"},
		Cmd:        []string{"sh", "-c", "echo hi", ""},
		Tty:        true,
		OpenStdin:  true,
		AutoRemove: true,
		WorkingDir: "/app",
		User:       "1000:1000",
		Labels:     map[string]string{"k": "v"},
	}
	cfg, hostCfg, err := buildContainerConfig(in)
	if err != nil {
		t.Fatalf("组装失败: %v", err)
	}
	if string(hostCfg.NetworkMode) != "bridge" {
		t.Fatalf("网络模式应默认 bridge, got %s", hostCfg.NetworkMode)
	}
	if len(cfg.Env) != 2 || cfg.Env[0] != "A=1" || cfg.Env[1] != "B=2" {
		t.Fatalf("env 空行清洗异常: %v", cfg.Env)
	}
	if len(cfg.Cmd) != 3 {
		t.Fatalf("cmd 空行清洗异常: %v", cfg.Cmd)
	}
	if !cfg.Tty || !cfg.OpenStdin || !hostCfg.AutoRemove {
		t.Fatal("开关字段应原样透传")
	}
	if cfg.WorkingDir != "/app" || cfg.User != "1000:1000" || cfg.Labels["k"] != "v" {
		t.Fatalf("工作目录/用户/标签透传异常: %+v", cfg)
	}
}

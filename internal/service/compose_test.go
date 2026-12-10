package service

import (
	"strings"
	"testing"

	"github.com/docker/docker/api/types"
)

// TestShellQuote 单引号转义必须把内部单引号拆成 '\”，且整体被单引号包裹，
// 保证含 shell 元字符的外部输入在命令行里始终是单一字面量。
func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"nginx":                "'nginx'",
		"/opt/app/compose.yml": "'/opt/app/compose.yml'",
		"a'b":                  "'a'\\''b'",
		"; rm -rf /":           "'; rm -rf /'",
		"$(reboot)":            "'$(reboot)'",
		"`id`":                 "'`id`'",
		"a&&b|c":               "'a&&b|c'",
	}
	for in, want := range cases {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q，期望 %q", in, got, want)
		}
	}
}

// TestValidateComposePath 只接受非空绝对路径，拒绝相对路径与控制字符。
func TestValidateComposePath(t *testing.T) {
	good := []string{"/opt/app/docker-compose.yml", "/root/a b/c.yaml", "/compose.yml"}
	for _, p := range good {
		if err := validateComposePath(p); err != nil {
			t.Errorf("合法路径 %q 被拒绝: %v", p, err)
		}
	}
	bad := []string{"", "  ", "compose.yml", "./compose.yml", "../compose.yml", "/opt/a\nb.yml", "/opt/a\rb.yml"}
	for _, p := range bad {
		if err := validateComposePath(p); err == nil {
			t.Errorf("非法路径 %q 应被拒绝却通过", p)
		}
	}
}

// TestBuildComposeCommand 校验白名单动作、-f/-p 拼装顺序、up 后台化与全量转义。
func TestBuildComposeCommand(t *testing.T) {
	t.Run("up 单文件后台化", func(t *testing.T) {
		cmd, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "up",
			Files:  []string{"/opt/app/compose.yml"},
		})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		want := "docker compose -f '/opt/app/compose.yml' up -d"
		if cmd != want {
			t.Fatalf("cmd=%q，期望 %q", cmd, want)
		}
	})

	t.Run("多文件+项目名+服务限定", func(t *testing.T) {
		cmd, err := buildComposeCommand("docker-compose", ComposeActionInput{
			Action:   "down",
			Project:  "web",
			Files:    []string{"/a/base.yml", "/a/override.yml"},
			Services: []string{"api", "worker"},
		})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		want := "docker-compose -p 'web' -f '/a/base.yml' -f '/a/override.yml' down 'api' 'worker'"
		if cmd != want {
			t.Fatalf("cmd=%q，期望 %q", cmd, want)
		}
	})

	t.Run("down 不带 -d 也不带 -v", func(t *testing.T) {
		cmd, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "down",
			Files:  []string{"/a/compose.yml"},
		})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		if strings.Contains(cmd, " -d") {
			t.Errorf("down 不应包含 -d: %s", cmd)
		}
		if strings.Contains(cmd, "-v") {
			t.Errorf("down 出于数据卷保护不应包含 -v: %s", cmd)
		}
	})

	t.Run("config 与 pull 在白名单内", func(t *testing.T) {
		for _, act := range []string{"config", "pull", "up", "down"} {
			if _, err := buildComposeCommand("docker compose", ComposeActionInput{
				Action: act, Files: []string{"/a/compose.yml"},
			}); err != nil {
				t.Errorf("动作 %s 应在白名单内: %v", act, err)
			}
		}
	})

	t.Run("拒绝非白名单动作", func(t *testing.T) {
		if _, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "run", Files: []string{"/a/compose.yml"},
		}); err == nil {
			t.Fatal("动作 run 应被白名单拒绝")
		}
		// start/stop/restart 属 SDK 项目级动作，不在 CLI 白名单。
		if _, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "restart", Files: []string{"/a/compose.yml"},
		}); err == nil {
			t.Fatal("CLI 端点不应接受 restart（由 SDK 项目级承接）")
		}
	})

	t.Run("无文件拒绝", func(t *testing.T) {
		if _, err := buildComposeCommand("docker compose", ComposeActionInput{Action: "up"}); err == nil {
			t.Fatal("无 compose 文件应报错")
		}
	})

	t.Run("相对路径拒绝", func(t *testing.T) {
		if _, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "up", Files: []string{"compose.yml"},
		}); err == nil {
			t.Fatal("相对路径应报错")
		}
	})
}

// TestBuildComposeCommandInjection 注入 payload 必须被 shellQuote 封成字面量，
// 命令中不得出现未转义的命令分隔符。
func TestBuildComposeCommandInjection(t *testing.T) {
	payloads := []string{
		"/opt/a.yml; rm -rf /",
		"/opt/a.yml && reboot",
		"/opt/a.yml | cat /etc/passwd",
		"/opt/a.yml\nrm -rf /",
	}
	for _, p := range payloads {
		_, err := buildComposeCommand("docker compose", ComposeActionInput{Action: "up", Files: []string{p}})
		// 含换行的路径被 validateComposePath 拒；其余应通过但被单引号包裹。
		if strings.ContainsAny(p, "\n\r") {
			if err == nil {
				t.Errorf("含换行路径 %q 应被拒绝", p)
			}
			continue
		}
		if err != nil {
			t.Fatalf("路径 %q 意外报错: %v", p, err)
		}
	}

	// 项目名/服务名注入：单引号包裹后元字符失效。
	cmd, err := buildComposeCommand("docker compose", ComposeActionInput{
		Action:   "up",
		Project:  "p;reboot",
		Files:    []string{"/a.yml"},
		Services: []string{"web; rm -rf /"},
	})
	if err != nil {
		t.Fatalf("构造失败: %v", err)
	}
	if !strings.Contains(cmd, "'p;reboot'") || !strings.Contains(cmd, "'web; rm -rf /'") {
		t.Fatalf("注入内容未被单引号包裹: %s", cmd)
	}
}

// TestSplitConfigFiles 解析逗号分隔路径，容忍空格与空段。
func TestSplitConfigFiles(t *testing.T) {
	got := splitConfigFiles("/a/base.yml, /a/override.yml ,")
	want := []string{"/a/base.yml", "/a/override.yml"}
	if len(got) != len(want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 项 got=%q want=%q", i, got[i], want[i])
		}
	}
	if splitConfigFiles("") != nil {
		t.Fatal("空输入应返回 nil")
	}
}

// composeContainer 构造带 compose label 的测试容器。
func composeContainer(id, name, project, service, state string, labels map[string]string) types.Container {
	if labels == nil {
		labels = map[string]string{}
	}
	labels[labelComposeProject] = project
	if service != "" {
		labels[labelComposeService] = service
	}
	return types.Container{
		ID:     id,
		Names:  []string{"/" + name},
		Image:  "nginx:latest",
		State:  state,
		Status: state + " status",
		Labels: labels,
	}
}

// TestAggregateComposeProjects 验证 label 聚合：忽略独立容器、状态归并、config_files 解析与排序。
func TestAggregateComposeProjects(t *testing.T) {
	list := []types.Container{
		// 无 compose label 的独立容器，必须被忽略。
		{ID: "standalone", Names: []string{"/alone"}, State: "running", Labels: map[string]string{}},
		composeContainer("id1", "zeta-web-1", "zeta", "web", "running", map[string]string{
			labelComposeWorkingDir:  "/opt/zeta",
			labelComposeConfigFiles: "/opt/zeta/compose.yml",
		}),
		composeContainer("id2", "zeta-db-1", "zeta", "db", "exited", nil),
		composeContainer("id3", "alpha-api-1", "alpha", "api", "running", map[string]string{
			labelComposeConfigFiles: "/opt/a/base.yml,/opt/a/override.yml",
		}),
	}
	projects := aggregateComposeProjects(list)
	if len(projects) != 2 {
		t.Fatalf("应聚合出 2 个项目，实际 %d: %+v", len(projects), projects)
	}
	// 名字排序：alpha 在前。
	if projects[0].Name != "alpha" || projects[1].Name != "zeta" {
		t.Fatalf("项目排序错误: %s, %s", projects[0].Name, projects[1].Name)
	}
	alpha := projects[0]
	if alpha.Status != "running" || alpha.TotalCount != 1 || alpha.RunningCount != 1 {
		t.Fatalf("alpha 聚合错误: %+v", alpha)
	}
	if len(alpha.ConfigFiles) != 2 || alpha.ConfigFiles[1] != "/opt/a/override.yml" {
		t.Fatalf("alpha config_files 解析错误: %v", alpha.ConfigFiles)
	}
	zeta := projects[1]
	if zeta.Status != "partial" || zeta.TotalCount != 2 || zeta.RunningCount != 1 {
		t.Fatalf("zeta 应为 partial(1/2): %+v", zeta)
	}
	if zeta.WorkingDir != "/opt/zeta" {
		t.Fatalf("zeta working_dir 错误: %s", zeta.WorkingDir)
	}

	// 全部停止 → stopped。
	stopped := aggregateComposeProjects([]types.Container{
		composeContainer("x", "p-a-1", "p", "a", "exited", nil),
		composeContainer("y", "p-b-1", "p", "b", "created", nil),
	})
	if stopped[0].Status != "stopped" {
		t.Fatalf("全停项目应为 stopped，实际 %s", stopped[0].Status)
	}
}

// TestExtractComposeServices 过滤指定项目并按服务名排序，短 ID 截断、容器名去前导斜杠。
func TestExtractComposeServices(t *testing.T) {
	longID := "0123456789abcdef0123456789abcdef"
	list := []types.Container{
		composeContainer(longID, "p-web-1", "p", "web", "running", nil),
		composeContainer("cid2", "p-db-1", "p", "db", "exited", nil),
		composeContainer("cid3", "other-x-1", "other", "x", "running", nil),
	}
	services := extractComposeServices(list, "p")
	if len(services) != 2 {
		t.Fatalf("应取到项目 p 的 2 个服务，实际 %d", len(services))
	}
	if services[0].Service != "db" || services[1].Service != "web" {
		t.Fatalf("应按服务名排序 db 在前: %s, %s", services[0].Service, services[1].Service)
	}
	web := services[1]
	if web.ShortID != "0123456789ab" {
		t.Fatalf("短 ID 截断错误: %s", web.ShortID)
	}
	if web.ContainerName != "p-web-1" {
		t.Fatalf("容器名应去前导斜杠: %s", web.ContainerName)
	}
	if !web.Running || services[0].Running {
		t.Fatalf("Running 标记错误: web=%v db=%v", web.Running, services[0].Running)
	}
}

// TestTruncateID 短 ID 边界：不足 12 位原样返回。
func TestTruncateID(t *testing.T) {
	if got := truncateID("0123456789abcdef"); got != "0123456789ab" {
		t.Fatalf("got=%s", got)
	}
	if got := truncateID("short"); got != "short" {
		t.Fatalf("短串应原样返回，got=%s", got)
	}
}

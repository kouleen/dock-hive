package service

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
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

// TestBuildComposeCommandEnvFile 可选 --env-file：留空不出现该选项；
// 非空时作为顶层选项放在 action 之前，且同样强制绝对路径 + 单引号转义。
func TestBuildComposeCommandEnvFile(t *testing.T) {
	t.Run("未提供 env 文件时不出现选项", func(t *testing.T) {
		cmd, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "up", Files: []string{"/a/compose.yml"},
		})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		if strings.Contains(cmd, "env-file") {
			t.Fatalf("EnvFile 留空时命令不应包含 --env-file: %s", cmd)
		}
	})

	t.Run("提供 env 文件时位于 action 之前", func(t *testing.T) {
		cmd, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action:  "config",
			Files:   []string{"/a/compose.yml"},
			EnvFile: "/a/.env",
		})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		want := "docker compose -f '/a/compose.yml' --env-file '/a/.env' config"
		if cmd != want {
			t.Fatalf("cmd=%q，期望 %q", cmd, want)
		}
		// --env-file 必须在 action（config）之前，符合 compose 顶层选项位置约定。
		if strings.Index(cmd, "--env-file") > strings.Index(cmd, " config") {
			t.Fatalf("--env-file 应位于 action 之前: %s", cmd)
		}
	})

	t.Run("env 空白字符串等价于未提供", func(t *testing.T) {
		cmd, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "up", Files: []string{"/a/compose.yml"}, EnvFile: "   ",
		})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		if strings.Contains(cmd, "env-file") {
			t.Fatalf("纯空白 EnvFile 应被忽略: %s", cmd)
		}
	})

	t.Run("env 相对路径拒绝", func(t *testing.T) {
		if _, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "up", Files: []string{"/a/compose.yml"}, EnvFile: ".env",
		}); err == nil {
			t.Fatal("env 相对路径应被拒绝")
		}
	})

	t.Run("env 路径注入被转义", func(t *testing.T) {
		cmd, err := buildComposeCommand("docker compose", ComposeActionInput{
			Action: "up", Files: []string{"/a/compose.yml"}, EnvFile: "/a/.env; reboot",
		})
		if err != nil {
			t.Fatalf("含元字符但绝对路径应通过并转义: %v", err)
		}
		if !strings.Contains(cmd, "--env-file '/a/.env; reboot'") {
			t.Fatalf("env 路径未被单引号包裹: %s", cmd)
		}
	})
}

// TestTailOrDefault 空 tail 回退默认行数，显式值（含 all）原样透传。
func TestTailOrDefault(t *testing.T) {
	if got := tailOrDefault(""); got != strconv.Itoa(defaultComposeLogTail) {
		t.Fatalf("空 tail 应回退默认 %d，got=%s", defaultComposeLogTail, got)
	}
	if got := tailOrDefault("   "); got != strconv.Itoa(defaultComposeLogTail) {
		t.Fatalf("空白 tail 应回退默认，got=%s", got)
	}
	if got := tailOrDefault("50"); got != "50" {
		t.Fatalf("显式 tail 应原样透传，got=%s", got)
	}
	if got := tailOrDefault("all"); got != "all" {
		t.Fatalf("all 应原样透传，got=%s", got)
	}
}

// TestSplitLogLines 去尾部多余换行、保留中间空行、空输入返回 nil。
func TestSplitLogLines(t *testing.T) {
	if got := splitLogLines([]byte("")); got != nil {
		t.Fatalf("空输入应返回 nil，got=%v", got)
	}
	if got := splitLogLines([]byte("\n\n")); got != nil {
		t.Fatalf("纯换行应返回 nil，got=%v", got)
	}
	// 尾部所有换行被 TrimRight 去掉，只切出两个非空行。
	got := splitLogLines([]byte("a\nb\n\n"))
	want := []string{"a", "b"}
	if len(got) != len(want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 行 got=%q want=%q", i, got[i], want[i])
		}
	}
	// 中间空行必须保留（Docker 日志本身可能含空行）。
	mid := splitLogLines([]byte("a\n\nb"))
	if len(mid) != 3 || mid[1] != "" {
		t.Fatalf("中间空行应保留，got=%v", mid)
	}
}

// TestRenderComposeLogSections 按服务分节：连续同服务不重复出头，交错输入在切换时出头。
func TestRenderComposeLogSections(t *testing.T) {
	lines := []ComposeLogLine{
		{Service: "web", Stream: "stdout", Line: "web-1"},
		{Service: "web", Stream: "stderr", Line: "web-2"},
		{Service: "db", Stream: "stdout", Line: "db-1"},
		{Service: "web", Stream: "stdout", Line: "web-3"},
	}
	got := RenderComposeLogSections(lines)
	// 切换服务时先输出一个空行做视觉分隔，再输出新分节头。
	want := "===== web =====\nweb-1\nweb-2\n\n===== db =====\ndb-1\n\n===== web =====\nweb-3"
	if got != want {
		t.Fatalf("分节结果不匹配:\ngot=%q\nwant=%q", got, want)
	}
	if RenderComposeLogSections(nil) != "" {
		t.Fatal("空输入应返回空串")
	}
}

// TestSafeLogName 保留安全字符、替换危险字符（含路径分隔符），空/纯符号回退 compose。
func TestSafeLogName(t *testing.T) {
	cases := map[string]string{
		"frp":              "frp",
		"my_app-1.2":       "my_app-1.2",
		"a/b c":            "a-b-c",
		"../../etc/passwd": "etc-passwd", // 点号合法保留，但首部的 . / - 被 Trim 裁掉，杜绝目录穿越形态
		"":                 "compose",
		"///":              "compose",
	}
	for in, want := range cases {
		if got := SafeLogName(in); got != want {
			t.Fatalf("SafeLogName(%q)=%q，want %q", in, got, want)
		}
	}
}

// TestComposeLineSplitter 模拟分包到达：跨 Write 的半行应在补全换行后才输出，
// 末尾无换行的残余由 FlushRemainder 输出，且每行带正确的 service/stream 标签。
func TestComposeLineSplitter(t *testing.T) {
	var got []ComposeLogLine
	w := &composeLineSplitter{
		service: "web",
		stream:  "stderr",
		emit:    func(l ComposeLogLine) { got = append(got, l) },
	}
	// 第一次写入半行，不应产生输出。
	if _, err := w.Write([]byte("partial")); err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("半行不应触发输出，got=%v", got)
	}
	// 补全第一行并带入第二行的一半。
	if _, err := w.Write([]byte("-line1\nline2-begin")); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Line != "partial-line1" {
		t.Fatalf("应只输出完整第一行，got=%v", got)
	}
	if got[0].Service != "web" || got[0].Stream != "stderr" {
		t.Fatalf("服务/流标签错误: %+v", got[0])
	}
	// 残余行（无换行）经 FlushRemainder 输出。
	w.FlushRemainder()
	if len(got) != 2 || got[1].Line != "line2-begin" {
		t.Fatalf("FlushRemainder 应输出残余行，got=%v", got)
	}
	// 已无残余时再次 Flush 不应重复输出。
	w.FlushRemainder()
	if len(got) != 2 {
		t.Fatalf("空残余不应再输出，got=%v", got)
	}
}

// TestExtractRegistryHosts 从 compose YAML 静态识别 registry：显式前缀原样、
// Hub 短名归一空串、插值变量跳过、引号兼容、去重保序、非法引用跳过。
func TestExtractRegistryHosts(t *testing.T) {
	yaml := `
services:
  web:
    image: ghcr.io/kouleen/app:v1
  db:
    image: "nginx:1.27"
  cache:
    image: 'library/redis:7-alpine'
  reg:
    image: registry.example.com:5000/team/api:latest
  dup:
    image: ghcr.io/kouleen/other:v2
  var1:
    image: ${IMAGE}:latest
  var2:
    image: $REGISTRY/x:y
  bad:
    image: "INVALID UPPER:tag"
`
	got := extractRegistryHosts(yaml)
	want := []string{"ghcr.io", "", "registry.example.com:5000"}
	if len(got) != len(want) {
		t.Fatalf("hosts=%v, want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hosts[%d]=%q, want=%q（全量=%v）", i, got[i], want[i], got)
		}
	}

	if hosts := extractRegistryHosts("image: onlyhub:1"); len(hosts) != 1 || hosts[0] != "" {
		t.Fatalf("纯 Hub 短名应归一为空串，got=%v", hosts)
	}
	if hosts := extractRegistryHosts("image: ${ONLY}"); hosts != nil {
		t.Fatalf("纯插值条目应跳过，got=%v", hosts)
	}
	if hosts := extractRegistryHosts(""); hosts != nil {
		t.Fatalf("空文本应返回 nil，got=%v", hosts)
	}
}

// TestBuildComposePullAuthCommand 凭据拉取命令的安全结构：临时 HOME 隔离、stdin 喂密码、
// 脱敏版不含密码、Hub 省略 registry、非法密码与非 pull 动作被拒。
func TestBuildComposePullAuthCommand(t *testing.T) {
	base := ComposeActionInput{
		Action:   "pull",
		Project:  "frp",
		Files:    []string{"/opt/app/compose.yml"},
		Services: []string{"web"},
		Username: "kouleen",
		Password: "s3cr3t-token",
	}

	t.Run("显式 registry 完整结构与脱敏", func(t *testing.T) {
		full, safe, err := buildComposePullAuthCommand("docker compose", base, []string{"ghcr.io"})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		mustContain := []string{
			"set -e",
			`AUTH_DIR=$(mktemp -d)`,
			`trap 'rm -rf "$AUTH_DIR"' EXIT`,
			`HOME="$AUTH_DIR" docker login 'ghcr.io' -u 'kouleen' --password-stdin <<'` + composeAuthHereDoc + "'",
			"s3cr3t-token",
			`HOME="$AUTH_DIR" docker compose -p 'frp' -f '/opt/app/compose.yml' pull 'web'`,
		}
		for _, frag := range mustContain {
			if !strings.Contains(full, frag) {
				t.Errorf("执行版缺少片段 %q\n完整命令:\n%s", frag, full)
			}
		}
		if strings.Contains(safe, "s3cr3t-token") {
			t.Fatalf("脱敏版不得包含密码，safe=\n%s", safe)
		}
		if !strings.Contains(safe, "***") {
			t.Fatalf("脱敏版应以 *** 占位，safe=\n%s", safe)
		}
		// 脱敏版除密码行外结构应与执行版一致。
		if !strings.Contains(safe, `docker login 'ghcr.io'`) || !strings.Contains(safe, "pull 'web'") {
			t.Fatalf("脱敏版结构缺失，safe=\n%s", safe)
		}
	})

	t.Run("Docker Hub 省略 registry 参数", func(t *testing.T) {
		full, _, err := buildComposePullAuthCommand("docker compose", base, nil)
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		if strings.Contains(full, "docker login ''") {
			t.Fatalf("Hub 登录不应带空引号 registry: %s", full)
		}
		if !strings.Contains(full, `docker login -u 'kouleen'`) {
			t.Fatalf("Hub 应省略 registry 直接 login: %s", full)
		}
	})

	t.Run("多 registry 逐个登录且去重输入保留顺序", func(t *testing.T) {
		full, _, err := buildComposePullAuthCommand("docker-compose", base,
			[]string{"ghcr.io", "", "registry.example.com:5000"})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		if strings.Count(full, "docker login") != 3 {
			t.Fatalf("三个 registry 应产生三条 login，got:\n%s", full)
		}
		if !strings.Contains(full, "docker-compose -p 'frp'") {
			t.Fatalf("V1 binary 应原样透传到 pull 命令: %s", full)
		}
	})

	t.Run("密码安全校验", func(t *testing.T) {
		bad := base
		bad.Password = "line1\nline2"
		if _, _, err := buildComposePullAuthCommand("docker compose", bad, []string{"ghcr.io"}); err == nil {
			t.Fatal("含换行的密码必须拒绝")
		}
		bad.Password = "abc" + composeAuthHereDoc + "xyz"
		if _, _, err := buildComposePullAuthCommand("docker compose", bad, []string{"ghcr.io"}); err == nil {
			t.Fatal("含 here-doc 定界符的密码必须拒绝")
		}
	})

	t.Run("非 pull 动作与空用户名拒绝", func(t *testing.T) {
		up := base
		up.Action = "up"
		if _, _, err := buildComposePullAuthCommand("docker compose", up, nil); err == nil {
			t.Fatal("非 pull 动作必须拒绝")
		}
		noUser := base
		noUser.Username = "   "
		if _, _, err := buildComposePullAuthCommand("docker compose", noUser, nil); err == nil {
			t.Fatal("空用户名必须拒绝")
		}
	})

	t.Run("用户名 shell 注入被转义", func(t *testing.T) {
		evil := base
		evil.Username = "a'; rm -rf /; echo '"
		full, safe, err := buildComposePullAuthCommand("docker compose", evil, []string{"ghcr.io"})
		if err != nil {
			t.Fatalf("构造失败: %v", err)
		}
		if strings.Contains(full, "rm -rf /;") && !strings.Contains(full, `'\''`) {
			t.Fatalf("用户名中的单引号必须经 shellQuote 转义:\n%s", full)
		}
		if strings.Contains(safe, "s3cr3t-token") {
			t.Fatal("脱敏版仍泄露密码")
		}
	})
}

// TestDedupStrings 跨文件 registry 合并去重保持首次出现顺序。
func TestDedupStrings(t *testing.T) {
	got := dedupStrings([]string{"ghcr.io", "", "ghcr.io", "a.io", ""})
	want := []string{"ghcr.io", "", "a.io"}
	if len(got) != len(want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got=%v want=%v", got, want)
		}
	}
}

// TestRunComposeCLIStreamGuards 流式 pull 的前置守卫必须在建立任何 SSH 通道前拒绝：
// 非 pull 动作、非 SSH 节点两类，且 onLine 回调一次都不能被触发。
// 真实 SSH 流式链路开发机无 Docker/SSH 无法端到端覆盖，守卫逻辑在此独立验证。
func TestRunComposeCLIStreamGuards(t *testing.T) {
	st, err := store.Open(t.TempDir() + "/compose-stream.db")
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := New(&config.Config{SessionTTL: time.Hour, ComposeTimeout: 30 * time.Second},
		st, dockclient.NewManager(nil), event.New())

	lineCalled := false
	onLine := func(string) { lineCalled = true }

	t.Run("非pull动作被拒绝", func(t *testing.T) {
		_, err := svc.RunComposeCLIStream(context.Background(),
			&model.Node{Mode: model.NodeModeSSH},
			ComposeActionInput{Action: "up"}, onLine)
		if err == nil || !strings.Contains(err.Error(), "流式执行仅支持 pull") {
			t.Fatalf("期望流式仅限 pull 的守卫错误，got=%v", err)
		}
	})

	t.Run("非SSH节点被拒绝", func(t *testing.T) {
		_, err := svc.RunComposeCLIStream(context.Background(),
			&model.Node{Mode: model.NodeModeLocal},
			ComposeActionInput{Action: "pull"}, onLine)
		if err == nil || !strings.Contains(err.Error(), "非 SSH 接入") {
			t.Fatalf("期望非 SSH 节点守卫错误，got=%v", err)
		}
	})

	if lineCalled {
		t.Fatal("守卫路径不应触发任何 onLine 回调")
	}
}

// TestWithMergedStderr 流式 pull 必须用子 shell 包裹整条命令并重定向 stderr：
// 单行匿名命令与多行私有仓库登录脚本都要在最外层合并，保证 compose 写在 stderr 的进度行进入 stdout 管道。
func TestWithMergedStderr(t *testing.T) {
	t.Run("单行命令", func(t *testing.T) {
		got := withMergedStderr("docker compose -f '/a/compose.yml' pull")
		want := "(docker compose -f '/a/compose.yml' pull) 2>&1"
		if got != want {
			t.Fatalf("got=%q，期望 %q", got, want)
		}
	})

	t.Run("多行登录脚本整体包裹", func(t *testing.T) {
		script := "set -e\nAUTH_DIR=$(mktemp -d)\nHOME=\"$AUTH_DIR\" docker compose pull\n"
		got := withMergedStderr(script)
		if !strings.HasPrefix(got, "(set -e\n") {
			t.Fatalf("子 shell 必须在脚本最外层开启: %q", got)
		}
		if !strings.HasSuffix(got, "\n) 2>&1") {
			t.Fatalf("重定向必须作用于整个子 shell，got 后缀: %q", got[strings.LastIndex(got, "\n"):])
		}
		// here-doc 等内部内容必须原样保留，不能被包裹改写。
		if !strings.Contains(got, "docker compose pull") {
			t.Fatalf("脚本内部命令丢失: %q", got)
		}
	})
}

// TestNormalizeStreamLine 非 TTY 进度输出的回车残留必须剥离，普通行原样返回。
func TestNormalizeStreamLine(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"带尾部回车", "Pulling fs layer\r", "Pulling fs layer"},
		{"多个回车", "Downloading\r\r", "Downloading"},
		{"普通行不动", "Pull complete", "Pull complete"},
		{"纯回车清空", "\r", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := normalizeStreamLine(tc.in); got != tc.want {
				t.Fatalf("normalizeStreamLine(%q)=%q，期望 %q", tc.in, got, tc.want)
			}
		})
	}
}

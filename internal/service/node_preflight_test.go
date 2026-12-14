package service

import (
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
)

// TestParseProbeOutput 验证预检脚本输出解析：值内允许 '='、忽略空行与 CR。
func TestParseProbeOutput(t *testing.T) {
	out := "HOSTNAME=node-1\r\nNO_PROXY=a=b,c=d\n\nSOCKET=yes\n"
	f := parseProbeOutput(out)
	if f["HOSTNAME"] != "node-1" {
		t.Fatalf("HOSTNAME = %q", f["HOSTNAME"])
	}
	if f["NO_PROXY"] != "a=b,c=d" {
		t.Fatalf("NO_PROXY 应保留值内等号，实际 %q", f["NO_PROXY"])
	}
	if f["SOCKET"] != "yes" {
		t.Fatalf("SOCKET = %q", f["SOCKET"])
	}
}

// TestPreflightVerdicts 覆盖四类关键结论：未装 Docker、服务未启动、socket 权限不足、就绪。
func TestPreflightVerdicts(t *testing.T) {
	cases := []struct {
		name    string
		rep     PreflightReport
		fields  map[string]string
		verdict string
	}{
		{
			name:    "未安装 Docker 并给出 apt 安装命令",
			rep:     PreflightReport{SSHReachable: true},
			fields:  map[string]string{"PKG_APT": "/usr/bin/apt-get"},
			verdict: PreflightDockerMissing,
		},
		{
			name: "已安装但服务未运行",
			rep: PreflightReport{SSHReachable: true, DockerInstalled: true, Systemd: true,
				ServiceState: "inactive", IsRoot: true, SocketExists: true, SocketAccessible: true},
			fields:  map[string]string{},
			verdict: PreflightDockerStopped,
		},
		{
			name: "非 root 且无权访问 socket",
			rep: PreflightReport{SSHReachable: true, DockerInstalled: true, Systemd: true,
				ServiceActive: true, ServiceState: "active", SocketExists: true,
				SudoAvailable: true, LoginUser: "deploy"},
			fields:  map[string]string{},
			verdict: PreflightPermission,
		},
		{
			name: "就绪",
			rep: PreflightReport{SSHReachable: true, DockerInstalled: true, Systemd: true,
				ServiceActive: true, ServiceState: "active", SocketExists: true, IsRoot: true},
			fields:  map[string]string{},
			verdict: PreflightReady,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rep := c.rep
			finishPreflight(&rep, c.fields)
			if rep.Verdict != c.verdict {
				t.Fatalf("verdict = %q, want %q (summary=%s)", rep.Verdict, c.verdict, rep.Summary)
			}
			if rep.Summary == "" {
				t.Fatal("summary 不应为空")
			}
			if c.verdict == PreflightDockerMissing {
				if rep.Install == nil || len(rep.Install.Steps) == 0 {
					t.Fatal("未安装 Docker 时必须给出安装命令")
				}
				if !strings.HasPrefix(rep.Install.Steps[0], "sudo ") {
					t.Fatalf("非 root 安装命令应带 sudo 前缀，实际 %q", rep.Install.Steps[0])
				}
			}
		})
	}
}

// TestProxyDropinRoundtrip 验证 drop-in 生成与回读一致，三项全空时不生成文件。
func TestProxyDropinRoundtrip(t *testing.T) {
	conf := buildProxyDropin(DaemonConfigInput{
		HTTPProxy:  "http://127.0.0.1:7890",
		HTTPSProxy: "http://127.0.0.1:7890",
		NoProxy:    "localhost,127.0.0.1,.local",
	})
	if !strings.HasPrefix(conf, "[Service]\nEnvironment=") {
		t.Fatalf("drop-in 结构不符合预期: %q", conf)
	}
	if got := proxyEnvValue(conf, "HTTP_PROXY"); got != "http://127.0.0.1:7890" {
		t.Fatalf("HTTP_PROXY = %q", got)
	}
	if got := proxyEnvValue(conf, "HTTPS_PROXY"); got != "http://127.0.0.1:7890" {
		t.Fatalf("HTTPS_PROXY = %q", got)
	}
	if got := proxyEnvValue(conf, "NO_PROXY"); got != "localhost,127.0.0.1,.local" {
		t.Fatalf("NO_PROXY = %q", got)
	}
	if empty := buildProxyDropin(DaemonConfigInput{}); empty != "" {
		t.Fatalf("三项全空应返回空串，实际 %q", empty)
	}
}

// TestDaemonJSONMergeKeepsUnknownKeys 验证合并只动 registry-mirrors，数值键按原始字面量写回。
func TestDaemonJSONMergeKeepsUnknownKeys(t *testing.T) {
	obj, err := parseJSONObject(`{"storage-driver":"overlay2","max-concurrent-downloads":10,"x-big":1234567890123}`)
	if err != nil {
		t.Fatalf("解析失败: %v", err)
	}
	mirrors := mergeRegistryMirrors(obj, []string{" https://a.example ", "https://a.example", "", "https://b.example"})
	if len(mirrors) != 2 {
		t.Fatalf("镜像加速去重去空后应为 2 项，实际 %v", mirrors)
	}
	raw, err := marshalDaemonJSON(obj)
	if err != nil {
		t.Fatalf("序列化失败: %v", err)
	}
	if !strings.Contains(raw, "1234567890123") {
		t.Fatalf("大整数被改写: %s", raw)
	}
	if !strings.Contains(raw, `"storage-driver": "overlay2"`) {
		t.Fatalf("未改动的键丢失: %s", raw)
	}
	keys := preservedDaemonKeys(obj)
	if len(keys) != 3 {
		t.Fatalf("保留键 = %v，应为 3 项且不含 registry-mirrors", keys)
	}
	// 空数组表示删除该项。
	mergeRegistryMirrors(obj, []string{})
	trimmed, _ := marshalDaemonJSON(obj)
	if strings.Contains(trimmed, "registry-mirrors") {
		t.Fatalf("空镜像列表应删除该键: %s", trimmed)
	}
	if daemonJSONValid("{bad json") {
		t.Fatal("非法 JSON 不应通过校验")
	}
}

// TestWriteFileCommandRoundtrip 验证文件写入命令里的 base64 可还原原文（含引号/换行）。
func TestWriteFileCommandRoundtrip(t *testing.T) {
	content := "{\n  \"registry-mirrors\": [\"https://a.example\"]\n}\n"
	cmd := writeFileCommand("sudo -n ", daemonJSONPath, content)
	m := regexp.MustCompile(`'([A-Za-z0-9+/=]{8,})'`).FindStringSubmatch(cmd)
	if m == nil {
		t.Fatalf("命令结构不符合预期: %s", cmd)
	}
	decoded, err := base64.StdEncoding.DecodeString(m[1])
	if err != nil {
		t.Fatalf("base64 解码失败: %v", err)
	}
	if string(decoded) != content {
		t.Fatalf("内容不一致: %q", string(decoded))
	}
	if !strings.Contains(cmd, "sudo -n tee /etc/docker/daemon.json") {
		t.Fatalf("命令未带 sudo tee: %s", cmd)
	}
}

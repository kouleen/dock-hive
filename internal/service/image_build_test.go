package service

import (
	"archive/tar"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kouleen/dock-hive/internal/config"
	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/event"
	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/store"
)

// TestNormalizeBuildTags 标签规整：去空白、去重保序、空列表拒绝、非法字符拒绝。
func TestNormalizeBuildTags(t *testing.T) {
	got, err := normalizeBuildTags([]string{" app:v1 ", "app:v1", "nginx:latest", "", "  "})
	if err != nil {
		t.Fatalf("合法标签应通过: %v", err)
	}
	want := []string{"app:v1", "nginx:latest"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("去重保序结果不符，got=%v want=%v", got, want)
	}
	if _, err := normalizeBuildTags([]string{"  ", ""}); err == nil {
		t.Fatal("全空标签应报错")
	}
	if _, err := normalizeBuildTags([]string{"bad image:v1"}); err == nil {
		t.Fatal("含空格的标签应报错")
	}
	if _, err := normalizeBuildTags([]string{"<none>:<none>"}); err == nil {
		t.Fatal("悬空占位标签应报错")
	}
}

// TestValidateImageReference 通用引用校验边界。
func TestValidateImageReference(t *testing.T) {
	good := []string{"nginx:1.27", "registry.example.com:5000/app/api:v1.2", "library/redis"}
	for _, ref := range good {
		if err := validateImageReference(ref); err != nil {
			t.Errorf("合法引用 %q 被拒绝: %v", ref, err)
		}
	}
	bad := []string{"", "<none>:<none>", "has space:v1", "tab\tname:v1"}
	for _, ref := range bad {
		if err := validateImageReference(ref); err == nil {
			t.Errorf("非法引用 %q 应被拒绝", ref)
		}
	}
}

// TestSafeContextPath 上下文路径消毒：反斜杠归一、绝对路径与 .. 越界必须拒绝。
func TestSafeContextPath(t *testing.T) {
	cases := map[string]string{
		"Dockerfile":       "Dockerfile",
		"sub/../a.txt":     "a.txt",
		"dir\\sub\\app.go": "dir/sub/app.go",
		"./conf/app.conf":  "conf/app.conf",
	}
	for in, want := range cases {
		got, err := safeContextPath(in)
		if err != nil {
			t.Errorf("路径 %q 应放行: %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("safeContextPath(%q)=%q, want %q", in, got, want)
		}
	}
	reject := []string{"", "/etc/passwd", "../secret", "a/../../b", "..", "dir/../../x"}
	for _, in := range reject {
		if _, err := safeContextPath(in); err == nil {
			t.Errorf("危险路径 %q 应被拒绝", in)
		}
	}
}

// readTarEntries 测试辅助：把 tar 字节解为 路径→内容 映射。
func readTarEntries(t *testing.T, raw []byte) map[string]string {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(raw))
	out := map[string]string{}
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		buf := new(bytes.Buffer)
		if _, err := buf.ReadFrom(tr); err != nil {
			t.Fatalf("读取 tar 条目 %s 失败: %v", hdr.Name, err)
		}
		out[hdr.Name] = buf.String()
	}
	return out
}

// TestTarUploadContext 上传上下文打包：条目齐全、内联 Dockerfile 覆盖同名上传文件、
// 路径穿越拒绝、空上下文拒绝。
func TestTarUploadContext(t *testing.T) {
	raw, err := tarUploadContext(map[string][]byte{
		"main.go":       []byte("package main"),
		"conf/app.conf": []byte("k=v"),
		"Dockerfile":    []byte("FROM old"),
	}, "FROM scratch\nCOPY . /\n")
	if err != nil {
		t.Fatalf("打包失败: %v", err)
	}
	entries := readTarEntries(t, raw)
	if entries["main.go"] != "package main" {
		t.Fatalf("main.go 内容不符: %q", entries["main.go"])
	}
	if entries["Dockerfile"] != "FROM scratch\nCOPY . /\n" {
		t.Fatalf("内联 Dockerfile 应覆盖上传条目，实际 %q", entries["Dockerfile"])
	}
	if _, ok := entries["conf/app.conf"]; !ok {
		t.Fatal("子目录条目缺失")
	}

	if _, err := tarUploadContext(map[string][]byte{"../escape": []byte("x")}, ""); err == nil {
		t.Fatal("包含越界路径必须拒绝")
	}
	if _, err := tarUploadContext(nil, "   "); err == nil {
		t.Fatal("空上下文必须拒绝")
	}

	// 体积上限：构造超限文件应报错而非静默截断。
	big := bytes.Repeat([]byte("x"), MaxUploadContextBytes+1)
	if _, err := tarUploadContext(map[string][]byte{"big.bin": big}, ""); err == nil {
		t.Fatal("超过上下文体积上限必须拒绝")
	}
}

// TestEncodeRegistryAuth 凭据编码：匿名返回空串；带用户名时为 base64(JSON) 且字段名遵循 Docker 契约。
func TestEncodeRegistryAuth(t *testing.T) {
	empty, err := encodeRegistryAuth(RegistryCredential{})
	if err != nil || empty != "" {
		t.Fatalf("匿名凭据应编码为空串，got=%q err=%v", empty, err)
	}
	encoded, err := encodeRegistryAuth(RegistryCredential{
		Server:   "registry.example.com",
		Username: "kou",
		Password: "secret",
	})
	if err != nil {
		t.Fatalf("编码失败: %v", err)
	}
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("base64 解码失败: %v", err)
	}
	var cred map[string]string
	if err := json.Unmarshal(decoded, &cred); err != nil {
		t.Fatalf("JSON 解析失败: %v", err)
	}
	if cred["username"] != "kou" || cred["password"] != "secret" || cred["serveraddress"] != "registry.example.com" {
		t.Fatalf("凭据字段不符: %v", cred)
	}
}

// TestRegistryServerFromReference 仓库地址从镜像标签前缀解析：
// 显式 registry（含端口/localhost）原样返回，无前缀短名归一为 Docker Hub 认证地址，非法引用兜底空串。
func TestRegistryServerFromReference(t *testing.T) {
	cases := map[string]string{
		"ghcr.io/kouleen/gateway:latest":         "ghcr.io",
		"registry.example.com:5000/app/api:v1.2": "registry.example.com:5000",
		"localhost:5000/app:latest":              "localhost:5000",
		"nginx:1.27":                             dockerHubAuthServer,
		"library/redis:7-alpine":                 dockerHubAuthServer,
		"nginx":                                  dockerHubAuthServer,
		"  ghcr.io/kouleen/app:v1  ":             "ghcr.io",
		"INVALID UPPER WITH SPACE:tag":           "",
	}
	for ref, want := range cases {
		if got := registryServerFromReference(ref); got != want {
			t.Errorf("registryServerFromReference(%q) = %q, want %q", ref, got, want)
		}
	}
}

// TestBuildTarCommand 远端打包命令必须带 -C 目录且路径经单引号转义。
func TestBuildTarCommand(t *testing.T) {
	cmd := buildTarCommand("/opt/app")
	if !strings.Contains(cmd, "tar -C '/opt/app' -cf - .") {
		t.Fatalf("打包命令不符: %s", cmd)
	}
}

// TestParseBuildStream 构建流解析：stream/aux/error 帧正确转换，error 帧上抛错误，非 JSON 行不致命。
func TestParseBuildStream(t *testing.T) {
	raw := strings.Join([]string{
		`{"stream":"Step 1/2 : FROM scratch\n"}`,
		"not-a-json-line",
		`{"aux":{"ID":"sha256:abcdef"}}`,
		`{"status":"exporting layers","id":"buildx"}`,
		`{"error":"build failed","errorDetail":{"message":"build failed"}}`,
		"",
	}, "\n")
	var msgs []BuildMessage
	log := &logAccumulator{}
	err := parseBuildStream(strings.NewReader(raw), func(m BuildMessage) { msgs = append(msgs, m) }, log)
	if err == nil || err.Error() != "build failed" {
		t.Fatalf("应返回构建错误 build failed，got %v", err)
	}
	var sawAux bool
	for _, m := range msgs {
		if m.AuxID == "sha256:abcdef" {
			sawAux = true
		}
	}
	if !sawAux {
		t.Fatal("aux 镜像 ID 未透传")
	}
	if !strings.Contains(log.String(), "Step 1/2") || !strings.Contains(log.String(), "exporting layers") {
		t.Fatalf("日志累积内容不符: %q", log.String())
	}
	if !strings.Contains(log.String(), "not-a-json-line") {
		t.Fatal("非 JSON 行应原样落入日志，实际缺失")
	}
}

// TestLogAccumulatorTruncation 日志超限后停止追加并给出截断提示。
func TestLogAccumulatorTruncation(t *testing.T) {
	log := &logAccumulator{}
	log.append(strings.Repeat("a", maxBuildLogBytes-10))
	log.append("bbbbbbbbbbbbbbbb")
	if !log.truncated {
		t.Fatal("超限应置截断标记")
	}
	out := log.String()
	if !strings.Contains(out, "已截断") {
		t.Fatal("截断日志应包含提示语")
	}
}

// newBuildTestService 构建带临时 SQLite 的服务，manager 传 nil：构建历史用例不触达 Docker。
func newBuildTestService(t *testing.T) (*store.Store, *Service) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "build.db"))
	if err != nil {
		t.Fatalf("打开测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, New(&config.Config{SessionTTL: time.Hour}, st, dockclient.NewManager(nil), event.New())
}

// TestBuildRecordCRUD 构建记录的分页/详情/删除与 NodeScope 隔离。
func TestBuildRecordCRUD(t *testing.T) {
	st, svc := newBuildTestService(t)
	records := []model.BuildRecord{
		{NodeID: 1, NodeName: "n1", Reference: "app:v1", ContextMode: model.BuildContextRemote, Status: model.BuildStatusSuccess, StartedAt: time.Now()},
		{NodeID: 2, NodeName: "n2", Reference: "app:v2", ContextMode: model.BuildContextUpload, Status: model.BuildStatusFailed, StartedAt: time.Now()},
	}
	for i := range records {
		records[i].Tags = `["` + records[i].Reference + `"]`
		if err := st.DB.Create(&records[i]).Error; err != nil {
			t.Fatalf("写入构建记录失败: %v", err)
		}
	}

	// admin 全量可见，按 id 倒序。
	all, total, err := svc.ListBuildRecords(&NodeScope{All: true}, BuildRecordFilter{Page: 1, PageSize: 10})
	if err != nil {
		t.Fatalf("查询失败: %v", err)
	}
	if total != 2 || len(all) != 2 {
		t.Fatalf("admin 应见 2 条，got total=%d len=%d", total, len(all))
	}
	if all[0].Reference != "app:v2" {
		t.Fatalf("应按 id 倒序，首条 got=%s", all[0].Reference)
	}
	if len(all[0].TagList) != 1 || all[0].TagList[0] != "app:v2" {
		t.Fatalf("TagList 回填不符: %v", all[0].TagList)
	}

	// 状态过滤。
	success, total, err := svc.ListBuildRecords(&NodeScope{All: true}, BuildRecordFilter{Status: model.BuildStatusSuccess})
	if err != nil || total != 1 || len(success) != 1 || success[0].Reference != "app:v1" {
		t.Fatalf("成功状态过滤不符: total=%d err=%v", total, err)
	}

	// 非 admin scope 仅见节点 1。
	scoped, total, err := svc.ListBuildRecords(&NodeScope{IDs: map[uint]struct{}{1: {}}}, BuildRecordFilter{})
	if err != nil || total != 1 || scoped[0].NodeID != 1 {
		t.Fatalf("scope 隔离结果不符: total=%d err=%v", total, err)
	}
	if _, err := svc.GetBuildRecord(&NodeScope{IDs: map[uint]struct{}{1: {}}}, records[1].ID); err == nil {
		t.Fatal("越权访问节点 2 的记录应被拒绝")
	}

	// 详情与删除。
	got, err := svc.GetBuildRecord(&NodeScope{All: true}, records[0].ID)
	if err != nil || got.Reference != "app:v1" {
		t.Fatalf("详情查询失败: %v", err)
	}
	if err := svc.DeleteBuildRecord(&NodeScope{All: true}, records[0].ID); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	if _, err := svc.GetBuildRecord(&NodeScope{All: true}, records[0].ID); err == nil {
		t.Fatal("删除后应查不到")
	}
}

// TestBuildImageValidation 构建前置校验失败时不触达 daemon（manager 为 nil 也安全）。
func TestBuildImageValidation(t *testing.T) {
	_, svc := newBuildTestService(t)
	node := &model.Node{ID: 9, Name: "local-node", Mode: model.NodeModeLocal}
	if _, err := svc.BuildImage(t.Context(), node, BuildOptions{
		ContextMode: model.BuildContextUpload,
		Tags:        nil,
		Files:       map[string][]byte{"Dockerfile": []byte("FROM scratch")},
	}, nil); err == nil {
		t.Fatal("空标签必须报错")
	}
	if _, err := svc.BuildImage(t.Context(), node, BuildOptions{
		ContextMode: "weird",
		Tags:        []string{"app:v1"},
	}, nil); err == nil {
		t.Fatal("非法上下文模式必须报错")
	}
}

package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/kouleen/dock-hive/internal/model"
	"github.com/kouleen/dock-hive/internal/service"
)

// newSSEEmitter 输出 SSE 公共头并返回帧发射器，构建/推送流共用同一帧协议
// （event: progress/done/error），与镜像拉取端点保持一致。
func newSSEEmitter(c *gin.Context) func(string, interface{}) error {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	c.Writer.Flush()
	return func(eventName string, data interface{}) error {
		payload, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if _, err := c.Writer.Write([]byte("event: " + eventName + "\ndata: " + string(payload) + "\n\n")); err != nil {
			return err
		}
		c.Writer.Flush()
		return nil
	}
}

// firstFormValue 取 multipart 表单中某字段的首个值，缺省返回空串。
func firstFormValue(values map[string][]string, key string) string {
	if vs := values[key]; len(vs) > 0 {
		return vs[0]
	}
	return ""
}

// parseFormTags 表单标签兼容 JSON 数组字符串与换行/逗号分隔两种形态。
func parseFormTags(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var tags []string
	if err := json.Unmarshal([]byte(raw), &tags); err == nil {
		return tags
	}
	return strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == ',' || r == '\r' })
}

// parseFormBuildArgs 解析 JSON 对象形态的构建参数，坏 JSON 返回错误由处理器回 400。
func parseFormBuildArgs(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var args map[string]string
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return nil, err
	}
	return args, nil
}

// parseFormPaths 解析与 files 部件同序的相对路径清单（JSON 数组）。
// Go 1.26 起 mime/multipart 的 Part.FileName() 按 RFC 7578 强制 filepath.Base 消毒，
// 浏览器 FormData 给出的多层相对路径（internal/config/service.go）在服务端只剩基名，
// 目录结构因此改由普通表单字段 paths 传递——表单值不经过文件名消毒。
func parseFormPaths(raw string) ([]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	var paths []string
	if err := json.Unmarshal([]byte(raw), &paths); err != nil {
		return nil, err
	}
	return paths, nil
}

// buildFilesFromForm 把 multipart 表单的 files 部件还原为 相对路径→内容 映射。
// 带 paths 清单时按同序下标配对（数量不一致视为坏请求，避免静默错配）；
// 缺省 paths 时回退部件 filename，兼容尚未强刷的旧前端（Go 1.26 下只剩基名）。
// 路径安全性不在此层承诺，统一由 service 层 safeContextPath 拒绝绝对路径与 .. 穿越。
func buildFilesFromForm(form *multipart.Form) (map[string][]byte, error) {
	headers := form.File["files"]
	paths, err := parseFormPaths(firstFormValue(form.Value, "paths"))
	if err != nil {
		return nil, errors.New("paths 不是合法 JSON 数组")
	}
	if len(paths) > 0 && len(paths) != len(headers) {
		return nil, fmt.Errorf("文件路径清单(%d 个)与上传文件(%d 个)数量不一致，请刷新页面后重试", len(paths), len(headers))
	}
	files := make(map[string][]byte, len(headers))
	for i, fh := range headers {
		rel := fh.Filename
		if len(paths) > 0 {
			rel = paths[i]
		}
		f, err := fh.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(f)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
		files[rel] = data
	}
	return files, nil
}

// buildRemoteRequestBody JSON（远端目录模式）构建请求体。
type buildRemoteRequestBody struct {
	ContextMode    string            `json:"context_mode"`
	ContextDir     string            `json:"context_dir"`
	DockerfilePath string            `json:"dockerfile_path"`
	Tags           []string          `json:"tags"`
	BuildArgs      map[string]string `json:"build_args"`
	NoCache        bool              `json:"no_cache"`
	PullBase       bool              `json:"pull_base"`
	Platform       string            `json:"platform"`
}

// buildImage 镜像构建 SSE 端点，按 Content-Type 分两种入参形态：
//   - application/json：SSH 远端目录模式，面板经 SSH tar 流式构建；
//   - multipart/form-data：本地上传模式，文件走 files 字段，面板 archive/tar 打包。
//
// 校验类错误在 SSE 头写出前回 400；构建开始后的失败以 event:error 帧返回，记录仍落库。
func (h *Handler) buildImage(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}

	var opts service.BuildOptions
	contentType := c.ContentType()
	switch {
	case strings.HasPrefix(contentType, "multipart/form-data"):
		limit := int64(service.MaxUploadContextBytes) + (1 << 20)
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
		if err := c.Request.ParseMultipartForm(limit); err != nil {
			fail(c, http.StatusBadRequest, "解析上传表单失败（上下文总大小不能超过 50 MiB）: "+err.Error())
			return
		}
		form := c.Request.MultipartForm
		args, err := parseFormBuildArgs(firstFormValue(form.Value, "build_args"))
		if err != nil {
			fail(c, http.StatusBadRequest, "build_args 不是合法 JSON 对象")
			return
		}
		files, err := buildFilesFromForm(form)
		if err != nil {
			fail(c, http.StatusBadRequest, "解析上传文件失败: "+err.Error())
			return
		}
		opts = service.BuildOptions{
			ContextMode:      model.BuildContextUpload,
			Tags:             parseFormTags(firstFormValue(form.Value, "tags")),
			BuildArgs:        args,
			NoCache:          firstFormValue(form.Value, "no_cache") == "1",
			PullBase:         firstFormValue(form.Value, "pull_base") == "1",
			Platform:         firstFormValue(form.Value, "platform"),
			Files:            files,
			InlineDockerfile: firstFormValue(form.Value, "inline_dockerfile"),
		}

	case strings.Contains(contentType, "application/json"):
		var body buildRemoteRequestBody
		if err := c.ShouldBindJSON(&body); err != nil {
			fail(c, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
			return
		}
		mode := body.ContextMode
		if mode == "" {
			mode = model.BuildContextRemote
		}
		opts = service.BuildOptions{
			ContextMode:    mode,
			ContextDir:     body.ContextDir,
			DockerfilePath: body.DockerfilePath,
			Tags:           body.Tags,
			BuildArgs:      body.BuildArgs,
			NoCache:        body.NoCache,
			PullBase:       body.PullBase,
			Platform:       body.Platform,
		}

	default:
		fail(c, http.StatusBadRequest, "不支持的 Content-Type，请使用 application/json 或 multipart/form-data")
		return
	}

	emit := newSSEEmitter(c)
	rec, err := h.svc.BuildImage(c.Request.Context(), n, opts, func(msg service.BuildMessage) {
		_ = emit("progress", msg)
	})
	if err != nil {
		// rec 非空表示记录已落库（构建阶段失败），把 id 带给前端便于跳转历史详情。
		_ = emit("error", gin.H{"message": err.Error(), "record": rec})
		return
	}
	_ = emit("done", rec)
}

// pushImage 推送节点上已有镜像到仓库，SSE 帧协议与构建一致；
// 仓库凭据仅在本次请求内存活，build_id 非零时回写构建记录的推送状态。
func (h *Handler) pushImage(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var body struct {
		Reference string `json:"reference"`
		Username  string `json:"username"`
		Password  string `json:"password"`
		BuildID   uint   `json:"build_id"`
	}
	if err := c.ShouldBindJSON(&body); err != nil || strings.TrimSpace(body.Reference) == "" {
		fail(c, http.StatusBadRequest, "镜像引用 reference 不能为空")
		return
	}

	emit := newSSEEmitter(c)
	err := h.svc.PushImage(c.Request.Context(), n, strings.TrimSpace(body.Reference),
		service.RegistryCredential{
			Username: body.Username,
			Password: body.Password,
		}, body.BuildID, func(msg service.BuildMessage) {
			_ = emit("progress", msg)
		})
	if err != nil {
		_ = emit("error", gin.H{"message": err.Error()})
		return
	}
	_ = emit("done", gin.H{"reference": body.Reference, "pushed": true})
}

// listBuilds 分页查询构建历史，响应包裹与审计/告警列表一致：{total,page,page_size,items}。
func (h *Handler) listBuilds(c *gin.Context) {
	scope, valid := h.currentScope(c)
	if !valid {
		return
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("page_size", "10"))
	filter := service.BuildRecordFilter{
		Status:   c.Query("status"),
		Page:     page,
		PageSize: pageSize,
	}
	if raw := c.Query("node_id"); raw != "" {
		if id, err := strconv.ParseUint(raw, 10, 64); err == nil {
			filter.NodeID = uint(id)
		}
	}
	items, total, err := h.svc.ListBuildRecords(scope, filter)
	if err != nil {
		failErr(c, http.StatusInternalServerError, err)
		return
	}
	ok(c, gin.H{"total": total, "page": page, "page_size": filter.PageSize, "items": items})
}

// getBuild 构建记录详情（含完整日志）。
func (h *Handler) getBuild(c *gin.Context) {
	scope, valid := h.currentScope(c)
	if !valid {
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		fail(c, http.StatusBadRequest, "构建记录 ID 非法")
		return
	}
	rec, err := h.svc.GetBuildRecord(scope, uint(id))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "构建记录不存在")
			return
		}
		failErr(c, http.StatusForbidden, err)
		return
	}
	ok(c, rec)
}

// deleteBuild 删除构建记录，不影响节点上已构建的镜像。
func (h *Handler) deleteBuild(c *gin.Context) {
	scope, valid := h.currentScope(c)
	if !valid {
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		fail(c, http.StatusBadRequest, "构建记录 ID 非法")
		return
	}
	if err := h.svc.DeleteBuildRecord(scope, uint(id)); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			fail(c, http.StatusNotFound, "构建记录不存在")
			return
		}
		failErr(c, http.StatusForbidden, err)
		return
	}
	ok(c, gin.H{"deleted": id})
}

// listBuildDir 复用 compose 模块的 SSH 目录列举能力，供构建向导选择远端上下文目录；
// 挂 image:manage，避免与 compose:view 形成权限交叉依赖。
func (h *Handler) listBuildDir(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	entries, err := h.svc.ListNodeDirectory(c.Request.Context(), n, c.Query("dir"))
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, entries)
}

// getBuildFile 经 SSH 读取远端 Dockerfile 文本。
func (h *Handler) getBuildFile(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	view, err := h.svc.ReadComposeFile(c.Request.Context(), n, c.Query("path"))
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, view)
}

// saveBuildFile 经 SSH 安全写入远端 Dockerfile（备份+原子替换+回读校验，与 compose 文件同链路）。
func (h *Handler) saveBuildFile(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	var in service.ComposeFileInput
	if err := c.ShouldBindJSON(&in); err != nil {
		fail(c, http.StatusBadRequest, "请求体不是合法 JSON: "+err.Error())
		return
	}
	result, err := h.svc.WriteComposeFile(c.Request.Context(), n, in)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, result)
}

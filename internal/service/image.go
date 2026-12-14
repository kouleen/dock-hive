package service

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/distribution/reference"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/errdefs"

	"github.com/kouleen/dock-hive/internal/dockclient"
	"github.com/kouleen/dock-hive/internal/model"
)

// PullMessage 镜像拉取过程中的一行进度。
type PullMessage struct {
	Status   string `json:"status"`
	ID       string `json:"id,omitempty"`
	Progress string `json:"progress,omitempty"`
	Error    string `json:"error,omitempty"`
}

// PruneResult 悬空镜像清理结果。
type PruneResult struct {
	Deleted        []image.DeleteResponse `json:"deleted"`
	SpaceReclaimed uint64                 `json:"space_reclaimed"`
}

// ImageUpdateResult 一次「更新镜像」（按原引用重新拉取）的结果。
// Changed 表示标签指向的镜像 ID 确实发生了变化；false 即远端无新版本（already up to date）。
type ImageUpdateResult struct {
	Reference     string `json:"reference"`
	Changed       bool   `json:"changed"`
	AlreadyLatest bool   `json:"already_latest"`
	OldID         string `json:"old_id"`
	NewID         string `json:"new_id"`
	OldShortID    string `json:"old_short_id"`
	NewShortID    string `json:"new_short_id"`
}

// noneImageTag 悬空镜像的占位标签，Docker 对无 tag 镜像统一展示为 <none>:<none>。
const noneImageTag = "<none>:<none>"

// validateUpdateReference 校验「更新镜像」的引用：
// 空引用与悬空占位标签不可拉取；digest 锚定引用（repo@sha256:...）内容不可变，
// 「更新」对其没有语义，一并拒绝，引导用户改用可变 tag。
func validateUpdateReference(ref string) error {
	if ref == "" {
		return errors.New("镜像名不能为空")
	}
	if ref == noneImageTag {
		return errors.New("悬空镜像（<none>）没有可拉取的仓库标签，无法更新")
	}
	if strings.Contains(ref, "@") {
		return errors.New("digest 锚定引用内容不可变，不存在更新语义；请改用可变 tag（如 app:latest）")
	}
	return nil
}

// shortImageID 把 sha256:xxxx 完整 ID 压缩为 12 位短 ID，供结果展示与审计使用。
func shortImageID(id string) string {
	short := strings.TrimPrefix(id, "sha256:")
	if len(short) > 12 {
		return short[:12]
	}
	return short
}

// ListImages 返回节点镜像列表。
func (s *Service) ListImages(ctx context.Context, n *model.Node) ([]dockclient.ImageDTO, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	list, err := cli.ImageList(ctx, image.ListOptions{All: true})
	if err != nil {
		return nil, err
	}
	out := make([]dockclient.ImageDTO, 0, len(list))
	for _, img := range list {
		out = append(out, dockclient.ToImageDTO(img))
	}
	return out, nil
}

// InspectImage 返回单个镜像的完整详情（平台、配置、入口、环境、暴露端口、卷、标签、层信息等）。
// imageID 可传完整 sha256 ID 或镜像引用，与 docker image inspect 同源。
func (s *Service) InspectImage(ctx context.Context, n *model.Node, imageID string) (image.InspectResponse, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return image.InspectResponse{}, err
	}
	return cli.ImageInspect(ctx, imageID)
}

// PullImage 拉取镜像，逐行解析 Docker 返回的 JSON 流并回调进度；
// onProgress 为 nil 时静默消费。出现 error 行时返回错误。
// cred 为可选的私有仓库凭据：Username 为空即匿名拉取，凭据仅在本次请求内存活、不落库。
func (s *Service) PullImage(ctx context.Context, n *model.Node, ref string, cred RegistryCredential, onProgress func(PullMessage)) error {
	if ref == "" {
		return errors.New("镜像名不能为空")
	}
	// 仓库地址从镜像引用解析（标签前缀即 registry），匿名时 encodeRegistryAuth 返回空串。
	cred.Server = registryServerFromReference(ref)
	authBase64, err := encodeRegistryAuth(cred)
	if err != nil {
		return err
	}
	err = s.streamImagePull(ctx, n, ref, authBase64, onProgress)
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.pull", "", err)
	return err
}

// streamImagePull 拉取镜像的无审计内核：建立 Docker 拉取流并逐行解析 JSON 进度。
// 审计由上层 PullImage / UpdateImage 各自记录，避免一次更新写出两条审计。
// authBase64 为 Docker API 契约的 base64 注册中心鉴权头，空串表示匿名拉取。
func (s *Service) streamImagePull(ctx context.Context, n *model.Node, ref, authBase64 string, onProgress func(PullMessage)) error {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return err
	}
	rc, err := cli.ImagePull(ctx, ref, image.PullOptions{RegistryAuth: authBase64})
	if err != nil {
		return err
	}
	defer rc.Close()

	var pullErr error
	scanner := bufio.NewScanner(rc)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			continue
		}
		var msg PullMessage
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		if msg.Error != "" {
			pullErr = errors.New(msg.Error)
		}
		if onProgress != nil {
			onProgress(msg)
		}
	}
	if scanErr := scanner.Err(); scanErr != nil && pullErr == nil {
		pullErr = scanErr
	}
	if pullErr == nil {
		pullErr = ctx.Err()
	}
	return pullErr
}

// UpdateImage 按镜像原有引用重新拉取以更新到仓库最新版本，并通过更新前后两次 inspect
// 的镜像 ID 对比判定是否真的发生变化：
//   - 远端无新版本时 Docker 直接返回 up-to-date，前后 ID 相同 → AlreadyLatest=true；
//   - 标签被移到新镜像时 ID 变化 → Changed=true，旧镜像变为悬空（<none>）但不会被自动删除；
//   - 已在运行的容器仍持有旧镜像，必须重建容器才会切换到新版本（面板只做拉取，不代用户重建）。
func (s *Service) UpdateImage(ctx context.Context, n *model.Node, ref string, cred RegistryCredential, onProgress func(PullMessage)) (*ImageUpdateResult, error) {
	if err := validateUpdateReference(ref); err != nil {
		return nil, err
	}
	cred.Server = registryServerFromReference(ref)
	authBase64, err := encodeRegistryAuth(cred)
	if err != nil {
		return nil, err
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}

	// 更新前基线：镜像来自列表，正常必然可 inspect；失败则不发起拉取，避免无基线可比。
	before, err := cli.ImageInspect(ctx, ref)
	if err != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.update", "baseline=inspect-failed", err)
		return nil, fmt.Errorf("建立更新前镜像基线失败: %w", err)
	}

	pullErr := s.streamImagePull(ctx, n, ref, authBase64, onProgress)
	if pullErr != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.update",
			fmt.Sprintf("old=%s", shortImageID(before.ID)), pullErr)
		return nil, pullErr
	}

	after, err := cli.ImageInspect(ctx, ref)
	if err != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.update",
			fmt.Sprintf("old=%s verify=inspect-failed", shortImageID(before.ID)), err)
		return nil, fmt.Errorf("拉取成功但回读镜像失败: %w", err)
	}

	result := &ImageUpdateResult{
		Reference:     ref,
		OldID:         before.ID,
		NewID:         after.ID,
		OldShortID:    shortImageID(before.ID),
		NewShortID:    shortImageID(after.ID),
		Changed:       before.ID != after.ID,
		AlreadyLatest: before.ID == after.ID,
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.update",
		fmt.Sprintf("changed=%v old=%s new=%s", result.Changed, result.OldShortID, result.NewShortID), nil)
	return result, nil
}

// RemoveImage 删除镜像；force=true 时强制删除（含运行中容器引用）。
func (s *Service) RemoveImage(ctx context.Context, n *model.Node, imageID string, force bool) ([]image.DeleteResponse, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	resp, err := cli.ImageRemove(ctx, imageID, image.RemoveOptions{Force: force, PruneChildren: true})
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, imageID, "image.remove",
		fmt.Sprintf("force=%v", force), err)
	return resp, err
}

// ImageUntagResult 一次「删除标签」的结果：默认只解绑本地引用名，
// 当被删标签是镜像的最后一个引用时 Docker 会连同镜像层一起删除。
type ImageUntagResult struct {
	Reference    string `json:"reference"`
	ImageDeleted bool   `json:"image_deleted"`
}

// normalizeUntagReference 校验待删除标签：必须是明确的 name:tag 本地引用，
// 拒绝空值、悬空占位与 digest 锚定（repo@sha256:... 删除的是整个镜像，不属于「删标签」语义）。
func normalizeUntagReference(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == noneImageTag {
		return "", errors.New("悬空镜像（<none>）没有可删除的标签")
	}
	if err := validateImageReference(ref); err != nil {
		return "", err
	}
	if strings.Contains(ref, "@") {
		return "", errors.New("digest 锚定引用不能按标签删除，请使用 name:tag 形式")
	}
	named, err := reference.ParseNormalizedNamed(ref)
	if err != nil {
		return "", fmt.Errorf("标签引用不合法: %w", err)
	}
	if _, ok := named.(reference.Tagged); !ok {
		return "", errors.New("请提供完整的 name:tag 标签")
	}
	return named.String(), nil
}

// RemoveImageTag 删除镜像的单个标签（docker rmi repo:tag 语义）：
// 只解绑本地引用名，镜像层与其它标签不受影响；若该标签是最后一个引用，
// Docker 会连同镜像一起删除。仍被容器引用的最后一个标签会被 Docker 拒绝，这里翻译为中文提示。
func (s *Service) RemoveImageTag(ctx context.Context, n *model.Node, ref string) (*ImageUntagResult, error) {
	normalized, err := normalizeUntagReference(ref)
	if err != nil {
		return nil, err
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	resp, err := cli.ImageRemove(ctx, normalized, image.RemoveOptions{PruneChildren: true})
	if err != nil {
		if errdefs.IsConflict(err) {
			err = errors.New("该标签是镜像的最后一个引用且仍被容器使用，请先删除相关容器")
		}
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.untag", "", err)
		return nil, err
	}
	result := &ImageUntagResult{Reference: ref}
	for _, item := range resp {
		if item.Deleted != "" {
			result.ImageDeleted = true
		}
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, ref, "image.untag",
		fmt.Sprintf("image_deleted=%v", result.ImageDeleted), nil)
	return result, nil
}

// PruneDanglingImages 清理无 tag 的悬空镜像（<none>）。
func (s *Service) PruneDanglingImages(ctx context.Context, n *model.Node) (*PruneResult, error) {
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	args := filters.NewArgs(filters.Arg("dangling", "true"))
	report, err := cli.ImagesPrune(ctx, args)
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, "<dangling>", "image.prune",
		fmt.Sprintf("deleted=%d space=%d", len(report.ImagesDeleted), report.SpaceReclaimed), err)
	if err != nil {
		return nil, err
	}
	// 没有悬空镜像时 Docker 返回 nil 切片，JSON 会序列化为 null，前端取 .length 会报错；统一为空数组。
	deleted := report.ImagesDeleted
	if deleted == nil {
		deleted = []image.DeleteResponse{}
	}
	return &PruneResult{
		Deleted:        deleted,
		SpaceReclaimed: report.SpaceReclaimed,
	}, nil
}

// ImageTagResult 一次打标签的结果：仅新增本地引用名，不复制层、不产生网络传输。
type ImageTagResult struct {
	Source  string `json:"source"`
	Target  string `json:"target"`
	ShortID string `json:"short_id"`
}

// validateTagTarget 校验并归一化打标签的目标引用：
// 先走通用引用校验，再用 Docker 官方 reference 解析，拒绝非法引用与 digest 锚定
// （tag 目标必须是 name:tag）；缺省 tag 时按 docker tag CLI 语义补 :latest，短名归一为全名。
func validateTagTarget(target string) (string, error) {
	target = strings.TrimSpace(target)
	if err := validateImageReference(target); err != nil {
		return "", err
	}
	if strings.Contains(target, "@") {
		return "", errors.New("目标引用不能是 digest 锚定（repo@sha256:...），请使用 name:tag 形式")
	}
	named, err := reference.ParseNormalizedNamed(target)
	if err != nil {
		return "", fmt.Errorf("目标镜像引用不合法: %w", err)
	}
	// TagNameOnly 对无 tag 引用补 :latest，与 docker tag CLI 行为一致。
	return reference.TagNameOnly(named).String(), nil
}

// TagImage 给节点上已有镜像追加一个本地引用名（docker tag 语义）：
// 仅在本地元数据上新增/重指标签，不复制镜像层、不产生网络传输、不推送仓库；
// 目标标签已存在时会被重新指向源镜像（与 docker tag 的覆盖语义一致），悬空镜像也可借此补名。
func (s *Service) TagImage(ctx context.Context, n *model.Node, source, target string) (*ImageTagResult, error) {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil, errors.New("源镜像 ID 不能为空")
	}
	normalized, err := validateTagTarget(target)
	if err != nil {
		return nil, err
	}
	cli, err := s.manager.Get(ctx, n)
	if err != nil {
		return nil, err
	}
	if err := cli.ImageTag(ctx, source, normalized); err != nil {
		s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, source, "image.tag",
			fmt.Sprintf("target=%s", normalized), err)
		return nil, err
	}
	s.recordAudit(ctx, n.ID, n.Name, model.ResourceImage, source, "image.tag",
		fmt.Sprintf("target=%s", normalized), nil)
	return &ImageTagResult{Source: source, Target: normalized, ShortID: shortImageID(source)}, nil
}

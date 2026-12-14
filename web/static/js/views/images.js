// 镜像管理视图：列表、拉取（实时进度流）、更新、删除、悬空镜像清理。
import { api, getToken, handleUnauthorized } from '../api.js';
import {
  openModal, confirmDialog, toast, escapeHTML, formatBytes, formatTime,
} from '../ui.js';
import { currentNode } from '../store.js';
import { openCreateContainer } from './container-form.js';
import { hasPermission } from '../auth.js';

export const imagesView = {
  async render(el) {
    const node = currentNode();
    if (!node) {
      el.innerHTML = `<div class="empty"><div class="icon">💿</div>
        <div>请先在右上角选择一个节点</div></div>`;
      return;
    }
    const canManage = hasPermission('image:manage');
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">镜像 · ${escapeHTML(node.name)}</div>
          <div class="spacer"></div>
          ${canManage ? `
            <button class="btn" id="btnPrune">清理悬空镜像</button>
            <button class="btn btn-primary" id="btnPull">拉取镜像</button>` : ''}
        </div>
        <div class="panel-body table-wrap">
          <div id="imageTable"><div class="loading">加载中…</div></div>
        </div>
      </div>`;
    // 两个写按钮仅 image:manage 时渲染，只读用户无此元素，判空后再绑定避免 null 异常，
    // 同时与行内「更新/删除」按钮的权限口径保持一致。
    const btnPull = document.getElementById('btnPull');
    const btnPrune = document.getElementById('btnPrune');
    if (btnPull) btnPull.onclick = openPull;
    if (btnPrune) btnPrune.onclick = prune;
    await load();
  },
};

async function load() {
  const node = currentNode();
  const box = document.getElementById('imageTable');
  if (!node || !box) return;
  const canManage = hasPermission('image:manage');
  try {
    const images = await api.get(`/nodes/${node.id}/images`);
    if (!images.length) {
      box.innerHTML = '<div class="empty"><div class="icon">💿</div>该节点还没有镜像</div>';
      return;
    }
    box.innerHTML = `
      <table class="data">
        <thead><tr><th>标签</th><th>镜像 ID</th><th>大小</th><th>创建时间</th><th>引用容器</th><th>操作</th></tr></thead>
        <tbody>
          ${images.map((img) => `
            <tr>
              <td data-label="标签">
                ${img.repo_tags.map((t) => {
                  const removable = canManage && t && t !== '<none>:<none>';
                  return `<span class="tag ${img.dangling ? 'dangling' : ''}">${escapeHTML(t)}${removable
                    ? `<button type="button" class="tag-x" title="删除该标签" aria-label="删除标签 ${escapeHTML(t)}"
                        data-untag="${encodeURIComponent(t)}" data-img="${encodeURIComponent(img.id)}">×</button>`
                    : ''}</span>`;
                }).join('')}
              </td>
              <td data-label="镜像 ID" class="mono">${escapeHTML(img.short_id)}</td>
              <td data-label="大小">${formatBytes(img.size)}</td>
              <td data-label="创建时间">${formatTime(img.created_at)}</td>
              <td data-label="引用容器">${img.containers}</td>
              <td data-label="操作" class="actions-cell">
                <div class="actions">
                  ${hasPermission('container:manage') ? `<button class="btn btn-sm" data-act="run" data-id="${encodeURIComponent(img.id)}">创建容器</button>` : ''}
                  <button class="btn btn-sm" data-act="detail" data-id="${encodeURIComponent(img.id)}">详情</button>
                  ${hasPermission('image:manage') ? `<button class="btn btn-sm" data-act="tag" data-id="${encodeURIComponent(img.id)}">打标签</button>` : ''}
                  ${hasPermission('image:manage') && !img.dangling ? `<button class="btn btn-sm" data-act="update" data-id="${encodeURIComponent(img.id)}">更新</button>` : ''}
                  ${hasPermission('image:manage') && !img.dangling ? `<button class="btn btn-sm" data-act="push" data-id="${encodeURIComponent(img.id)}">推送</button>` : ''}
                  ${hasPermission('image:manage') ? `<button class="btn btn-sm btn-danger" data-act="remove" data-id="${encodeURIComponent(img.id)}">删除</button>` : ''}
                </div>
              </td>
            </tr>`).join('')}
        </tbody>
      </table>`;
    box.querySelectorAll('button[data-id]').forEach((btn) => {
      btn.onclick = () => {
        const target = images.find((x) => encodeURIComponent(x.id) === btn.dataset.id);
        if (btn.dataset.act === 'detail') return openImageDetail(node, target);
        if (btn.dataset.act === 'run') return runFromImage(node, target);
        if (btn.dataset.act === 'tag') return openTag(node, target);
        if (btn.dataset.act === 'update') return updateImage(node, target);
        if (btn.dataset.act === 'push') return openPush(node, target);
        removeImage(btn.dataset.id, target);
      };
    });
    // 标签上的 × 复用同一行数据：按引用名解绑，不经过镜像 ID。
    box.querySelectorAll('button[data-untag]').forEach((btn) => {
      btn.onclick = () => {
        const target = images.find((x) => encodeURIComponent(x.id) === btn.dataset.img);
        untagImage(node, target, decodeURIComponent(btn.dataset.untag));
      };
    });
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

// imageRef 选择可用于创建容器的镜像引用：有 tag 用首个 tag，悬空镜像回退完整 ID。
function imageRef(img) {
  const tag = img.repo_tags && img.repo_tags[0];
  return !tag || tag === '<none>:<none>' ? img.id : tag;
}

// runFromImage 基于镜像打开创建表单，仅预填镜像，其余配置走默认值。
function runFromImage(node, img) {
  openCreateContainer(node, { _title: '基于镜像创建容器', image: imageRef(img) });
}

async function openImageDetail(node, img) {
  const modal = openModal({ title: '镜像详情', body: '<div class="loading">加载中…</div>', wide: true });
  try {
    const d = await api.get(`/nodes/${node.id}/images/inspect?imageId=${encodeURIComponent(img.id)}`);
    const cfg = d.Config || {};
    const tags = d.RepoTags || [];
    const digests = d.RepoDigests || [];
    const platform = `${d.Architecture || '-'}${d.Variant ? '/' + d.Variant : ''} · ${d.Os || '-'}${d.OsVersion ? ' ' + d.OsVersion : ''}`;
    const ports = cfg.ExposedPorts ? Object.keys(cfg.ExposedPorts) : [];
    const vols = cfg.Volumes ? Object.keys(cfg.Volumes) : [];
    const labels = Object.entries(cfg.Labels || {});
    const layers = d.RootFS?.Layers || [];

    modal.bodyEl.innerHTML = `
      <dl class="detail-grid">
        <dt>标签</dt><dd>${tags.length ? tags.map((t) => `<span class="tag">${escapeHTML(t)}</span>`).join(' ') : '-'}</dd>
        <dt>镜像 ID</dt><dd class="mono">${escapeHTML(d.Id || '-')}</dd>
        <dt>平台</dt><dd>${escapeHTML(platform)}</dd>
        <dt>大小</dt><dd>${formatBytes(d.Size)}</dd>
        <dt>创建时间</dt><dd>${formatTime(d.Created)}</dd>
        <dt>作者</dt><dd>${escapeHTML(d.Author || '-')}</dd>
        <dt>Docker 版本</dt><dd>${escapeHTML(d.DockerVersion || '-')}</dd>
        <dt>入口</dt><dd class="mono">${escapeHTML((cfg.Entrypoint || []).join(' ') || '-')}</dd>
        <dt>启动命令</dt><dd class="mono">${escapeHTML((cfg.Cmd || []).join(' ') || '-')}</dd>
        <dt>工作目录</dt><dd class="mono">${escapeHTML(cfg.WorkingDir || '-')}</dd>
        <dt>运行用户</dt><dd class="mono">${escapeHTML(cfg.User || '-')}</dd>
        <dt>暴露端口</dt><dd class="mono">${ports.length ? escapeHTML(ports.join(', ')) : '-'}</dd>
        <dt>数据卷</dt><dd class="mono">${vols.length ? escapeHTML(vols.join(', ')) : '-'}</dd>
      </dl>
      <h4 style="margin:18px 0 8px">环境变量 (${(cfg.Env || []).length})</h4>
      <pre class="code-block">${escapeHTML((cfg.Env || []).join('\n')) || '-'}</pre>
      <h4 style="margin:18px 0 8px">Labels (${labels.length})</h4>
      ${labels.length
        ? `<table class="data"><thead><tr><th>Key</th><th>Value</th></tr></thead><tbody>
           ${labels.map(([k, v]) => `<tr><td class="mono">${escapeHTML(k)}</td><td class="mono">${escapeHTML(v)}</td></tr>`).join('')}
           </tbody></table>`
        : '<div class="muted">无 Labels</div>'}
      <h4 style="margin:18px 0 8px">镜像层 (${layers.length} · ${escapeHTML(d.RootFS?.Type || '-')})</h4>
      ${layers.length
        ? `<pre class="code-block">${escapeHTML(layers.map((l, i) => `${String(i + 1).padStart(2, '0')} ${l}`).join('\n'))}</pre>`
        : '<div class="muted">无层信息</div>'}
      <h4 style="margin:18px 0 8px">RepoDigests (${digests.length})</h4>
      ${digests.length
        ? `<pre class="code-block">${escapeHTML(digests.join('\n'))}</pre>`
        : '<div class="muted">无（本地构建、未推送仓库的镜像通常没有 digest）</div>'}`;
  } catch (err) {
    modal.bodyEl.innerHTML = `<div class="empty">加载失败: ${escapeHTML(err.message)}</div>`;
  }
}

async function removeImage(encodedID, img) {
  const node = currentNode();
  // 展示名取首个 tag；悬空镜像无有效 tag，回退「悬空镜像」，并统一附带括号短 ID 便于辨认。
  const firstTag = img && img.repo_tags && img.repo_tags[0];
  const tagName = firstTag && firstTag !== '<none>:<none>' ? firstTag : '悬空镜像';
  const label = `${tagName} (${img ? img.short_id : ''})`;
  const force = img && img.containers > 0
    ? await confirmDialog({
      title: '强制删除镜像',
      content: `镜像 ${label} 仍被 ${img.containers} 个容器引用，普通删除会失败。确认强制删除？`,
      danger: true, confirmText: '强制删除',
    })
    : await confirmDialog({
      title: '删除镜像',
      content: `确认删除镜像 ${label}？关联的悬空层会一并清理。`,
      danger: true, confirmText: '删除',
    });
  if (!force) return;
  try {
    await api.del(`/nodes/${node.id}/images?imageId=${encodedID}&force=${img && img.containers > 0}`);
    toast('镜像已删除', 'success');
    load();
  } catch (err) {
    toast(err.message, 'error', 5000);
  }
}

// untagImage 删除单个标签（docker rmi repo:tag 语义）：只解绑本地引用名，
// 镜像层与其它标签不受影响；若是最后一个标签，Docker 会连同镜像一起删除。
async function untagImage(node, img, reference) {
  const tags = (img && img.repo_tags ? img.repo_tags : []).filter((t) => t && t !== '<none>:<none>');
  const isLast = tags.length <= 1;
  const running = img && img.containers > 0;
  const ok = await confirmDialog({
    title: '删除镜像标签',
    content: isLast
      ? `标签 ${reference} 是该镜像的最后一个引用，删除后会连同镜像一起移除${running ? `；当前仍有 ${img.containers} 个容器引用它，可能被拒绝` : ''}。`
      : `确认删除标签 ${reference}？只移除本地引用名，镜像层与其它 ${tags.length - 1} 个标签不受影响。`,
    danger: true,
    confirmText: '删除标签',
  });
  if (!ok) return;
  try {
    const result = await api.del(`/nodes/${node.id}/images/tag?reference=${encodeURIComponent(reference)}`);
    toast(result && result.image_deleted
      ? `已删除最后一个标签，镜像已一并移除`
      : `已删除标签：${reference}`, 'success', 4500);
    load();
  } catch (err) {
    toast(err.message, 'error', 5000);
  }
}

async function prune() {
  const node = currentNode();
  const ok = await confirmDialog({
    title: '清理悬空镜像',
    content: '将删除所有无 tag 的 <none> 镜像，确认继续？',
    confirmText: '开始清理',
  });
  if (!ok) return;
  try {
    const r = await api.post(`/nodes/${node.id}/images/prune`, {});
    const deleted = r.deleted || []; // 后端已保证非 null，这里再兜底一次
    toast(`清理完成：删除 ${deleted.length} 个镜像，释放 ${formatBytes(r.space_reclaimed || 0)}`, 'success', 4500);
    load();
  } catch (err) {
    toast(err.message, 'error', 5000);
  }
}

// registryAuthFields 生成可选私有仓库凭据表单片段：用户名留空即匿名，
// 仓库地址无需填写——后端从镜像标签前缀（如 ghcr.io/...）自动解析；
// 凭据仅本次请求内存活、面板不落库，与推送/构建弹窗同一口径。
function registryAuthFields(prefix) {
  return `
    <div class="field">
      <span>私有仓库凭据<span class="hint">可选；用户名留空即匿名拉取，仓库地址按镜像标签自动识别，凭据仅用于本次请求，面板不会保存</span></span>
      <div class="editor-path-row">
        <input id="${prefix}Username" placeholder="用户名" autocomplete="off"/>
        <input id="${prefix}Password" type="password" placeholder="密码 / 令牌" autocomplete="new-password"/>
      </div>
    </div>`;
}

// collectRegistryAuth 收集弹窗中的仓库凭据，供 pull/update payload 透传。
function collectRegistryAuth(container, prefix) {
  return {
    username: container.querySelector(`#${prefix}Username`).value.trim(),
    password: container.querySelector(`#${prefix}Password`).value,
  };
}

function openPull() {
  const node = currentNode();
  const body = document.createElement('div');
  body.innerHTML = `
    <label class="field"><span>镜像名<span class="hint">支持私有仓库地址，例如 registry.example.com/app/api:v1.2</span></span>
      <input id="pullRef" placeholder="nginx:1.27" value=""/></label>
    ${registryAuthFields('pull')}
    <div id="pullProgress" style="max-height:46vh;overflow:auto;margin-top:8px"></div>`;
  const footer = document.createElement('div');
  footer.style.display = 'flex';
  footer.style.gap = '10px';
  footer.innerHTML = `
    <button class="btn" data-act="cancel">关闭</button>
    <button class="btn btn-primary" data-act="pull">开始拉取</button>`;

  let abortCtrl = null;
  const modal = openModal({
    title: '拉取镜像',
    body,
    footer,
    onClose: () => abortCtrl?.abort(), // 弹窗关掉即断开拉取流，避免请求在后台悬挂
  });
  const progress = body.querySelector('#pullProgress');
  const cancelBtn = footer.querySelector('[data-act=cancel]');
  const pullBtn = footer.querySelector('[data-act=pull]');

  // Docker 对每个 layer 高频推送 Downloading/Extracting 进度，同一 layer 必须原地更新一行，
  // 否则每条都 append 会让 DOM 无限增长、界面刷屏；无 id 的全局状态合并到顶部单行。
  const renderMsg = createProgressRenderer(progress);

  cancelBtn.onclick = () => {
    if (abortCtrl) abortCtrl.abort();
    else modal.close();
  };

  pullBtn.onclick = async () => {
    const reference = body.querySelector('#pullRef').value.trim();
    if (!reference) return toast('请输入镜像名', 'error');
    abortCtrl = new AbortController();
    pullBtn.disabled = true;
    cancelBtn.textContent = '取消拉取';
    progress.innerHTML = '';
    renderMsg({ status: '开始拉取 ' + reference + ' …' });
    try {
      await streamImageAction(node.id, 'pull', { reference, ...collectRegistryAuth(body, 'pull') }, renderMsg, abortCtrl.signal);
      renderMsg({ status: '✓ 拉取完成' });
      toast('镜像拉取成功', 'success');
      load();
    } catch (err) {
      if (err.name === 'AbortError') {
        renderMsg({ status: '已取消拉取' });
      } else {
        renderMsg({ status: '✗ ' + err.message });
        toast(err.message, 'error', 5000);
      }
    } finally {
      abortCtrl = null;
      pullBtn.disabled = false;
      cancelBtn.textContent = '关闭';
    }
  };
}

// openTag 给本地镜像追加引用名（docker tag 语义）：不复制层、不推送，目标标签已存在则被覆盖重指。
// 悬空镜像（<none>）同样开放——这正是给无标签镜像补名字、再走推送的入口。
function openTag(node, img) {
  const existing = (img.repo_tags || []).filter((t) => t && t !== '<none>:<none>');
  const body = document.createElement('div');
  body.innerHTML = `
    <label class="field"><span>源镜像<span class="hint">ID：${escapeHTML(img.short_id)}${existing.length ? `；现有引用：${existing.map(escapeHTML).join('、')}` : '（悬空镜像，暂无引用名）'}</span></span>
      <input class="mono" value="${escapeHTML(img.short_id)}" readonly/>
    </label>
    <label class="field"><span>目标引用<span class="hint">name:tag 形式，可含仓库地址，如 ghcr.io/kouleen/gateway:v1.2；缺省 tag 自动补 latest</span></span>
      <input id="tagTarget" class="mono" autocomplete="off" placeholder="ghcr.io/kouleen/gateway:v1.2"/>
    </label>
    <div class="hint">打标签只在本节点新增一个引用名，不复制镜像层、不推送仓库；目标标签若已存在，会被重新指向当前镜像。</div>`;
  const footer = document.createElement('div');
  footer.style.display = 'flex';
  footer.style.gap = '10px';
  footer.innerHTML = `
    <button class="btn" data-act="cancel">关闭</button>
    <button class="btn btn-primary" data-act="ok">确认打标签</button>`;
  const modal = openModal({ title: `打标签 · ${img.short_id}`, body, footer });
  const input = body.querySelector('#tagTarget');
  input.focus();
  footer.querySelector('[data-act=cancel]').onclick = () => modal.close();
  footer.querySelector('[data-act=ok]').onclick = async () => {
    const target = input.value.trim();
    if (!target) return toast('请填写目标引用', 'error');
    const okBtn = footer.querySelector('[data-act=ok]');
    okBtn.disabled = true;
    try {
      const result = await api.post(`/nodes/${node.id}/images/tag`, {
        image_id: img.id,
        target,
      });
      toast(`已打标签：${result.target}`, 'success', 4500);
      modal.close();
      load();
    } catch (err) {
      toast(err.message, 'error', 6000);
      okBtn.disabled = false;
    }
  };
}

// openPush 推送本地镜像到仓库：引用可在多 tag 间选择，凭据仅本次请求使用、面板不落库。
function openPush(node, img) {
  const refs = (img.repo_tags || []).filter((t) => t && t !== '<none>:<none>');
  if (!refs.length) {
    toast('悬空镜像没有可推送的仓库标签，无法推送', 'error', 5000);
    return;
  }
  const body = document.createElement('div');
  body.innerHTML = `
    <label class="field"><span>推送引用<span class="hint">多标签镜像可选择具体引用；引用需包含目标仓库地址</span></span>
      ${refs.length > 1
        ? `<select id="pushRef" class="mono">${refs.map((r) => `<option value="${escapeHTML(r)}">${escapeHTML(r)}</option>`).join('')}</select>`
        : `<input id="pushRef" class="mono" value="${escapeHTML(refs[0])}" readonly/>`}
    </label>
    <label class="field"><span>用户名<span class="hint">仓库地址按推送引用的标签前缀自动识别，无需手填</span></span>
      <input id="pushUsername" autocomplete="off" placeholder="Docker Hub 用户名或仓库账号"/></label>
    <label class="field"><span>密码 / 令牌<span class="hint">仅用于本次推送请求，面板不会保存</span></span>
      <input id="pushPassword" type="password" autocomplete="new-password" placeholder="密码或访问令牌"/></label>
    <div id="pushProgress" style="max-height:38vh;overflow:auto;margin-top:8px"></div>`;
  const footer = document.createElement('div');
  footer.style.display = 'flex';
  footer.style.gap = '10px';
  footer.innerHTML = `
    <button class="btn" data-act="cancel">关闭</button>
    <button class="btn btn-primary" data-act="push">开始推送</button>`;

  let abortCtrl = null;
  const modal = openModal({
    title: '推送镜像',
    body,
    footer,
    onClose: () => abortCtrl?.abort(),
  });
  const progress = body.querySelector('#pushProgress');
  const cancelBtn = footer.querySelector('[data-act=cancel]');
  const pushBtn = footer.querySelector('[data-act=push]');
  const renderMsg = createProgressRenderer(progress);

  cancelBtn.onclick = () => {
    if (abortCtrl) abortCtrl.abort();
    else modal.close();
  };

  pushBtn.onclick = async () => {
    const reference = body.querySelector('#pushRef').value.trim();
    const username = body.querySelector('#pushUsername').value.trim();
    if (!reference) return toast('请选择推送引用', 'error');
    if (!username) return toast('请输入仓库用户名；匿名仓库请先 docker login 或改用其他方式', 'error');
    abortCtrl = new AbortController();
    pushBtn.disabled = true;
    cancelBtn.textContent = '取消推送';
    progress.innerHTML = '';
    renderMsg({ status: '开始推送 ' + reference + ' …' });
    try {
      await streamImageAction(node.id, 'push', {
        reference,
        username,
        password: body.querySelector('#pushPassword').value,
      }, renderMsg, abortCtrl.signal);
      renderMsg({ status: '✓ 推送完成' });
      toast('镜像推送成功', 'success');
      modal.close();
    } catch (err) {
      if (err.name === 'AbortError') {
        renderMsg({ status: '已取消推送' });
      } else {
        renderMsg({ status: '✗ ' + err.message });
        toast(err.message, 'error', 5000);
      }
    } finally {
      abortCtrl = null;
      pushBtn.disabled = false;
      cancelBtn.textContent = '关闭';
    }
  };
}

// createProgressRenderer 生成 SSE 进度帧渲染器：layer 级消息按 id 原地更新，全局状态置顶单行。
function createProgressRenderer(progress) {
  const layerRows = new Map();
  let statusRow = null;
  return (msg) => {
    if (msg.id) {
      let row = layerRows.get(msg.id);
      if (!row) {
        row = document.createElement('div');
        row.className = 'mono';
        row.style.cssText = 'font-size:12px;margin-top:4px;white-space:pre-wrap';
        progress.appendChild(row);
        layerRows.set(msg.id, row);
      }
      const finished = /complete|exists|already/i.test(msg.status || '');
      row.style.color = finished ? 'var(--green)' : 'var(--text-2)';
      row.textContent = [msg.id.slice(0, 12), msg.status, msg.progress].filter(Boolean).join(' | ');
    } else if (msg.status) {
      if (!statusRow) {
        statusRow = document.createElement('div');
        statusRow.className = 'mono';
        statusRow.style.cssText = 'font-size:12px;margin-top:4px;color:var(--primary)';
        progress.prepend(statusRow);
      }
      statusRow.textContent = msg.status;
    }
    progress.scrollTop = progress.scrollHeight;
  };
}

// streamImageAction 读取 POST 返回的 SSE 风格帧并回调进度；resolve done 帧数据，signal 支持中途取消。
// action 为 pull/update，payload 为请求体。
// 注意：这是绕过 api.request 的裸 fetch，必须手动注入 Bearer token，否则鉴权中间件直接 401；
// 401 时同样要走统一的清会话+跳登录，不能只在弹窗里报「未登录」。
async function streamImageAction(nodeID, action, payload, onProgress, signal) {
  const headers = { 'Content-Type': 'application/json' };
  const token = getToken();
  if (token) headers.Authorization = `Bearer ${token}`;
  const resp = await fetch(`/api/nodes/${nodeID}/images/${action}`, {
    method: 'POST',
    headers,
    body: JSON.stringify(payload),
    signal,
  });
  if (resp.status === 401) {
    handleUnauthorized();
    throw new Error('登录已失效，请重新登录');
  }
  if (!resp.ok || !resp.body) {
    let msg = `HTTP ${resp.status}`;
    try { msg = (await resp.json()).message || msg; } catch { /* 非 JSON */ }
    throw new Error(msg);
  }
  const reader = resp.body.getReader();
  const decoder = new TextDecoder();
  let buffer = '';
  for (;;) {
    const { value, done } = await reader.read();
    if (done) break;
    buffer += decoder.decode(value, { stream: true });
    const frames = buffer.split('\n\n');
    buffer = frames.pop() || '';
    for (const frame of frames) {
      const event = /event: (\w+)/.exec(frame)?.[1];
      const data = /data: (.*)/.exec(frame)?.[1];
      if (!event || !data) continue;
      if (event === 'progress') {
        onProgress(JSON.parse(data));
      } else if (event === 'error') {
        throw new Error(JSON.parse(data).message || '操作失败');
      } else if (event === 'done') {
        return JSON.parse(data);
      }
    }
  }
  throw new Error('连接意外结束，未收到完成帧');
}

// updateImage 按镜像原有引用重新拉取更新；多 tag 镜像可选择具体引用。
// 明确告知两条语义：旧镜像变悬空不自动删除、运行中容器需重建才会切换新版本。
async function updateImage(node, img) {
  const refs = (img.repo_tags || []).filter((t) => t && t !== '<none>:<none>');
  if (!refs.length) {
    toast('悬空镜像没有可拉取的仓库标签，无法更新', 'error', 5000);
    return;
  }

  const body = document.createElement('div');
  body.innerHTML = `
    <label class="field"><span>更新引用<span class="hint">按该引用从仓库重新拉取最新版本</span></span>
      ${refs.length > 1
        ? `<select id="updRef" class="mono">${refs.map((r) => `<option value="${escapeHTML(r)}">${escapeHTML(r)}</option>`).join('')}</select>`
        : `<input id="updRef" class="mono" value="${escapeHTML(refs[0])}" readonly/>`}
    </label>
    <div class="compose-tip warn" style="margin:0 0 12px">
      更新只拉取新镜像，不会自动重建容器：正在运行的容器仍使用旧版本，需手动重建后才会切换；旧镜像会变为悬空（&lt;none&gt;）状态，不会被自动删除。
    </div>
    ${registryAuthFields('upd')}
    <div id="updProgress" style="max-height:42vh;overflow:auto"></div>`;
  const footer = document.createElement('div');
  footer.style.display = 'flex';
  footer.style.gap = '10px';
  footer.innerHTML = `
    <button class="btn" data-act="cancel">关闭</button>
    <button class="btn btn-primary" data-act="update">开始更新</button>`;

  let abortCtrl = null;
  const modal = openModal({
    title: `更新镜像 · ${img.short_id}`,
    body,
    footer,
    onClose: () => abortCtrl?.abort(),
  });
  const progress = body.querySelector('#updProgress');
  const renderMsg = createProgressRenderer(progress);
  const cancelBtn = footer.querySelector('[data-act=cancel]');
  const updateBtn = footer.querySelector('[data-act=update]');

  cancelBtn.onclick = () => {
    if (abortCtrl) abortCtrl.abort();
    else modal.close();
  };

  updateBtn.onclick = async () => {
    const reference = body.querySelector('#updRef').value.trim();
    const confirmed = await confirmDialog({
      title: '更新镜像',
      content: `将重新拉取 ${reference} 并覆盖本地 tag。\n运行中的容器不会自动切换，需后续手动重建。`,
      confirmText: '开始更新',
    });
    if (!confirmed) return;

    abortCtrl = new AbortController();
    updateBtn.disabled = true;
    cancelBtn.textContent = '取消更新';
    renderMsg({ status: '开始更新 ' + reference + ' …' });
    try {
      const result = await streamImageAction(node.id, 'update', { reference, ...collectRegistryAuth(body, 'upd') }, renderMsg, abortCtrl.signal);
      if (result.already_latest) {
        renderMsg({ status: '✓ 远端无新版本，当前已是最新（镜像 ID 未变化）' });
        toast('镜像已是最新', 'success');
      } else {
        renderMsg({ status: `✓ 更新完成：${result.old_short_id} → ${result.new_short_id}` });
        showUpdateResult(result);
        toast('镜像已更新，旧镜像变为悬空状态', 'success', 5000);
      }
      load();
    } catch (err) {
      if (err.name === 'AbortError') {
        renderMsg({ status: '已取消更新' });
      } else {
        renderMsg({ status: '✗ ' + err.message });
        toast(err.message, 'error', 5000);
      }
    } finally {
      abortCtrl = null;
      updateBtn.disabled = false;
      cancelBtn.textContent = '关闭';
    }
  };
}

// showUpdateResult 回显一次镜像更新的前后 ID 与后续动作提示。
function showUpdateResult(result) {
  const body = document.createElement('div');
  body.innerHTML = `
    <div class="result-status ok">✅ 镜像已更新到仓库最新版本</div>
    <dl class="detail-grid" style="margin-top:14px">
      <dt>引用</dt><dd class="mono">${escapeHTML(result.reference)}</dd>
      <dt>旧镜像 ID</dt><dd class="mono">${escapeHTML(result.old_short_id || '-')}</dd>
      <dt>新镜像 ID</dt><dd class="mono">${escapeHTML(result.new_short_id || '-')}</dd>
    </dl>
    <div class="compose-tip warn" style="margin-top:12px">
      旧镜像已变为悬空（&lt;none&gt;）状态且仍被现有容器引用；重建容器后可在「清理悬空镜像」中回收其磁盘空间。
    </div>`;
  openModal({ title: '更新结果', body, wide: true });
}

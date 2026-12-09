// 镜像管理视图：列表、拉取（实时进度流）、删除、悬空镜像清理。
import { api } from '../api.js';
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
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">镜像 · ${escapeHTML(node.name)}</div>
          <div class="spacer"></div>
          <button class="btn" id="btnPrune">清理悬空镜像</button>
          <button class="btn btn-primary" id="btnPull">拉取镜像</button>
        </div>
        <div class="panel-body table-wrap">
          <div id="imageTable"><div class="loading">加载中…</div></div>
        </div>
      </div>`;
    document.getElementById('btnPull').onclick = openPull;
    document.getElementById('btnPrune').onclick = prune;
    await load();
  },
};

async function load() {
  const node = currentNode();
  const box = document.getElementById('imageTable');
  if (!node || !box) return;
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
                ${img.repo_tags.map((t) =>
                  `<span class="tag ${img.dangling ? 'dangling' : ''}">${escapeHTML(t)}</span>`).join('')}
              </td>
              <td data-label="镜像 ID" class="mono">${escapeHTML(img.short_id)}</td>
              <td data-label="大小">${formatBytes(img.size)}</td>
              <td data-label="创建时间">${formatTime(img.created_at)}</td>
              <td data-label="引用容器">${img.containers}</td>
              <td data-label="操作" class="actions-cell">
                <div class="actions">
                  ${hasPermission('container:manage') ? `<button class="btn btn-sm" data-act="run" data-id="${encodeURIComponent(img.id)}">创建容器</button>` : ''}
                  <button class="btn btn-sm" data-act="detail" data-id="${encodeURIComponent(img.id)}">详情</button>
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
        removeImage(btn.dataset.id, target);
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

function openPull() {
  const node = currentNode();
  const body = document.createElement('div');
  body.innerHTML = `
    <label class="field"><span>镜像名<span class="hint">支持私有仓库地址，例如 registry.example.com/app/api:v1.2</span></span>
      <input id="pullRef" placeholder="nginx:1.27" value=""/></label>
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
  const layerRows = new Map();
  let statusRow = null;
  const renderMsg = (msg) => {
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
    layerRows.clear();
    statusRow = null;
    renderMsg({ status: '开始拉取 ' + reference + ' …' });
    try {
      await streamPull(node.id, reference, renderMsg, abortCtrl.signal);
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

// streamPull 读取 POST 返回的 SSE 风格帧并回调进度；signal 用于 AbortController 中途取消。
async function streamPull(nodeID, reference, onProgress, signal) {
  const resp = await fetch(`/api/nodes/${nodeID}/images/pull`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ reference }),
    signal,
  });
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
        throw new Error(JSON.parse(data).message || '拉取失败');
      } else if (event === 'done') {
        return;
      }
    }
  }
}

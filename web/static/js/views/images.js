// 镜像管理视图：列表、拉取（实时进度流）、删除、悬空镜像清理。
import { api } from '../api.js';
import {
  openModal, confirmDialog, toast, escapeHTML, formatBytes, formatTime,
} from '../ui.js';
import { currentNode } from '../store.js';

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
                  <button class="btn btn-sm btn-danger" data-id="${encodeURIComponent(img.id)}">删除</button>
                </div>
              </td>
            </tr>`).join('')}
        </tbody>
      </table>`;
    box.querySelectorAll('button[data-id]').forEach((btn) => {
      btn.onclick = () => removeImage(btn.dataset.id, images.find((x) => encodeURIComponent(x.id) === btn.dataset.id));
    });
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

async function removeImage(encodedID, img) {
  const node = currentNode();
  const force = img && img.containers > 0
    ? await confirmDialog({
      title: '强制删除镜像',
      content: `镜像仍被 ${img.containers} 个容器引用，普通删除会失败。确认强制删除？`,
      danger: true, confirmText: '强制删除',
    })
    : await confirmDialog({
      title: '删除镜像',
      content: '确认删除该镜像？关联的悬空层会一并清理。',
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

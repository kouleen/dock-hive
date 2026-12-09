// 数据卷管理视图：节点维度卷列表、创建（名称可空由 daemon 生成）、详情、删除（引用中 force 二次确认）。
// 只读受 volume:view 控制，变更受 volume:manage 控制。
// 容量不可得时后端返回 null，formatBytes 统一渲染为「-」，绝不显示伪造的 0。
// 全程 escapeHTML/textContent 渲染卷名、挂载点、label 等数据，不使用未转义的 innerHTML 拼接。
import { api } from '../api.js';
import {
  openModal, confirmDialog, toast, escapeHTML, formatBytes, formatTime,
} from '../ui.js';
import { currentNode } from '../store.js';
import { hasPermission } from '../auth.js';

export const volumesView = {
  async render(el) {
    const node = currentNode();
    if (!node) {
      el.innerHTML = `<div class="empty"><div class="icon">🗄</div>
        <div>请先在右上角选择一个节点</div></div>`;
      return;
    }
    const canManage = hasPermission('volume:manage');
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">数据卷 · ${escapeHTML(node.name)}</div>
          <div class="spacer"></div>
          ${canManage ? '<button class="btn btn-primary" id="btnCreateVolume">＋ 创建数据卷</button>' : ''}
        </div>
        <div class="panel-body table-wrap">
          <div id="volumeTable"><div class="loading">加载中…</div></div>
        </div>
      </div>`;
    if (canManage) document.getElementById('btnCreateVolume').onclick = () => createVolumeModal(node);
    await load();
  },
};

// refText 统一渲染引用计数：-1 表示 daemon 不可得，显示「未知」而非伪造的 0。
function refText(refCount) {
  if (refCount < 0) return '<span class="muted">未知</span>';
  return refCount > 0
    ? `<span class="badge offline">${refCount}</span>`
    : '<span class="muted">0</span>';
}

async function load() {
  const node = currentNode();
  const box = document.getElementById('volumeTable');
  if (!node || !box) return;
  try {
    const volumes = await api.get(`/nodes/${node.id}/volumes`);
    if (!volumes.length) {
      box.innerHTML = '<div class="empty"><div class="icon">🗄</div>该节点还没有数据卷</div>';
      return;
    }
    const canManage = hasPermission('volume:manage');
    box.innerHTML = `
      <table class="data">
        <thead><tr><th>名称</th><th>驱动</th><th>Scope</th><th>引用容器</th><th>占用容量</th><th>创建时间</th><th>操作</th></tr></thead>
        <tbody>
          ${volumes.map((v) => `
            <tr>
              <td data-label="名称"><b>${escapeHTML(v.name)}</b></td>
              <td data-label="驱动" class="mono">${escapeHTML(v.driver || '-')}</td>
              <td data-label="Scope" class="mono">${escapeHTML(v.scope || '-')}</td>
              <td data-label="引用容器">${refText(v.ref_count)}</td>
              <td data-label="占用容量">${formatBytes(v.size)}</td>
              <td data-label="创建时间">${v.created_at ? formatTime(v.created_at) : '-'}</td>
              <td data-label="操作" class="actions-cell">
                <div class="actions">
                  <button class="btn btn-sm" data-act="detail" data-name="${escapeHTML(v.name)}">详情</button>
                  ${canManage ? `<button class="btn btn-sm btn-danger" data-act="remove" data-name="${escapeHTML(v.name)}" data-ref="${v.ref_count}">删除</button>` : ''}
                </div>
              </td>
            </tr>`).join('')}
        </tbody>
      </table>`;
    box.querySelectorAll('button[data-act]').forEach((btn) => {
      btn.onclick = () => {
        const name = btn.dataset.name;
        if (btn.dataset.act === 'detail') return detailModal(node, name);
        const target = volumes.find((x) => x.name === name);
        removeVolume(node, target || { name, ref_count: Number(btn.dataset.ref) });
      };
    });
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

// parseKVLines 把 textarea 中每行 key=value 解析为 map；空行与不含等号的行忽略并返回被忽略的行数提示。
function parseKVLines(text) {
  const map = {};
  const invalid = [];
  text.split('\n').map((line) => line.trim()).filter(Boolean).forEach((line) => {
    const idx = line.indexOf('=');
    if (idx <= 0) {
      invalid.push(line);
      return;
    }
    const key = line.slice(0, idx).trim();
    const val = line.slice(idx + 1).trim();
    if (key) map[key] = val;
  });
  return { map, invalid };
}

// createVolumeModal 创建数据卷：名称留空由 daemon 自动生成；驱动默认 local；labels 每行 key=value。
function createVolumeModal(node) {
  const form = document.createElement('div');
  form.innerHTML = `
    <label class="field"><span>名称<span class="hint">留空则由 Docker 自动生成随机名称</span></span>
      <input id="volName" placeholder="例如 app-data" autocomplete="off"/></label>
    <label class="field"><span>驱动<span class="hint">默认 local；远程/集群存储按需填写对应驱动名</span></span>
      <input id="volDriver" list="volDriverList" placeholder="local" autocomplete="off"/>
      <datalist id="volDriverList"><option value="local"></option></datalist></label>
    <label class="field" style="margin-bottom:0"><span>Labels<span class="hint">可选，每行一个 key=value</span></span>
      <textarea id="volLabels" rows="4" placeholder="env=prod&#10;team=infra" style="font-family:var(--mono,monospace);font-size:12px"></textarea></label>
    <div id="volError" class="auth-error" hidden style="margin-top:14px"></div>`;

  const modal = openModal({ title: '创建数据卷', body: form });
  const footer = document.createElement('div');
  footer.className = 'modal-foot';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.textContent = '取消';
  const okBtn = document.createElement('button');
  okBtn.className = 'btn btn-primary';
  okBtn.textContent = '创建';
  footer.append(cancelBtn, okBtn);
  modal.modal.appendChild(footer);
  cancelBtn.onclick = modal.close;

  okBtn.onclick = async () => {
    const errBox = form.querySelector('#volError');
    errBox.hidden = true;
    const { map: labels, invalid } = parseKVLines(form.querySelector('#volLabels').value);
    if (invalid.length) {
      errBox.textContent = `以下 Label 行格式非法（需 key=value）：${invalid.join('、')}`;
      errBox.hidden = false;
      return;
    }
    const payload = {
      name: form.querySelector('#volName').value.trim(),
      driver: form.querySelector('#volDriver').value.trim(),
      labels,
    };
    try {
      const created = await api.post(`/nodes/${node.id}/volumes`, payload);
      toast(`数据卷 ${created.name || ''} 已创建`, 'success');
      modal.close();
      load();
    } catch (err) {
      errBox.textContent = err.message;
      errBox.hidden = false;
    }
  };
}

// detailModal 数据卷详情：基础信息 + 挂载点 + 容量/引用 + labels。
async function detailModal(node, name) {
  const modal = openModal({ title: `数据卷详情 · ${name}`, body: '<div class="loading">加载中…</div>', wide: true });
  try {
    const d = await api.get(`/nodes/${node.id}/volumes/inspect?name=${encodeURIComponent(name)}`);
    const labelEntries = Object.entries(d.labels || {});
    modal.bodyEl.innerHTML = `
      <dl class="detail-grid">
        <dt>名称</dt><dd><b>${escapeHTML(d.name)}</b></dd>
        <dt>驱动</dt><dd class="mono">${escapeHTML(d.driver || '-')}</dd>
        <dt>Scope</dt><dd class="mono">${escapeHTML(d.scope || '-')}</dd>
        <dt>挂载点</dt><dd class="mono">${escapeHTML(d.mountpoint || '-')}</dd>
        <dt>引用容器</dt><dd>${d.ref_count < 0 ? '未知（daemon 未提供）' : d.ref_count}</dd>
        <dt>占用容量</dt><dd>${formatBytes(d.size)}</dd>
        <dt>创建时间</dt><dd>${d.created_at ? formatTime(d.created_at) : '-'}</dd>
      </dl>
      <h4 style="margin:18px 0 8px">Labels (${labelEntries.length})</h4>
      ${labelEntries.length
        ? `<table class="data"><thead><tr><th>Key</th><th>Value</th></tr></thead><tbody>
           ${labelEntries.map(([k, val]) => `<tr><td class="mono">${escapeHTML(k)}</td><td class="mono">${escapeHTML(val)}</td></tr>`).join('')}
           </tbody></table>`
        : '<div class="muted">无 Labels</div>'}`;
  } catch (err) {
    modal.bodyEl.innerHTML = `<div class="empty">加载失败: ${escapeHTML(err.message)}</div>`;
  }
}

// removeVolume 删除数据卷（TR-11.1）：
// - ref_count>0：第一次普通确认后，再弹第二次「强制删除」确认，两次 confirmDialog 都通过才带 force=true；
// - ref_count<=0：一次普通确认，force=false；
// - ref_count=-1（未知）：先普通删除，若 daemon 返回引用冲突（409）再补一次 force 二次确认兜底。
async function removeVolume(node, vol) {
  const first = await confirmDialog({
    title: '删除数据卷',
    content: `确认删除节点「${node.name}」上的数据卷「${vol.name}」？卷内数据将被永久清除且不可恢复。`,
    danger: true, confirmText: '删除',
  });
  if (!first) return;

  // 引用计数明确 >0：直接进入强制二次确认，不发注定失败的普通请求。
  if (vol.ref_count > 0) {
    const force = await confirmDialog({
      title: '强制删除被引用的数据卷',
      content: `数据卷「${vol.name}」正被 ${vol.ref_count} 个容器引用，普通删除会被拒绝。确认强制删除？请确保相关容器已不再需要该卷数据。`,
      danger: true, confirmText: '强制删除',
    });
    if (!force) return;
    return doRemove(node, vol.name, true);
  }

  // 引用数为 0 或未知：先走普通删除。
  try {
    await doRemove(node, vol.name, false);
  } catch (err) {
    // 未知计数下 daemon 判定仍被引用（HTTP 409），提供强制删除的二次确认。
    if (vol.ref_count < 0) {
      const force = await confirmDialog({
        title: '强制删除被引用的数据卷',
        content: `普通删除被拒绝：${err.message}\n是否强制删除该数据卷？`,
        danger: true, confirmText: '强制删除',
      });
      if (!force) return;
      return doRemove(node, vol.name, true);
    }
    toast(err.message, 'error', 5000);
  }
}

async function doRemove(node, name, force) {
  await api.del(`/nodes/${node.id}/volumes?name=${encodeURIComponent(name)}&force=${force}`);
  toast(force ? '数据卷已强制删除' : '数据卷已删除', 'success');
  load();
}

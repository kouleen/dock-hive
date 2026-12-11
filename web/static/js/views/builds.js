// 镜像构建视图：Dockerfile 构建管理与构建历史。
// - 上下文双来源：SSH 节点远端目录（流式 tar）/ 浏览器本地上传（面板 archive/tar）；
// - 构建与推送均为 POST SSE 流，实时日志不落轮询；
// - 构建记录持久化在面板 SQLite，支持分页回看、详情日志下载与删除；
// - 仓库凭据每次弹窗手输，仅在请求内存活，不做本地持久化。
import { api, getToken, handleUnauthorized } from '../api.js';
import {
  openModal, confirmDialog, toast, escapeHTML, formatBytes, formatTime, downloadText,
} from '../ui.js';
import { currentNode } from '../store.js';
import { hasPermission } from '../auth.js';

const PAGE_SIZE = 10;
const MAX_LOG_LINES = 2000;
// 与后端 service.MaxUploadContextBytes（50 MiB）保持一致的客户端预检阈值：
// 超限时在浏览器侧直接拦截，不发请求，避免服务端 MaxBytesReader 在上传中途
// 切断连接，浏览器只给出不透明的 "Failed to fetch"。
const MAX_UPLOAD_BYTES = 50 * 1024 * 1024;
const DEFAULT_DOCKERFILE = 'FROM alpine:3.20\nWORKDIR /app\nCOPY . .\nCMD ["sh"]\n';

let page = 1;
let statusFilter = '';

export const buildsView = {
  async render(el) {
    const node = currentNode();
    if (!node) {
      el.innerHTML = `<div class="empty"><div class="icon">🔨</div>
        <div>请先在右上角选择一个节点</div></div>`;
      return;
    }
    const canManage = hasPermission('image:manage');
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">镜像构建</div>
          <div class="spacer"></div>
          <select id="buildStatusFilter" style="width:130px">
            <option value="">全部状态</option>
            <option value="building" ${statusFilter === 'building' ? 'selected' : ''}>构建中</option>
            <option value="success" ${statusFilter === 'success' ? 'selected' : ''}>成功</option>
            <option value="failed" ${statusFilter === 'failed' ? 'selected' : ''}>失败</option>
          </select>
          ${canManage ? '<button class="btn btn-primary" id="btnNewBuild">＋ 构建镜像</button>' : ''}
        </div>
        <div class="panel-body table-wrap">
          <div id="buildTable"><div class="loading">加载中…</div></div>
          <div id="buildPager" style="margin-top:14px;display:flex;gap:8px;align-items:center;justify-content:flex-end"></div>
        </div>
      </div>`;
    document.getElementById('buildStatusFilter').onchange = (e) => {
      statusFilter = e.target.value;
      page = 1;
      load();
    };
    const newBtn = document.getElementById('btnNewBuild');
    if (newBtn) newBtn.onclick = () => openBuildModal(node);
    await load();
  },
};

async function load() {
  const box = document.getElementById('buildTable');
  if (!box) return;
  const params = new URLSearchParams({ page: String(page), page_size: String(PAGE_SIZE) });
  if (statusFilter) params.set('status', statusFilter);
  try {
    const data = await api.get('/builds?' + params.toString());
    if (!data.items.length) {
      box.innerHTML = '<div class="empty"><div class="icon">🔨</div>暂无构建记录，点击右上角「构建镜像」开始</div>';
    } else {
      box.innerHTML = `
        <table class="data">
          <thead><tr><th>开始时间</th><th>节点</th><th>镜像标签</th><th>上下文</th><th>状态</th><th>耗时</th><th>推送</th><th>操作</th></tr></thead>
          <tbody>
            ${data.items.map(buildRow).join('')}
          </tbody>
        </table>`;
      box.querySelectorAll('button[data-act]').forEach((btn) => {
        const rec = data.items.find((r) => String(r.id) === btn.dataset.id);
        if (!rec) return;
        btn.onclick = () => {
          if (btn.dataset.act === 'detail') return openBuildDetail(rec.id);
          if (btn.dataset.act === 'delete') return removeBuild(rec.id);
        };
      });
    }
    renderPager(data.total);
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

function buildRow(r) {
  const badges = {
    building: ['restarting', '构建中'],
    success: ['running', '成功'],
    failed: ['offline', '失败'],
  };
  const [cls, text] = badges[r.status] || ['unknown', r.status || '未知'];
  const tags = (r.tags || []).map((t) => `<span class="tag">${escapeHTML(t)}</span>`).join('') || '-';
  const canManage = hasPermission('image:manage');
  return `
    <tr>
      <td data-label="开始时间" class="mono">${formatTime(r.started_at)}</td>
      <td data-label="节点">${escapeHTML(r.node_name || '-')}</td>
      <td data-label="镜像标签">${tags}</td>
      <td data-label="上下文">
        <span class="badge ${r.context_mode === 'remote' ? 'running' : 'unknown'}">
          ${r.context_mode === 'remote' ? '远端目录' : '本地上传'}
        </span>
        <div class="muted mono" style="font-size:12px;margin-top:2px;max-width:260px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap">${escapeHTML(r.context_path || '-')}</div>
      </td>
      <td data-label="状态"><span class="badge ${cls}">${text}</span></td>
      <td data-label="耗时" class="mono">${formatDuration(r.duration_ms)}</td>
      <td data-label="推送">${r.pushed ? `<span class="badge running">已推送</span>` : '<span class="muted">-</span>'}</td>
      <td data-label="操作" class="actions-cell">
        <div class="actions">
          <button class="btn btn-sm" data-act="detail" data-id="${r.id}">日志</button>
          ${canManage ? `<button class="btn btn-sm btn-danger" data-act="delete" data-id="${r.id}">删除</button>` : ''}
        </div>
      </td>
    </tr>`;
}

function renderPager(total) {
  const pages = Math.max(1, Math.ceil(total / PAGE_SIZE));
  const pager = document.getElementById('buildPager');
  if (!pager) return;
  pager.innerHTML = `
    <span class="muted" style="font-size:12.5px">共 ${total} 条</span>
    <button class="btn btn-sm" id="buildPrev" ${page <= 1 ? 'disabled' : ''}>上一页</button>
    <span class="muted" style="font-size:12.5px">${page} / ${pages}</span>
    <button class="btn btn-sm" id="buildNext" ${page >= pages ? 'disabled' : ''}>下一页</button>`;
  document.getElementById('buildPrev').onclick = () => { page--; load(); };
  document.getElementById('buildNext').onclick = () => { page++; load(); };
}

function formatDuration(ms) {
  if (!ms && ms !== 0) return '-';
  if (ms < 1000) return `${ms} ms`;
  return `${(ms / 1000).toFixed(1)} s`;
}

async function removeBuild(id) {
  const ok2 = await confirmDialog({
    title: '删除构建记录',
    content: '仅删除面板里的构建历史与日志，不会删除节点上已构建的镜像。确认删除？',
    danger: true,
    confirmText: '删除',
  });
  if (!ok2) return;
  try {
    await api.del(`/builds/${id}`);
    toast('构建记录已删除', 'success');
    load();
  } catch (err) {
    toast(err.message, 'error', 5000);
  }
}

// openBuildDetail 详情弹窗：元信息 + 完整日志 + 下载。
async function openBuildDetail(id) {
  const modal = openModal({ title: '构建记录详情', body: '<div class="loading">加载中…</div>', wide: true });
  try {
    const r = await api.get(`/builds/${id}`);
    const tags = (r.tags || []).map((t) => `<span class="tag">${escapeHTML(t)}</span>`).join(' ') || '-';
    modal.bodyEl.innerHTML = `
      <dl class="detail-grid">
        <dt>节点</dt><dd>${escapeHTML(r.node_name || '-')}</dd>
        <dt>状态</dt><dd>${escapeHTML(r.status)}</dd>
        <dt>镜像标签</dt><dd>${tags}</dd>
        <dt>上下文</dt><dd class="mono">${escapeHTML(r.context_mode)} · ${escapeHTML(r.context_path || '-')}</dd>
        <dt>Dockerfile</dt><dd class="mono">${escapeHTML(r.dockerfile || '-')}</dd>
        <dt>开始时间</dt><dd class="mono">${formatTime(r.started_at)}</dd>
        <dt>耗时</dt><dd class="mono">${formatDuration(r.duration_ms)}</dd>
        <dt>推送</dt><dd>${r.pushed ? `已推送 → ${escapeHTML(r.push_target || '')}` : '-'}</dd>
        ${r.error_message ? `<dt>错误</dt><dd style="color:var(--red,#dc2626)">${escapeHTML(r.error_message)}</dd>` : ''}
      </dl>
      <div style="display:flex;justify-content:space-between;align-items:center;margin:10px 0 6px">
        <b>构建日志</b>
        <button class="btn btn-sm" id="btnDownloadLog">下载日志</button>
      </div>
      <div class="log-box" style="height:42vh">${escapeHTML(r.logs || '（无日志输出）')}</div>`;
    modal.bodyEl.querySelector('#btnDownloadLog').onclick = () => {
      downloadText(`build-${r.id}-${(r.reference || 'image').replace(/[^A-Za-z0-9._-]/g, '-')}.log`, r.logs || '');
    };
  } catch (err) {
    modal.bodyEl.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

// streamBuildSSE 读取 POST 返回的 SSE 帧（progress/done/error），支持 JSON 与 FormData 两种请求体；
// 裸 fetch 手动注入 Bearer，401 走统一登出回调。
async function streamBuildSSE(url, body, isForm, signal, onFrame) {
  const headers = {};
  if (!isForm) headers['Content-Type'] = 'application/json';
  const token = getToken();
  if (token) headers.Authorization = `Bearer ${token}`;
  let resp;
  try {
    resp = await fetch(url, { method: 'POST', headers, body, signal });
  } catch (err) {
    // AbortError 是用户主动取消，交给上层分支处理，不改写。
    if (err.name === 'AbortError') throw err;
    // 其余 TypeError（典型文案 "Failed to fetch"）意味着响应头都没拿到：
    // 面板容器重启/不可达、网络中断，或上传模式下请求体过大被服务端中途切连接。
    const hint = isForm
      ? '请求未能送达面板：请检查面板容器是否正常运行、网络是否中断，以及上传上下文是否超过 50 MiB 上限'
      : '请求未能送达面板：请检查面板容器是否重启或网络是否中断后重试';
    throw new Error(`${hint}（${err.message}）`);
  }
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
      const payload = JSON.parse(data);
      if (event === 'error') throw new Error(payload.message || '操作失败');
      if (event === 'done') return payload;
      onFrame?.(event, payload);
    }
  }
  throw new Error('连接意外结束，未收到完成帧');
}

// ========== 构建弹窗 ==========

function openBuildModal(node) {
  const isSSH = node.mode === 'ssh';
  let mode = isSSH ? 'remote' : 'upload';
  // 远端目录浏览状态。
  let browseDir = '';
  // 上传文件表：relPath -> File，文件夹选择时剥掉浏览器给出的首层目录前缀。
  const uploadFiles = new Map();

  const body = document.createElement('div');
  body.innerHTML = `
    <div class="seg" id="ctxModeSeg">
      <button type="button" class="seg-btn" data-mode="remote" ${isSSH ? '' : 'disabled title="仅 SSH 接入节点支持远端目录构建"'}>远端目录</button>
      <button type="button" class="seg-btn" data-mode="upload">本地上传</button>
    </div>

    <div id="paneRemote" ${isSSH ? '' : 'hidden'}>
      <label class="field"><span>上下文目录<span class="hint">节点上的绝对路径，构建会把该目录整体打包发送给 Docker</span></span>
        <div class="editor-path-row">
          <input id="ctxDir" class="mono" placeholder="/opt/myapp" autocomplete="off"/>
          <button class="btn btn-sm" id="btnBrowse" type="button">浏览</button>
        </div>
      </label>
      <div id="dirBrowser" class="dir-browser" hidden></div>
      <label class="field"><span>Dockerfile 路径<span class="hint">相对于上下文目录，默认 Dockerfile</span></span>
        <div class="editor-path-row">
          <input id="remoteDockerfile" class="mono" value="Dockerfile" autocomplete="off"/>
          <button class="btn btn-sm" id="btnLoadDockerfile" type="button">读取到编辑器</button>
          <button class="btn btn-sm" id="btnSaveDockerfile" type="button">保存到节点</button>
        </div>
      </label>
    </div>

    <div id="paneUpload" ${isSSH ? 'hidden' : ''}>
      <div class="field">
        <span>构建上下文文件<span class="hint">单文件可多选；文件夹会自动剥除首层目录名，总大小上限 50 MiB</span></span>
        <div class="editor-path-row">
          <input type="file" id="filePick" multiple hidden/>
          <input type="file" id="dirPick" hidden/>
          <button class="btn btn-sm" id="btnPickFiles" type="button">选择文件</button>
          <button class="btn btn-sm" id="btnPickDir" type="button">选择文件夹</button>
          <button class="btn btn-sm" id="btnClearFiles" type="button">清空</button>
        </div>
        <div id="fileList" class="file-list muted">未选择文件</div>
      </div>
    </div>

    <label class="field"><span>Dockerfile 内容<span class="hint">上传模式以此覆盖上下文中的 Dockerfile；远端模式可读取节点文件后编辑保存</span></span>
      <textarea id="dockerfileEditor" rows="7" class="mono">${escapeHTML(DEFAULT_DOCKERFILE)}</textarea></label>

    <label class="field"><span>镜像标签<span class="hint">每行一个，例如 registry.example.com/app:v1.0</span></span>
      <textarea id="buildTags" rows="2" class="mono" placeholder="myapp:v1.0"></textarea></label>

    <div class="field">
      <span>构建参数（--build-arg）</span>
      <div id="argRows"></div>
      <button class="btn btn-sm" id="btnAddArg" type="button" style="margin-top:6px">＋ 添加参数</button>
    </div>

    <div class="form-inline-row">
      <label class="switch"><input type="checkbox" id="optNoCache"/><span class="track"></span><span class="switch-label">--no-cache</span></label>
      <label class="switch"><input type="checkbox" id="optPull"/><span class="track"></span><span class="switch-label">始终拉取基础镜像</span></label>
      <input id="optPlatform" placeholder="平台（可选，如 linux/arm64）" style="width:200px"/>
    </div>

    <div class="field">
      <label class="switch"><input type="checkbox" id="optPush"/><span class="track"></span><span class="switch-label">构建成功后推送到镜像仓库</span></label>
      <div id="pushFields" hidden style="margin-top:8px">
        <div class="editor-path-row">
          <input id="pushUsername" placeholder="用户名" autocomplete="off"/>
          <input id="pushPassword" type="password" placeholder="密码/令牌" autocomplete="new-password"/>
        </div>
        <div class="hint" style="margin-top:6px">仓库地址按镜像标签前缀自动识别，无需手填；凭据仅用于本次推送请求，面板不会保存，推送引用取第一个镜像标签。</div>
      </div>
    </div>

    <div class="log-box" id="buildLog" style="height:32vh" hidden></div>`;

  const footer = document.createElement('div');
  footer.style.display = 'flex';
  footer.style.gap = '10px';
  footer.innerHTML = `
    <button class="btn" data-act="cancel">关闭</button>
    <button class="btn btn-primary" data-act="build">开始构建</button>`;

  let abortCtrl = null;
  const modal = openModal({ title: `构建镜像 · ${node.name}`, body, footer, wide: true, onClose: () => abortCtrl?.abort() });
  const $ = (id) => body.querySelector(id);

  // 上下文模式切换。
  const syncMode = () => {
    body.querySelectorAll('.seg-btn').forEach((b) => {
      b.classList.toggle('active', b.dataset.mode === mode);
    });
    $('#paneRemote').hidden = mode !== 'remote';
    $('#paneUpload').hidden = mode !== 'upload';
  };
  body.querySelectorAll('.seg-btn').forEach((b) => {
    b.onclick = () => { if (!b.disabled) { mode = b.dataset.mode; syncMode(); } };
  });
  syncMode();

  // 构建参数动态行。
  const argRows = $('#argRows');
  const addArgRow = (k = '', v = '') => {
    const row = document.createElement('div');
    row.className = 'editor-path-row arg-row';
    row.innerHTML = `
      <input class="arg-key mono" placeholder="参数名" value="${escapeHTML(k)}"/>
      <input class="arg-val mono" placeholder="参数值" value="${escapeHTML(v)}"/>
      <button class="btn btn-sm" type="button">删除</button>`;
    row.querySelector('button').onclick = () => row.remove();
    argRows.appendChild(row);
  };
  $('#btnAddArg').onclick = () => addArgRow();
  addArgRow();

  // 远端目录浏览。
  const dirBrowser = $('#dirBrowser');
  const renderDir = async (dir) => {
    browseDir = dir;
    dirBrowser.hidden = false;
    dirBrowser.innerHTML = '<div class="loading">加载中…</div>';
    try {
      const entries = await api.get(`/nodes/${node.id}/images/build/dir?dir=${encodeURIComponent(dir)}`);
      if (!entries.length) {
        dirBrowser.innerHTML = '<div class="muted" style="padding:8px 0">该目录为空</div>';
        return;
      }
      dirBrowser.innerHTML = `
        <div class="wz-path muted mono">${escapeHTML(dir)}</div>
        ${entries.map((e) => `
          <div class="wz-entry ${e.is_dir ? 'wz-dir' : 'wz-file'}" data-path="${escapeHTML(e.path)}" data-dir="${e.is_dir ? '1' : '0'}">
            ${e.is_dir ? '📁' : '📄'} ${escapeHTML(e.name)}
          </div>`).join('')}`;
      dirBrowser.querySelectorAll('.wz-entry').forEach((el) => {
        el.onclick = () => {
          if (el.dataset.dir === '1') {
            renderDir(el.dataset.path);
          } else {
            // 点文件：目录锁定为当前浏览目录，Dockerfile 相对路径取文件名。
            $('#ctxDir').value = browseDir;
            const base = el.dataset.path.split('/').pop();
            $('#remoteDockerfile').value = base;
            toast(`已选择上下文目录，Dockerfile：${base}`, 'info');
          }
        };
      });
    } catch (err) {
      dirBrowser.innerHTML = `<div class="empty" style="padding:8px 0">${escapeHTML(err.message)}</div>`;
    }
  };
  $('#btnBrowse').onclick = () => {
    const dir = $('#ctxDir').value.trim() || '/';
    renderDir(dir);
  };

  // 远端 Dockerfile 读取/保存。
  $('#btnLoadDockerfile').onclick = async () => {
    const dir = $('#ctxDir').value.trim();
    const rel = $('#remoteDockerfile').value.trim() || 'Dockerfile';
    if (!dir) return toast('请先填写并选择上下文目录', 'error');
    const full = `${dir.replace(/\/$/, '')}/${rel}`;
    try {
      const view = await api.get(`/nodes/${node.id}/images/build/file?path=${encodeURIComponent(full)}`);
      $('#dockerfileEditor').value = view.content;
      toast('Dockerfile 已载入编辑器', 'success');
    } catch (err) {
      toast(err.message, 'error', 5000);
    }
  };
  $('#btnSaveDockerfile').onclick = async () => {
    const dir = $('#ctxDir').value.trim();
    const rel = $('#remoteDockerfile').value.trim() || 'Dockerfile';
    const content = $('#dockerfileEditor').value;
    if (!dir) return toast('请先填写并选择上下文目录', 'error');
    if (!content.trim()) return toast('Dockerfile 内容不能为空', 'error');
    const full = `${dir.replace(/\/$/, '')}/${rel}`;
    const ok2 = await confirmDialog({
      title: '保存 Dockerfile',
      content: `覆盖写入节点文件 ${full}？原文件会自动备份。`,
      confirmText: '保存',
    });
    if (!ok2) return;
    try {
      await api.post(`/nodes/${node.id}/images/build/file`, { path: full, content });
      toast('Dockerfile 已安全写入节点', 'success');
    } catch (err) {
      toast(err.message, 'error', 5000);
    }
  };

  // 本地上传文件收集。
  // uploadTotalBytes 汇总当前待上传文件字节数，供列表展示与提交前 50 MiB 预检。
  const uploadTotalBytes = () => Array.from(uploadFiles.values()).reduce((sum, f) => sum + f.size, 0);
  const renderFileList = () => {
    const list = $('#fileList');
    if (!uploadFiles.size) {
      list.className = 'file-list muted';
      list.textContent = '未选择文件';
      return;
    }
    const total = uploadTotalBytes();
    const over = total > MAX_UPLOAD_BYTES;
    list.className = 'file-list';
    list.innerHTML = `
      <div class="file-row mono" style="font-weight:600;color:${over ? '#dc2626' : 'inherit'}">
        <span>共 ${uploadFiles.size} 个文件，合计 ${formatBytes(total)}${over ? '（已超 50 MiB 上限，请精简后再构建）' : ''}</span>
      </div>
      ${Array.from(uploadFiles.entries())
        .map(([p, f]) => `<div class="file-row mono"><span>${escapeHTML(p)}</span><span class="muted">${formatBytes(f.size)}</span></div>`)
        .join('')}`;
  };
  const collectFiles = (fileList, stripFirstSegment) => {
    for (const f of Array.from(fileList)) {
      let rel = f.webkitRelativePath || f.name;
      if (stripFirstSegment && rel.includes('/')) rel = rel.slice(rel.indexOf('/') + 1);
      uploadFiles.set(rel, f);
    }
    renderFileList();
  };
  $('#btnPickFiles').onclick = () => $('#filePick').click();
  $('#btnPickDir').onclick = () => {
    const input = $('#dirPick');
    input.setAttribute('webkitdirectory', '');
    input.setAttribute('directory', '');
    input.click();
  };
  $('#filePick').onchange = (e) => collectFiles(e.target.files, false);
  $('#dirPick').onchange = (e) => collectFiles(e.target.files, true);
  $('#btnClearFiles').onclick = () => { uploadFiles.clear(); renderFileList(); };

  // 推送区域显隐。
  $('#optPush').onchange = (e) => { $('#pushFields').hidden = !e.target.checked; };

  // 日志输出。
  const logBox = $('#buildLog');
  const lineCount = { n: 0 };
  const appendLog = (text, cls = '') => {
    logBox.hidden = false;
    const div = document.createElement('div');
    div.className = 'log-line ' + cls;
    div.textContent = text;
    logBox.appendChild(div);
    lineCount.n++;
    while (logBox.childElementCount > MAX_LOG_LINES) logBox.firstElementChild.remove();
    logBox.scrollTop = logBox.scrollHeight;
  };
  const onFrame = (_event, msg) => {
    if (msg.stream) appendLog(msg.stream.replace(/\n$/, ''), msg.error ? 'stderr' : '');
    else if (msg.status) appendLog([msg.id, msg.status, msg.progress].filter(Boolean).join(' | '));
    if (msg.error) appendLog('✗ ' + msg.error, 'stderr');
  };

  const collectArgs = () => {
    const args = {};
    argRows.querySelectorAll('.arg-row').forEach((row) => {
      const k = row.querySelector('.arg-key').value.trim();
      if (k) args[k] = row.querySelector('.arg-val').value;
    });
    return args;
  };

  const buildBtn = footer.querySelector('[data-act=build]');
  const cancelBtn = footer.querySelector('[data-act=cancel]');
  cancelBtn.onclick = () => {
    if (abortCtrl) abortCtrl.abort();
    else modal.close();
  };

  buildBtn.onclick = async () => {
    const tags = $('#buildTags').value.split('\n').map((s) => s.trim()).filter(Boolean);
    if (!tags.length) return toast('至少填写一个镜像标签', 'error');
    const ctxDir = $('#ctxDir').value.trim();
    if (mode === 'remote' && !ctxDir) return toast('请选择远端上下文目录', 'error');
    if (mode === 'upload' && !uploadFiles.size && !$('#dockerfileEditor').value.trim()) {
      return toast('请上传上下文文件或填写 Dockerfile', 'error');
    }
    // 客户端预检：超限直接拦截不发请求，否则服务端在上传中途切连接只会得到不透明的 Failed to fetch。
    if (mode === 'upload') {
      const totalBytes = uploadTotalBytes() + new Blob([$('#dockerfileEditor').value]).size;
      if (totalBytes > MAX_UPLOAD_BYTES) {
        return toast(`上传上下文合计 ${formatBytes(totalBytes)}，超过 50 MiB 上限；请剔除 vendor/.git/构建产物等大文件，或改用 SSH 远端目录模式`, 'error', 8000);
      }
    }
    const buildArgs = collectArgs();
    const wantPush = $('#optPush').checked;
    const pushCred = {
      username: $('#pushUsername').value.trim(),
      password: $('#pushPassword').value,
    };
    if (wantPush && !pushCred.username) {
      return toast('推送需要填写仓库用户名（匿名推送请取消勾选后改用镜像页的推送入口）', 'error');
    }

    abortCtrl = new AbortController();
    buildBtn.disabled = true;
    cancelBtn.textContent = '取消构建';
    logBox.innerHTML = '';
    lineCount.n = 0;
    appendLog(`▶ 开始构建 ${tags.join(', ')}`);

    try {
      let record;
      if (mode === 'remote') {
        record = await streamBuildSSE(
          `/api/nodes/${node.id}/images/build`,
          JSON.stringify({
            context_mode: 'remote',
            context_dir: ctxDir,
            dockerfile_path: $('#remoteDockerfile').value.trim(),
            tags,
            build_args: buildArgs,
            no_cache: $('#optNoCache').checked,
            pull_base: $('#optPull').checked,
            platform: $('#optPlatform').value.trim(),
          }),
          false, abortCtrl.signal, onFrame,
        );
      } else {
        const form = new FormData();
        form.append('tags', JSON.stringify(tags));
        form.append('build_args', JSON.stringify(buildArgs));
        if ($('#optNoCache').checked) form.append('no_cache', '1');
        if ($('#optPull').checked) form.append('pull_base', '1');
        form.append('platform', $('#optPlatform').value.trim());
        form.append('inline_dockerfile', $('#dockerfileEditor').value);
        // Go 1.26 的 multipart 解析按 RFC 7578 对 filename 强制 filepath.Base 消毒，
        // 相对路径不能再借文件名传输（internal/x.go 会被拍成 x.go）：filename 只放序号，
        // 目录层级随 paths 普通表单字段上传，后端按下标配对还原。
        const relPaths = [];
        let uploadIndex = 0;
        for (const [rel, file] of uploadFiles) {
          form.append('files', file, `upload_${uploadIndex}`);
          relPaths.push(rel);
          uploadIndex++;
        }
        form.append('paths', JSON.stringify(relPaths));
        record = await streamBuildSSE(`/api/nodes/${node.id}/images/build`, form, true, abortCtrl.signal, onFrame);
      }
      appendLog('✓ 构建完成', 'stderr');
      toast('镜像构建成功', 'success');

      if (wantPush) {
        appendLog(`▶ 推送 ${tags[0]}`);
        await streamBuildSSE(
          `/api/nodes/${node.id}/images/push`,
          JSON.stringify({
            reference: tags[0],
            username: pushCred.username,
            password: pushCred.password,
            build_id: record?.id || 0,
          }),
          false, abortCtrl.signal, onFrame,
        );
        appendLog('✓ 推送完成', 'stderr');
        toast('镜像推送成功', 'success');
      }
      modal.close();
      load();
    } catch (err) {
      if (err.name === 'AbortError') appendLog('已取消构建', 'stderr');
      else {
        appendLog('✗ ' + err.message, 'stderr');
        toast(err.message, 'error', 5000);
      }
      load();
    } finally {
      abortCtrl = null;
      buildBtn.disabled = false;
      cancelBtn.textContent = '关闭';
    }
  };
}

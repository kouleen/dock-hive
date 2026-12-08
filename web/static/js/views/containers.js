// 容器管理视图：列表与实时资源占用、生命周期操作、详情、实时日志。
import { api, eventSourceURL } from '../api.js';
import {
  openModal, confirmDialog, toast, escapeHTML, formatBytes,
  formatTime, downloadText,
} from '../ui.js';
import { currentNode, onContainerStats } from '../store.js';

let unsubStats = null;
let statsNodeId = null;
let latestStats = {};
let keyword = '';
let showAll = true;

// stripAnsi 去除终端 ANSI 转义序列（颜色/光标控制等），避免日志里出现 [0m、[1;34m 之类的裸码。
const ANSI_PATTERN = /\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g;
function stripAnsi(text) {
  return text.replace(ANSI_PATTERN, '');
}

export const containersView = {
  async render(el) {
    const node = currentNode();
    if (!node) {
      el.innerHTML = emptyNodeHTML();
      return;
    }
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">容器 · ${escapeHTML(node.name)}</div>
          <div class="spacer"></div>
          <input id="containerSearch" placeholder="搜索名称/镜像" style="width:200px" value="${escapeHTML(keyword)}"/>
          <select id="containerScope" style="width:130px">
            <option value="all" ${showAll ? 'selected' : ''}>全部容器</option>
            <option value="running" ${!showAll ? 'selected' : ''}>仅运行中</option>
          </select>
          <button class="btn btn-sm" id="btnRefresh">刷新</button>
        </div>
        <div class="panel-body table-wrap">
          <div id="containerTable"><div class="loading">加载中…</div></div>
        </div>
      </div>`;

    document.getElementById('containerSearch').oninput = (e) => {
      keyword = e.target.value.trim();
      load();
    };
    document.getElementById('containerScope').onchange = (e) => {
      showAll = e.target.value === 'all';
      load();
    };
    document.getElementById('btnRefresh').onclick = load;

    // 指标改由后台采样器经 SSE 推送：先订阅防止种子快照与首条推送之间出现空档，
    // 再读一次内存快照即时填充；结构列表仍按需 load()，彻底移除 stats 定时轮询。
    statsNodeId = node.id;
    latestStats = {};
    unsubStats = onContainerStats(handleContainerStats);
    await seedSnapshot(node.id);
    await load();
    return () => {
      unsubStats?.();
      unsubStats = null;
    };
  },
};

// seedSnapshot 读取采样器内存快照作为首屏数据，没有缓存时静默等待 SSE 首推。
async function seedSnapshot(nodeId) {
  try {
    const snap = await api.get(`/nodes/${nodeId}/sampling`);
    if (snap?.container_stats) latestStats = snap.container_stats;
  } catch { /* 尚无快照，忽略 */ }
}

// handleContainerStats 接收后台推送的当前节点容器指标，只原地刷新数字单元格，
// 不重建整张表，避免打断操作与滚动位置。
function handleContainerStats(payload) {
  if (!payload || payload.node_id !== statsNodeId) return;
  latestStats = payload.stats || {};
  paintStatsCells();
}

function emptyNodeHTML() {
  return `<div class="empty"><div class="icon">📦</div>
    <div>请先在右上角选择一个节点</div>
    <div class="muted" style="margin-top:6px">或前往「节点管理」新增节点</div></div>`;
}

async function load() {
  const node = currentNode();
  const box = document.getElementById('containerTable');
  if (!node || !box) return;
  try {
    // 只拉容器结构（单次轻量请求）；资源指标来自 SSE 维护的 latestStats，不再随列表轮询。
    const containers = await api.get(`/nodes/${node.id}/containers?all=${showAll}`);
    containers.forEach((c) => { c.stats = latestStats[c.id] || null; });
    const filtered = keyword
      ? containers.filter((c) =>
        c.name.includes(keyword) || c.image.includes(keyword) || c.id.includes(keyword))
      : containers;
    if (!filtered.length) {
      box.innerHTML = '<div class="empty"><div class="icon">📭</div>该节点下没有匹配的容器</div>';
      return;
    }
    box.innerHTML = tableHTML(filtered);
    box.querySelectorAll('[data-act]').forEach((btn) => {
      btn.onclick = () => handleOp(btn.dataset.act, btn.dataset.id);
    });
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

// paintStatsCells 用 latestStats 原地刷新当前表格里的指标单元格。
// 单元格带 data-stat + data-cid 锚点，只更新文本、不重建 DOM；
// 已被过滤掉或已删除的容器查不到锚点，自然跳过。
function paintStatsCells() {
  const box = document.getElementById('containerTable');
  if (!box) return;
  Object.entries(latestStats).forEach(([cid, s]) => {
    const cpu = box.querySelector(`[data-stat="cpu"][data-cid="${cid}"]`);
    if (cpu) cpu.textContent = s.cpu_percent.toFixed(1) + '%';
    const mem = box.querySelector(`[data-stat="mem"][data-cid="${cid}"]`);
    if (mem) mem.textContent = `${formatBytes(s.mem_usage)} / ${s.mem_percent.toFixed(1)}%`;
    const net = box.querySelector(`[data-stat="net"][data-cid="${cid}"]`);
    if (net) net.textContent = `↓${formatBytes(s.network_rx)} ↑${formatBytes(s.network_tx)}`;
  });
}

function tableHTML(rows) {
  return `
  <table class="data">
    <thead><tr>
      <th>名称</th><th>状态</th><th>镜像</th><th>端口映射</th>
      <th>CPU</th><th>内存</th><th>网络 I/O</th><th>创建时间</th><th>操作</th>
    </tr></thead>
    <tbody>
      ${rows.map((c) => {
        const s = c.stats;
        return `<tr>
          <td data-label="名称"><b>${escapeHTML(c.name)}</b><br/><span class="mono muted">${escapeHTML(c.id.slice(0, 12))}</span></td>
          <td data-label="状态"><span class="badge ${escapeHTML(c.state)}">${escapeHTML(c.status)}</span></td>
          <td data-label="镜像">${escapeHTML(c.image)}</td>
          <td data-label="端口" class="mono">${escapeHTML(portText(c.ports))}</td>
          <td data-label="CPU" data-stat="cpu" data-cid="${c.id}">${s ? s.cpu_percent.toFixed(1) + '%' : '-'}</td>
          <td data-label="内存" data-stat="mem" data-cid="${c.id}">${s ? formatBytes(s.mem_usage) + ' / ' + s.mem_percent.toFixed(1) + '%' : '-'}</td>
          <td data-label="网络 I/O" data-stat="net" data-cid="${c.id}">${s ? '↓' + formatBytes(s.network_rx) + ' ↑' + formatBytes(s.network_tx) : '-'}</td>
          <td data-label="创建时间">${formatTime(c.created_at)}</td>
          <td data-label="操作" class="actions-cell">
            <div class="actions">
              <button class="btn btn-sm" data-act="logs" data-id="${c.id}">日志</button>
              <button class="btn btn-sm" data-act="detail" data-id="${c.id}">详情</button>
              ${c.running
                ? `<button class="btn btn-sm" data-act="stop" data-id="${c.id}">停止</button>
                   <button class="btn btn-sm" data-act="restart" data-id="${c.id}">重启</button>
                   <button class="btn btn-sm" data-act="pause" data-id="${c.id}">暂停</button>`
                : `<button class="btn btn-sm" data-act="start" data-id="${c.id}">启动</button>`}
              ${c.state === 'paused' ? `<button class="btn btn-sm" data-act="unpause" data-id="${c.id}">恢复</button>` : ''}
              <button class="btn btn-sm" data-act="rename" data-id="${c.id}">重命名</button>
              <button class="btn btn-sm btn-danger" data-act="remove" data-id="${c.id}">删除</button>
            </div>
          </td>
        </tr>`;
      }).join('')}
    </tbody>
  </table>`;
}

function portText(ports) {
  if (!ports || !ports.length) return '-';
  // 后端 PortMapping 的 JSON 字段是 container_port/host_port，曾误写 p.container 导致恒为 undefined。
  return ports.map((p) => {
    const host = p.host || '0.0.0.0';
    return p.host_port
      ? `${host}:${p.host_port}->${p.container_port}/${p.type}`
      : `${p.container_port}/${p.type}`;
  }).join(', ');
}

async function handleOp(op, id) {
  const node = currentNode();
  const base = `/nodes/${node.id}/containers/${id}`;
  if (op === 'logs') return openLogs(node, id);
  if (op === 'detail') return openDetail(node, id);
  if (op === 'rename') return renameContainer(node, id);
  if (op === 'remove') {
    const force = await confirmDialog({
      title: '删除容器',
      content: '确认删除该容器？运行中的容器将强制停止后删除，数据卷不会被删除。',
      danger: true, confirmText: '强制删除',
    });
    if (!force) return;
    try {
      await api.post(`${base}/remove?force=true`);
      toast('容器已删除', 'success');
      load();
    } catch (err) { toast(err.message, 'error', 5000); }
    return;
  }
  try {
    await api.post(`${base}/${op}`);
    toast(`操作 ${op} 已下发`, 'success');
    setTimeout(load, 800);
  } catch (err) {
    toast(err.message, 'error', 5000);
  }
}

async function renameContainer(node, id) {
  const input = document.createElement('input');
  input.placeholder = '输入新的容器名称';
  const footer = document.createElement('div');
  footer.style.display = 'flex';
  footer.style.gap = '10px';
  footer.innerHTML = `<button class="btn" data-act="cancel">取消</button>
    <button class="btn btn-primary" data-act="ok">保存</button>`;
  const modal = openModal({ title: '重命名容器', body: input, footer });
  footer.querySelector('[data-act=cancel]').onclick = modal.close;
  footer.querySelector('[data-act=ok]').onclick = async () => {
    const name = input.value.trim();
    if (!name) return toast('名称不能为空', 'error');
    try {
      await api.post(`/nodes/${node.id}/containers/${id}/rename`, { name });
      toast('重命名成功', 'success');
      modal.close();
      load();
    } catch (err) { toast(err.message, 'error', 5000); }
  };
  setTimeout(() => input.focus(), 50);
}

async function openDetail(node, id) {
  const modal = openModal({ title: '容器详情', body: '<div class="loading">加载中…</div>', wide: true });
  try {
    const d = await api.get(`/nodes/${node.id}/containers/${id}`);
    const cfg = d.Config || {};
    const hostCfg = d.HostConfig || {};
    const mounts = (d.Mounts || []).map((m) =>
      `<tr><td>${escapeHTML(m.Type)}</td><td class="mono">${escapeHTML(m.Source)}</td>
       <td class="mono">${escapeHTML(m.Destination)}</td><td>${m.RW ? '读写' : '只读'}</td></tr>`).join('');
    const nets = Object.entries(d.NetworkSettings?.Networks || {}).map(([name, net]) =>
      `<tr><td>${escapeHTML(name)}</td><td class="mono">${escapeHTML(net.IPAddress || '-')}</td>
       <td class="mono">${escapeHTML(net.Gateway || '-')}</td></tr>`).join('');
    modal.bodyEl.innerHTML = `
      <dl class="detail-grid">
        <dt>名称</dt><dd><b>${escapeHTML(d.Name?.replace(/^\//, ''))}</b></dd>
        <dt>状态</dt><dd>${escapeHTML(d.State?.Status)} ${d.State?.Running ? '(运行中)' : ''} ${d.State?.Error ? escapeHTML(d.State.Error) : ''}</dd>
        <dt>镜像</dt><dd class="mono">${escapeHTML(cfg.Image)}</dd>
        <dt>命令</dt><dd class="mono">${escapeHTML((cfg.Cmd || []).join(' ')) || '-'}</dd>
        <dt>入口</dt><dd class="mono">${escapeHTML((cfg.Entrypoint || []).join(' ')) || '-'}</dd>
        <dt>重启策略</dt><dd>${escapeHTML(hostCfg.RestartPolicy?.Name || 'no')}</dd>
        <dt>网络模式</dt><dd>${escapeHTML(hostCfg.NetworkMode || '-')}</dd>
        <dt>环境变量</dt><dd class="mono" style="white-space:pre-wrap">${escapeHTML((cfg.Env || []).join('\n')) || '-'}</dd>
      </dl>
      <h4 style="margin:18px 0 8px">挂载 (${(d.Mounts || []).length})</h4>
      ${mounts ? `<table class="data"><thead><tr><th>类型</th><th>宿主路径</th><th>容器路径</th><th>权限</th></tr></thead><tbody>${mounts}</tbody></table>` : '<div class="muted">无挂载</div>'}
      <h4 style="margin:18px 0 8px">网络</h4>
      ${nets ? `<table class="data"><thead><tr><th>网络</th><th>IP</th><th>网关</th></tr></thead><tbody>${nets}</tbody></table>` : '<div class="muted">无网络</div>'}
      <h4 style="margin:18px 0 8px">端口绑定</h4>
      <pre class="code-block">${escapeHTML(JSON.stringify(d.NetworkSettings?.Ports || {}, null, 2))}</pre>`;
  } catch (err) {
    modal.bodyEl.innerHTML = `<div class="empty">加载失败: ${escapeHTML(err.message)}</div>`;
  }
}

// ========== 实时日志 ==========
async function openLogs(node, id) {
  const body = document.createElement('div');
  body.innerHTML = `
    <div class="log-toolbar">
      <input id="logSearch" placeholder="关键词过滤…"/>
      <label class="checkbox-row" style="gap:6px">
        <input type="checkbox" id="logFollow" checked/><span>跟随</span>
      </label>
      <label class="checkbox-row" style="gap:6px">
        <input type="checkbox" id="logTS" checked/><span>时间戳</span>
      </label>
      <button class="btn btn-sm" id="logClear">清屏</button>
      <button class="btn btn-sm" id="logDownload">下载</button>
      <span class="muted" id="logCount" style="font-size:12px;margin-left:auto"></span>
    </div>
    <div class="log-box" id="logBox"></div>`;
  // onClose 保证弹窗以任意方式关闭（✕/遮罩/Esc）都断开 follow 流，
  // 否则 EventSource 在后台存活并被浏览器自动重连，网络面板会持续刷 logs 请求。
  openModal({
    title: `容器日志 · ${id.slice(0, 12)}`,
    body,
    wide: true,
    onClose: () => es?.close(),
  });
  const logBox = body.querySelector('#logBox');
  let lineCount = 0;
  let es = null;

  // applyFilter 必须先于 appendLine 声明：历史日志在 await fetch 返回后立即
  // 经 appendLine 调用它，const 存在暂时性死区，后置声明会抛
  // "Cannot access 'applyFilter' before initialization"。
  const applyFilter = () => {
    const kw = body.querySelector('#logSearch').value.trim().toLowerCase();
    logBox.querySelectorAll('.log-line').forEach((line) => {
      line.classList.toggle('hide', kw && !line.dataset.raw.toLowerCase().includes(kw));
    });
  };
  body.querySelector('#logSearch').oninput = applyFilter;

  const appendLine = (stream, line) => {
    const clean = stripAnsi(line);
    const div = document.createElement('div');
    div.className = `log-line ${stream}`;
    div.dataset.raw = clean;
    div.textContent = clean;
    logBox.appendChild(div);
    if (++lineCount > 2000) {
      logBox.firstChild?.remove();
      lineCount--;
    }
    logBox.scrollTop = logBox.scrollHeight;
    body.querySelector('#logCount').textContent = `${lineCount} 行`;
    applyFilter();
  };

  // 先拉取历史尾部日志，再建立 follow 流。
  const ts = body.querySelector('#logTS').checked ? 1 : 0;
  try {
    const resp = await fetch(eventSourceURL(
      `/nodes/${node.id}/containers/${id}/logs?follow=0&tail=300&timestamps=${ts}`));
    const text = await resp.text();
    text.split('\n').filter(Boolean).forEach((line) => appendLine('stdout', line));
  } catch (err) {
    appendLine('stderr', '历史日志加载失败: ' + err.message);
  }

  const connect = () => {
    es?.close();
    es = new EventSource(eventSourceURL(
      `/nodes/${node.id}/containers/${id}/logs?follow=1&tail=50&timestamps=${ts}`));
    es.addEventListener('log', (e) => {
      const msg = JSON.parse(e.data);
      appendLine(msg.stream, msg.line);
    });
    es.onerror = () => {
      // EventSource 遇到错误（HTTP 4xx/5xx、节点离线、网络中断）默认会无限自动重连，
      // 这正是网络面板里 logs?follow=1 请求一直刷的根因。这里主动 close 终止重连，
      // 取消「跟随」勾选并提示，由用户手动重新勾选恢复，避免后台请求堆积。
      if (!es) return;
      es.close();
      es = null;
      const follow = body.querySelector('#logFollow');
      if (follow) follow.checked = false;
      appendLine('stderr', '日志连接已中断，重新勾选「跟随」可手动恢复');
    };
  };
  connect();

  body.querySelector('#logClear').onclick = () => { logBox.innerHTML = ''; lineCount = 0; };
  body.querySelector('#logFollow').onchange = (e) => {
    if (e.target.checked) connect();
    else { es?.close(); es = null; }
  };
  body.querySelector('#logTS').onchange = () => { es?.close(); logBox.innerHTML = ''; lineCount = 0; connect(); };
  body.querySelector('#logDownload').onclick = async () => {
    const resp = await fetch(eventSourceURL(
      `/nodes/${node.id}/containers/${id}/logs?follow=0&tail=5000&timestamps=1&download=1`));
    downloadText(`${id.slice(0, 12)}.log`, await resp.text());
  };
}

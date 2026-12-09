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

// 打开日志时默认回看的历史行数：只取尾部少量行，避免大日志容器首屏拉取过多内容
// 被反向代理判定超时/重置而打不开。历史与实时流职责分离（见 openLogs）。
const HISTORY_TAIL = 10;
// 向上滚动时每次向 Docker 拉取的更早日志行数（until 游标分页）。
const HISTORY_PAGE = 50;
// 日志 DOM 节点硬上限，防止长时间停留或频繁翻页导致节点无限膨胀拖慢页面。
const MAX_LOG_LINES = 5000;
// Docker timestamps 行前缀形如 2026-12-09T02:38:21.112168886Z，空格后才是正文。
const DOCKER_TS_PATTERN = /^(\d{4}-\d{2}-\d{2}T\S+)\s([\s\S]*)$/;

// parseLogLine 拆出 Docker 注入的 RFC3339 时间戳与正文；无时间戳时 ts 返回 null。
function parseLogLine(raw) {
  const m = DOCKER_TS_PATTERN.exec(raw);
  return m ? { ts: m[1], content: m[2] } : { ts: null, content: raw };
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
        <dt>TTY 模式</dt><dd>${cfg.Tty ? '开启（日志为原始流）' : '关闭（stdout/stderr 复用流）'}</dd>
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
      <label class="switch">
        <input type="checkbox" id="logFollow" checked/>
        <span class="track"></span><span class="switch-label">跟随</span>
      </label>
      <label class="switch">
        <input type="checkbox" id="logTS" checked/>
        <span class="track"></span><span class="switch-label">时间戳</span>
      </label>
      <button class="btn btn-sm" id="logClear">清屏</button>
      <button class="btn btn-sm" id="logDownload">下载</button>
      <span class="muted" id="logCount" style="font-size:12px;margin-left:auto"></span>
    </div>
    <div class="log-wrap">
      <div class="log-top-hint" id="logTopHint">向上滚动加载更早日志</div>
      <div class="log-box" id="logBox"></div>
      <button class="log-jump-bottom" id="logJump" style="display:none">↓ 回到底部</button>
    </div>`;
  let es = null;
  // session 单调递增标识每一次 connect：旧连接残留的 error 事件凭令牌比对被丢弃，
  // 确保「连接已中断」提示每次断线最多一行，不会因代理抖动/多次重连刷屏。
  let session = 0;
  // onClose 保证弹窗以任意方式关闭（✕/遮罩/Esc）都断开 follow 流，
  // 否则 EventSource 在后台存活并被浏览器自动重连，网络面板会持续刷 logs 请求。
  openModal({
    title: `容器日志 · ${id.slice(0, 12)}`,
    body,
    wide: true,
    onClose: () => es?.close(),
  });

  const logBox = body.querySelector('#logBox');
  const topHint = body.querySelector('#logTopHint');
  const jumpBtn = body.querySelector('#logJump');

  // —— 历史分页与跟随状态 ——
  const keySet = new Set();   // 已渲染行的稳定键，历史窗口重叠时按它去重
  let oldestTs = null;        // 当前最旧行时间戳，作为下一次 until 翻页游标
  let hasMoreOlder = true;    // 是否还可能存在更早日志
  let loadingOlder = false;   // 历史加载门控，防止滚动事件重复触发
  let autoFollow = true;      // 是否自动滚到底部，用户主动上滑后置 false
  let showTS = body.querySelector('#logTS').checked;
  // Docker 的 tail 作用于「整个日志文件的最后 N 行」，until 只在该窗口内二次过滤，
  // 固定小 tail 深翻页时窗口够不到更早历史。故每次翻页递增窗口，使其始终覆盖当前最旧行之前。
  let tailWindow = HISTORY_TAIL;

  const isPinnedToBottom = () =>
    logBox.scrollTop + logBox.clientHeight >= logBox.scrollHeight - 8;
  const lineKey = (ts, content) => (ts ? `${ts}|${content}` : content);

  // renderLineContent 按 showTS 决定是否渲染时间戳；时间戳独立 span 弱化着色，
  // 与正文形成层次。全程 textContent/DOM 节点拼接，不碰 innerHTML，避免日志内容注入。
  const renderLineContent = (div, ts, content) => {
    div.textContent = '';
    if (showTS && ts) {
      const tsEl = document.createElement('span');
      tsEl.className = 'ts';
      tsEl.textContent = ts;
      div.append(tsEl, document.createTextNode(' ' + content));
    } else {
      div.textContent = content;
    }
  };

  // buildLineDiv 把一行原始日志解析为带去重键/时间戳游标的 DOM 节点。
  const buildLineDiv = (stream, raw) => {
    const { ts, content } = parseLogLine(raw);
    const div = document.createElement('div');
    div.className = `log-line ${stream}`;
    div.dataset.key = lineKey(ts, content);
    div.dataset.ts = ts || '';
    div.dataset.raw = raw;
    renderLineContent(div, ts, content);
    return { div, key: div.dataset.key, ts };
  };

  // trimToLimit 控制 DOM 上限：跟随中删最旧行、浏览历史时删最新行，始终保住当前浏览焦点。
  const trimToLimit = (focus) => {
    while (logBox.childElementCount > MAX_LOG_LINES) {
      const node = focus === 'bottom' ? logBox.firstChild : logBox.lastChild;
      if (!node) break;
      keySet.delete(node.dataset.key);
      node.remove();
    }
  };

  // applyFilter 必须先于 appendLine/prependLines 声明，const 存在暂时性死区。
  // 同时负责刷新计数：无关键词显示总行数，有关键词显示「匹配 X / 共 N 行」，
  // 避免过滤后计数仍显示全部行数造成误导。
  const applyFilter = () => {
    const kw = body.querySelector('#logSearch').value.trim().toLowerCase();
    let visible = 0;
    logBox.querySelectorAll('.log-line').forEach((line) => {
      const hidden = !!kw && !line.dataset.raw.toLowerCase().includes(kw);
      line.classList.toggle('hide', hidden);
      if (!hidden) visible++;
    });
    const total = logBox.childElementCount;
    body.querySelector('#logCount').textContent = kw
      ? `匹配 ${visible} / 共 ${total} 行`
      : `${total} 行`;
  };
  // 行数变化后统一走 applyFilter，保证计数与过滤态一致。
  const updateCount = () => applyFilter();
  body.querySelector('#logSearch').oninput = applyFilter;

  // appendLine 追加新行（首屏历史 + SSE 实时）。仅自动跟随态才滚到底，避免打断用户上滑浏览。
  const appendLine = (stream, raw) => {
    const clean = stripAnsi(raw);
    const { div, key } = buildLineDiv(stream, clean);
    if (keySet.has(key)) return;
    keySet.add(key);
    logBox.appendChild(div);
    trimToLimit('bottom');
    if (autoFollow) logBox.scrollTop = logBox.scrollHeight;
    updateCount();
    applyFilter();
  };

  // prependLines 把更早日志头插到顶部，按高度差修正 scrollTop 保持视口不跳动。
  // 入参按旧→新排列；重叠窗口中的重复行按键跳过，返回实际新增行数。
  const prependLines = (rawLines) => {
    const frag = document.createDocumentFragment();
    let added = 0;
    let newOldest = null;
    for (const raw of rawLines) {
      const clean = stripAnsi(raw);
      const { div, key, ts } = buildLineDiv('stdout', clean);
      if (keySet.has(key)) continue;
      keySet.add(key);
      frag.appendChild(div);
      added++;
      if (ts && !newOldest) newOldest = ts; // 旧→新顺序下首个带 ts 的即最旧行
    }
    if (added === 0) return 0;
    const prevHeight = logBox.scrollHeight;
    const prevTop = logBox.scrollTop;
    logBox.insertBefore(frag, logBox.firstChild);
    logBox.scrollTop = prevTop + (logBox.scrollHeight - prevHeight);
    if (newOldest) oldestTs = newOldest;
    trimToLimit('top');
    updateCount();
    applyFilter();
    return added;
  };

  const markNoMore = (msg = '已到最早日志') => {
    hasMoreOlder = false;
    topHint.textContent = msg;
  };

  // loadOlder 以 until=最旧行时间戳 向 Docker 取更早日志，返回旧→新后头部插入。
  // tail 窗口逐页递增（tailWindow），抵消 Docker「tail 先定位文件尾部、until 再过滤」的语义，
  // 保证读取范围始终覆盖当前最旧行之前；到顶只以去重后零新增为准，不看返回行数（末页本就不足一页）。
  const loadOlder = async () => {
    if (loadingOlder || !hasMoreOlder) return;
    if (!oldestTs) { markNoMore('该日志无时间戳，不支持向前翻页'); return; }
    loadingOlder = true;
    topHint.textContent = '加载更早日志…';
    tailWindow += HISTORY_PAGE;
    try {
      const resp = await fetch(eventSourceURL(
        `/nodes/${node.id}/containers/${id}/logs?follow=0&tail=${tailWindow}&timestamps=1&until=${encodeURIComponent(oldestTs)}`));
      const text = await resp.text();
      const rawLines = text.split('\n').filter(Boolean);
      const added = prependLines(rawLines);
      if (added === 0) {
        // 递增窗口已覆盖到文件头仍无新增，才是真正触达日志起点。
        markNoMore();
        return;
      }
      topHint.textContent = '向上滚动加载更早日志';
      // 内容仍不足一屏时不会产生滚动事件，自动续拉直到撑满可视区或到顶，避免短行场景翻不动。
      if (hasMoreOlder && logBox.scrollHeight <= logBox.clientHeight + 40) {
        loadingOlder = false; // 放行递归重入
        await loadOlder();
      }
    } catch (err) {
      // 请求失败回退窗口计数，下次重试仍停在同一档，不会因虚增窗口而跳过日志。
      tailWindow -= HISTORY_PAGE;
      topHint.textContent = '更早日志加载失败：' + err.message;
    } finally {
      loadingOlder = false;
    }
  };

  // 滚动：到顶触发历史加载；离开/回到底部切换跟随态并显隐「回到底部」。
  logBox.addEventListener('scroll', () => {
    if (logBox.scrollTop < 30) void loadOlder();
    if (isPinnedToBottom()) {
      autoFollow = true;
      jumpBtn.style.display = 'none';
    } else {
      autoFollow = false;
      jumpBtn.style.display = '';
    }
  });
  jumpBtn.onclick = () => {
    logBox.scrollTop = logBox.scrollHeight;
    autoFollow = true;
    jumpBtn.style.display = 'none';
  };

  // 首屏固定带时间戳拉取尾部，用于初始化 until 游标；是否展示时间戳由 showTS 控制。
  // 历史只由普通 fetch 负责，follow 流 tail=0 不重放历史，二者职责分离，杜绝重复行。
  try {
    const resp = await fetch(eventSourceURL(
      `/nodes/${node.id}/containers/${id}/logs?follow=0&tail=${HISTORY_TAIL}&timestamps=1`));
    const text = await resp.text();
    const rawLines = text.split('\n').filter(Boolean);
    rawLines.forEach((line) => appendLine('stdout', line));
    for (const line of rawLines) {
      const { ts } = parseLogLine(stripAnsi(line));
      if (ts) { oldestTs = ts; break; }
    }
    if (!oldestTs) markNoMore('该日志无时间戳，不支持向前翻页');
    // 首屏行数撑不满日志框时不会产生滚动事件，用户无法靠上滑触发翻页。
    // 这里主动补拉，直到填满可视区或确认真的没有更早日志，避免短日志弹窗「无反应」。
    if (hasMoreOlder && logBox.scrollHeight <= logBox.clientHeight + 40) {
      void loadOlder();
    }
  } catch (err) {
    appendLine('stderr', '历史日志加载失败: ' + err.message);
  }

  const connect = () => {
    es?.close();
    // 令牌先于新建连接自增：此前所有连接的 onerror 随即失效，只有本次连接能写中断提示。
    const token = ++session;
    // tail=0：follow 流不重放任何历史，只推连接建立后的新日志；历史已由 fetch 负责，避免重复行。
    es = new EventSource(eventSourceURL(
      `/nodes/${node.id}/containers/${id}/logs?follow=1&tail=0&timestamps=${showTS ? 1 : 0}`));
    es.addEventListener('log', (e) => {
      const msg = JSON.parse(e.data);
      appendLine(msg.stream, msg.line);
    });
    es.onerror = () => {
      // 非当前连接的残留事件直接忽略，杜绝「连接已中断」提示重复刷屏。
      if (token !== session) return;
      // EventSource 遇到错误默认会无限自动重连，这里主动 close 终止重连，
      // 取消「跟随」勾选并提示一次，由用户手动重新勾选恢复，避免后台请求堆积。
      es.close();
      es = null;
      const follow = body.querySelector('#logFollow');
      if (follow) follow.checked = false;
      appendLine('stderr', '日志连接已中断，重新勾选「跟随」可手动恢复');
    };
  };
  connect();

  body.querySelector('#logClear').onclick = () => {
    logBox.innerHTML = '';
    keySet.clear();
    oldestTs = null;
    hasMoreOlder = true;
    tailWindow = HISTORY_TAIL;
    topHint.textContent = '向上滚动加载更早日志';
    updateCount();
  };
  body.querySelector('#logFollow').onchange = (e) => {
    if (e.target.checked) connect();
    else { es?.close(); es = null; }
  };
  // 切换时间戳只重渲染现有行并让后续 SSE 行带上/去掉时间，无需清空已加载的历史。
  body.querySelector('#logTS').onchange = () => {
    showTS = body.querySelector('#logTS').checked;
    logBox.querySelectorAll('.log-line').forEach((d) => {
      const { ts, content } = parseLogLine(d.dataset.raw);
      renderLineContent(d, ts, content);
    });
    applyFilter();
    connect();
  };
  body.querySelector('#logDownload').onclick = async () => {
    const resp = await fetch(eventSourceURL(
      `/nodes/${node.id}/containers/${id}/logs?follow=0&tail=5000&timestamps=1&download=1`));
    downloadText(`${id.slice(0, 12)}.log`, await resp.text());
  };
}

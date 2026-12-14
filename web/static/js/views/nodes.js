// 节点管理视图：分组卡片、接入表单（本机/TLS/SSH）、连通测试、主机详情与资源指标。
import { api, getToken, handleUnauthorized } from '../api.js';
import {
  openModal, confirmDialog, toast, escapeHTML, formatBytes,
  formatTime, meterLevel,
} from '../ui.js';
import { state, refreshNodes, onNodeStatus, onNodeStats } from '../store.js';
import { hasPermission, currentUser } from '../auth.js';

let unsubStatus = null;
let unsubStats = null;
let ownerMap = new Map();

function isAdmin() {
  return currentUser()?.role_code === 'admin';
}

export const nodesView = {
  async render(el) {
    const canManage = hasPermission('node:manage');
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">节点列表</div>
          <div class="spacer"></div>
          ${canManage ? '<button class="btn btn-primary" id="btnAddNode">＋ 新增节点</button>' : ''}
        </div>
        <div class="panel-body" id="nodeGroups"><div class="loading">加载中…</div></div>
      </div>`;

    if (canManage) document.getElementById('btnAddNode').onclick = () => nodeForm(null);
    await paint();

    // 资源指标改由后台采样器经 SSE 推送：初次打开读一次内存快照即时渲染，
    // 之后 node_stats 事件到达时只原地更新对应卡片，不再前端定时轮询。
    unsubStatus = onNodeStatus(() => paint());
    unsubStats = onNodeStats(handleNodeStats);
    return () => {
      unsubStatus?.();
      unsubStats?.();
      unsubStatus = null;
      unsubStats = null;
    };
  },
};

async function paint() {
  const wrap = document.getElementById('nodeGroups');
  if (!wrap) return;
  if (!state.nodes.length) {
    const canManage = hasPermission('node:manage');
    wrap.innerHTML = `
      <div class="empty">
        <div class="icon">🖥</div>
        <div>还没有纳管任何节点</div>
        <div style="margin:10px 0 16px">${canManage ? '点击「新增节点」接入本机或远端 Docker 主机' : '当前账号尚未被授权任何节点，请联系管理员分配'}</div>
        ${canManage ? '<button class="btn btn-primary" id="btnEmptyAdd">＋ 新增节点</button>' : ''}
      </div>`;
    if (canManage) document.getElementById('btnEmptyAdd').onclick = () => nodeForm(null);
    return;
  }

  const groups = new Map();
  state.nodes.forEach((n) => {
    const g = n.group || '未分组';
    if (!groups.has(g)) groups.set(g, []);
    groups.get(g).push(n);
  });

  wrap.innerHTML = [...groups.entries()].map(([g, nodes]) => `
    <div style="margin-bottom:22px">
      <div style="font-weight:600;margin-bottom:10px;color:var(--text-2)">
        ${escapeHTML(g)} <span class="muted" style="font-weight:400">（${nodes.length}）</span>
      </div>
      <div class="grid">${nodes.map(cardHTML).join('')}</div>
    </div>`).join('');

  wrap.querySelectorAll('[data-action]').forEach((btn) => {
    btn.onclick = () => handleAction(btn.dataset.action, Number(btn.dataset.id));
  });
  paintStats();
}

function cardHTML(n) {
  const canManage = hasPermission('node:manage');
  const canAdmin = hasPermission('user:manage');
  const owner = canAdmin ? (ownerMap.get(n.created_by) || (n.created_by ? `用户#${n.created_by}` : '无主节点')) : null;
  return `
  <div class="panel node-card" data-node-id="${n.id}">
    <div class="node-card-head">
      <span class="node-name">${escapeHTML(n.name)}</span>
      <span class="badge ${escapeHTML(n.status)}">${escapeHTML(n.status)}</span>
      <span class="node-addr">
        <span class="tag">${escapeHTML(n.mode)}</span><br/>
        ${escapeHTML(n.address || n.socket_path || '本机 socket')}
      </span>
    </div>
    <div class="node-meta">
      <div>主机名：<b>${escapeHTML(n.hostname || '-')}</b></div>
      <div>Docker：<b>${escapeHTML(n.docker_version || '-')}</b></div>
      <div>系统：<b>${escapeHTML(n.host_os || '-')}</b></div>
      <div>内核：<b>${escapeHTML(n.kernel_version || '-')}</b></div>
      <div>CPU：<b>${n.cpu_count || '-'} 核</b></div>
      <div>内存：<b>${n.mem_total ? formatBytes(n.mem_total) : '-'}</b></div>
      ${owner ? `<div>归属：<b>${escapeHTML(owner)}</b></div>` : ''}
    </div>
    <div class="node-stats" id="stats-${n.id}">
      <div class="muted" style="font-size:12px">${n.status === 'online' ? '资源指标采集中…' : '节点离线，暂无资源指标'}</div>
    </div>
    ${n.last_error ? `<div class="muted" style="font-size:12px;color:var(--red)">最近错误：${escapeHTML(n.last_error)}</div>` : ''}
    <div style="font-size:12px" class="muted">最近心跳：${formatTime(n.last_heartbeat)}</div>
    <div class="node-actions">
      <button class="btn btn-sm" data-action="detail" data-id="${n.id}">主机详情</button>
      <button class="btn btn-sm" data-action="test" data-id="${n.id}">连通测试</button>
      ${canManage && n.mode === 'ssh' ? `<button class="btn btn-sm" data-action="maintain" data-id="${n.id}">诊断与配置</button>` : ''}
      ${canAdmin ? `<button class="btn btn-sm" data-action="transfer" data-id="${n.id}">转移归属</button>` : ''}
      ${canManage ? `
      <button class="btn btn-sm" data-action="edit" data-id="${n.id}">编辑</button>
      <button class="btn btn-sm btn-danger" data-action="delete" data-id="${n.id}">删除</button>` : ''}
    </div>
  </div>`;
}

// paintStats 仅在卡片（重）渲染后执行一次：读采样器内存快照做即时填充。
// 后续更新由 handleNodeStats 接收 SSE 事件原地完成，这里不再周期性发请求。
async function paintStats() {
  await Promise.allSettled(state.nodes.filter((n) => n.status === 'online').map(async (n) => {
    const box = document.getElementById(`stats-${n.id}`);
    if (!box) return;
    try {
      const snap = await api.get(`/nodes/${n.id}/sampling`);
      if (snap?.node_stats) box.innerHTML = nodeStatsHTML(snap.node_stats);
      // 快照尚未生成时保留卡片里的「资源指标采集中…」占位，等 SSE 推送即可。
    } catch {
      /* 忽略快照读取失败，下一条 node_stats 事件会补上 */
    }
  }));
}

// handleNodeStats 接收后台推送的节点指标，只更新对应卡片，避免整表重渲染。
function handleNodeStats(payload) {
  if (!payload || !payload.stats) return;
  const box = document.getElementById(`stats-${payload.node_id}`);
  if (!box) return;
  box.innerHTML = nodeStatsHTML(payload.stats);
}

function nodeStatsHTML(s) {
  // SSH 节点带宿主机真实指标（host）：CPU/内存/磁盘以主机口径为主，
  // Docker 容器聚合口径降级为副文本；非 SSH 节点 host 为 null，完全沿用旧渲染。
  if (s.host) {
    const h = s.host;
    return `
    ${meterLine('CPU', h.cpu_percent, h.cpu_percent.toFixed(1) + '%')}
    ${meterLine('内存', h.mem_percent, `${formatBytes(h.mem_usage)} / ${formatBytes(h.mem_total)}`)}
    ${meterLine('磁盘', h.disk_percent, `${formatBytes(h.disk_usage)} / ${formatBytes(h.disk_total)}`)}
    <div class="muted" style="font-size:12px;margin-top:4px">
      容器 ${s.container_count} 个 · 运行 ${s.running_count} 个
    </div>
    <div class="muted" style="font-size:12px">Docker 数据 ${formatBytes(s.docker_data_usage)} 占用</div>`;
  }
  return `
    ${meterLine('CPU', s.cpu_percent, s.cpu_percent.toFixed(1) + '%')}
    ${meterLine('内存', s.mem_percent, `${formatBytes(s.mem_usage)} / ${formatBytes(s.mem_total)}`)}
    <div class="meter-line"><span>磁盘</span><span class="meter"><i style="width:100%"></i></span>
      <span>${formatBytes(s.docker_data_usage)} 占用</span></div>
    <div class="muted" style="font-size:12px;margin-top:4px">
      容器 ${s.container_count} 个 · 运行 ${s.running_count} 个
    </div>`;
}

function meterLine(label, percent, text) {
  const p = Math.min(Number(percent) || 0, 100);
  return `
    <div class="meter-line">
      <span>${label}</span>
      <span class="meter ${meterLevel(p)}"><i style="width:${p.toFixed(1)}%"></i></span>
      <span>${escapeHTML(text)}</span>
    </div>`;
}

async function handleAction(action, id) {
  const n = state.nodes.find((x) => x.id === id);
  if (!n) return;
  if (action === 'delete') {
    const ok = await confirmDialog({
      title: '删除节点',
      content: `确认删除节点「${n.name}」？该操作只移除面板配置，不影响主机上的容器。`,
      danger: true, confirmText: '删除',
    });
    if (!ok) return;
    await api.del(`/nodes/${id}`);
    toast('节点已删除', 'success');
    await refreshNodes();
    paint();
    return;
  }
  if (action === 'edit') return nodeForm(n);
  if (action === 'test') {
    toast('正在测试连通性…');
    try {
      const r = await api.post(`/nodes/${id}/test`, {});
      toast(`连通正常：${r.hostname} / Docker ${r.api_version}`, 'success');
    } catch (err) {
      toast('连通失败: ' + err.message, 'error', 5000);
    }
    return;
  }
  if (action === 'detail') return showDetail(id);
  if (action === 'maintain') return openDiagnostics({
    title: `节点诊断与配置 · ${n.name}`,
    node: n,
    load: () => api.get(`/nodes/${id}/preflight`),
  });
  if (action === 'transfer') return transferOwner(n);
}

async function transferOwner(n) {
  const users = await api.get('/users');
  const form = document.createElement('div');
  const desc = document.createElement('p');
  desc.className = 'muted';
  desc.style.marginTop = '0';
  desc.textContent = `将节点「${n.name}」的归属转移给指定用户，原归属人不再拥有该节点的所有权（角色授权不受影响）。`;
  const field = document.createElement('label');
  field.className = 'field';
  const span = document.createElement('span');
  span.textContent = '新归属人 *';
  const select = document.createElement('select');
  const options = ['<option value="">请选择用户</option>']
    .concat(users.map((u) => `<option value="${u.id}" ${u.id === n.created_by ? 'selected' : ''}>${escapeHTML(u.display_name || u.email)}</option>`));
  select.innerHTML = options.join('');
  field.append(span, select);
  const errBox = document.createElement('div');
  errBox.className = 'auth-error';
  errBox.hidden = true;
  form.append(desc, field, errBox);

  const modal = openModal({ title: `转移归属 · ${n.name}`, body: form });
  const footer = document.createElement('div');
  footer.className = 'modal-foot';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.textContent = '取消';
  const okBtn = document.createElement('button');
  okBtn.className = 'btn btn-primary';
  okBtn.textContent = '确认转移';
  footer.append(cancelBtn, okBtn);
  modal.modal.appendChild(footer);
  cancelBtn.onclick = modal.close;
  okBtn.onclick = async () => {
    errBox.hidden = true;
    const userId = Number(select.value);
    if (!userId) {
      errBox.textContent = '请选择新归属人';
      errBox.hidden = false;
      return;
    }
    try {
      await api.put(`/nodes/${n.id}/owner`, { user_id: userId });
      toast('节点归属已转移', 'success');
      modal.close();
      await refreshNodes();
      paint();
    } catch (err) {
      errBox.textContent = err.message;
      errBox.hidden = false;
    }
  };
}

async function showDetail(id) {
  const modal = openModal({ title: '主机详情', body: '<div class="loading">加载中…</div>', wide: true });
  try {
    const d = await api.get(`/nodes/${id}/detail`);
    const n = d.node;
    const rows = [
      ['主机名', n.hostname], ['操作系统', n.host_os], ['内核版本', n.kernel_version],
      ['架构', n.architecture], ['CPU 核数', n.cpu_count], ['内存总量', formatBytes(n.mem_total)],
      ['Docker 版本', n.docker_version], ['接入方式', n.mode], ['地址', n.address || n.socket_path || '-'],
      ['最近心跳', formatTime(n.last_heartbeat)],
    ];
    const dl = rows.map(([k, v]) =>
      `<dt>${escapeHTML(k)}</dt><dd>${escapeHTML(String(v ?? '-'))}</dd>`).join('');
    const hostSection = d.host_command_supported ? `
      <h4 style="margin:18px 0 8px">磁盘分区</h4>
      <pre class="code-block">${escapeHTML(d.disk || '无数据')}</pre>
      <h4 style="margin:18px 0 8px">网络网卡</h4>
      <pre class="code-block">${escapeHTML(d.network || '无数据')}</pre>`
      : `<p class="muted" style="margin-top:16px">磁盘分区与网卡信息需要主机命令通道，仅 SSH 接入节点支持；TLS/本机节点可通过 Docker API 获取上述容器维度信息。</p>`;
    modal.bodyEl.innerHTML = `<dl class="detail-grid">${dl}</dl>${hostSection}`;
  } catch (err) {
    modal.bodyEl.innerHTML = `<div class="empty">加载失败: ${escapeHTML(err.message)}</div>`;
  }
}

// ========== 节点预检诊断 + Docker daemon 配置 ==========

// 预检结论 → 展示色调与文案，与后端 service/node_preflight.go 的 verdict 枚举逐项对齐。
const DIAG_TONE = {
  ready: ['ok', '✓ 就绪'],
  network: ['bad', '✗ 网络不通'],
  auth: ['bad', '✗ SSH 认证失败'],
  host_key: ['bad', '✗ 主机密钥未信任'],
  ssh_failed: ['bad', '✗ SSH 连接失败'],
  probe_failed: ['warn', '! 采集失败'],
  docker_missing: ['warn', '! 未安装 Docker'],
  docker_stopped: ['warn', '! Docker 未运行'],
  socket_missing: ['warn', '! Docker socket 缺失'],
  permission: ['warn', '! socket 权限不足'],
};

function diagItem(label, valueHTML, tone) {
  return `<div class="diag-item">
    <span class="diag-label">${escapeHTML(label)}</span>
    <span class="diag-value${tone ? ' ' + tone : ''}">${valueHTML}</span>
  </div>`;
}

// openDiagnostics 诊断弹窗：load() 返回预检报告；node 为已保存节点时额外加载 daemon 配置
// （仅管理员可改），新增表单里的未保存配置只做诊断与安装指引。
function openDiagnostics({ title, node, load }) {
  const body = document.createElement('div');
  body.innerHTML = `
    <div class="diag-head">
      <div class="diag-verdict" id="diagVerdict">⏳ 正在检测…</div>
      <button class="btn btn-sm" id="diagRefresh">重新检测</button>
    </div>
    <div id="diagDetail"></div>
    <div id="daemonBox"></div>`;
  openModal({ title, body, wide: true });
  const verdictEl = body.querySelector('#diagVerdict');
  const detailEl = body.querySelector('#diagDetail');
  const daemonBox = body.querySelector('#daemonBox');

  async function refresh() {
    verdictEl.className = 'diag-verdict';
    verdictEl.textContent = '⏳ 正在检测…';
    detailEl.innerHTML = '<div class="loading">检测中…</div>';
    daemonBox.innerHTML = '';
    try {
      const rep = await load();
      renderReport(rep);
      if (node && rep.ssh_reachable && rep.docker_installed && isAdmin()) {
        await loadDaemonConfig(node);
      }
    } catch (err) {
      verdictEl.className = 'diag-verdict bad';
      verdictEl.textContent = '检测失败';
      detailEl.innerHTML = `<div class="empty">${escapeHTML(err.message)}</div>`;
    }
  }

  function renderReport(rep) {
    const [tone, label] = DIAG_TONE[rep.verdict] || ['warn', rep.verdict || '未知'];
    verdictEl.className = `diag-verdict ${tone}`;
    verdictEl.innerHTML = `<b>${escapeHTML(label)}</b><span>${escapeHTML(rep.summary || '')}</span>`;

    const sudoText = rep.is_root ? 'root'
      : !rep.sudo_available ? '无 sudo'
        : rep.sudo_nopass ? '免密 sudo 可用' : 'sudo 需密码';
    const osText = rep.os_name || [rep.os_id, rep.os_version].filter(Boolean).join(' ') || '-';
    const dockerText = rep.docker_installed
      ? (rep.docker_version || rep.docker_path || '已安装')
      : '未安装 docker / dockerd';
    const socketText = `${rep.socket_path}：${rep.socket_exists ? '存在' : '不存在'}${rep.socket_accessible ? '，可读写' : '，当前用户不可读写'}`;

    const rows = [
      diagItem('接入地址', `${escapeHTML(rep.address || '-')}（TCP ${rep.tcp_reachable ? '可达' : '不可达'}）`, rep.tcp_reachable ? 'ok' : 'bad'),
      diagItem('SSH 登录', escapeHTML(rep.login_user || '-'), rep.ssh_reachable ? 'ok' : 'bad'),
      diagItem('操作系统', escapeHTML(osText), ''),
      diagItem('内核 / 架构', escapeHTML(`${rep.kernel_version || '-'} / ${rep.arch || '-'}`), ''),
      diagItem('登录身份', escapeHTML(sudoText), rep.is_root || rep.sudo_nopass ? 'ok' : 'warn'),
      diagItem('systemd', rep.systemd ? '可用' : '不可用', rep.systemd ? 'ok' : 'bad'),
      diagItem('Docker', escapeHTML(dockerText), rep.docker_installed ? 'ok' : 'bad'),
      diagItem('Docker 服务', escapeHTML(rep.service_active ? '运行中' : (rep.service_state || '未运行')), rep.service_active ? 'ok' : 'bad'),
      diagItem('Docker socket', escapeHTML(socketText), rep.socket_exists && (rep.socket_accessible || rep.is_root) ? 'ok' : 'bad'),
      diagItem('daemon.json', escapeHTML(rep.daemon_json_exists ? '已存在' : '未创建'), ''),
      diagItem('代理 drop-in', escapeHTML(rep.proxy_dropin_exists ? '已存在' : '未配置'), ''),
      diagItem('冲突运行时', escapeHTML([rep.snap_docker ? 'snap docker' : '', rep.podman_docker ? 'podman-docker' : ''].filter(Boolean).join('、') || '无'), rep.snap_docker || rep.podman_docker ? 'warn' : 'ok'),
      diagItem('SELinux / firewalld', escapeHTML(`${rep.selinux || '未启用'} / ${rep.firewalld_active ? '运行中' : '未运行'}`), ''),
    ].join('');

    const issues = (rep.issues || []).length
      ? `<ul class="diag-issues">${rep.issues.map((i) => `<li>${escapeHTML(i)}</li>`).join('')}</ul>`
      : '';
    const install = rep.verdict === 'docker_missing' && rep.install ? `
      <div class="diag-section">
        <div class="diag-section-title">安装 Docker <span class="muted">· ${escapeHTML(rep.install.distro)}</span></div>
        <div class="diag-inline">
          <input id="diagProxyInput" placeholder="可选：安装代理，如 http://127.0.0.1:7890" autocomplete="off"/>
          <button class="btn btn-sm" id="diagGenCmd" type="button">生成命令</button>
          <button class="btn btn-sm" id="diagCopyCmd" type="button">复制</button>
        </div>
        <pre class="log-pre light" id="diagInstallCmd"></pre>
        <div class="hint">${escapeHTML(rep.install.note || '')}</div>
      </div>` : '';

    detailEl.innerHTML = `<div class="diag-grid">${rows}</div>${issues}${install}`;

    const genBtn = detailEl.querySelector('#diagGenCmd');
    if (genBtn) {
      const proxyInput = detailEl.querySelector('#diagProxyInput');
      const cmdBox = detailEl.querySelector('#diagInstallCmd');
      const script = () => {
        const lines = [];
        const proxy = proxyInput.value.trim();
        if (proxy) {
          lines.push(`export http_proxy=${proxy}`, `export https_proxy=${proxy}`);
        }
        lines.push(...(rep.install.steps || []));
        return lines.join('\n');
      };
      cmdBox.textContent = script();
      genBtn.onclick = () => { cmdBox.textContent = script(); };
      detailEl.querySelector('#diagCopyCmd').onclick = async () => {
        try {
          await copyText(cmdBox.textContent);
          toast('安装命令已复制', 'success');
        } catch {
          toast('复制失败，请手动选中复制', 'error');
        }
      };
    }
  }

  async function loadDaemonConfig(target) {
    daemonBox.innerHTML = '<div class="diag-section"><div class="loading">读取 daemon 配置…</div></div>';
    let cfg;
    try {
      cfg = await api.get(`/nodes/${target.id}/daemon-config`);
    } catch (err) {
      daemonBox.innerHTML = `<div class="diag-section"><div class="muted">读取 daemon 配置失败：${escapeHTML(err.message)}</div></div>`;
      return;
    }
    const preserved = (cfg.preserved_keys || []).length
      ? `其余键原样保留：${escapeHTML(cfg.preserved_keys.join('、'))}` : '当前 daemon.json 没有其他键';
    daemonBox.innerHTML = `
      <div class="diag-section">
        <div class="diag-section-title">Docker daemon 配置
          <span class="muted">· ${escapeHTML(cfg.daemon_json_path)}</span></div>
        ${cfg.can_manage ? '' : `<div class="diag-note bad">${escapeHTML(cfg.manage_block_reason || '当前环境不支持面板写入配置')}</div>`}
        ${cfg.parse_error ? `<div class="diag-note bad">${escapeHTML(cfg.parse_error)}</div>` : ''}
        <label class="field"><span>镜像加速 registry-mirrors<span class="hint">每行一个，留空表示删除该项</span></span>
          <textarea id="dmMirrors" rows="3" placeholder="https://docker.m.daocloud.io">${escapeHTML((cfg.registry_mirrors || []).join('\n'))}</textarea></label>
        <div class="form-grid-3">
          <label class="field"><span>HTTP 代理</span>
            <input id="dmHTTP" placeholder="http://127.0.0.1:7890" value="${escapeHTML(cfg.http_proxy || '')}"/></label>
          <label class="field"><span>HTTPS 代理</span>
            <input id="dmHTTPS" placeholder="http://127.0.0.1:7890" value="${escapeHTML(cfg.https_proxy || '')}"/></label>
          <label class="field"><span>NO_PROXY</span>
            <input id="dmNoProxy" placeholder="localhost,127.0.0.1,*.local" value="${escapeHTML(cfg.no_proxy || '')}"/></label>
        </div>
        <div class="hint" style="margin:-4px 0 12px">
          代理写入 ${escapeHTML(cfg.proxy_dropin_path)}（systemd drop-in）；${preserved}
        </div>
        <details class="diag-details">
          <summary>查看当前 daemon.json${cfg.daemon_json_exists ? '' : '（文件不存在，将新建）'}</summary>
          <pre class="log-pre light">${escapeHTML(cfg.daemon_json_raw || '（文件不存在）')}</pre>
          ${cfg.proxy_dropin_raw ? `<pre class="log-pre light">${escapeHTML(cfg.proxy_dropin_raw)}</pre>` : ''}
        </details>
        <label class="checkbox-row" style="margin:12px 0">
          <input type="checkbox" id="dmRestart" ${cfg.docker_active ? '' : 'disabled'}/>
          <span>应用后重启 Docker（当前运行 ${cfg.running_containers} 个容器，会短暂中断）</span></label>
        <div class="diag-actions">
          <button class="btn btn-primary btn-sm" id="dmApply" ${cfg.can_manage && !cfg.parse_error ? '' : 'disabled'}>应用配置</button>
          <span class="muted">Docker ${escapeHTML(cfg.docker_version || '版本未知')}${cfg.docker_active ? ' · 运行中' : ' · 未运行'}</span>
        </div>
        <pre class="log-pre light" id="dmOut" hidden></pre>
      </div>`;

    const applyBtn = daemonBox.querySelector('#dmApply');
    const out = daemonBox.querySelector('#dmOut');
    applyBtn.onclick = async () => {
      const payload = {
        registry_mirrors: splitLines(daemonBox.querySelector('#dmMirrors').value),
        http_proxy: daemonBox.querySelector('#dmHTTP').value.trim(),
        https_proxy: daemonBox.querySelector('#dmHTTPS').value.trim(),
        no_proxy: daemonBox.querySelector('#dmNoProxy').value.trim(),
        restart: daemonBox.querySelector('#dmRestart').checked,
      };
      if (payload.restart) {
        const okRestart = await confirmDialog({
          title: '重启 Docker',
          content: `应用配置后会重启 Docker，该节点 ${cfg.running_containers} 个运行中容器将短暂中断；若启动失败，面板会自动回滚到修改前配置。`,
          danger: true, confirmText: '应用并重启',
        });
        if (!okRestart) return;
      }
      out.hidden = false;
      out.textContent = '';
      applyBtn.disabled = true;
      try {
        const result = await streamDaemonApply(target.id, payload, (line) => {
          out.textContent += line + '\n';
          out.scrollTop = out.scrollHeight;
        });
        out.textContent += `${result.message || '配置已应用'}\n`;
        toast(result.restarted ? '配置已应用，Docker 已重启' : '配置已写入', 'success');
        refreshNodes().then(paint);
      } catch (err) {
        out.textContent += `❌ ${err.message}\n`;
        toast(err.message, 'error', 7000);
      } finally {
        applyBtn.disabled = false;
      }
    };
  }

  body.querySelector('#diagRefresh').onclick = refresh;
  refresh();
}

// streamDaemonApply 读取配置应用的 SSE 流（EventSource 不支持 POST，走裸 fetch），
// progress 逐行回显，done/error 决定最终结论。
async function streamDaemonApply(nodeID, payload, onLine) {
  const headers = { 'Content-Type': 'application/json' };
  const token = getToken();
  if (token) headers.Authorization = `Bearer ${token}`;
  const resp = await fetch(`/api/nodes/${nodeID}/daemon-config`, {
    method: 'POST',
    headers,
    body: JSON.stringify(payload),
  });
  if (resp.status === 401) {
    handleUnauthorized();
    throw new Error('登录已失效，请重新登录');
  }
  if (!resp.ok || !resp.body) {
    let msg = `HTTP ${resp.status}`;
    try { msg = (await resp.json()).message || msg; } catch { /* 非 JSON 响应 */ }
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
        const msg = JSON.parse(data);
        if (msg.line) onLine(msg.line);
      } else if (event === 'error') {
        throw new Error(JSON.parse(data).message || '配置应用失败');
      } else if (event === 'done') {
        return JSON.parse(data);
      }
    }
  }
  throw new Error('连接意外结束，未收到完成帧');
}

function splitLines(text) {
  return text.split(/\r?\n/).map((s) => s.trim()).filter(Boolean);
}

async function copyText(text) {
  if (navigator.clipboard?.writeText) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const ta = document.createElement('textarea');
  ta.value = text;
  ta.style.position = 'fixed';
  ta.style.opacity = '0';
  document.body.appendChild(ta);
  ta.select();
  document.execCommand('copy');
  ta.remove();
}

// ========== 新增 / 编辑表单 ==========
function nodeForm(node) {
  const isEdit = !!node;
  const form = document.createElement('div');
  form.innerHTML = `
    <label class="field"><span>节点名称 *</span>
      <input id="fName" placeholder="例如：家用 NAS" value="${escapeHTML(node?.name || '')}"/></label>
    <label class="field"><span>分组</span>
      <input id="fGroup" placeholder="生产组 / 测试组 / 家用服务器组" value="${escapeHTML(node?.group || '')}"/></label>
    <div class="mode-tabs">
      <button type="button" data-mode="local">本机 Socket</button>
      <button type="button" data-mode="tcp">API 明文 (2375)</button>
      <button type="button" data-mode="tls">API TLS (2376)</button>
      <button type="button" data-mode="ssh">SSH 隧道</button>
    </div>
    <div id="modeFields"></div>
    <div id="testResult"></div>`;

  const modal = openModal({
    title: isEdit ? '编辑节点' : '新增节点',
    body: form,
    wide: true,
    footer: footerButtons(),
  });

  let mode = node?.mode || 'local';
  const renderModeFields = () => {
    form.querySelectorAll('.mode-tabs button').forEach((b) =>
      b.classList.toggle('active', b.dataset.mode === mode));
    const box = form.querySelector('#modeFields');
    if (mode === 'local') {
      box.innerHTML = `
        <label class="field"><span>Socket 路径<span class="hint">留空使用默认 /var/run/docker.sock，容器化部署面板时需挂载该 socket</span></span>
          <input id="fSocket" placeholder="/var/run/docker.sock" value="${escapeHTML(node?.socket_path || '')}"/></label>`;
    } else if (mode === 'tcp') {
      box.innerHTML = `
        <div style="background:var(--red-weak);color:var(--red);border-radius:var(--radius-sm);padding:10px 12px;font-size:12.5px;margin-bottom:14px">
          ⚠ 明文模式无加密、无认证，任何能访问该端口的人都可控制 Docker（等同宿主机 root）。仅限可信内网使用，切勿暴露公网；公网场景请改用 TLS 或 SSH。
        </div>
        <label class="field"><span>主机地址 host:port *<span class="hint">Docker daemon 监听的明文端口，约定为 2375，可自定义</span></span>
          <input id="fAddress" placeholder="10.0.0.5:2375" value="${escapeHTML(node?.address || '')}"/></label>`;
    } else if (mode === 'tls') {
      box.innerHTML = `
        <label class="field"><span>主机地址 host:port *</span>
          <input id="fAddress" placeholder="10.0.0.5:2376" value="${escapeHTML(node?.address || '')}"/></label>
        ${pemField('fTLSCA', 'CA 证书 (PEM) *', node?.tls_ca_set)}
        ${pemField('fTLSCert', '客户端证书 (PEM) *', node?.tls_cert_set)}
        ${pemField('fTLSKey', '客户端私钥 (PEM) *', node?.tls_key_set)}`;
    } else {
      box.innerHTML = `
        <label class="field"><span>主机地址 host:port *</span>
          <input id="fAddress" placeholder="10.0.0.5:22" value="${escapeHTML(node?.address || '')}"/></label>
        <label class="field"><span>SSH 用户 *</span>
          <input id="fSSHUser" placeholder="root" value="${escapeHTML(node?.ssh_user || '')}"/></label>
        <label class="field"><span>认证方式</span>
          <select id="fSSHAuth">
            <option value="key" ${node?.ssh_auth_type !== 'password' ? 'selected' : ''}>私钥</option>
            <option value="password" ${node?.ssh_auth_type === 'password' ? 'selected' : ''}>密码</option>
          </select></label>
        <div id="sshAuthFields"></div>
        <label class="field"><span>远端 Socket 路径<span class="hint">留空使用默认 /var/run/docker.sock</span></span>
          <input id="fSocket" value="${escapeHTML(node?.socket_path || '')}"/></label>
        <label class="field checkbox-row">
          <input type="checkbox" id="fInsecure" ${node?.host_key_insecure ? 'checked' : ''}/>
          <span>跳过 SSH 主机密钥校验（内网自用）</span></label>`;
      renderSSHAuth(node);
      form.querySelector('#fSSHAuth').onchange = () => renderSSHAuth(node);
    }
  };

  function renderSSHAuth(n) {
    const usePassword = form.querySelector('#fSSHAuth').value === 'password';
    form.querySelector('#sshAuthFields').innerHTML = usePassword
      ? passwordField('fSSHPassword', 'SSH 密码 *', n?.ssh_password_set)
      : pemField('fSSHKey', 'SSH 私钥 (PEM) *', n?.ssh_key_set);
  }

  form.querySelectorAll('.mode-tabs button').forEach((b) => {
    b.onclick = () => { mode = b.dataset.mode; renderModeFields(); };
  });
  renderModeFields();

  function collectPayload() {
    const payload = {
      name: form.querySelector('#fName').value.trim(),
      group: form.querySelector('#fGroup').value.trim(),
      mode,
      socket_path: valOrEmpty(form.querySelector('#fSocket')),
      address: valOrEmpty(form.querySelector('#fAddress')),
      host_key_insecure: form.querySelector('#fInsecure')?.checked || false,
      ssh_user: valOrEmpty(form.querySelector('#fSSHUser')),
      ssh_auth_type: form.querySelector('#fSSHAuth')?.value || 'key',
      ssh_password: valOrEmpty(form.querySelector('#fSSHPassword')),
      ssh_key: valOrEmpty(form.querySelector('#fSSHKey')),
      tls_ca: valOrEmpty(form.querySelector('#fTLSCA')),
      tls_cert: valOrEmpty(form.querySelector('#fTLSCert')),
      tls_key: valOrEmpty(form.querySelector('#fTLSKey')),
    };
    return payload;
  }

  const foot = modal.modal.querySelector('.modal-foot');
  foot.querySelector('[data-act="test"]').onclick = async () => {
    const result = form.querySelector('#testResult');
    result.innerHTML = '<div class="muted" style="margin-top:10px">测试中…</div>';
    try {
      const r = await api.post('/nodes/test', collectPayload());
      result.innerHTML = `<div style="margin-top:10px;color:var(--green)">✓ 连通正常：${escapeHTML(r.hostname)} / Docker ${escapeHTML(r.api_version)}</div>`;
      toast('连通性测试通过', 'success');
    } catch (err) {
      result.innerHTML = `<div style="margin-top:10px;color:var(--red)">✗ ${escapeHTML(err.message)}</div>`;
    }
  };
  foot.querySelector('[data-act="preflight"]').onclick = () => {
    const payload = collectPayload();
    if (payload.mode !== 'ssh') {
      toast('预检诊断仅支持 SSH 接入节点', 'error');
      return;
    }
    // 编辑态密钥字段留空表示沿用已存值，此时改用已保存节点的预检接口。
    const reuseSaved = isEdit && !payload.ssh_password && !payload.ssh_key;
    openDiagnostics({
      title: reuseSaved ? '节点预检诊断（沿用已保存密钥）' : '节点预检诊断（未保存配置）',
      node: null,
      load: () => (reuseSaved ? api.get(`/nodes/${node.id}/preflight`) : api.post('/nodes/preflight', payload)),
    });
  };
  foot.querySelector('[data-act="save"]').onclick = async () => {
    try {
      if (isEdit) await api.put(`/nodes/${node.id}`, collectPayload());
      else await api.post('/nodes', collectPayload());
      toast(isEdit ? '节点已更新' : '节点已添加', 'success');
      modal.close();
      await refreshNodes();
      paint();
    } catch (err) {
      toast(err.message, 'error', 5000);
    }
  };
  foot.querySelector('[data-act="cancel"]').onclick = modal.close;
}

function footerButtons() {
  const div = document.createElement('div');
  div.style.display = 'flex';
  div.style.gap = '10px';
  div.innerHTML = `
    <button class="btn" data-act="test">连通测试</button>
    <button class="btn" data-act="preflight">预检诊断</button>
    <button class="btn" data-act="cancel">取消</button>
    <button class="btn btn-primary" data-act="save">保存</button>`;
  return div;
}

function pemField(id, label, alreadySet) {
  return `<label class="field"><span>${label}${alreadySet ? '<span class="hint">已配置，留空表示不修改</span>' : ''}</span>
    <textarea id="${id}" placeholder="-----BEGIN CERTIFICATE-----"></textarea></label>`;
}
function passwordField(id, label, alreadySet) {
  return `<label class="field"><span>${label}${alreadySet ? '<span class="hint">已配置，留空表示不修改</span>' : ''}</span>
    <input type="password" id="${id}" autocomplete="new-password"/></label>`;
}
function valOrEmpty(el) { return el ? el.value.trim() : ''; }

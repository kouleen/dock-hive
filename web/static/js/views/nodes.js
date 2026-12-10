// 节点管理视图：分组卡片、接入表单（本机/TLS/SSH）、连通测试、主机详情与资源指标。
import { api } from '../api.js';
import {
  openModal, confirmDialog, toast, escapeHTML, formatBytes,
  formatTime, meterLevel,
} from '../ui.js';
import { state, refreshNodes, onNodeStatus, onNodeStats } from '../store.js';
import { hasPermission } from '../auth.js';

let unsubStatus = null;
let unsubStats = null;
let ownerMap = new Map();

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

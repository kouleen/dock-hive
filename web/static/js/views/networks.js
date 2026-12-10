// 网络管理视图：节点维度网络列表、创建、详情（接入容器清单 + 断开）、容器连接、删除。
// 只读能力受 network:view 控制，变更动作受 network:manage 控制；内置/占用网络在前端直接阻断删除，不发请求。
// 全程 escapeHTML/textContent 渲染网络名、容器名等用户数据，不使用 innerHTML 拼接未转义内容。
import { api } from '../api.js';
import {
  openModal, confirmDialog, toast, escapeHTML, formatTime,
} from '../ui.js';
import { currentNode } from '../store.js';
import { hasPermission } from '../auth.js';

export const networksView = {
  async render(el) {
    const node = currentNode();
    if (!node) {
      el.innerHTML = `<div class="empty"><div class="icon">🌐</div>
        <div>请先在右上角选择一个节点</div></div>`;
      return;
    }
    const canManage = hasPermission('network:manage');
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">网络 · ${escapeHTML(node.name)}</div>
          <div class="spacer"></div>
          ${canManage ? '<button class="btn btn-primary" id="btnCreateNetwork">＋ 创建网络</button>' : ''}
        </div>
        <div class="panel-body table-wrap">
          <div id="networkTable"><div class="loading">加载中…</div></div>
        </div>
      </div>`;
    if (canManage) document.getElementById('btnCreateNetwork').onclick = () => createNetworkModal(node);
    await load();
  },
};

async function load() {
  const node = currentNode();
  const box = document.getElementById('networkTable');
  if (!node || !box) return;
  try {
    const networks = await api.get(`/nodes/${node.id}/networks`);
    if (!networks.length) {
      box.innerHTML = '<div class="empty"><div class="icon">🌐</div>该节点还没有自定义网络（内置 bridge/host/none 由 Docker 预置）</div>';
      return;
    }
    const canManage = hasPermission('network:manage');
    box.innerHTML = `
      <table class="data">
        <thead><tr><th>名称</th><th>驱动</th><th>Scope</th><th>内部</th><th>占用容器</th><th>创建时间</th><th>操作</th></tr></thead>
        <tbody>
          ${networks.map((net) => `
            <tr>
              <td data-label="名称">
                <b>${escapeHTML(net.name)}</b>
                ${net.built_in ? ' <span class="tag">内置</span>' : ''}
                ${net.internal ? ' <span class="tag dangling">内部</span>' : ''}
              </td>
              <td data-label="驱动" class="mono">${escapeHTML(net.driver || '-')}</td>
              <td data-label="Scope" class="mono">${escapeHTML(net.scope || '-')}</td>
              <td data-label="内部">${net.internal ? '是' : '否'}</td>
              <td data-label="占用容器">
                <span class="${net.containers > 0 ? 'badge offline' : 'muted'}">${net.containers}</span>
              </td>
              <td data-label="创建时间">${net.created_at ? formatTime(net.created_at) : '-'}</td>
              <td data-label="操作" class="actions-cell">
                <div class="actions">
                  <button class="btn btn-sm" data-act="detail" data-name="${escapeHTML(net.name)}">详情</button>
                  ${canManage ? `<button class="btn btn-sm" data-act="connect" data-name="${escapeHTML(net.name)}">连接容器</button>` : ''}
                  ${canManage && !net.built_in ? `<button class="btn btn-sm btn-danger" data-act="remove" data-name="${escapeHTML(net.name)}" data-count="${net.containers}">删除</button>` : ''}
                </div>
              </td>
            </tr>`).join('')}
        </tbody>
      </table>`;
    box.querySelectorAll('button[data-act]').forEach((btn) => {
      btn.onclick = () => {
        const name = btn.dataset.name;
        const target = networks.find((x) => x.name === name);
        if (btn.dataset.act === 'detail') return detailModal(node, name);
        if (btn.dataset.act === 'connect') return connectModal(node, name);
        removeNetwork(node, target || { name, containers: Number(btn.dataset.count) || 0 });
      };
    });
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

// createNetworkModal 创建网络：名称必填，驱动默认 bridge（可手填 overlay 等），internal/IPv6 开关。
function createNetworkModal(node) {
  const form = document.createElement('div');
  form.innerHTML = `
    <label class="field"><span>网络名称 *</span>
      <input id="nwName" placeholder="例如 app-net" autocomplete="off"/></label>
    <label class="field"><span>驱动<span class="hint">默认 bridge；Swarm 集群级网络用 overlay</span></span>
      <input id="nwDriver" list="nwDriverList" placeholder="bridge" autocomplete="off"/>
      <datalist id="nwDriverList">
        <option value="bridge"></option>
        <option value="overlay"></option>
      </datalist></label>
    <label class="switch field">
      <input type="checkbox" id="nwInternal"/>
      <span class="track"></span>
      <span class="switch-label">内部网络（隔离外部出口，仅网络内容器互通）</span>
    </label>
    <label class="switch field">
      <input type="checkbox" id="nwIPv6"/>
      <span class="track"></span>
      <span class="switch-label">开启 IPv6（双栈，容器获得 ULA/公网 IPv6 地址）</span>
    </label>
    <div id="nwIPv6Box" class="field" hidden style="margin-bottom:0">
      <span>IPv6 子网<span class="hint">可选；留空由 Docker 自动分配，多节点规划建议显式指定 ULA 段，如 fd00:1::/64</span></span>
      <input id="nwIPv6Subnet" class="mono" placeholder="fd00:1::/64" autocomplete="off"/>
    </div>
    <div id="nwError" class="auth-error" hidden style="margin-top:14px"></div>`;

  const modal = openModal({ title: '创建网络', body: form });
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

  // IPv6 开关联动：关闭时收起并清空子网输入，避免把无效配置带给后端。
  const ipv6Toggle = form.querySelector('#nwIPv6');
  const ipv6Box = form.querySelector('#nwIPv6Box');
  ipv6Toggle.onchange = () => {
    ipv6Box.hidden = !ipv6Toggle.checked;
    if (!ipv6Toggle.checked) form.querySelector('#nwIPv6Subnet').value = '';
  };

  okBtn.onclick = async () => {
    const errBox = form.querySelector('#nwError');
    errBox.hidden = true;
    const enableIPv6 = ipv6Toggle.checked;
    const ipv6Subnet = form.querySelector('#nwIPv6Subnet').value.trim();
    const payload = {
      name: form.querySelector('#nwName').value.trim(),
      driver: form.querySelector('#nwDriver').value.trim(),
      internal: form.querySelector('#nwInternal').checked,
      enable_ipv6: enableIPv6,
      ipv6_subnet: enableIPv6 ? ipv6Subnet : '',
    };
    if (!payload.name) {
      errBox.textContent = '网络名称不能为空';
      errBox.hidden = false;
      return;
    }
    // 前端先拦一层明显非法的子网（必须含 / 掩码且是冒号分隔的 IPv6 写法），权威校验仍以后端为准。
    if (enableIPv6 && ipv6Subnet && (!ipv6Subnet.includes(':') || !ipv6Subnet.includes('/'))) {
      errBox.textContent = 'IPv6 子网格式不正确，应为 CIDR 写法，例如 fd00:1::/64';
      errBox.hidden = false;
      return;
    }
    try {
      await api.post(`/nodes/${node.id}/networks`, payload);
      toast(`网络 ${payload.name} 已创建`, 'success');
      modal.close();
      load();
    } catch (err) {
      errBox.textContent = err.message;
      errBox.hidden = false;
    }
  };
}

// detailModal 网络详情：基础信息 + 子网 + 接入容器清单，可直接在弹窗内连接/断开容器。
async function detailModal(node, name) {
  const modal = openModal({ title: `网络详情 · ${name}`, body: '<div class="loading">加载中…</div>', wide: true });
  const canManage = hasPermission('network:manage');

  async function paint() {
    try {
      const d = await api.get(`/nodes/${node.id}/networks/inspect?name=${encodeURIComponent(name)}`);
      const subnets = (d.subnets || []).map((s) => `<span class="tag">${escapeHTML(s)}</span>`).join(' ') || '-';
      modal.bodyEl.innerHTML = `
        <dl class="detail-grid">
          <dt>名称</dt><dd><b>${escapeHTML(d.name)}</b>${d.built_in ? ' <span class="tag">内置</span>' : ''}</dd>
          <dt>网络 ID</dt><dd class="mono">${escapeHTML(d.id || '-')}</dd>
          <dt>驱动</dt><dd class="mono">${escapeHTML(d.driver || '-')}</dd>
          <dt>Scope</dt><dd class="mono">${escapeHTML(d.scope || '-')}</dd>
          <dt>内部网络</dt><dd>${d.internal ? '是' : '否'}</dd>
          <dt>IPv6</dt><dd>${d.enable_ipv6 ? '启用' : '未启用'}</dd>
          <dt>子网</dt><dd>${subnets}</dd>
          <dt>创建时间</dt><dd>${d.created_at ? formatTime(d.created_at) : '-'}</dd>
        </dl>
        <h4 style="margin:18px 0 8px">接入容器 (${(d.attached_containers || []).length})</h4>
        ${d.attached_containers && d.attached_containers.length ? `
          <table class="data">
            <thead><tr><th>容器</th><th>短 ID</th><th>IPv4</th><th>IPv6</th>${canManage ? '<th>操作</th>' : ''}</tr></thead>
            <tbody>
              ${d.attached_containers.map((ct) => `
                <tr>
                  <td data-label="容器"><b>${escapeHTML(ct.name || ct.short_id)}</b></td>
                  <td data-label="短 ID" class="mono">${escapeHTML(ct.short_id)}</td>
                  <td data-label="IPv4" class="mono">${escapeHTML(ct.ipv4_address || '-')}</td>
                  <td data-label="IPv6" class="mono">${escapeHTML(ct.ipv6_address || '-')}</td>
                  ${canManage ? `<td data-label="操作"><button class="btn btn-sm btn-danger" data-act="disconnect" data-cid="${escapeHTML(ct.id)}" data-cname="${escapeHTML(ct.name || ct.short_id)}">断开</button></td>` : ''}
                </tr>`).join('')}
            </tbody>
          </table>` : '<div class="muted">暂无容器接入</div>'}
        ${canManage ? '<div style="margin-top:14px"><button class="btn btn-primary" id="btnDetailConnect">＋ 连接容器到此网络</button></div>' : ''}`;

      if (canManage) {
        modal.bodyEl.querySelector('#btnDetailConnect').onclick = () => connectModal(node, name, paint);
        modal.bodyEl.querySelectorAll('button[data-act="disconnect"]').forEach((btn) => {
          btn.onclick = () => disconnectOne(node, name, btn.dataset.cid, btn.dataset.cname, paint);
        });
      }
    } catch (err) {
      modal.bodyEl.innerHTML = `<div class="empty">加载失败: ${escapeHTML(err.message)}</div>`;
    }
  }
  await paint();
}

// connectModal 选择节点上的容器接入当前网络，可填网络内 DNS 别名（逗号/空格分隔）。
async function connectModal(node, networkName, onChanged) {
  let containers = [];
  try {
    containers = await api.get(`/nodes/${node.id}/containers?all=true`);
  } catch (err) {
    toast('加载容器列表失败: ' + err.message, 'error', 5000);
    return;
  }
  const form = document.createElement('div');
  const options = ['<option value="">请选择容器</option>']
    .concat(containers.map((c) => `<option value="${escapeHTML(c.id)}">${escapeHTML(c.name)}（${escapeHTML(c.id.slice(0, 12))}）</option>`));
  form.innerHTML = `
    <p class="muted" style="margin-top:0">把运行中的容器接入网络「${escapeHTML(networkName)}」。</p>
    <label class="field"><span>容器 *</span><select id="ctSelect">${options.join('')}</select></label>
    <label class="field" style="margin-bottom:0"><span>网络别名<span class="hint">可选，多个别名用逗号或空格分隔，作为该容器在此网络内的 DNS 名</span></span>
      <input id="ctAliases" placeholder="例如 web,api" autocomplete="off"/></label>
    <div id="ctError" class="auth-error" hidden style="margin-top:14px"></div>`;

  const modal = openModal({ title: `连接容器 · ${networkName}`, body: form });
  const footer = document.createElement('div');
  footer.className = 'modal-foot';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.textContent = '取消';
  const okBtn = document.createElement('button');
  okBtn.className = 'btn btn-primary';
  okBtn.textContent = '连接';
  footer.append(cancelBtn, okBtn);
  modal.modal.appendChild(footer);
  cancelBtn.onclick = modal.close;

  okBtn.onclick = async () => {
    const errBox = form.querySelector('#ctError');
    errBox.hidden = true;
    const container = form.querySelector('#ctSelect').value;
    if (!container) {
      errBox.textContent = '请选择要接入的容器';
      errBox.hidden = false;
      return;
    }
    const aliases = form.querySelector('#ctAliases').value
      .split(/[,\s]+/).map((a) => a.trim()).filter(Boolean);
    try {
      await api.post(`/nodes/${node.id}/networks/connect`, { network: networkName, container, aliases });
      toast('容器已接入网络', 'success');
      modal.close();
      if (typeof onChanged === 'function') onChanged();
      else load();
    } catch (err) {
      errBox.textContent = err.message;
      errBox.hidden = false;
    }
  };
}

// disconnectOne 把单个容器从网络断开；普通断开失败时提供强制断开的二次选择。
async function disconnectOne(node, networkName, cid, cname, onChanged) {
  const confirmed = await confirmDialog({
    title: '断开网络',
    content: `确认将容器「${cname}」从网络「${networkName}」断开？`,
    danger: true, confirmText: '断开',
  });
  if (!confirmed) return;
  try {
    await api.post(`/nodes/${node.id}/networks/disconnect`, { network: networkName, container: cid, force: false });
    toast('容器已断开网络', 'success');
    onChanged?.();
  } catch (err) {
    const force = await confirmDialog({
      title: '强制断开',
      content: `普通断开失败：${err.message}\n容器可能已停止但端点残留，是否强制断开？`,
      danger: true, confirmText: '强制断开',
    });
    if (!force) return;
    try {
      await api.post(`/nodes/${node.id}/networks/disconnect`, { network: networkName, container: cid, force: true });
      toast('已强制断开', 'success');
      onChanged?.();
    } catch (forceErr) {
      toast(forceErr.message, 'error', 5000);
    }
  }
}

// removeNetwork 删除网络：
// 内置网络与仍被占用的网络在前端直接阻断并提示，不发任何请求（TR-9.1）；
// 仅无占用的自定义网络弹确认后调用删除接口。
async function removeNetwork(node, net) {
  if (net.built_in) {
    toast(`内置网络 ${net.name} 禁止删除`, 'error', 5000);
    return;
  }
  if (net.containers > 0) {
    toast(`网络 ${net.name} 仍被 ${net.containers} 个容器占用，请先在详情中断开全部容器再删除`, 'error', 6000);
    return;
  }
  const confirmed = await confirmDialog({
    title: '删除网络',
    content: `确认删除节点「${node.name}」上的网络「${net.name}」？该操作不可恢复。`,
    danger: true, confirmText: '删除',
  });
  if (!confirmed) return;
  try {
    await api.del(`/nodes/${node.id}/networks?name=${encodeURIComponent(net.name)}`);
    toast('网络已删除', 'success');
    load();
  } catch (err) {
    toast(err.message, 'error', 5000);
  }
}

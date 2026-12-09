// 容器创建表单：容器管理「创建」、容器行「复制」、镜像行「创建容器」三个入口共用。
// 仅负责采集配置并提交到统一的 POST /nodes/:id/containers/create，不在前端做任何模拟。
import { api } from '../api.js';
import { openModal, toast, escapeHTML, confirmDialog } from '../ui.js';

// 重启策略白名单，与后端 parseRestartPolicy 保持一致。
const RESTART_POLICIES = [
  { value: 'no', label: '不自动重启 (no)' },
  { value: 'always', label: '总是重启 (always)' },
  { value: 'unless-stopped', label: '除非手动停止 (unless-stopped)' },
  { value: 'on-failure', label: '失败时重启 (on-failure)' },
];

// Docker 预置的标准网络；host/none 独占容器网络栈，不能与任何其他网络共存。
const STANDARD_NETS = ['bridge', 'host', 'none'];
const EXCLUSIVE_NETS = ['host', 'none'];

// normalizePresetNetworks 把预填的 networks 数组（或旧版单值 network_mode）
// 归一化为去空白、去重、保序的非空数组，兜底 bridge。
function normalizePresetNetworks(preset) {
  const candidates = Array.isArray(preset.networks) && preset.networks.length
    ? preset.networks
    : (preset.network_mode ? [preset.network_mode] : []);
  const seen = new Set();
  const out = [];
  for (const raw of candidates) {
    const name = String(raw || '').trim();
    if (name && !seen.has(name)) {
      seen.add(name);
      out.push(name);
    }
  }
  return out.length ? out : ['bridge'];
}

// openCreateContainer 打开创建弹窗。
// preset 预填字段（image/cmd/env/ports/binds 等）；onCreated 为创建成功后的刷新回调。
export function openCreateContainer(node, preset = {}, onCreated = null) {
  const state = {
    name: preset.name || '',
    image: preset.image || '',
    restart_policy: preset.restart_policy || 'no',
    networks: normalizePresetNetworks(preset),
    cmd: preset.cmd || '',
    entrypoint: preset.entrypoint || '',
    env: Array.isArray(preset.env) ? preset.env.join('\n') : (preset.env || ''),
    working_dir: preset.working_dir || '',
    user: preset.user || '',
    tty: !!preset.tty,
    open_stdin: !!preset.open_stdin,
    auto_remove: !!preset.auto_remove,
    start: preset.start !== false,
    ports: (preset.ports && preset.ports.length)
      ? preset.ports.map((p) => ({ ...p }))
      : [{ host_ip: '', host_port: '', container_port: '', protocol: 'tcp' }],
    binds: (preset.binds && preset.binds.length)
      ? preset.binds.map((b) => ({ ...b }))
      : [{ host_path: '', container_path: '', read_only: false }],
  };

  const body = document.createElement('div');
  body.innerHTML = `
    <label class="field"><span>容器名称<span class="hint">留空则由 Docker 自动生成；克隆时建议填写新名称</span></span>
      <input id="cfName" placeholder="例如 web-api" value="${escapeHTML(state.name)}"/></label>
    <label class="field"><span>镜像 <b style="color:var(--red)">*</b><span class="hint">镜像名:标签，例如 nginx:1.27</span></span>
      <input id="cfImage" placeholder="nginx:1.27" value="${escapeHTML(state.image)}"/></label>

    <div class="form-grid">
      <label class="field"><span>重启策略</span>
        <select id="cfRestart">
          ${RESTART_POLICIES.map((p) =>
            `<option value="${p.value}" ${p.value === state.restart_policy ? 'selected' : ''}>${p.label}</option>`).join('')}
        </select></label>
    </div>

    <div class="field net-field">
      <span>网络<span class="hint">支持多选，首个为主网络；host/none 为独占模式；手填节点上不存在的网络，提交确认后会自动以 bridge 驱动创建</span></span>
      <div id="cfNetChips" class="net-chips"></div>
      <div id="cfNetPicker" class="net-picker"></div>
      <div class="net-add">
        <input id="cfNetCustom" autocomplete="off" placeholder="输入自定义网络名，回车或点添加"/>
        <button class="btn btn-sm" id="cfNetAdd" type="button">添加网络</button>
      </div>
    </div>

    <div class="form-section">端口映射</div>
    <div id="cfPortRows" class="dynamic-rows"></div>
    <button class="btn btn-sm" id="cfAddPort" type="button">+ 添加端口</button>

    <div class="form-section">卷挂载（bind）</div>
    <div id="cfBindRows" class="dynamic-rows"></div>
    <button class="btn btn-sm" id="cfAddBind" type="button">+ 添加挂载</button>

    <label class="field" style="margin-top:14px"><span>启动命令<span class="hint">覆盖镜像 CMD，多个参数用空格分隔，留空用镜像默认</span></span>
      <input id="cfCmd" placeholder="sh -c 'echo hello'" value="${escapeHTML(state.cmd)}"/></label>
    <label class="field"><span>入口点<span class="hint">覆盖镜像 ENTRYPOINT，通常留空</span></span>
      <input id="cfEntrypoint" placeholder="/docker-entrypoint.sh" value="${escapeHTML(state.entrypoint)}"/></label>
    <label class="field"><span>环境变量<span class="hint">每行一个，格式 KEY=VALUE</span></span>
      <textarea id="cfEnv" placeholder="TZ=Asia/Shanghai&#10;LOG_LEVEL=info">${escapeHTML(state.env)}</textarea></label>

    <div class="form-grid">
      <label class="field"><span>工作目录</span>
        <input id="cfWorkDir" placeholder="/app" value="${escapeHTML(state.working_dir)}"/></label>
      <label class="field"><span>运行用户</span>
        <input id="cfUser" placeholder="1000:1000" value="${escapeHTML(state.user)}"/></label>
    </div>

    <div class="cf-switches">
      <label class="switch"><input type="checkbox" id="cfTty" ${state.tty ? 'checked' : ''}/><span class="track"></span><span class="switch-label">TTY 终端</span></label>
      <label class="switch"><input type="checkbox" id="cfStdin" ${state.open_stdin ? 'checked' : ''}/><span class="track"></span><span class="switch-label">标准输入</span></label>
      <label class="switch"><input type="checkbox" id="cfAutoRm" ${state.auto_remove ? 'checked' : ''}/><span class="track"></span><span class="switch-label">退出即删</span></label>
      <label class="switch"><input type="checkbox" id="cfStart" ${state.start ? 'checked' : ''}/><span class="track"></span><span class="switch-label">创建后启动</span></label>
    </div>`;

  const footer = document.createElement('div');
  footer.style.display = 'flex';
  footer.style.gap = '10px';
  footer.innerHTML = `
    <button class="btn" data-act="cancel">取消</button>
    <button class="btn btn-primary" data-act="ok">创建容器</button>`;

  const modal = openModal({
    title: preset._title || '创建容器',
    body, wide: true, footer,
  });

  const portBox = body.querySelector('#cfPortRows');
  const bindBox = body.querySelector('#cfBindRows');

  const renderPorts = () => {
    portBox.innerHTML = state.ports.map((p, i) => `
      <div class="dyn-row">
        <input data-k="host_ip" data-i="${i}" placeholder="主机 IP(可空)" value="${escapeHTML(p.host_ip)}"/>
        <input data-k="host_port" data-i="${i}" placeholder="主机端口" value="${escapeHTML(p.host_port)}"/>
        <input data-k="container_port" data-i="${i}" placeholder="容器端口" value="${escapeHTML(p.container_port)}"/>
        <select data-k="protocol" data-i="${i}">
          <option value="tcp" ${p.protocol !== 'udp' ? 'selected' : ''}>tcp</option>
          <option value="udp" ${p.protocol === 'udp' ? 'selected' : ''}>udp</option>
        </select>
        <button class="icon-btn dyn-del" data-port-del="${i}" type="button">✕</button>
      </div>`).join('');
  };
  const renderBinds = () => {
    bindBox.innerHTML = state.binds.map((b, i) => `
      <div class="dyn-row bind-row">
        <input data-k="host_path" data-i="${i}" placeholder="宿主路径 /data" value="${escapeHTML(b.host_path)}"/>
        <input data-k="container_path" data-i="${i}" placeholder="容器路径 /var/lib/app" value="${escapeHTML(b.container_path)}"/>
        <label class="switch dyn-ro"><input type="checkbox" data-k="read_only" data-i="${i}" ${b.read_only ? 'checked' : ''}/><span class="track"></span><span class="switch-label">只读</span></label>
        <button class="icon-btn dyn-del" data-bind-del="${i}" type="button">✕</button>
      </div>`).join('');
  };
  renderPorts();
  renderBinds();

  // 节点真实存在的网络清单；接口失败时仅保留标准三项，自定义网络仍可手填，不阻断创建。
  let availableNetworks = [];
  const chipsEl = body.querySelector('#cfNetChips');
  const pickerEl = body.querySelector('#cfNetPicker');
  const customInput = body.querySelector('#cfNetCustom');

  const isKnownNetwork = (name) => STANDARD_NETS.includes(name)
    || availableNetworks.some((x) => x && x.name === name);

  // 候选名合并顺序：标准网络 → 节点网络 → 已选但节点不存在的自定义网络（后者标记待创建）。
  const mergeNetworkNames = () => {
    const seen = new Set();
    const out = [];
    const push = (n) => { if (n && !seen.has(n)) { seen.add(n); out.push(n); } };
    STANDARD_NETS.forEach(push);
    availableNetworks.forEach((x) => push(x && x.name));
    state.networks.forEach(push);
    return out;
  };

  const renderNetworks = () => {
    // 已选网络 chips：首个标「主」，节点上不存在的标「待创建」。
    chipsEl.innerHTML = state.networks.length
      ? state.networks.map((name, i) => {
        const pending = !isKnownNetwork(name);
        return `<span class="net-chip${pending ? ' pending' : ''}">
          <span class="net-chip-name">${i === 0 ? '主 · ' : ''}${escapeHTML(name)}</span>
          ${pending ? '<em class="net-chip-tag">待创建</em>' : ''}
          <button type="button" class="net-chip-del" data-net-del="${escapeHTML(name)}" aria-label="移除网络">×</button>
        </span>`;
      }).join('')
      : '<span class="net-empty">尚未选择网络，提交时将默认使用 bridge</span>';

    const exclusiveSelected = state.networks.some((n) => EXCLUSIVE_NETS.includes(n));
    pickerEl.innerHTML = mergeNetworkNames().map((name) => {
      const selected = state.networks.includes(name);
      const isExclusive = EXCLUSIVE_NETS.includes(name);
      // 已进入独占模式时禁用普通网络；普通模式下已有网络时禁用 host/none，防止非法共存。
      const disabled = (exclusiveSelected && !isExclusive)
        || (!exclusiveSelected && state.networks.length > 0 && isExclusive && !selected);
      const meta = availableNetworks.find((x) => x && x.name === name);
      let tag;
      if (meta) tag = `${meta.built_in ? '内置' : '自定义'} · ${meta.driver || 'bridge'}`;
      else if (STANDARD_NETS.includes(name)) tag = '内置';
      else tag = '待创建';
      return `<button type="button" class="net-option${selected ? ' selected' : ''}${disabled ? ' disabled' : ''}"
        data-net-name="${escapeHTML(name)}" ${disabled ? 'disabled' : ''}>
        <span>${escapeHTML(name)}</span><small>${escapeHTML(tag)}</small></button>`;
    }).join('');
  };

  const toggleNetwork = (name) => {
    const isExclusive = EXCLUSIVE_NETS.includes(name);
    const idx = state.networks.indexOf(name);
    if (idx >= 0) {
      state.networks.splice(idx, 1);  // 再次点击已选项即取消
    } else if (isExclusive) {
      state.networks = [name];        // 独占网络替换全部已有选择
    } else {
      state.networks = state.networks.filter((n) => !EXCLUSIVE_NETS.includes(n));
      state.networks.push(name);
    }
    renderNetworks();
  };

  const addCustomNetwork = () => {
    const name = customInput.value.trim();
    if (!name) return;
    if (state.networks.includes(name)) {
      toast('该网络已在选择列表中', 'info');
      customInput.value = '';
      return;
    }
    if (EXCLUSIVE_NETS.includes(name)) {
      state.networks = [name];
    } else {
      state.networks = state.networks.filter((n) => !EXCLUSIVE_NETS.includes(n));
      state.networks.push(name);
    }
    customInput.value = '';
    renderNetworks();
  };

  pickerEl.addEventListener('click', (e) => {
    const btn = e.target.closest('[data-net-name]');
    if (!btn || btn.disabled) return;
    toggleNetwork(btn.dataset.netName);
  });
  chipsEl.addEventListener('click', (e) => {
    const del = e.target.closest('[data-net-del]');
    if (!del) return;
    state.networks = state.networks.filter((n) => n !== del.dataset.netDel);
    renderNetworks();
  });
  body.querySelector('#cfNetAdd').addEventListener('click', addCustomNetwork);
  customInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') { e.preventDefault(); addCustomNetwork(); }
  });

  renderNetworks();
  api.get(`/nodes/${node.id}/networks`)
    .then((nets) => { availableNetworks = Array.isArray(nets) ? nets : []; renderNetworks(); })
    .catch(() => { renderNetworks(); });

  // 输入回写：事件委托，按 data-k/data-i 定位到 state 对应单元格。
  portBox.addEventListener('input', (e) => {
    const t = e.target;
    if (t.dataset.k) state.ports[+t.dataset.i][t.dataset.k] = t.value;
  });
  portBox.addEventListener('change', (e) => {
    const t = e.target;
    if (t.dataset.k === 'protocol') state.ports[+t.dataset.i].protocol = t.value;
  });
  bindBox.addEventListener('input', (e) => {
    const t = e.target;
    if (t.dataset.k && t.type !== 'checkbox') state.binds[+t.dataset.i][t.dataset.k] = t.value;
  });
  bindBox.addEventListener('change', (e) => {
    const t = e.target;
    if (t.dataset.k === 'read_only') state.binds[+t.dataset.i].read_only = t.checked;
  });
  portBox.addEventListener('click', (e) => {
    if (e.target.dataset.portDel !== undefined) {
      state.ports.splice(+e.target.dataset.portDel, 1);
      renderPorts();
    }
  });
  bindBox.addEventListener('click', (e) => {
    if (e.target.dataset.bindDel !== undefined) {
      state.binds.splice(+e.target.dataset.bindDel, 1);
      renderBinds();
    }
  });
  body.querySelector('#cfAddPort').onclick = () => {
    state.ports.push({ host_ip: '', host_port: '', container_port: '', protocol: 'tcp' });
    renderPorts();
  };
  body.querySelector('#cfAddBind').onclick = () => {
    state.binds.push({ host_path: '', container_path: '', read_only: false });
    renderBinds();
  };

  footer.querySelector('[data-act=cancel]').onclick = modal.close;
  footer.querySelector('[data-act=ok]').onclick = async () => {
    const image = body.querySelector('#cfImage').value.trim();
    if (!image) return toast('请填写镜像', 'error');
    // 提交前比对节点网络清单，未知网络需用户确认后由后端自动创建，避免静默报错。
    const networks = state.networks.map((n) => n.trim()).filter(Boolean);
    const unknownNets = networks.filter((n) => !isKnownNetwork(n));
    if (unknownNets.length) {
      const confirmed = await confirmDialog({
        title: '网络不存在，是否自动创建？',
        content: `以下网络在当前节点上不存在：${unknownNets.map(escapeHTML).join('、')}。确认后将以 bridge 驱动自动创建这些网络并接入容器。`,
        confirmText: '创建并接入',
      });
      if (!confirmed) return;
    }
    const payload = {
      name: body.querySelector('#cfName').value.trim(),
      image,
      restart_policy: body.querySelector('#cfRestart').value,
      networks,
      cmd: body.querySelector('#cfCmd').value.trim().split(/\s+/).filter(Boolean),
      entrypoint: body.querySelector('#cfEntrypoint').value.trim().split(/\s+/).filter(Boolean),
      env: body.querySelector('#cfEnv').value.split('\n').map((s) => s.trim()).filter(Boolean),
      working_dir: body.querySelector('#cfWorkDir').value.trim(),
      user: body.querySelector('#cfUser').value.trim(),
      tty: body.querySelector('#cfTty').checked,
      open_stdin: body.querySelector('#cfStdin').checked,
      auto_remove: body.querySelector('#cfAutoRm').checked,
      start: body.querySelector('#cfStart').checked,
      // 仅提交至少填了容器端口/容器路径的有效行，后端也会再兜底过滤一次。
      ports: state.ports.filter((p) => p.container_port.trim()),
      binds: state.binds.filter((b) => b.host_path.trim() && b.container_path.trim()),
    };
    const btn = footer.querySelector('[data-act=ok]');
    btn.disabled = true;
    try {
      const resp = await api.post(`/nodes/${node.id}/containers/create`, payload);
      toast(payload.start ? `容器已创建并启动 (${String(resp.id).slice(0, 12)})` : '容器已创建', 'success', 4500);
      modal.close();
      onCreated?.();
    } catch (err) {
      toast(err.message, 'error', 6000);
      btn.disabled = false;
    }
  };
}

// presetFromInspect 把容器 inspect 结果映射为创建表单的预填数据，用于「复制」生成新容器。
// 名称强制留空（避免重名），labels 不透传（保证新容器身份干净）。
export function presetFromInspect(d) {
  const cfg = d.Config || {};
  const hostCfg = d.HostConfig || {};

  const ports = [];
  const portMap = hostCfg.PortBindings || {};
  Object.keys(portMap).forEach((key) => {
    const [containerPort, protocol = 'tcp'] = key.split('/');
    (portMap[key] || []).forEach((b) => {
      ports.push({
        host_ip: b.HostIP || '',
        host_port: b.HostPort || '',
        container_port: containerPort,
        protocol,
      });
    });
  });

  const binds = (hostCfg.Binds || []).map((spec) => {
    const parts = spec.split(':');
    return {
      host_path: parts[0] || '',
      container_path: parts[1] || '',
      read_only: parts[2] === 'ro',
    };
  });

  // 复制时还原容器实际接入的全部网络（主网络 + NetworkConnect 追加的），
  // key 即网络名；取不到时回退 HostConfig.NetworkMode，再兜底 bridge。
  const netMap = d.NetworkSettings?.Networks || {};
  const networkNames = Object.keys(netMap);
  const networks = networkNames.length ? networkNames : [hostCfg.NetworkMode || 'bridge'];

  return {
    _title: '复制创建容器',
    name: '',
    image: cfg.Image || '',
    env: cfg.Env || [],
    cmd: (cfg.Cmd || []).join(' '),
    entrypoint: (cfg.Entrypoint || []).join(' '),
    working_dir: cfg.WorkingDir || '',
    user: cfg.User || '',
    tty: !!cfg.Tty,
    open_stdin: !!cfg.OpenStdin,
    auto_remove: !!hostCfg.AutoRemove,
    restart_policy: hostCfg.RestartPolicy?.Name || 'no',
    networks,
    ports,
    binds,
  };
}

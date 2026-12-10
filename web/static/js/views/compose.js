// Docker Compose 编排视图：
// - 项目发现/服务/日志走 Docker API 的 compose label 聚合，四种接入模式通用；
// - 项目级启动/停止/重启走 SDK，逐容器驱动，不解析 YAML；
// - up/down/pull/config 走 SSH compose CLI，仅 SSH 节点可用，非 SSH 节点按钮置灰并说明原因。
// 所有外部输入在后端经白名单 + shellQuote 转义；前端仅做绝对路径的前置提示，不承担安全边界。
import { api } from '../api.js';
import { openModal, confirmDialog, toast, escapeHTML } from '../ui.js';
import { currentNode } from '../store.js';
import { hasPermission } from '../auth.js';

// CLI 编排动作元数据：down 标注危险操作，config 为只读校验。
const CLI_ACTIONS = {
  up: { label: '启动 up -d', danger: false, desc: '按 compose 文件创建/更新并后台启动服务' },
  down: { label: '停止 down', danger: true, desc: '停止并移除项目容器与默认网络（不添加 -v，数据卷保留）' },
  pull: { label: '拉取镜像 pull', danger: false, desc: '拉取 compose 文件中声明服务的最新镜像' },
  config: { label: '校验 config', danger: false, desc: '校验语法与变量插值，回显合并后的完整配置' },
};
// SDK 项目级动作元数据，四模式通用。
const SDK_ACTIONS = {
  start: { label: '启动', danger: false },
  stop: { label: '停止', danger: true },
  restart: { label: '重启', danger: false },
};

// 能力在一次视图生命周期内缓存，切换节点会重新 render 而重新拉取。
let capability = { mode: '', orchestration: false, compose_binary: '' };

export const composeView = {
  async render(el) {
    const node = currentNode();
    if (!node) {
      el.innerHTML = `<div class="empty"><div class="icon">🧩</div>
        <div>请先在右上角选择一个节点</div></div>`;
      return;
    }
    const canManage = hasPermission('compose:manage');
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">Compose 编排 · ${escapeHTML(node.name)}</div>
          <div class="spacer"></div>
          <button class="btn" id="btnRefreshCompose">刷新</button>
        </div>
        <div id="composeCapTip"></div>
        <div class="panel-body table-wrap">
          <div id="composeTable"><div class="loading">加载中…</div></div>
        </div>
      </div>`;
    document.getElementById('btnRefreshCompose').onclick = loadAll;
    await loadAll(node, canManage);
  },
};

async function loadAll(node = currentNode(), canManage = hasPermission('compose:manage')) {
  const tip = document.getElementById('composeCapTip');
  const box = document.getElementById('composeTable');
  if (!box) return;
  try {
    const [cap, projects] = await Promise.all([
      api.get(`/nodes/${node.id}/compose/capabilities`),
      api.get(`/nodes/${node.id}/compose/projects`),
    ]);
    capability = cap || capability;
    renderCapTip(tip);
    renderProjects(box, node, projects || [], canManage);
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

// renderCapTip 非 SSH 节点给出能力边界说明，告知编排按钮为何置灰。
function renderCapTip(tip) {
  if (!tip) return;
  if (capability.orchestration) {
    const bin = capability.compose_binary
      ? `已探测到 <b class="mono">${escapeHTML(capability.compose_binary)}</b>`
      : '节点为 SSH 接入，但<b>尚未探测到 compose CLI</b>，编排动作将提示安装';
    tip.innerHTML = `<div class="compose-tip ok">🧩 ${bin}，支持完整 compose 编排。</div>`;
    return;
  }
  tip.innerHTML = `<div class="compose-tip warn">🔒 当前节点为 <b>${escapeHTML(capability.mode || '-')}</b> 接入，无主机 shell 通道：
    仅支持项目查看、启动/停止/重启与日志；<b>up/down/pull/config 需 SSH 接入节点</b>。</div>`;
}

// projectBadge 把后端聚合状态映射为中文徽章，partial 复用 restarting 的琥珀色。
function projectBadge(status) {
  const map = {
    running: ['running', '运行中'],
    partial: ['restarting', '部分运行'],
    stopped: ['unknown', '已停止'],
  };
  const [cls, text] = map[status] || ['unknown', status || '未知'];
  return `<span class="badge ${cls}">${escapeHTML(text)}</span>`;
}

function renderProjects(box, node, projects, canManage) {
  if (!projects.length) {
    box.innerHTML = `<div class="empty"><div class="icon">🧩</div>该节点没有发现 Compose 项目
      <div class="hint" style="margin-top:8px">项目由容器的 com.docker.compose.project 标签自动聚合，先用 compose up 部署后在此展示</div></div>`;
    return;
  }
  const orchEnabled = canManage && capability.orchestration;
  box.innerHTML = `
    <table class="data">
      <thead><tr>
        <th>项目</th><th>工作目录</th><th>服务</th><th>状态</th><th>操作</th>
      </tr></thead>
      <tbody>
        ${projects.map((p) => `
          <tr data-project="${escapeHTML(p.name)}">
            <td data-label="项目"><b>${escapeHTML(p.name)}</b></td>
            <td data-label="工作目录" class="mono">${escapeHTML(p.working_dir || '-')}</td>
            <td data-label="服务">${p.running_count}/${p.total_count} 运行</td>
            <td data-label="状态">${projectBadge(p.status)}</td>
            <td data-label="操作" class="actions-cell">
              <div class="actions">
                <button class="btn btn-sm" data-act="services">服务</button>
                <button class="btn btn-sm" data-act="logs">日志</button>
                ${canManage ? `
                  <button class="btn btn-sm" data-act="sdk" data-sdk="start">启动</button>
                  <button class="btn btn-sm btn-danger" data-act="sdk" data-sdk="stop">停止</button>
                  <button class="btn btn-sm" data-act="sdk" data-sdk="restart">重启</button>
                  <button class="btn btn-sm btn-primary" data-act="orchestrate"
                    ${orchEnabled ? '' : 'disabled title="仅 SSH 接入节点支持 compose 编排"'}>编排</button>
                ` : ''}
              </div>
            </td>
          </tr>`).join('')}
      </tbody>
    </table>`;

  box.querySelectorAll('button[data-act]').forEach((btn) => {
    const project = projects.find((p) => p.name === btn.closest('tr').dataset.project);
    if (!project) return;
    btn.onclick = () => {
      const act = btn.dataset.act;
      if (act === 'services') return servicesModal(node, project);
      if (act === 'logs') return logsModal(node, project);
      if (act === 'sdk') return sdkAction(node, project, btn.dataset.sdk);
      if (act === 'orchestrate') return orchestrateModal(node, project);
    };
  });
}

// sdkAction 项目级启动/停止/重启，逐容器驱动，四模式通用。
async function sdkAction(node, project, action) {
  const meta = SDK_ACTIONS[action];
  const ok2 = await confirmDialog({
    title: `${meta.label}项目`,
    content: `确认对节点「${node.name}」上项目「${project.name}」的全部 ${project.total_count} 个容器执行【${meta.label}】？`,
    danger: meta.danger, confirmText: meta.label,
  });
  if (!ok2) return;
  try {
    const result = await api.post(`/nodes/${node.id}/compose/project/action`, { project: project.name, action });
    showResultModal(`${meta.label} · ${project.name}`, result);
    if (result.success) toast(`项目 ${project.name} ${meta.label}成功`, 'success');
    else toast(`项目 ${project.name} ${meta.label}部分失败`, 'error', 5000);
    loadAll();
  } catch (err) {
    toast(err.message, 'error', 5000);
  }
}

// orchestrateModal SSH compose 编排：编辑 compose 文件路径（预填 label 发现值）后选择动作。
function orchestrateModal(node, project) {
  const form = document.createElement('div');
  form.innerHTML = `
    <label class="field"><span>Compose 文件路径<span class="hint">节点上的绝对路径，每行一个；多文件按顺序覆盖合并</span></span>
      <textarea id="cfFiles" rows="3" class="mono" placeholder="/opt/app/docker-compose.yml">${escapeHTML((project.config_files || []).join('\n'))}</textarea></label>
    <label class="field"><span>项目名（-p，可选）</span>
      <input id="cfProject" class="mono" value="${escapeHTML(project.name)}" autocomplete="off"/></label>
    <label class="field" style="margin-bottom:0"><span>限定服务（可选，空格或逗号分隔；留空作用于全部服务）</span>
      <input id="cfServices" class="mono" placeholder="web worker" autocomplete="off"/></label>
    <div id="cfError" class="auth-error" hidden style="margin-top:12px"></div>
    <div class="compose-actions" id="cfActions"></div>`;
  const modal = openModal({ title: `Compose 编排 · ${project.name}`, body: form, wide: true });

  const actionsBox = form.querySelector('#cfActions');
  Object.entries(CLI_ACTIONS).forEach(([key, meta]) => {
    const btn = document.createElement('button');
    btn.className = 'btn btn-sm ' + (meta.danger ? 'btn-danger' : key === 'up' ? 'btn-primary' : '');
    btn.textContent = meta.label;
    btn.title = meta.desc;
    btn.onclick = () => runCLI(node, project.name, key, form, modal);
    actionsBox.appendChild(btn);
  });
}

// runCLI 校验输入并下发 SSH compose 命令，动作经后端白名单二次校验。
async function runCLI(node, projectName, action, form, modal) {
  const errBox = form.querySelector('#cfError');
  errBox.hidden = true;
  const files = form.querySelector('#cfFiles').value.split('\n').map((s) => s.trim()).filter(Boolean);
  if (!files.length) {
    errBox.textContent = '请至少填写一个 compose 文件绝对路径';
    errBox.hidden = false;
    return;
  }
  if (files.some((f) => !f.startsWith('/'))) {
    errBox.textContent = '所有路径必须是节点上的绝对路径（以 / 开头）';
    errBox.hidden = false;
    return;
  }
  const project = form.querySelector('#cfProject').value.trim();
  const services = form.querySelector('#cfServices').value
    .split(/[\s,]+/).map((s) => s.trim()).filter(Boolean);

  const meta = CLI_ACTIONS[action];
  const confirmed = await confirmDialog({
    title: meta.label,
    content: `确认在节点「${node.name}」对项目「${project || projectName}」执行【${meta.label}】？\n${meta.desc}`,
    danger: meta.danger, confirmText: meta.label,
  });
  if (!confirmed) return;

  const loading = openModal({ title: `执行中 · ${meta.label}`, body: '<div class="loading">命令正在节点上执行，请稍候…</div>' });
  try {
    const result = await api.post(`/nodes/${node.id}/compose/action`, { action, project, files, services });
    loading.close();
    modal.close();
    showResultModal(`${meta.label} · ${project || projectName}`, result);
    if (result.success) toast(`${meta.label} 执行成功`, 'success');
    else toast(`${meta.label} 执行失败，请查看输出`, 'error', 6000);
    loadAll();
  } catch (err) {
    loading.close();
    toast(err.message, 'error', 6000);
  }
}

// servicesModal 列出项目下各服务容器的实时状态。
async function servicesModal(node, project) {
  const modal = openModal({ title: `服务列表 · ${project.name}`, body: '<div class="loading">加载中…</div>', wide: true });
  try {
    const services = await api.get(`/nodes/${node.id}/compose/services?project=${encodeURIComponent(project.name)}`);
    if (!services.length) {
      modal.bodyEl.innerHTML = '<div class="empty">该项目下没有容器</div>';
      return;
    }
    modal.bodyEl.innerHTML = `
      <table class="data">
        <thead><tr><th>服务</th><th>容器名</th><th>状态</th><th>镜像</th><th>容器 ID</th></tr></thead>
        <tbody>
          ${services.map((s) => `
            <tr>
              <td data-label="服务"><b>${escapeHTML(s.service)}</b></td>
              <td data-label="容器名">${escapeHTML(s.container_name || '-')}</td>
              <td data-label="状态"><span class="badge ${s.running ? 'running' : 'unknown'}">${escapeHTML(s.state || '-')}</span></td>
              <td data-label="镜像" class="mono">${escapeHTML(s.image || '-')}</td>
              <td data-label="容器 ID" class="mono">${escapeHTML(s.short_id || '-')}</td>
            </tr>`).join('')}
        </tbody>
      </table>`;
  } catch (err) {
    modal.bodyEl.innerHTML = `<div class="empty">加载失败: ${escapeHTML(err.message)}</div>`;
  }
}

// logsModal 拉取项目聚合日志，按服务分节，支持调整 tail 行数。
async function logsModal(node, project) {
  let tail = 200;
  const modal = openModal({
    title: `项目日志 · ${project.name}`,
    body: `<div class="log-toolbar">
        <label>尾部行数 <input id="logTail" type="number" min="10" max="5000" value="${tail}" class="mono" style="width:90px"/></label>
        <button class="btn btn-sm" id="logReload">刷新</button>
      </div>
      <pre id="logPre" class="log-pre"><div class="loading">加载中…</div></pre>`,
    wide: true,
  });
  const fetchLogs = async () => {
    const pre = modal.bodyEl.querySelector('#logPre');
    pre.innerHTML = '<div class="loading">加载中…</div>';
    try {
      const data = await api.get(`/nodes/${node.id}/compose/logs?project=${encodeURIComponent(project.name)}&tail=${tail}`);
      pre.textContent = data.logs || '（无日志输出）';
    } catch (err) {
      pre.textContent = '日志加载失败: ' + err.message;
    }
  };
  modal.bodyEl.querySelector('#logReload').onclick = () => {
    const v = parseInt(modal.bodyEl.querySelector('#logTail').value, 10);
    tail = Number.isFinite(v) && v > 0 ? v : 200;
    fetchLogs();
  };
  fetchLogs();
}

// showResultModal 回显一次动作的命令原文与合并输出，失败时高亮错误段。
function showResultModal(title, result) {
  const okFlag = result.success;
  const body = document.createElement('div');
  body.innerHTML = `
    <div class="result-status ${okFlag ? 'ok' : 'fail'}">
      ${okFlag ? '✅ 执行成功' : '❌ 命令返回非零退出码'}
    </div>
    <h4 style="margin:14px 0 6px">执行命令</h4>
    <pre class="log-pre cmd">${escapeHTML(result.command || '-')}</pre>
    <h4 style="margin:14px 0 6px">输出</h4>
    <pre class="log-pre">${escapeHTML(result.output || result.error || '（无输出）')}</pre>`;
  openModal({ title, body, wide: true });
}

// Docker Compose 编排视图：
// - 项目发现/服务/日志走 Docker API 的 compose label 聚合，四种接入模式通用；
// - 项目级启动/停止/重启走 SDK，逐容器驱动，不解析 YAML；
// - up/down/pull/config 走 SSH compose CLI，仅 SSH 节点可用，非 SSH 节点按钮置灰并说明原因。
// 所有外部输入在后端经白名单 + shellQuote 转义；前端仅做绝对路径的前置提示，不承担安全边界。
import { api, eventSourceURL, getToken, handleUnauthorized } from '../api.js';
import { openModal, confirmDialog, toast, escapeHTML, downloadText } from '../ui.js';
import { currentNode } from '../store.js';
import { hasPermission } from '../auth.js';
import { stripAnsi, parseLogLine } from './containers.js';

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
          ${canManage ? `<button class="btn btn-primary" id="btnNewCompose" disabled title="加载中…">＋ 新建</button>` : ''}
          <button class="btn" id="btnRefreshCompose">刷新</button>
        </div>
        <div id="composeCapTip"></div>
        <div class="panel-body table-wrap">
          <div id="composeTable"><div class="loading">加载中…</div></div>
        </div>
      </div>`;
    // 必须用箭头函数包裹：直接把 loadAll 当处理器时，浏览器会把 MouseEvent 当作
    // 第一个参数 node 传入（默认参数 currentNode() 仅在实参为 undefined 时生效），
    // 导致 node.id 为 undefined、请求拼成 /nodes/undefined/... 报「节点 ID 非法」。
    document.getElementById('btnRefreshCompose').onclick = () => loadAll();
    const newBtn = document.getElementById('btnNewCompose');
    if (newBtn) {
      newBtn.onclick = () => newProjectWizard(node);
    }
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
  // 「新建」依赖 SSH shell（目录列举/写文件/CLI），与编排能力同生命周期。
  const newBtn = document.getElementById('btnNewCompose');
  if (!tip) return;
  if (capability.orchestration) {
    if (newBtn) {
      newBtn.disabled = false;
      newBtn.title = '指定目录新建 compose 编排项目';
    }
    const bin = capability.compose_binary
      ? `已探测到 <b class="mono">${escapeHTML(capability.compose_binary)}</b>`
      : '节点为 SSH 接入，但<b>尚未探测到 compose CLI</b>，编排动作将提示安装';
    tip.innerHTML = `<div class="compose-tip ok">🧩 ${bin}，支持完整 compose 编排。</div>`;
    return;
  }
  if (newBtn) {
    newBtn.disabled = true;
    newBtn.title = '仅 SSH 接入节点支持新建编排项目';
  }
  tip.innerHTML = `<div class="compose-tip warn">🔒 当前节点为 <b>${escapeHTML(capability.mode || '-')}</b> 接入，无主机 shell 通道：
    仅支持项目查看、启动/停止/重启与日志；<b>up/down/pull/config 与新建编排需 SSH 接入节点</b>。</div>`;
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

// projectActionState 以项目聚合状态为唯一数据源，派生项目级动作按钮的可用性矩阵：
// running（全部运行）时「启动」无作用对象；stopped（全部停止）时「停止/重启」无运行容器；
// partial（部分运行）三者皆有意义；未知状态默认全部可用，避免新枚举把操作锁死。
function projectActionState(status) {
  const on = { enabled: true, reason: '' };
  const off = (reason) => ({ enabled: false, reason });
  switch (status) {
    case 'running':
      return {
        start: off('项目所有服务已在运行，无需启动'),
        stop: on,
        restart: on,
      };
    case 'partial':
      return { start: on, stop: on, restart: on };
    case 'stopped':
      return {
        start: on,
        stop: off('项目没有运行中的容器，无需停止'),
        restart: off('项目没有运行中的容器，请先启动'),
      };
    default:
      return { start: on, stop: on, restart: on };
  }
}

// projectActionButtons 始终渲染三个项目级按钮（保留表格结构稳定，不随状态增删导致布局跳动），
// 仅按状态矩阵切换 disabled 与 title 提示。
function projectActionButtons(p, canManage, orchEnabled) {
  if (!canManage) return '';
  const state = projectActionState(p.status);
  const dis = (slot) => (slot.enabled ? '' : ` disabled title="${escapeHTML(slot.reason)}"`);
  return `
                  <button class="btn btn-sm" data-act="sdk" data-sdk="start"${dis(state.start)}>启动</button>
                  <button class="btn btn-sm btn-danger" data-act="sdk" data-sdk="stop"${dis(state.stop)}>停止</button>
                  <button class="btn btn-sm" data-act="sdk" data-sdk="restart"${dis(state.restart)}>重启</button>
                  <button class="btn btn-sm btn-primary" data-act="orchestrate"
                    ${orchEnabled ? '' : 'disabled title="仅 SSH 接入节点支持 compose 编排"'}>编排</button>`;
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
                ${projectActionButtons(p, canManage, orchEnabled)}
              </div>
            </td>
          </tr>`).join('')}
      </tbody>
    </table>`;

  box.querySelectorAll('button[data-act]').forEach((btn) => {
    const project = projects.find((p) => p.name === btn.closest('tr').dataset.project);
    if (!project) return;
    btn.onclick = () => {
      if (btn.disabled) return;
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
// envFile 可选，由「新建编排项目」向导带入的 .env 绝对路径，映射 compose 顶层 --env-file。
// isNew 标记入口来自新建向导：此时项目尚未部署、节点上没有可停止的容器，down 按钮置灰，
// 从项目列表「编排」入口进入时 isNew=false，四个动作全部可用。
function orchestrateModal(node, project, envFile = '', isNew = false) {
  const form = document.createElement('div');
  form.innerHTML = `
    <label class="field"><span>Compose 文件路径<span class="hint">节点上的绝对路径，每行一个；多文件按顺序覆盖合并</span></span>
      <textarea id="cfFiles" rows="3" class="mono" placeholder="/opt/app/docker-compose.yml">${escapeHTML((project.config_files || []).join('\n'))}</textarea></label>
    <div class="compose-file-row">
      <button class="btn btn-sm" id="btnEditFile">✎ 编辑/新建 YAML 文件</button>
      <span class="hint">经 SSH 写入节点，覆盖前自动备份并回读校验</span>
    </div>
    <label class="field"><span>.env 文件（可选）<span class="hint">映射 compose 顶层 --env-file，用于变量插值；留空则不加载</span></span>
      <div class="editor-path-row">
        <input id="cfEnv" class="mono" value="${escapeHTML(envFile || '')}" placeholder="/opt/app/.env（可留空）" autocomplete="off"/>
        <button class="btn btn-sm" id="btnEditEnv" type="button">✎ 编辑 .env</button>
      </div>
    </label>
    <label class="field"><span>项目名（-p，可选）</span>
      <input id="cfProject" class="mono" value="${escapeHTML(project.name)}" autocomplete="off"/></label>
    <label class="field" style="margin-bottom:0"><span>限定服务（可选，空格或逗号分隔；留空作用于全部服务）</span>
      <input id="cfServices" class="mono" placeholder="web worker" autocomplete="off"/></label>
    <div id="cfError" class="auth-error" hidden style="margin-top:12px"></div>
    <div class="compose-actions" id="cfActions"></div>`;
  const modal = openModal({ title: `Compose 编排 · ${project.name}`, body: form, wide: true });

  // 打开 YAML 编辑器；保存成功后把目标路径自动并入文件列表（去重），免去手工复制路径。
  form.querySelector('#btnEditFile').onclick = () => {
    const firstPath = form.querySelector('#cfFiles').value
      .split('\n').map((s) => s.trim()).filter(Boolean)[0] || '';
    fileEditorModal(node, project, firstPath, (savedPath) => {
      const box = form.querySelector('#cfFiles');
      const lines = box.value.split('\n').map((s) => s.trim()).filter(Boolean);
      if (!lines.includes(savedPath)) {
        lines.push(savedPath);
        box.value = lines.join('\n');
      }
    });
  };

  // 打开 .env 编辑器（复用同一安全写入通道）；保存后回填到 --env-file 输入框。
  form.querySelector('#btnEditEnv').onclick = () => {
    const envPath = form.querySelector('#cfEnv').value.trim();
    fileEditorModal(node, project, envPath, (savedPath) => {
      form.querySelector('#cfEnv').value = savedPath;
    });
  };

  const actionsBox = form.querySelector('#cfActions');
  Object.entries(CLI_ACTIONS).forEach(([key, meta]) => {
    const btn = document.createElement('button');
    btn.className = 'btn btn-sm ' + (meta.danger ? 'btn-danger' : key === 'up' ? 'btn-primary' : '');
    btn.textContent = meta.label;
    btn.title = meta.desc;
    // 新建入口：项目还没 up 过，down 没有作用对象，置灰并在 title 说明原因，引导先部署。
    if (isNew && key === 'down') {
      btn.disabled = true;
      btn.title = '新建项目尚未部署，节点上没有可停止的容器；请先执行「启动 up -d」';
    }
    btn.onclick = () => runCLI(node, project.name, key, form, modal);
    actionsBox.appendChild(btn);
  });
}

// confirmPullWithAuth compose pull 专用确认弹窗：在确认文案之外提供可选私有仓库凭据。
// 与镜像页拉取同一口径——不填仓库地址（后端从 compose 文件的 image 自动解析 registry），
// 用户名留空即匿名；返回 {confirmed, username, password}，取消时 confirmed=false。
function confirmPullWithAuth(meta, node, project, envFile) {
  return new Promise((resolve) => {
    const body = document.createElement('div');
    body.innerHTML = `
      <p style="margin:0 0 12px">确认在节点「${escapeHTML(node.name)}」对项目「${escapeHTML(project)}」执行【${escapeHTML(meta.label)}】？<br/>${escapeHTML(meta.desc)}${envFile ? `<br/>将加载环境文件：${escapeHTML(envFile)}` : ''}</p>
      <label class="field"><span>私有仓库凭据<span class="hint">可选；用户名留空即匿名拉取，仓库地址按 compose 文件中的镜像自动识别；凭据仅用于本次请求，面板不会保存，远端登录态写入临时目录并在命令结束后自动删除</span></span>
        <div class="editor-path-row">
          <input id="cpPullUsername" placeholder="用户名" autocomplete="off"/>
          <input id="cpPullPassword" type="password" placeholder="密码 / 令牌" autocomplete="new-password"/>
        </div>
      </label>`;
    const footer = document.createElement('div');
    footer.style.display = 'flex';
    footer.style.gap = '10px';
    footer.innerHTML = `
      <button class="btn" data-act="cancel">取消</button>
      <button class="btn btn-primary" data-act="ok">${escapeHTML(meta.label)}</button>`;
    const modal = openModal({ title: meta.label, body, footer });
    const finish = (result) => { modal.close(); resolve(result); };
    footer.querySelector('[data-act=cancel]').onclick = () => finish({ confirmed: false });
    footer.querySelector('[data-act=ok]').onclick = () => finish({
      confirmed: true,
      username: body.querySelector('#cpPullUsername').value.trim(),
      password: body.querySelector('#cpPullPassword').value,
    });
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
  // .env 为可选项：留空不下发；填写则同样强制绝对路径，后端再做权威校验与转义。
  const envFile = form.querySelector('#cfEnv').value.trim();
  if (envFile && !envFile.startsWith('/')) {
    errBox.textContent = '.env 文件路径必须是节点上的绝对路径（以 / 开头），或留空不使用';
    errBox.hidden = false;
    return;
  }
  const services = form.querySelector('#cfServices').value
    .split(/[\s,]+/).map((s) => s.trim()).filter(Boolean);

  const meta = CLI_ACTIONS[action];
  // pull 走带可选仓库凭据的自定义弹窗；up/down/config 保持原确认框。
  let auth = { confirmed: false };
  if (action === 'pull') {
    auth = await confirmPullWithAuth(meta, node, project || projectName, envFile);
  } else {
    auth.confirmed = await confirmDialog({
      title: meta.label,
      content: `确认在节点「${node.name}」对项目「${project || projectName}」执行【${meta.label}】？\n${meta.desc}${envFile ? `\n将加载环境文件：${envFile}` : ''}`,
      danger: meta.danger, confirmText: meta.label,
    });
  }
  if (!auth.confirmed) return;

  const payload = { action, project, files, env_file: envFile, services };
  // 仅 pull 且填写用户名时附带凭据，匿名拉取请求体与旧版完全一致。
  if (action === 'pull' && auth.username) {
    payload.username = auth.username;
    payload.password = auth.password;
  }

  // pull 走 SSE 流式弹窗：SSH stdout 逐行实时滚动，不再阻塞到命令结束才回显。
  // up/down/config 输出短、实时性诉求弱，保持原阻塞 JSON 路径。
  if (action === 'pull') {
    runPullStreamModal(node, project || projectName, payload, meta);
    return;
  }

  const loading = openModal({ title: `执行中 · ${meta.label}`, body: '<div class="loading">命令正在节点上执行，请稍候…</div>' });
  try {
    const result = await api.post(`/nodes/${node.id}/compose/action`, payload);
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

// streamComposePull 裸 fetch 读取 compose pull 的 SSE 流（EventSource 不支持 POST/自定义头），
// 帧协议与镜像拉取一致：progress 每行文本、done 完整结果、error 前置失败。
// onLine 回调保留帧消费能力；当前弹窗不再渲染逐行日志，调用方传空函数即可，
// 流必须读到 done/error 才能拿到最终结论，且连接存活是「取消拉取」能终止远端进程的前提。
async function streamComposePull(nodeID, payload, onLine, signal) {
  const headers = { 'Content-Type': 'application/json' };
  const token = getToken();
  if (token) headers.Authorization = `Bearer ${token}`;
  const resp = await fetch(`/api/nodes/${nodeID}/compose/action/stream`, {
    method: 'POST',
    headers,
    body: JSON.stringify(payload),
    signal,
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
        throw new Error(JSON.parse(data).message || '命令执行失败');
      } else if (event === 'done') {
        return JSON.parse(data);
      }
    }
  }
  throw new Error('连接意外结束，未收到完成帧');
}

// runPullStreamModal compose pull 状态弹窗：只保留状态条与浅色命令回显，不再渲染终端式黑色日志框
// （pull 进度行对操作无决策价值，成败以状态条为准）。SSE 连接仍全程保持——读到 done 才能拿到
// 最终结论，且「取消拉取」靠 AbortController 断连触发后端 ctx 看门狗终止远端 pull 进程；
// 失败时 done 帧携带的有界合并输出在浅色错误块回显，诊断信息不丢。
async function runPullStreamModal(node, projectName, payload, meta) {
  const body = document.createElement('div');
  body.innerHTML = `
    <div class="result-status" id="cpsStatus">⏳ 正在节点「${escapeHTML(node.name)}」上拉取镜像…</div>
    <pre class="log-pre cmd" id="cpsCmd" hidden style="margin:12px 0 0"></pre>
    <pre class="log-pre light err" id="cpsErr" hidden style="margin:12px 0 0;max-height:32vh"></pre>`;
  const footer = document.createElement('div');
  footer.className = 'modal-footer-actions';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.type = 'button';
  cancelBtn.textContent = '取消拉取';
  footer.append(cancelBtn);
  const modal = openModal({ title: `${meta.label} · ${projectName}`, body, wide: true, footer });

  const statusEl = body.querySelector('#cpsStatus');
  const cmdEl = body.querySelector('#cpsCmd');
  const errEl = body.querySelector('#cpsErr');
  const showErrorBlock = (text) => {
    errEl.textContent = text;
    errEl.hidden = false;
  };

  const controller = new AbortController();
  let aborted = false;
  cancelBtn.onclick = () => {
    aborted = true;
    controller.abort();
    cancelBtn.disabled = true;
    statusEl.className = 'result-status fail';
    statusEl.textContent = '⏹ 已发起取消，正在终止节点上的拉取进程…';
  };

  try {
    // 空回调：progress 帧仍被读取消费以驱动流走到 done，但不再逐行渲染。
    const result = await streamComposePull(node.id, payload, () => {}, controller.signal);
    if (result.command) {
      cmdEl.hidden = false;
      cmdEl.textContent = result.command;
    }
    if (result.success) {
      statusEl.className = 'result-status ok';
      statusEl.textContent = '✅ 执行成功';
      toast(`${meta.label} 执行成功`, 'success');
    } else {
      statusEl.className = 'result-status fail';
      statusEl.textContent = '❌ 命令返回非零退出码';
      showErrorBlock(result.output || result.error || '（无错误输出）');
      toast(`${meta.label} 执行失败，请查看输出`, 'error', 6000);
    }
    loadAll();
  } catch (err) {
    if (aborted || err.name === 'AbortError') {
      toast('已取消拉取', 'info');
    } else {
      statusEl.className = 'result-status fail';
      statusEl.textContent = '❌ ' + err.message;
      toast(err.message, 'error', 6000);
    }
  } finally {
    cancelBtn.textContent = '关闭';
    cancelBtn.disabled = false;
    cancelBtn.onclick = () => modal.close();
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

// 日志历史/翻页/DOM 上限常量，与单容器日志查看器保持同一量级，避免两类日志体验不一致。
// 统一分页页大小：任何时间条件首屏最新 PAGE 行、向上滚动每次补 PAGE 行（后端截尾或递增 tail）。
const LOG_HISTORY_PAGE = 50;
const LOG_MAX_LINES = 5000;
// 关键词上下文行（匹配前/后/上下）允许填写的最大行数，与单容器日志同一上限。
const LOG_MAX_CONTEXT_LINES = 500;

// 服务标签配色板：按服务名哈希稳定取色，同一服务在弹窗生命周期内颜色不变，便于在多服务混排中区分来源。
const SVC_PALETTE = ['#2563eb', '#0891b2', '#7c3aed', '#059669', '#d97706', '#dc2626', '#db2777', '#4f46e5'];
function serviceColor(name) {
  let h = 0;
  for (let i = 0; i < name.length; i++) h = (h * 31 + name.charCodeAt(i)) >>> 0;
  return SVC_PALETTE[h % SVC_PALETTE.length];
}

// logsModal 项目聚合日志查看器，交互与单容器日志完全同构：关键词过滤、时间窗、SSE 跟随、
// 时间戳/自动换行开关、清屏、下载、向上翻页、回到底部；区别仅在每行带服务标签、数据为多路 fan-in。
async function logsModal(node, project) {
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
      <label class="switch">
        <input type="checkbox" id="logWrap" checked/>
        <span class="track"></span><span class="switch-label">自动换行</span>
      </label>
      <button class="btn btn-sm" id="logClear">清屏</button>
      <button class="btn btn-sm" id="logDownload">下载</button>
      <span class="muted" id="logCount" style="font-size:12px;margin-left:auto"></span>
    </div>
    <div class="log-filter-row">
      <span class="lf-group">
        <span class="lf-label">时间范围</span>
        <select id="logSince" title="按时间范围过滤">
          <option value="30" selected>最近30分钟</option>
          <option value="60">最近1小时</option>
          <option value="180">最近3小时</option>
          <option value="360">最近6小时</option>
          <option value="all">全部</option>
          <option value="custom">自定义范围</option>
        </select>
        <div class="log-custom-range" id="logCustomRange" hidden>
          <input type="datetime-local" id="logStart" step="1" title="开始时间（含）"/>
          <span class="muted">至</span>
          <input type="datetime-local" id="logEnd" step="1" title="结束时间（不含）"/>
          <button class="btn btn-sm btn-primary" id="logRangeApply" type="button">查询</button>
        </div>
      </span>
      <span class="lf-group" id="logCtxGroup" title="填写关键词后才可用：围绕每个匹配行额外展示相邻日志">
        <span class="lf-label">上下文行</span>
        <label class="lf-radio"><input type="radio" name="logCtxMode" value="before"/>匹配前</label>
        <label class="lf-radio"><input type="radio" name="logCtxMode" value="after"/>匹配后</label>
        <label class="lf-radio"><input type="radio" name="logCtxMode" value="around" checked/>上下各</label>
        <label class="lf-num"><input type="number" id="logCtxN" min="0" max="500" step="1" value="0" inputmode="numeric" title="额外展示的相邻日志行数，0 表示不扩展"/>行</label>
      </span>
    </div>
    <div class="log-wrap">
      <div class="log-top-hint" id="logTopHint">向上滚动加载更早日志</div>
      <div class="log-box" id="logBox"></div>
      <button class="log-jump-bottom" id="logJump" style="display:none">↓ 回到底部</button>
    </div>`;
  let es = null;
  // session 令牌：旧 follow 连接残留的 onerror 凭令牌比对丢弃，断线提示每次最多一行。
  let session = 0;
  // onClose 保证弹窗以任意方式关闭都断开 follow 流，避免 EventSource 后台自动重连刷请求。
  openModal({
    title: `项目日志 · ${project.name}`,
    body,
    wide: true,
    // 铺满/恢复图标位于头部 ✕ 之前，与单容器日志同一 openModal 选项、同一套 .modal.fullscreen 样式。
    fullscreen: true,
    onFullscreen: () => {
      if (autoFollow) logBox.scrollTop = logBox.scrollHeight;
    },
    onClose: () => es?.close(),
  });

  const logBox = body.querySelector('#logBox');
  const topHint = body.querySelector('#logTopHint');
  const jumpBtn = body.querySelector('#logJump');
  const projectQ = encodeURIComponent(project.name);

  // —— 历史分页与跟随状态（语义与容器日志一致）——
  const keySet = new Set();
  let oldestTs = null;       // 当前全局最旧行时间戳，作为下一次 until 翻页游标（对所有服务容器生效）
  let hasMoreOlder = true;
  let loadingOlder = false;
  let autoFollow = true;
  let showTS = body.querySelector('#logTS').checked;
  // 「全部」模式（无时间窗）专用：Docker tail 无 offset 能力，翻页只能递增 tail 窗口；
  // 时间窗模式不用它，改走后端 limit 截尾（与单容器日志同构）。
  let tailWindow = LOG_HISTORY_PAGE;
  let sinceIso = '';
  let untilIso = '';
  // windowedMode=true 表示查询带 since/until 时间窗（预设窗口或自定义范围）：发 tail=all 由 daemon
  // 全量时间过滤、后端聚合数组截尾最后 PAGE 行，until 游标翻页每页恒定 PAGE 行；该模式同样支持向上翻页。
  let windowedMode = false;
  let reloadSeq = 0;

  // toLocalInputValue 把 Date 转为 datetime-local 控件值（本地时区，精确到秒）。
  const toLocalInputValue = (d) => {
    const p = (n) => String(n).padStart(2, '0');
    return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
  };
  // toLocalRFC3339 输出带本地时区偏移的 RFC3339（如 2026-12-10T00:08:13+08:00），
  // 完整保留用户所选的墙钟时间，不再像 toISOString() 那样强制换算成 UTC「退 8 小时」。
  // 偏移量取自浏览器时区，故与 UTC 版表示同一时刻，Docker/Go 按 RFC3339 解析偏移，查询语义完全不变。
  const toLocalRFC3339 = (d) => {
    const p = (n) => String(n).padStart(2, '0');
    const offMin = -d.getTimezoneOffset(); // UTC+8 时为 480
    const sign = offMin >= 0 ? '+' : '-';
    const abs = Math.abs(offMin);
    return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())}T${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}${sign}${p(Math.floor(abs / 60))}:${p(abs % 60)}`;
  };
  // readRange 是唯一的查询参数构造入口：预设窗口返回 {since, until:''}，自定义范围返回起止时间；
  // 首屏、翻页、下载都复用它，避免各入口拼参不一致。
  const readRange = () => {
    if (body.querySelector('#logSince').value !== 'custom') {
      const mins = Number(body.querySelector('#logSince').value);
      return {
        since: Number.isFinite(mins) && mins > 0 ? toLocalRFC3339(new Date(Date.now() - mins * 60000)) : '',
        until: '',
      };
    }
    const startRaw = body.querySelector('#logStart').value;
    const endRaw = body.querySelector('#logEnd').value;
    if (!startRaw && !endRaw) return { error: '请至少填写开始或结束时间' };
    const start = startRaw ? new Date(startRaw) : null;
    const end = endRaw ? new Date(endRaw) : null;
    if ((start && Number.isNaN(start.getTime())) || (end && Number.isNaN(end.getTime()))) {
      return { error: '时间格式无效，请重新选择' };
    }
    if (start && end && start >= end) return { error: '开始时间必须早于结束时间' };
    return {
      since: start ? toLocalRFC3339(start) : '',
      until: end ? toLocalRFC3339(end) : '',
    };
  };
  const isPinnedToBottom = () =>
    logBox.scrollTop + logBox.clientHeight >= logBox.scrollHeight - 8;
  // 去重键纳入服务名，避免不同服务的相同正文/时间戳被误判为重复行。
  const lineKey = (rec, ts, content) => `${rec.service}|${ts ? ts + '|' : ''}${content}`;

  const renderLineContent = (div, rec, ts, content) => {
    div.textContent = '';
    const tag = document.createElement('span');
    tag.className = 'svc-tag';
    tag.textContent = rec.service;
    tag.style.setProperty('--svc-color', serviceColor(rec.service));
    div.appendChild(tag);
    if (showTS && ts) {
      const tsEl = document.createElement('span');
      tsEl.className = 'ts';
      tsEl.textContent = ts;
      div.append(tsEl, document.createTextNode(' ' + content));
    } else {
      div.appendChild(document.createTextNode(' ' + content));
    }
  };

  // buildLineDiv 把结构化记录 {service,stream,line} 渲染为带去重键/时间戳游标的 DOM 节点。
  const buildLineDiv = (rec) => {
    const { ts, content } = parseLogLine(rec.line);
    const div = document.createElement('div');
    div.className = `log-line ${rec.stream === 'stderr' ? 'stderr' : ''}`;
    const key = lineKey(rec, ts, content);
    div.dataset.key = key;
    div.dataset.ts = ts || '';
    div.dataset.raw = rec.line;
    div.dataset.svc = rec.service;
    renderLineContent(div, rec, ts, content);
    return { div, key, ts };
  };

  const trimToLimit = (focus) => {
    while (logBox.childElementCount > LOG_MAX_LINES) {
      const node = focus === 'bottom' ? logBox.firstChild : logBox.lastChild;
      if (!node) break;
      keySet.delete(node.dataset.key);
      node.remove();
    }
  };

  // readContextN 把单选模式 + 单个行数换算成 {before, after} 半径：
  // before=只取匹配行之前 N 行（grep -B），after=只取之后 N 行（grep -A），around=上下各 N（grep -C）。
  // 空值/负数归零，硬上限 LOG_MAX_CONTEXT_LINES 防极端输入；模式互斥，不再有多框叠加歧义。
  const readContextN = () => {
    const raw = Math.floor(Number(body.querySelector('#logCtxN').value));
    const n = Number.isFinite(raw) && raw > 0 ? Math.min(raw, LOG_MAX_CONTEXT_LINES) : 0;
    const mode = body.querySelector('input[name="logCtxMode"]:checked')?.value || 'around';
    if (mode === 'before') return { before: n, after: 0 };
    if (mode === 'after') return { before: 0, after: n };
    return { before: n, after: n };
  };
  // syncContextState：上下文控件仅在有关键词时可用；无关键词整体禁用并变灰，从交互上拦住无效配置。
  const syncContextState = (hasKw) => {
    const group = body.querySelector('#logCtxGroup');
    group.classList.toggle('is-disabled', !hasKw);
    group.querySelectorAll('input').forEach((el) => { el.disabled = !hasKw; });
  };
  // 无关键词全部展示；有关键词时先标记命中行，再按所选方向/行数扩张可见区间：
  // 命中行 .match 高亮，仅因上下文可见的相邻行 .ctx 弱化，其余 .hide；计数文案随上下文状态切换。
  const applyFilter = () => {
    const kw = body.querySelector('#logSearch').value.trim().toLowerCase();
    const lines = Array.from(logBox.querySelectorAll('.log-line'));
    const total = lines.length;
    const countEl = body.querySelector('#logCount');
    syncContextState(!!kw);
    if (!kw) {
      lines.forEach((line) => line.classList.remove('hide', 'match', 'ctx'));
      countEl.textContent = `${total} 行`;
      return;
    }
    const { before, after } = readContextN();
    const hit = new Uint8Array(total);
    let matchCount = 0;
    lines.forEach((line, i) => {
      if (line.dataset.raw.toLowerCase().includes(kw)) {
        hit[i] = 1;
        matchCount++;
      }
    });
    // 以命中行为中心按上下文半径扩张可见区间，相邻命中的窗口自然合并去重。
    const visible = new Uint8Array(total);
    for (let i = 0; i < total; i++) {
      if (!hit[i]) continue;
      const lo = Math.max(0, i - before);
      const hi = Math.min(total - 1, i + after);
      for (let j = lo; j <= hi; j++) visible[j] = 1;
    }
    let shown = 0;
    lines.forEach((line, i) => {
      const isShown = visible[i] === 1;
      line.classList.toggle('hide', !isShown);
      line.classList.toggle('match', isShown && hit[i] === 1);
      line.classList.toggle('ctx', isShown && hit[i] === 0);
      if (isShown) shown++;
    });
    countEl.textContent = before || after
      ? `匹配 ${matchCount} / 显示 ${shown} / 共 ${total} 行`
      : `匹配 ${matchCount} / 共 ${total} 行`;
  };
  const updateCount = () => applyFilter();
  body.querySelector('#logSearch').oninput = applyFilter;
  body.querySelector('#logCtxN').oninput = applyFilter;
  body.querySelectorAll('input[name="logCtxMode"]').forEach((el) => { el.onchange = applyFilter; });
  // 弹窗初始无关键词，上下文控件先置为禁用态，避免首帧可点。
  syncContextState(false);

  // appendRecord 追加一行（首屏历史 + SSE 实时），ANSI 码在此统一剥离。
  const appendRecord = (rec) => {
    const clean = { ...rec, line: stripAnsi(rec.line) };
    const { div, key } = buildLineDiv(clean);
    if (keySet.has(key)) return;
    keySet.add(key);
    logBox.appendChild(div);
    trimToLimit('bottom');
    if (autoFollow) logBox.scrollTop = logBox.scrollHeight;
    updateCount();
  };

  // prependRecords 头插更早日志（旧→新），按高度差修正 scrollTop 保持视口不跳动；重复按键跳过。
  const prependRecords = (records) => {
    const frag = document.createDocumentFragment();
    let added = 0;
    let newOldest = null;
    for (const rec of records) {
      const clean = { ...rec, line: stripAnsi(rec.line) };
      const { div, key, ts } = buildLineDiv(clean);
      if (keySet.has(key)) continue;
      keySet.add(key);
      frag.appendChild(div);
      added++;
      if (ts && !newOldest) newOldest = ts;
    }
    if (added === 0) return 0;
    const prevHeight = logBox.scrollHeight;
    const prevTop = logBox.scrollTop;
    logBox.insertBefore(frag, logBox.firstChild);
    logBox.scrollTop = prevTop + (logBox.scrollHeight - prevHeight);
    if (newOldest) oldestTs = newOldest;
    trimToLimit('top');
    updateCount();
    return added;
  };

  const markNoMore = (msg = '已到最早日志') => {
    hasMoreOlder = false;
    topHint.textContent = msg;
  };

  // historyURL 组装一次性历史查询（follow=0），返回结构化 {lines:[{service,stream,line}]}。
  const historyURL = (extra) => {
    const q = new URLSearchParams({ follow: '0', timestamps: '1', ...extra });
    return `/nodes/${node.id}/compose/logs?project=${projectQ}&${q.toString()}`;
  };

  // loadOlder 以全局最旧时间戳为 until，让每个服务容器返回该时刻之前的日志，头部插入。
  // 时间窗模式：tail=all + limit=PAGE，后端聚合后截尾恒定一页；全部模式：递增 tailWindow。
  const loadOlder = async () => {
    if (loadingOlder || !hasMoreOlder) return;
    if (!oldestTs) { markNoMore('该日志无时间戳，不支持向前翻页'); return; }
    loadingOlder = true;
    const token = reloadSeq;
    topHint.textContent = '加载更早日志…';
    if (!windowedMode) tailWindow += LOG_HISTORY_PAGE;
    try {
      const extra = { until: oldestTs };
      if (windowedMode) {
        extra.tail = 'all';
        extra.limit = String(LOG_HISTORY_PAGE);
      } else {
        extra.tail = String(tailWindow);
      }
      if (sinceIso) extra.since = sinceIso;
      const data = await api.get(historyURL(extra));
      if (token !== reloadSeq) return;
      const records = data.lines || [];
      const added = prependRecords(records);
      if (added === 0) {
        markNoMore(sinceIso ? '已到时间范围起点' : '已到最早日志');
        return;
      }
      // 后端截尾模式返回不足一页即窗口耗尽；递增 tail 模式以零新增为到顶判据。
      if (windowedMode && records.length < LOG_HISTORY_PAGE) {
        markNoMore(sinceIso ? '已到时间范围起点' : '已到最早日志');
        return;
      }
      topHint.textContent = '向上滚动加载更早日志';
      if (hasMoreOlder && logBox.scrollHeight <= logBox.clientHeight + 40) {
        loadingOlder = false;
        await loadOlder();
      }
    } catch (err) {
      if (!windowedMode) tailWindow -= LOG_HISTORY_PAGE;
      topHint.textContent = '更早日志加载失败：' + err.message;
    } finally {
      loadingOlder = false;
    }
  };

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

  const reloadHistory = async () => {
    const range = readRange();
    if (range.error) {
      toast(range.error, 'error');
      return;
    }
    const token = ++reloadSeq;
    logBox.innerHTML = '';
    keySet.clear();
    oldestTs = null;
    hasMoreOlder = true;
    tailWindow = LOG_HISTORY_PAGE;
    sinceIso = range.since;
    untilIso = range.until;
    // 任一侧带时间边界即走后端 limit 截尾分页；两侧皆空（「全部」）走文件尾部 tail 递增。
    windowedMode = !!(sinceIso || untilIso);
    topHint.textContent = '向上滚动加载更早日志';
    updateCount();
    try {
      const extra = {};
      if (windowedMode) {
        // tail=all 让各服务容器全量时间过滤，limit 由后端聚合后截尾为最新 PAGE 行。
        extra.tail = 'all';
        extra.limit = String(LOG_HISTORY_PAGE);
      } else {
        extra.tail = String(LOG_HISTORY_PAGE);
      }
      if (sinceIso) extra.since = sinceIso;
      if (untilIso) extra.until = untilIso;
      const data = await api.get(historyURL(extra));
      if (token !== reloadSeq) return;
      const records = data.lines || [];
      records.forEach(appendRecord);
      for (const rec of records) {
        const { ts } = parseLogLine(stripAnsi(rec.line));
        if (ts) { oldestTs = ts; break; }
      }
      if (records.length === 0) {
        markNoMore(sinceIso ? '该时间范围内暂无日志' : '暂无日志');
      } else if (windowedMode && records.length < LOG_HISTORY_PAGE) {
        // 后端截尾不足一页：窗口内日志总共不足 PAGE 行，已全部在首屏。
        markNoMore(sinceIso ? '已到时间范围起点' : '已到最早日志');
      } else if (!oldestTs) {
        markNoMore('该日志无时间戳，不支持向前翻页');
      } else if (hasMoreOlder && logBox.scrollHeight <= logBox.clientHeight + 40) {
        void loadOlder();
      }
    } catch (err) {
      appendRecord({ service: project.name, stream: 'stderr', line: '历史日志加载失败: ' + err.message });
    }
  };
  void reloadHistory();

  // connect 建立一条到 compose 端点的 SSE，后端把项目下各服务容器 fan-in 后逐帧推送。
  const connect = () => {
    es?.close();
    const token = ++session;
    // tail=0：follow 流不重放历史，只推连接建立后的新日志；历史已由 fetch 负责，避免重复行。
    es = new EventSource(eventSourceURL(
      historyURL({ follow: '1', tail: '0', timestamps: showTS ? '1' : '0' })));
    es.addEventListener('log', (e) => {
      const rec = JSON.parse(e.data);
      appendRecord(rec);
    });
    es.onerror = () => {
      if (token !== session) return;
      es.close();
      es = null;
      const follow = body.querySelector('#logFollow');
      if (follow) follow.checked = false;
      appendRecord({ service: project.name, stream: 'stderr', line: '日志连接已中断，重新勾选「跟随」可手动恢复' });
    };
  };
  connect();

  body.querySelector('#logClear').onclick = () => {
    logBox.innerHTML = '';
    keySet.clear();
    oldestTs = null;
    hasMoreOlder = true;
    tailWindow = LOG_HISTORY_PAGE;
    topHint.textContent = '向上滚动加载更早日志';
    updateCount();
  };
  const rangePanel = body.querySelector('#logCustomRange');
  const startInput = body.querySelector('#logStart');
  const endInput = body.querySelector('#logEnd');
  // 切换时间范围：预设项立即重拉；自定义项只展开时间面板并预填「近 30 分钟」，等点查询再拉，避免空值请求。
  body.querySelector('#logSince').onchange = (e) => {
    const custom = e.target.value === 'custom';
    rangePanel.hidden = !custom;
    if (custom) {
      if (!startInput.value) startInput.value = toLocalInputValue(new Date(Date.now() - 30 * 60000));
      if (!endInput.value) endInput.value = toLocalInputValue(new Date());
      return;
    }
    void reloadHistory();
  };
  // 应用自定义范围：历史窗口与实时跟随语义互斥，自动关闭 follow，避免窗口外的新日志混进历史视图。
  body.querySelector('#logRangeApply').onclick = () => {
    const follow = body.querySelector('#logFollow');
    if (follow.checked) {
      follow.checked = false;
      es?.close();
      es = null;
    }
    void reloadHistory();
  };
  body.querySelector('#logFollow').onchange = (e) => {
    if (e.target.checked) connect();
    else { es?.close(); es = null; }
  };
  // 切换时间戳只重渲染现有行，历史行 raw 自带 Docker 时间戳，可即时显隐；并让后续 SSE 行跟随新设置。
  body.querySelector('#logTS').onchange = () => {
    showTS = body.querySelector('#logTS').checked;
    logBox.querySelectorAll('.log-line').forEach((d) => {
      const { ts, content } = parseLogLine(d.dataset.raw);
      renderLineContent(d, { service: d.dataset.svc }, ts, content);
    });
    applyFilter();
    connect();
  };
  body.querySelector('#logWrap').onchange = (e) => {
    logBox.classList.toggle('nowrap', !e.target.checked);
  };
  body.querySelector('#logDownload').onclick = async () => {
    // 下载同样受当前时间窗口约束，导出后端按服务分节的纯文本；「全部」时不带 since/until。
    // 时间窗 tail=all 导出全量、全部模式维持 5000 行上限；不带 limit，分页截尾不影响导出。
    const extra = { tail: windowedMode ? 'all' : '5000', download: '1' };
    if (sinceIso) extra.since = sinceIso;
    if (untilIso) extra.until = untilIso;
    const resp = await fetch(eventSourceURL(historyURL(extra)));
    downloadText(`${project.name}.log`, await resp.text());
  };
}

// showResultModal 回显一次动作的命令原文与合并输出：命令/输出统一浅色表面，不再使用终端式黑框；
// 输出为空时整块省略，失败时输出块用浅红底高亮。
function showResultModal(title, result) {
  const okFlag = result.success;
  const output = result.output || result.error || '';
  const body = document.createElement('div');
  body.innerHTML = `
    <div class="result-status ${okFlag ? 'ok' : 'fail'}">
      ${okFlag ? '✅ 执行成功' : '❌ 命令返回非零退出码'}
    </div>
    <h4 style="margin:14px 0 6px">执行命令</h4>
    <pre class="log-pre cmd">${escapeHTML(result.command || '-')}</pre>
    ${output ? `<h4 style="margin:14px 0 6px">输出</h4>
    <pre class="log-pre light${okFlag ? '' : ' err'}">${escapeHTML(output)}</pre>` : ''}`;
  openModal({ title, body, wide: true });
}

// MAX_COMPOSE_FILE_BYTES 与后端 maxComposeFileSize（1 MiB）保持一致，前端先拦一层避免无效上传。
const MAX_COMPOSE_FILE_BYTES = 1024 * 1024;

// fileEditorModal 面板内 YAML 编辑器：加载远端已有文件或新建，保存走「自动备份 + 原子替换 + 回读校验」。
// onSaved 回调把保存路径回传给编排弹窗，自动并入 compose 文件列表。
async function fileEditorModal(node, project, prefillPath, onSaved) {
  const editor = document.createElement('div');
  editor.innerHTML = `
    <label class="field"><span>文件绝对路径<span class="hint">SSH 节点上的目标路径；不存在则新建，覆盖前自动生成 .bak.时间戳 备份</span></span>
      <div class="editor-path-row">
        <input id="fePath" class="mono" value="${escapeHTML(prefillPath || '')}" placeholder="/opt/app/docker-compose.yml" autocomplete="off"/>
        <button class="btn btn-sm" id="feLoad" type="button">加载</button>
      </div>
    </label>
    <label class="field" style="margin-bottom:0"><span>YAML 内容<span class="hint" id="feHint">纯文本编辑，保存后建议先执行「校验 config」再 up</span></span>
      <textarea id="feContent" rows="20" class="mono yaml-editor" spellcheck="false"
        placeholder="services:\n  web:\n    image: nginx:latest"></textarea>
    </label>
    <div id="feError" class="auth-error" hidden style="margin-top:12px"></div>`;

  const footer = document.createElement('div');
  footer.className = 'modal-footer-actions';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn btn-sm';
  cancelBtn.type = 'button';
  cancelBtn.textContent = '取消';
  const saveBtn = document.createElement('button');
  saveBtn.className = 'btn btn-sm btn-primary';
  saveBtn.type = 'button';
  saveBtn.textContent = '保存到节点';
  footer.append(cancelBtn, saveBtn);

  const modal = openModal({ title: `YAML 编辑 · ${project.name}`, body: editor, wide: true, footer });
  const pathInput = editor.querySelector('#fePath');
  const contentBox = editor.querySelector('#feContent');
  const hint = editor.querySelector('#feHint');
  const errBox = editor.querySelector('#feError');
  const showError = (msg) => {
    errBox.textContent = msg;
    errBox.hidden = false;
  };

  // 加载远端文件：不存在时不锁死，用户可直接编辑后作为新文件保存。
  editor.querySelector('#feLoad').onclick = async () => {
    errBox.hidden = true;
    const p = pathInput.value.trim();
    if (!p.startsWith('/')) {
      showError('请先填写节点上的绝对路径（以 / 开头）');
      return;
    }
    try {
      const data = await api.get(`/nodes/${node.id}/compose/file?path=${encodeURIComponent(p)}`);
      contentBox.value = data.content;
      hint.textContent = `已加载远端文件，${data.size} 字节；直接保存会先备份原文件`;
      toast('文件已加载', 'success');
    } catch (err) {
      showError(`加载失败：${err.message}。若文件不存在，可直接编辑后作为新文件保存`);
    }
  };

  // 保存：前端绝对路径/非空/大小三重校验，确认后下发；成功展示备份路径并回传编排弹窗。
  saveBtn.onclick = async () => {
    errBox.hidden = true;
    const p = pathInput.value.trim();
    const content = contentBox.value;
    if (!p.startsWith('/')) {
      showError('文件路径必须是节点上的绝对路径（以 / 开头）');
      return;
    }
    if (!content.trim()) {
      showError('YAML 内容不能为空');
      return;
    }
    const bytes = new TextEncoder().encode(content).length;
    if (bytes > MAX_COMPOSE_FILE_BYTES) {
      showError(`文件 ${bytes} 字节超过 1 MiB 上限，请精简后再保存`);
      return;
    }
    const confirmed = await confirmDialog({
      title: '保存 compose 文件',
      content: `将写入节点「${node.name}」：${p}\n覆盖已有文件前自动备份（同目录 .bak.时间戳），写入后回读校验，失败自动回滚。`,
      confirmText: '保存',
    });
    if (!confirmed) return;

    saveBtn.disabled = true;
    try {
      const result = await api.post(`/nodes/${node.id}/compose/file`, { path: p, content });
      const backupNote = result.backup_path
        ? `\n备份文件：${result.backup_path}`
        : '\n新文件，无备份';
      showResultModal(`保存成功 · ${p}`, {
        success: true,
        command: result.created ? '新建文件' : '覆盖文件（已备份）',
        output: `路径：${result.path}\n大小：${result.size} 字节${backupNote}\n\n下一步可在编排弹窗执行「校验 config」或 up。`,
      });
      toast('文件已保存到节点', 'success');
      if (typeof onSaved === 'function') onSaved(p);
      modal.close();
    } catch (err) {
      showError(err.message);
      saveBtn.disabled = false;
    }
  };

  cancelBtn.onclick = () => modal.close();
}

// parentDir/baseName/joinPath 是 POSIX 路径的纯前端处理，仅用于目录导航与默认项目名，
// 安全边界仍在后端 validateComposePath。
function parentDir(p) {
  if (!p || p === '/') return '/';
  const trimmed = p.replace(/\/+$/, '');
  const idx = trimmed.lastIndexOf('/');
  return idx <= 0 ? '/' : trimmed.slice(0, idx);
}
function baseName(p) {
  if (!p || p === '/') return '';
  const trimmed = p.replace(/\/+$/, '');
  const idx = trimmed.lastIndexOf('/');
  return idx >= 0 ? trimmed.slice(idx + 1) : trimmed;
}
function isYamlName(name) {
  return /\.ya?ml$/i.test(name);
}
function isEnvName(name) {
  return /^\.env(\.|$)/i.test(name);
}

// newProjectWizard 新建编排项目向导（仅 SSH 节点，按钮已按能力置灰）：
// 指定目录 → 加载该目录一层条目 → 选择/新建 compose 文件与可选 .env → 编辑 → 进入编排。
async function newProjectWizard(node) {
  // 向导内可变状态：当前目录、选中的 compose/.env 绝对路径、项目名是否被手动改过。
  const state = { dir: '', composePath: '', envPath: '', nameTouched: false };

  const body = document.createElement('div');
  body.innerHTML = `
    <label class="field"><span>编排目录<span class="hint">节点上的绝对路径；面板会列举该目录下的文件与子目录（不递归）</span></span>
      <div class="editor-path-row">
        <input id="wzDir" class="mono" placeholder="/home/docker-compose/myapp" autocomplete="off"/>
        <button class="btn btn-sm btn-primary" id="wzLoad" type="button">加载目录</button>
      </div>
    </label>
    <div class="wz-nav">
      <button class="btn btn-sm" id="wzUp" type="button" disabled>⬆ 上级目录</button>
      <span class="hint mono" id="wzCur">未加载</span>
    </div>
    <div id="wzEntries" class="wz-entries"><div class="empty">填写目录后点击「加载目录」</div></div>
    <label class="field"><span>Compose 文件 *<span class="hint">可点选目录中的 .yml/.yaml，也可直接填写一个待新建的绝对路径</span></span>
      <input id="wzCompose" class="mono" placeholder="/home/docker-compose/myapp/docker-compose.yml" autocomplete="off"/></label>
    <label class="field"><span>.env 文件（可选）<span class="hint">点选目录中的 .env* 或填写待新建路径；留空则编排不加载环境文件</span></span>
      <div class="editor-path-row">
        <input id="wzEnv" class="mono" placeholder="/home/docker-compose/myapp/.env（可留空）" autocomplete="off"/>
        <button class="btn btn-sm" id="wzClearEnv" type="button">清除</button>
      </div>
    </label>
    <label class="field" style="margin-bottom:0"><span>项目名（-p，可选）<span class="hint">默认取目录名</span></span>
      <input id="wzName" class="mono" placeholder="默认取目录名" autocomplete="off"/></label>
    <div id="wzError" class="auth-error" hidden style="margin-top:12px"></div>`;

  const footer = document.createElement('div');
  footer.className = 'modal-footer-actions';
  const editComposeBtn = document.createElement('button');
  editComposeBtn.className = 'btn btn-sm';
  editComposeBtn.type = 'button';
  editComposeBtn.textContent = '✎ 编辑 compose 文件';
  const editEnvBtn = document.createElement('button');
  editEnvBtn.className = 'btn btn-sm';
  editEnvBtn.type = 'button';
  editEnvBtn.textContent = '✎ 编辑 .env';
  const enterBtn = document.createElement('button');
  enterBtn.className = 'btn btn-sm btn-primary';
  enterBtn.type = 'button';
  enterBtn.textContent = '进入编排 →';
  footer.append(editComposeBtn, editEnvBtn, enterBtn);

  const modal = openModal({ title: '新建编排项目', body, wide: true, footer });
  const $ = (sel) => body.querySelector(sel);
  const showError = (msg) => {
    const box = $('#wzError');
    box.textContent = msg;
    box.hidden = false;
  };
  const clearError = () => { $('#wzError').hidden = true; };

  // renderEntries 渲染一层目录：目录在前（整行点击进入），文件在后（点击设为 compose，可单独设为 .env）。
  const renderEntries = (entries) => {
    const box = $('#wzEntries');
    if (!entries.length) {
      box.innerHTML = '<div class="empty">该目录为空，可直接在下方填写待新建的文件路径</div>';
      return;
    }
    const dirs = entries.filter((e) => e.is_dir);
    const files = entries.filter((e) => !e.is_dir);
    const row = (e) => {
      const selectedCompose = state.composePath === e.path;
      const selectedEnv = state.envPath === e.path;
      if (e.is_dir) {
        return `<div class="wz-entry wz-dir" data-dir="${escapeHTML(e.path)}" role="button" tabindex="0">
            <span class="wz-icon">📁</span><span class="mono">${escapeHTML(e.name)}/</span></div>`;
      }
      const tag = isYamlName(e.name) ? '<span class="wz-tag">compose</span>'
        : isEnvName(e.name) ? '<span class="wz-tag env">env</span>' : '';
      return `<div class="wz-entry ${selectedCompose ? 'sel' : ''}" data-file="${escapeHTML(e.path)}" role="button" tabindex="0">
          <span class="wz-icon">📄</span>
          <span class="mono wz-fname">${escapeHTML(e.name)}</span>${tag}
          ${selectedEnv ? '<span class="wz-tag env">已选 .env</span>' : '<button class="btn btn-sm wz-setenv" type="button">设为 .env</button>'}
          ${selectedCompose ? '<span class="wz-tag">已选 compose</span>' : ''}
        </div>`;
    };
    box.innerHTML = `<div class="wz-list">${dirs.map(row).join('')}${files.map(row).join('')}</div>`;

    // 目录整行点击进入。
    box.querySelectorAll('.wz-dir').forEach((el) => {
      const go = () => loadDir(el.dataset.dir);
      el.onclick = go;
      el.onkeydown = (ev) => { if (ev.key === 'Enter') go(); };
    });
    // 文件整行点击设为 compose。
    box.querySelectorAll('[data-file]').forEach((el) => {
      const pick = () => {
        state.composePath = el.dataset.file;
        $('#wzCompose').value = state.composePath;
        clearError();
        renderEntries(entries);
      };
      el.onclick = (ev) => {
        if (ev.target.closest('.wz-setenv')) return; // .env 按钮单独处理，不触发 compose 选择
        pick();
      };
      el.onkeydown = (ev) => { if (ev.key === 'Enter') pick(); };
    });
    // 单独的「设为 .env」按钮。
    box.querySelectorAll('.wz-setenv').forEach((btn) => {
      btn.onclick = (ev) => {
        ev.stopPropagation();
        state.envPath = btn.closest('.wz-entry').dataset.file;
        $('#wzEnv').value = state.envPath;
        clearError();
        renderEntries(entries);
      };
    });
  };

  // loadDir 调后端列举目录；失败（目录不存在/无权限）在条目区内提示，不关闭向导。
  const loadDir = async (dir) => {
    const target = (dir || $('#wzDir').value).trim();
    if (!target.startsWith('/')) {
      showError('目录必须是节点上的绝对路径（以 / 开头）');
      return;
    }
    clearError();
    state.dir = target.replace(/\/+$/, '') || '/';
    $('#wzDir').value = state.dir;
    $('#wzCur').textContent = state.dir;
    $('#wzUp').disabled = state.dir === '/';
    $('#wzEntries').innerHTML = '<div class="loading">加载中…</div>';
    try {
      const entries = await api.get(`/nodes/${node.id}/compose/dir?path=${encodeURIComponent(state.dir)}`);
      // 用户未手动改过项目名时，用目录名作为默认 -p。
      if (!state.nameTouched) $('#wzName').value = baseName(state.dir);
      renderEntries(entries || []);
    } catch (err) {
      $('#wzEntries').innerHTML = `<div class="empty">目录加载失败：${escapeHTML(err.message)}</div>`;
    }
  };

  $('#wzLoad').onclick = () => loadDir();
  $('#wzDir').onkeydown = (ev) => { if (ev.key === 'Enter') loadDir(); };
  $('#wzUp').onclick = () => loadDir(parentDir(state.dir));

  // 手动编辑选择框时同步状态，保证「直接填新文件路径」与「点选」两条路径一致。
  $('#wzCompose').oninput = (ev) => { state.composePath = ev.target.value.trim(); };
  $('#wzEnv').oninput = (ev) => { state.envPath = ev.target.value.trim(); };
  $('#wzName').oninput = () => { state.nameTouched = true; };
  $('#wzClearEnv').onclick = () => {
    state.envPath = '';
    $('#wzEnv').value = '';
  };

  // 打开编辑器前的统一绝对路径校验。
  const requireAbs = (path, label) => {
    if (!path || !path.startsWith('/')) {
      showError(`请先选择或填写${label}的节点绝对路径（以 / 开头）`);
      return false;
    }
    return true;
  };

  // 编辑 compose：复用安全写入（备份+原子替换+回读），保存后回填选择框。
  editComposeBtn.onclick = () => {
    const p = $('#wzCompose').value.trim();
    if (!requireAbs(p, 'compose 文件')) return;
    const draft = { name: $('#wzName').value.trim() || baseName(state.dir) || 'new-project' };
    fileEditorModal(node, draft, p, (savedPath) => {
      state.composePath = savedPath;
      $('#wzCompose').value = savedPath;
    });
  };

  // 编辑 .env：未填路径时给出明确提示，不允许用空路径打开编辑器。
  editEnvBtn.onclick = () => {
    const p = $('#wzEnv').value.trim();
    if (!requireAbs(p, '.env 文件')) return;
    const draft = { name: $('#wzName').value.trim() || baseName(state.dir) || 'new-project' };
    fileEditorModal(node, draft, p, (savedPath) => {
      state.envPath = savedPath;
      $('#wzEnv').value = savedPath;
    });
  };

  // 进入编排：构造一个不落库的临时 project 对象交给既有编排弹窗，env 走第三参透传。
  enterBtn.onclick = () => {
    const composePath = $('#wzCompose').value.trim();
    const envPath = $('#wzEnv').value.trim();
    if (!requireAbs(composePath, 'compose 文件')) return;
    if (envPath && !envPath.startsWith('/')) {
      showError('.env 文件必须是绝对路径，或清空该输入框');
      return;
    }
    const name = $('#wzName').value.trim() || baseName(state.dir) || 'new-project';
    const draft = {
      name,
      working_dir: state.dir || parentDir(composePath),
      config_files: [composePath],
    };
    modal.close();
    // 第四参 true：新建入口，编排弹窗的 down 按钮置灰（项目尚未部署，无容器可停止）。
    orchestrateModal(node, draft, envPath, true);
  };
}

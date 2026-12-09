// 应用外壳：侧边导航、hash 路由、全局节点选择器、SSE 接线与视图生命周期。
import { api } from './api.js';
import { connectSSE } from './sse.js';
import { toast } from './ui.js';
import {
  state, refreshNodes, setCurrentNode, emitNodeStatus, emitAudit,
  emitNodeStats, emitContainerStats,
} from './store.js';
import { nodesView } from './views/nodes.js';
import { containersView } from './views/containers.js';
import { imagesView } from './views/images.js';
import { auditView } from './views/audit.js';

const routes = [
  { path: '/nodes', title: '节点管理', view: nodesView },
  { path: '/containers', title: '容器管理', view: containersView },
  { path: '/images', title: '镜像管理', view: imagesView },
  { path: '/audit', title: '操作审计', view: auditView },
];

const navIcons = { '/nodes': '🖥', '/containers': '📦', '/images': '💿', '/audit': '🧾' };
let activeCleanup = null;

function currentRoute() {
  const hash = location.hash.replace('#', '') || '/nodes';
  return routes.find((r) => r.path === hash) || routes[0];
}

function renderNav() {
  const nav = document.getElementById('nav');
  const route = currentRoute();
  nav.innerHTML = routes
    .map((r) => `
      <div class="nav-item ${r.path === route.path ? 'active' : ''}" data-path="${r.path}">
        <span>${navIcons[r.path]}</span><span>${r.title}</span>
      </div>`)
    .join('');
  nav.querySelectorAll('.nav-item').forEach((el) => {
    el.onclick = () => {
      location.hash = el.dataset.path;
      closeSidebar();
    };
  });
}

function renderNodeSelect() {
  const sel = document.getElementById('globalNodeSelect');
  sel.innerHTML = state.nodes
    .map((n) => `<option value="${n.id}" ${n.id === state.currentNodeId ? 'selected' : ''}>
      ${n.name}（${n.status}）</option>`)
    .join('');
  if (!state.nodes.length) {
    sel.innerHTML = '<option value="">暂无节点</option>';
  }
}

async function mountView() {
  if (typeof activeCleanup === 'function') activeCleanup();
  activeCleanup = null;
  const route = currentRoute();
  document.getElementById('pageTitle').textContent = route.title;
  renderNav();
  const el = document.getElementById('content');
  el.innerHTML = '<div class="loading">加载中…</div>';
  try {
    const cleanup = await route.view.render(el);
    activeCleanup = typeof cleanup === 'function' ? cleanup : null;
  } catch (err) {
    el.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${err.message}</div>`;
  }
}

function closeSidebar() {
  document.getElementById('sidebar').classList.remove('open');
  document.getElementById('sidebarMask').classList.remove('show');
}

function bindShell() {
  document.getElementById('menuToggle').onclick = () => {
    document.getElementById('sidebar').classList.toggle('open');
    document.getElementById('sidebarMask').classList.toggle('show');
  };
  document.getElementById('sidebarMask').onclick = closeSidebar;
  document.getElementById('globalNodeSelect').onchange = (e) => {
    setCurrentNode(e.target.value);
    mountView();
  };
  window.addEventListener('hashchange', mountView);
}

function bindSSE() {
  const dot = document.getElementById('sseDot');
  const text = document.getElementById('sseText');
  connectSSE({
    status: (online) => {
      dot.className = 'sse-dot ' + (online ? 'online' : 'offline');
      text.textContent = online ? '实时连接正常' : '连接断开，重连中…';
    },
    // SSE 断线重连成功后全量对齐一次节点，补回断连期间错过的 node_status 事件。
    // 以此取代原先的 30s 定时轮询：正常连接时零周期请求，仅在重连这一刻拉一次。
    reconnect: async () => {
      try {
        await refreshNodes();
        renderNodeSelect();
      } catch { /* 对齐失败则等下一次重连，不打扰用户 */ }
    },
    nodeStatus: (node) => {
      emitNodeStatus(node);
      renderNodeSelect();
      if (location.hash.startsWith('#/nodes')) mountView();
    },
    audit: (record) => {
      emitAudit(record);
    },
    nodeStats: (payload) => emitNodeStats(payload),
    containerStats: (payload) => emitContainerStats(payload),
    notify: (msg) => toast(msg.message || '通知', msg.level || 'info'),
  });
}

async function bootstrap() {
  bindShell();
  bindSSE();
  try {
    await refreshNodes();
  } catch (err) {
    toast('加载节点失败: ' + err.message, 'error');
  }
  renderNodeSelect();
  if (!location.hash) location.hash = '#/nodes';
  await mountView();
  // 不再做周期性轮询：节点状态由 SSE node_status 实时推送，
  // 断线重连后由 reconnect 回调全量对齐，全程无定时器数据请求。
}

bootstrap();

// 供视图模块切换节点后刷新选择器。
export { renderNodeSelect, mountView };

// 应用外壳：认证启动流程、侧边导航、hash 路由守卫、全局节点选择器、SSE 接线与视图生命周期。
import { api, setUnauthorizedHandler, getToken } from './api.js';
import { connectSSE } from './sse.js';
import { toast, escapeHTML } from './ui.js';
import {
  state, refreshNodes, setCurrentNode, emitNodeStatus, emitAudit,
  emitNodeStats, emitContainerStats, emitAlert, resetUnreadAlerts,
} from './store.js';
import { fetchMe, hasPermission, currentUser, logout, resetSession } from './auth.js';
import { renderLogin } from './views/login.js';
import { nodesView } from './views/nodes.js';
import { monitorView } from './views/monitor.js';
import { containersView } from './views/containers.js';
import { imagesView } from './views/images.js';
import { buildsView } from './views/builds.js';
import { auditView } from './views/audit.js';
import { usersView } from './views/users.js';
import { networksView } from './views/networks.js';
import { volumesView } from './views/volumes.js';
import { composeView } from './views/compose.js';

// perm 为路由所需权限点，与后端 requirePermission 使用同一字符串契约。
const routes = [
  { path: '/nodes', title: '节点管理', view: nodesView, perm: 'node:view' },
  { path: '/monitor', title: '监控告警', view: monitorView, perm: 'monitor:view' },
  { path: '/containers', title: '容器管理', view: containersView, perm: 'container:view' },
  { path: '/images', title: '镜像管理', view: imagesView, perm: 'image:view' },
  { path: '/builds', title: '镜像构建', view: buildsView, perm: 'image:view' },
  { path: '/networks', title: '网络管理', view: networksView, perm: 'network:view' },
  { path: '/volumes', title: '数据卷', view: volumesView, perm: 'volume:view' },
  { path: '/compose', title: 'Compose 编排', view: composeView, perm: 'compose:view' },
  { path: '/audit', title: '操作审计', view: auditView, perm: 'audit:view' },
  { path: '/users', title: '用户与权限', view: usersView, perm: 'user:manage' },
];

const navIcons = { '/nodes': '🖥', '/monitor': '📈', '/containers': '📦', '/images': '💿', '/builds': '🔨', '/networks': '🌐', '/volumes': '🗄', '/compose': '🧩', '/audit': '🧾', '/users': '👥' };
let activeCleanup = null;
let loginCleanup = null;
let sseConn = null;
let loginVisible = false;

function visibleRoutes() {
  return routes.filter((r) => hasPermission(r.perm));
}

function currentRoute() {
  const hash = location.hash.replace('#', '');
  const allowed = visibleRoutes();
  const matched = allowed.find((r) => r.path === hash);
  if (matched) return matched;
  return allowed[0] || null;
}

function renderNav() {
  const nav = document.getElementById('nav');
  const allowed = visibleRoutes();
  const route = currentRoute();
  nav.innerHTML = allowed
    .map((r) => `
      <div class="nav-item ${route && r.path === route.path ? 'active' : ''}" data-path="${r.path}">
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

function renderUserBlock() {
  const user = currentUser();
  if (!user) return;
  const nameEl = document.getElementById('userName');
  const emailEl = document.getElementById('userEmail');
  nameEl.textContent = user.display_name || user.email;
  emailEl.textContent = user.email;
}

function renderNodeSelect() {
  const sel = document.getElementById('globalNodeSelect');
  sel.innerHTML = state.nodes
    .map((n) => `<option value="${n.id}" ${n.id === state.currentNodeId ? 'selected' : ''}>
      ${escapeHTML(n.name)}（${escapeHTML(n.status)}）</option>`)
    .join('');
  if (!state.nodes.length) {
    sel.innerHTML = '<option value="">暂无节点</option>';
  }
}

async function mountView() {
  if (loginVisible) return;
  if (typeof activeCleanup === 'function') activeCleanup();
  activeCleanup = null;
  const route = currentRoute();
  if (!route) {
    document.getElementById('content').innerHTML = '<div class="empty"><div class="icon">🔒</div>当前账号没有任何可访问的功能</div>';
    return;
  }
  if (location.hash !== '#' + route.path) location.hash = route.path;
  document.getElementById('pageTitle').textContent = route.title;
  if (route.path === '/monitor') {
    resetUnreadAlerts();
    updateBell();
  }
  renderNav();
  const el = document.getElementById('content');
  el.innerHTML = '<div class="loading">加载中…</div>';
  try {
    const cleanup = await route.view.render(el);
    activeCleanup = typeof cleanup === 'function' ? cleanup : null;
  } catch (err) {
    el.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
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
  document.getElementById('logoutBtn').onclick = handleLogout;
  document.getElementById('alertBell').onclick = () => {
    location.hash = '#/monitor';
    closeSidebar();
  };
  window.addEventListener('hashchange', mountView);
}

async function handleLogout() {
  await logout();
  showLogin('已退出登录');
}

function bindSSE() {
  if (sseConn) return;
  const dot = document.getElementById('sseDot');
  const text = document.getElementById('sseText');
  sseConn = connectSSE({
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
    alert: (ev) => {
      emitAlert(ev);
      updateBell();
      const firing = ev?.status === 'firing';
      toast(
        `${firing ? '🚨 告警触发' : '✅ 告警恢复'} · ${ev.rule_name || ev.metric || ''}`,
        firing ? 'error' : 'success',
        4200,
      );
    },
    notify: (msg) => toast(msg.message || '通知', msg.level || 'info'),
  });
}

// updateBell 按监控权限与未读数刷新铃铛：无 monitor:view 的账号完全隐藏入口。
function updateBell() {
  const bell = document.getElementById('alertBell');
  const badge = document.getElementById('alertBellBadge');
  if (!bell || !badge) return;
  if (!hasPermission('monitor:view')) {
    bell.hidden = true;
    return;
  }
  bell.hidden = false;
  const count = state.unreadAlerts;
  badge.hidden = count <= 0;
  badge.textContent = count > 99 ? '99+' : String(count);
}

function teardownShell() {
  if (sseConn) {
    sseConn.close();
    sseConn = null;
  }
  if (typeof activeCleanup === 'function') {
    activeCleanup();
    activeCleanup = null;
  }
}

// showLogin 切到登录视图：拆除 SSE/视图、清会话，且不发起任何业务数据请求。
function showLogin(message) {
  if (loginVisible) return;
  loginVisible = true;
  teardownShell();
  resetSession();
  document.body.classList.add('auth-screen');
  const content = document.getElementById('content');
  loginCleanup = renderLogin(content, async () => {
    await enterShell();
  });
  if (message) toast(message, 'info');
}

// enterShell 登录成功后进入主外壳：恢复布局、建立 SSE、拉首屏数据。
async function enterShell() {
  loginVisible = false;
  if (typeof loginCleanup === 'function') {
    loginCleanup();
    loginCleanup = null;
  }
  document.body.classList.remove('auth-screen');
  renderUserBlock();
  renderNav();
  updateBell();
  bindSSE();
  try {
    await refreshNodes();
  } catch (err) {
    toast('加载节点失败: ' + err.message, 'error');
  }
  renderNodeSelect();
  const route = currentRoute();
  if (!location.hash || !route) location.hash = '#' + (route ? route.path : '/nodes');
  await mountView();
}

async function bootstrap() {
  bindShell();
  // 任一请求 401：清会话并回到登录页，全程无原生 alert。
  setUnauthorizedHandler(() => {
    showLogin('登录已失效，请重新登录');
  });

  if (!getToken()) {
    showLogin();
    return;
  }
  try {
    await fetchMe();
    await enterShell();
  } catch {
    // 存量 token 失效（进程重启/过期/被停用），fetchMe 的 401 已触发守卫，这里兜底渲染登录页。
    showLogin();
  }
}

bootstrap();

// 供视图模块切换节点后刷新选择器。
export { renderNodeSelect, mountView };

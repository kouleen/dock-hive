// 操作审计视图：变更操作记录查询，支持资源类型/结果过滤与分页，SSE 事件驱动自动刷新。
import { api } from '../api.js';
import { escapeHTML, formatTime, debounce } from '../ui.js';
import { onAudit } from '../store.js';

let page = 1;
const pageSize = 20;
let resourceType = '';
let statusFilter = '';
let actorFilter = '';
let unsubscribe = null;

export const auditView = {
  async render(el) {
    el.innerHTML = `
      <div class="panel">
        <div class="panel-head">
          <div class="title">操作审计</div>
          <div class="spacer"></div>
          <input id="auditActor" placeholder="操作人邮箱" style="width:170px" value="${escapeHTML(actorFilter)}"/>
          <select id="auditResource" style="width:140px">
            <option value="">全部资源</option>
            <option value="node">节点</option>
            <option value="container">容器</option>
            <option value="image">镜像</option>
            <option value="network">网络</option>
            <option value="volume">数据卷</option>
            <option value="user">用户</option>
            <option value="role">角色</option>
          </select>
          <select id="auditStatus" style="width:130px">
            <option value="">全部结果</option>
            <option value="success">成功</option>
            <option value="failed">失败</option>
          </select>
        </div>
        <div class="panel-body table-wrap">
          <div id="auditTable"><div class="loading">加载中…</div></div>
          <div id="pager" style="margin-top:14px;display:flex;gap:8px;align-items:center;justify-content:flex-end"></div>
        </div>
      </div>`;
    document.getElementById('auditResource').onchange = (e) => {
      resourceType = e.target.value; page = 1; load();
    };
    document.getElementById('auditStatus').onchange = (e) => {
      statusFilter = e.target.value; page = 1; load();
    };
    document.getElementById('auditActor').oninput = debounce((e) => {
      actorFilter = e.target.value.trim(); page = 1; load();
    }, 350);
    await load();
    // 新审计事件到达时静默刷新当前页（防抖避免连续操作时频繁请求）。
    const refresh = debounce(() => load(), 800);
    unsubscribe = onAudit(refresh);
    return () => unsubscribe?.();
  },
};

async function load() {
  const box = document.getElementById('auditTable');
  if (!box) return;
  const params = new URLSearchParams({ page: String(page), page_size: String(pageSize) });
  if (resourceType) params.set('resource_type', resourceType);
  if (statusFilter) params.set('status', statusFilter);
  if (actorFilter) params.set('actor', actorFilter);
  try {
    const data = await api.get('/audit?' + params.toString());
    if (!data.items.length) {
      box.innerHTML = '<div class="empty"><div class="icon">🧾</div>暂无审计记录</div>';
    } else {
      box.innerHTML = `
        <table class="data audit-table">
          <thead><tr><th>时间</th><th>操作人</th><th>节点</th><th>资源</th><th>对象</th><th>操作</th><th>结果</th><th>错误信息</th></tr></thead>
          <tbody>
            ${data.items.map((r) => `
              <tr>
                <td data-label="时间" class="mono">${formatTime(r.created_at)}</td>
                <td data-label="操作人" class="mono">${escapeHTML(r.actor || '-')}</td>
                <td data-label="节点">${escapeHTML(r.node_name || '-')}</td>
                <td data-label="资源">${escapeHTML(r.resource_type)}</td>
                <td data-label="对象" class="mono">${escapeHTML(r.resource_name)}</td>
                <td data-label="操作">${escapeHTML(r.action)}</td>
                <td data-label="结果">
                  <span class="badge ${r.status === 'success' ? 'online' : 'offline'}">
                    ${r.status === 'success' ? '成功' : '失败'}
                  </span>
                </td>
                <td data-label="错误信息" class="muted">${escapeHTML(r.error_message || '-')}</td>
              </tr>`).join('')}
          </tbody>
        </table>`;
    }
    renderPager(data.total);
  } catch (err) {
    box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
  }
}

function renderPager(total) {
  const pages = Math.max(1, Math.ceil(total / pageSize));
  const pager = document.getElementById('pager');
  pager.innerHTML = `
    <span class="muted" style="font-size:12.5px">共 ${total} 条</span>
    <button class="btn btn-sm" id="prevPage" ${page <= 1 ? 'disabled' : ''}>上一页</button>
    <span class="muted" style="font-size:12.5px">${page} / ${pages}</span>
    <button class="btn btn-sm" id="nextPage" ${page >= pages ? 'disabled' : ''}>下一页</button>`;
  document.getElementById('prevPage').onclick = () => { page--; load(); };
  document.getElementById('nextPage').onclick = () => { page++; load(); };
}

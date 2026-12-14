// 告警中心（事件分页/过滤 + SSE 实时头插）与告警规则管理（CRUD/启停）。
// 写操作全部按 monitor:manage gating，后端中间件是最终鉴权；用户数据全程 escapeHTML/value 赋值。
import { api } from '../api.js';
import { state, onAlert } from '../store.js';
import { openModal, confirmDialog, toast, escapeHTML, formatTime } from '../ui.js';
import { hasPermission, currentUser } from '../auth.js';

// 指标目录与后端 model/alert.go 常量逐项对齐，仅作展示枚举，后端校验仍是唯一权威。
const METRIC_OPTIONS = [
  { metric: 'node.offline', target: 'node', label: '节点离线', state: true },
  { metric: 'node.cpu', target: 'node', label: '节点 CPU 使用率（%）' },
  { metric: 'node.mem', target: 'node', label: '节点内存使用率（%）' },
  { metric: 'node.disk', target: 'node', label: '节点磁盘占用（字节）' },
  { metric: 'container.cpu', target: 'container', label: '容器 CPU 使用率（%）' },
  { metric: 'container.mem', target: 'container', label: '容器内存使用率（%）' },
  { metric: 'container.exited', target: 'container', label: '容器异常退出', state: true },
];
const OPERATORS = [['>', '> 大于'], ['>=', '>= 大于等于'], ['<', '< 小于'], ['<=', '<= 小于等于']];
const SEVERITY_LABELS = { info: '信息', warning: '警告', critical: '严重' };
const STATUS_LABELS = { firing: '触发中', resolved: '已恢复' };
const CHANNEL_LABELS = { in_panel: '面板内', email: '邮件', webhook: 'Webhook' };
const CHANNELS = ['in_panel', 'email', 'webhook'];

function isAdmin() {
  return currentUser()?.role_code === 'admin';
}

function metricLabel(metric) {
  return METRIC_OPTIONS.find((m) => m.metric === metric)?.label || metric;
}

function isStateMetric(metric) {
  return !!METRIC_OPTIONS.find((m) => m.metric === metric)?.state;
}

function nodeName(id) {
  if (id === 0) return '全局';
  return state.nodes.find((n) => n.id === id)?.name || `节点#${id}`;
}

function severityBadge(level) {
  const cls = level === 'critical' ? 'offline' : level === 'warning' ? 'paused' : 'unknown';
  return `<span class="badge ${cls}">${escapeHTML(SEVERITY_LABELS[level] || level)}</span>`;
}

// ========== 告警中心 ==========

// renderAlertCenter 挂载告警事件列表，返回卸载函数（取消 SSE 订阅）。
export function renderAlertCenter(el) {
  const filter = { status: '', severity: '', page: 1, pageSize: 20 };

  el.innerHTML = `
    <div class="panel">
      <div class="panel-head">
        <div class="title">告警中心</div>
        <div class="spacer"></div>
        <div class="filter-bar">
          <select id="alertStatusFilter" class="input-sm">
            <option value="">全部状态</option>
            <option value="firing">触发中</option>
            <option value="resolved">已恢复</option>
          </select>
          <select id="alertSeverityFilter" class="input-sm">
            <option value="">全部级别</option>
            <option value="info">信息</option>
            <option value="warning">警告</option>
            <option value="critical">严重</option>
          </select>
        </div>
      </div>
      <div class="panel-body table-wrap">
        <div id="alertTable"><div class="loading">加载中…</div></div>
        <div class="pager" id="alertPager"></div>
      </div>
    </div>`;

  document.getElementById('alertStatusFilter').onchange = (e) => {
    filter.status = e.target.value;
    filter.page = 1;
    load();
  };
  document.getElementById('alertSeverityFilter').onchange = (e) => {
    filter.severity = e.target.value;
    filter.page = 1;
    load();
  };

  async function load() {
    const box = document.getElementById('alertTable');
    if (!box) return;
    const params = new URLSearchParams({ page: String(filter.page), page_size: String(filter.pageSize) });
    if (filter.status) params.set('status', filter.status);
    if (filter.severity) params.set('severity', filter.severity);
    try {
      const data = await api.get(`/alerts?${params.toString()}`);
      renderTable(box, data.items || []);
      renderPager(data.total || 0);
    } catch (err) {
      box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
    }
  }

  function renderTable(box, items) {
    if (!items.length) {
      box.innerHTML = '<div class="empty"><div class="icon">🔕</div>当前筛选条件下暂无告警</div>';
      return;
    }
    box.innerHTML = `
      <table class="data">
        <thead><tr>
          <th>触发时间</th><th>恢复时间</th><th>级别</th><th>状态</th><th>节点</th><th>容器</th>
          <th>指标</th><th>观测值</th><th>阈值</th><th>通道</th><th>消息</th>
        </tr></thead>
        <tbody>
          ${items.map((ev) => {
            const stateMetric = isStateMetric(ev.metric);
            const failed = new Set(ev.channels_failed || []);
            const channels = [...new Set([...(ev.channels_sent || []), ...(ev.channels_failed || [])])];
            const channelHtml = channels.length
              ? channels.map((c) => `<span class="channel-chip ${failed.has(c) ? 'failed' : ''}" title="${failed.has(c) ? '发送失败' : '已发送'}">${escapeHTML(CHANNEL_LABELS[c] || c)}</span>`).join('')
              : '<span class="muted">-</span>';
            return `
            <tr>
              <td data-label="触发时间" class="nowrap">${escapeHTML(formatTime(ev.fired_at))}</td>
              <td data-label="恢复时间" class="nowrap">${ev.resolved_at ? escapeHTML(formatTime(ev.resolved_at)) : '<span class="muted">-</span>'}</td>
              <td data-label="级别">${severityBadge(ev.severity)}</td>
              <td data-label="状态"><span class="badge ${ev.status === 'firing' ? 'offline' : 'online'}">${escapeHTML(STATUS_LABELS[ev.status] || ev.status)}</span></td>
              <td data-label="节点">${escapeHTML(ev.node_name || nodeName(ev.node_id))}</td>
              <td data-label="容器">${ev.container_name ? escapeHTML(ev.container_name) : '<span class="muted">-</span>'}</td>
              <td data-label="指标" class="mono">${escapeHTML(metricLabel(ev.metric))}</td>
              <td data-label="观测值" class="mono">${stateMetric ? '<span class="muted">-</span>' : escapeHTML(String(ev.observed_value))}</td>
              <td data-label="阈值" class="mono">${stateMetric || !ev.operator ? '<span class="muted">-</span>' : `${escapeHTML(ev.operator)} ${escapeHTML(String(ev.threshold))}`}</td>
              <td data-label="通道"><div class="channel-chips">${channelHtml}</div></td>
              <td data-label="消息">${escapeHTML(ev.message || '-')}</td>
            </tr>`;
          }).join('')}
        </tbody>
      </table>`;
  }

  function renderPager(total) {
    const pager = document.getElementById('alertPager');
    if (!pager) return;
    const pages = Math.max(1, Math.ceil(total / filter.pageSize));
    pager.innerHTML = '';
    const info = document.createElement('span');
    info.className = 'pager-info muted';
    info.textContent = `共 ${total} 条 · 第 ${filter.page}/${pages} 页`;
    const prev = document.createElement('button');
    prev.className = 'btn btn-sm';
    prev.textContent = '上一页';
    prev.disabled = filter.page <= 1;
    prev.onclick = () => { filter.page -= 1; load(); };
    const next = document.createElement('button');
    next.className = 'btn btn-sm';
    next.textContent = '下一页';
    next.disabled = filter.page >= pages;
    next.onclick = () => { filter.page += 1; load(); };
    pager.append(info, prev, next);
  }

  load();

  // SSE 驱动的单次刷新：事件到达且匹配当前过滤时回到第一页重拉，非定时轮询。
  const offAlert = onAlert((ev) => {
    if (filter.status && filter.status !== ev.status) return;
    if (filter.severity && filter.severity !== ev.severity) return;
    filter.page = 1;
    load();
  });
  return offAlert;
}

// ========== 告警规则 ==========

// renderAlertRules 挂载规则列表；monitor:manage 持有者才渲染新建/编辑/删除/启停入口。
export function renderAlertRules(el) {
  const canManage = hasPermission('monitor:manage');
  el.innerHTML = `
    <div class="panel">
      <div class="panel-head">
        <div class="title">告警规则</div>
        <div class="spacer"></div>
        ${canManage ? '<button class="btn btn-primary btn-sm" id="btnCreateRule">＋ 新建规则</button>' : ''}
      </div>
      <div class="panel-body table-wrap">
        <div id="ruleTable"><div class="loading">加载中…</div></div>
      </div>
    </div>`;
  if (canManage) document.getElementById('btnCreateRule').onclick = () => ruleModal(null, load);
  load();

  async function load() {
    const box = document.getElementById('ruleTable');
    if (!box) return;
    try {
      const rules = await api.get('/alerts/rules');
      if (!rules.length) {
        box.innerHTML = '<div class="empty"><div class="icon">📐</div>还没有告警规则，点击右上角新建</div>';
        return;
      }
      box.innerHTML = `
        <table class="data">
          <thead><tr>
            <th>启用</th><th>名称</th><th>指标</th><th>范围</th><th>容器</th>
            <th>触发条件</th><th>持续</th><th>冷却</th><th>级别</th><th>通道</th><th>操作</th>
          </tr></thead>
          <tbody>
            ${rules.map((r) => {
              const stateMetric = isStateMetric(r.metric);
              const condition = stateMetric
                ? '状态触发'
                : `${escapeHTML(r.operator)} ${escapeHTML(String(r.threshold))}`;
              return `
              <tr>
                <td data-label="启用">
                  <label class="switch">
                    <input type="checkbox" data-act="toggle" data-id="${r.id}" ${r.enabled ? 'checked' : ''} ${canManage ? '' : 'disabled'}/>
                    <span class="track"></span>
                  </label>
                </td>
                <td data-label="名称"><b>${escapeHTML(r.name)}</b></td>
                <td data-label="指标">${escapeHTML(metricLabel(r.metric))}</td>
                <td data-label="范围">${escapeHTML(nodeName(r.node_id))}</td>
                <td data-label="容器">${r.container_match ? escapeHTML(r.container_match) : '<span class="muted">-</span>'}</td>
                <td data-label="触发条件" class="mono">${condition}</td>
                <td data-label="持续" class="nowrap">${r.duration_seconds}s</td>
                <td data-label="冷却" class="nowrap">${r.cooldown_seconds}s</td>
                <td data-label="级别">${severityBadge(r.severity)}</td>
                <td data-label="通道"><div class="channel-chips">${(r.channels || []).map((c) => {
                  const tip = c === 'webhook'
                    ? (r.webhook_url ? `规则级：${r.webhook_url}` : '使用全局环境变量配置')
                    : '';
                  return `<span class="channel-chip"${tip ? ` title="${escapeHTML(tip)}"` : ''}>${escapeHTML(CHANNEL_LABELS[c] || c)}</span>`;
                }).join('')}</div></td>
                <td data-label="操作" class="actions-cell">
                  <div class="actions">
                    ${canManage ? `
                      <button class="btn btn-sm" data-act="edit" data-id="${r.id}">编辑</button>
                      <button class="btn btn-sm btn-danger" data-act="delete" data-id="${r.id}" data-name="${escapeHTML(r.name)}">删除</button>`
                      : '<span class="muted">只读</span>'}
                  </div>
                </td>
              </tr>`;
            }).join('')}
          </tbody>
        </table>`;

      box.querySelectorAll('input[data-act="toggle"]').forEach((input) => {
        input.onchange = async () => {
          try {
            await api.post(`/alerts/rules/${input.dataset.id}/toggle`, { enabled: input.checked });
            toast(`规则已${input.checked ? '启用' : '停用'}`, 'success');
          } catch (err) {
            input.checked = !input.checked;
            toast(err.message, 'error');
          }
        };
      });
      box.querySelectorAll('button[data-act]').forEach((btn) => {
        btn.onclick = () => {
          const id = Number(btn.dataset.id);
          const target = rules.find((r) => r.id === id);
          if (btn.dataset.act === 'edit') return ruleModal(target, load);
          removeRule(btn.dataset.name || target?.name || `#${id}`, id, load);
        };
      });
    } catch (err) {
      box.innerHTML = `<div class="empty"><div class="icon">⚠️</div>${escapeHTML(err.message)}</div>`;
    }
  }
}

async function removeRule(name, id, reload) {
  const ok = await confirmDialog({
    title: '删除告警规则',
    content: `确认删除告警规则「${name}」？历史告警事件不会被删除，但后续不再评估该规则。`,
    danger: true,
    confirmText: '删除',
  });
  if (!ok) return;
  try {
    await api.del(`/alerts/rules/${id}`);
    toast('告警规则已删除', 'success');
    reload();
  } catch (err) {
    toast(err.message, 'error');
  }
}

// ruleModal 新建/编辑共用表单；编辑时通过 .value 回填，不用 innerHTML 拼用户数据。
function ruleModal(rule, reload) {
  const isEdit = !!rule;
  const form = document.createElement('div');
  form.innerHTML = `
    <label class="field"><span>规则名称</span>
      <input id="rfName" placeholder="例如 节点 CPU 高水位" autocomplete="off" maxlength="128"/></label>
    <label class="field"><span>监控指标</span>
      <select id="rfMetric">
        ${METRIC_OPTIONS.map((m) => `<option value="${m.metric}">${m.label}</option>`).join('')}
      </select></label>
    <label class="field" id="rfNodeField"><span>作用节点</span>
      <select id="rfNode"></select></label>
    <label class="field" id="rfContainerField"><span>容器名精确匹配</span>
      <input id="rfContainer" placeholder="例如 web" autocomplete="off" maxlength="128"/></label>
    <div class="form-grid-2" id="rfThresholdFields">
      <label class="field"><span>比较符</span>
        <select id="rfOperator">${OPERATORS.map(([v, label]) => `<option value="${v}">${label}</option>`).join('')}</select></label>
      <label class="field"><span>阈值</span>
        <input id="rfThreshold" type="number" step="any" placeholder="例如 80"/></label>
    </div>
    <div class="form-grid-2">
      <label class="field"><span>持续时长（秒）</span>
        <input id="rfDuration" type="number" min="0" value="0"/></label>
      <label class="field"><span>冷却时间（秒）</span>
        <input id="rfCooldown" type="number" min="0" value="300"/></label>
    </div>
    <label class="field"><span>严重级别</span>
      <select id="rfSeverity">
        <option value="info">信息</option>
        <option value="warning">警告</option>
        <option value="critical">严重</option>
      </select></label>
    <div class="field"><span>通知通道（至少一个）</span>
      <div class="check-row" id="rfChannels">
        ${CHANNELS.map((c) => `
          <label class="check-item"><input type="checkbox" class="rf-channel" value="${c}"/> ${escapeHTML(CHANNEL_LABELS[c])}</label>`).join('')}
      </div></div>
    <label class="field" id="rfWebhookField" hidden><span>Webhook 地址</span>
      <input id="rfWebhookURL" placeholder="https://example.com/hook；留空则使用全局环境变量 DOCKHIVE_ALERT_WEBHOOK_URL" autocomplete="off" maxlength="512"/>
      <span class="hint">规则级地址优先于全局配置；两者都为空时，触发后该通道会记录为发送失败。</span>
    </label>
    <label class="switch"><input type="checkbox" id="rfEnabled" checked/><span class="track"></span><span class="switch-label">启用规则</span></label>
    <div id="rfError" class="auth-error" hidden style="margin-top:14px"></div>`;

  const modal = openModal({ title: isEdit ? '编辑告警规则' : '新建告警规则', body: form, wide: true });
  const footer = document.createElement('div');
  footer.className = 'modal-foot';
  const cancelBtn = document.createElement('button');
  cancelBtn.className = 'btn';
  cancelBtn.textContent = '取消';
  const okBtn = document.createElement('button');
  okBtn.className = 'btn btn-primary';
  okBtn.textContent = isEdit ? '保存' : '创建';
  footer.append(cancelBtn, okBtn);
  modal.modal.appendChild(footer);
  cancelBtn.onclick = modal.close;

  // 节点下拉：全局选项仅 admin 可选（后端仍会二次鉴权），其余为当前账号可见节点。
  const nodeSelect = form.querySelector('#rfNode');
  if (isAdmin()) nodeSelect.appendChild(new Option('全部节点（全局）', '0'));
  state.nodes.forEach((n) => nodeSelect.appendChild(new Option(n.name, String(n.id))));

  const metricEl = form.querySelector('#rfMetric');
  const containerField = form.querySelector('#rfContainerField');
  const thresholdFields = form.querySelector('#rfThresholdFields');
  const applyMetricShape = () => {
    const meta = METRIC_OPTIONS.find((m) => m.metric === metricEl.value);
    containerField.style.display = meta.target === 'container' ? '' : 'none';
    thresholdFields.style.display = meta.state ? 'none' : '';
  };
  metricEl.onchange = applyMetricShape;

  // Webhook 地址输入框仅在勾选 webhook 通道时展开，取消勾选即收起（值保留，便于重新勾选）。
  const webhookField = form.querySelector('#rfWebhookField');
  const applyWebhookShape = () => {
    const checked = !!form.querySelector('.rf-channel[value="webhook"]:checked');
    webhookField.hidden = !checked;
  };
  form.querySelectorAll('.rf-channel').forEach((cb) => { cb.onchange = applyWebhookShape; });

  // 编辑回填。
  if (isEdit) {
    form.querySelector('#rfName').value = rule.name;
    metricEl.value = rule.metric;
    nodeSelect.value = String(rule.node_id);
    form.querySelector('#rfContainer').value = rule.container_match || '';
    if (rule.operator) form.querySelector('#rfOperator').value = rule.operator;
    form.querySelector('#rfThreshold').value = rule.threshold;
    form.querySelector('#rfDuration').value = rule.duration_seconds;
    form.querySelector('#rfCooldown').value = rule.cooldown_seconds;
    form.querySelector('#rfSeverity').value = rule.severity;
    form.querySelector('#rfEnabled').checked = rule.enabled;
    form.querySelectorAll('.rf-channel').forEach((cb) => {
      cb.checked = (rule.channels || []).includes(cb.value);
    });
    form.querySelector('#rfWebhookURL').value = rule.webhook_url || '';
  } else {
    form.querySelector('.rf-channel[value="in_panel"]').checked = true;
  }
  applyMetricShape();
  applyWebhookShape();

  okBtn.onclick = async () => {
    const errBox = form.querySelector('#rfError');
    errBox.hidden = true;
    const meta = METRIC_OPTIONS.find((m) => m.metric === metricEl.value);
    const channels = Array.from(form.querySelectorAll('.rf-channel:checked')).map((cb) => cb.value);
    const webhookURL = form.querySelector('#rfWebhookURL').value.trim();
    const payload = {
      name: form.querySelector('#rfName').value.trim(),
      enabled: form.querySelector('#rfEnabled').checked,
      target_type: meta.target,
      metric: metricEl.value,
      node_id: Number(nodeSelect.value) || 0,
      container_match: form.querySelector('#rfContainer').value.trim(),
      operator: meta.state ? '' : form.querySelector('#rfOperator').value,
      threshold: meta.state ? 0 : Number(form.querySelector('#rfThreshold').value),
      duration_seconds: Number(form.querySelector('#rfDuration').value) || 0,
      cooldown_seconds: Number(form.querySelector('#rfCooldown').value) || 0,
      severity: form.querySelector('#rfSeverity').value,
      channels,
      webhook_url: webhookURL,
    };
    if (!payload.name) {
      errBox.textContent = '规则名称不能为空';
      errBox.hidden = false;
      return;
    }
    if (!meta.state && Number.isNaN(payload.threshold)) {
      errBox.textContent = '阈值类指标必须填写数值阈值';
      errBox.hidden = false;
      return;
    }
    if (meta.target === 'container' && !payload.container_match) {
      errBox.textContent = '容器规则必须填写容器名匹配';
      errBox.hidden = false;
      return;
    }
    if (!channels.length) {
      errBox.textContent = '至少选择一个通知通道';
      errBox.hidden = false;
      return;
    }
    if (channels.includes('webhook') && webhookURL && !/^https?:\/\/.+/i.test(webhookURL)) {
      errBox.textContent = 'Webhook 地址必须是 http:// 或 https:// 开头的完整 URL（留空则使用全局配置）';
      errBox.hidden = false;
      return;
    }
    try {
      if (isEdit) {
        await api.put(`/alerts/rules/${rule.id}`, payload);
        toast('告警规则已更新', 'success');
      } else {
        await api.post('/alerts/rules', payload);
        toast('告警规则已创建', 'success');
      }
      modal.close();
      reload();
    } catch (err) {
      errBox.textContent = err.message;
      errBox.hidden = false;
    }
  };
}

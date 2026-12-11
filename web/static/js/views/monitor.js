// 监控视图：Tab 容器（实时监控 / 告警中心 / 告警规则）。
// 实时曲线首屏拉一次历史，之后完全靠 SSE node_stats/container_stats 原地追加并重绘，
// 无任何业务 setInterval/轮询；不可得状态显示「-」，null 点断线，绝不伪造零值。
import { api } from '../api.js';
import { currentNode, onNodeStats, onContainerStats } from '../store.js';
import { escapeHTML, formatBytes, formatTime } from '../ui.js';
import { renderLineChart, PALETTE } from '../chart.js';
import { renderAlertCenter, renderAlertRules } from './alerts.js';

// 客户端序列上限：默认 5s 采样 × 720 点 ≈ 60 分钟，与后端历史窗口口径对齐，防止 DOM 无限增长。
const MAX_POINTS = 720;

function pushCap(arr, point) {
  const last = arr[arr.length - 1];
  // 历史快照与首帧 SSE 可能在同一采样点相交，同时间戳去重，避免曲线出现竖直重复段。
  if (last && last.t === point.t) return;
  arr.push(point);
  if (arr.length > MAX_POINTS) arr.shift();
}

function toMillis(iso) {
  const t = new Date(iso).getTime();
  return Number.isFinite(t) ? t : Date.now();
}

// SSH 节点的 NodeStats 带 host（宿主机真实口径），优先取主机值；
// 非 SSH 节点 host 为 null，回退容器聚合/Docker 数据口径，两套语义不在同一帧混用。
const cpuOf = (s) => (s.host ? s.host.cpu_percent : s.cpu_percent);
const memOf = (s) => (s.host ? s.host.mem_percent : s.mem_percent);
const diskOf = (s) => (s.host ? s.host.disk_usage : s.docker_data_usage);

export const monitorView = {
  async render(el) {
    const node = currentNode();
    if (!node) {
      el.innerHTML = '<div class="empty"><div class="icon">📈</div>请先在右上角选择一个节点</div>';
      return;
    }

    el.innerHTML = `
      <div class="tab-bar">
        <button class="tab-item active" data-tab="charts">实时监控</button>
        <button class="tab-item" data-tab="alerts">告警中心</button>
        <button class="tab-item" data-tab="rules">告警规则</button>
      </div>
      <div id="monitorTabContent"></div>`;

    // 当前 Tab 的卸载函数：切 Tab 或视图销毁时先清理上一个 Tab 的 SSE 订阅。
    let tabCleanup = null;
    // 代际令牌：charts Tab 首屏历史是异步的，快速连切时旧请求返回后不得覆盖新 Tab 的 cleanup，
    // 否则旧 Tab 的 SSE 订阅会泄漏（回调虽有 DOM 守卫不报错，但不会被卸载）。
    let tabGen = 0;
    const content = () => document.getElementById('monitorTabContent');

    const switchTab = async (tab) => {
      const gen = ++tabGen;
      if (typeof tabCleanup === 'function') tabCleanup();
      tabCleanup = null;
      el.querySelectorAll('.tab-item').forEach((b) => {
        b.classList.toggle('active', b.dataset.tab === tab);
      });
      const box = content();
      if (!box) return;
      if (tab === 'charts') {
        const cleanup = await renderChartsTab(box, node);
        if (gen !== tabGen) {
          // 已被更新的切 Tab 动作取代：立即释放本次挂载的订阅，不碰 tabCleanup。
          if (typeof cleanup === 'function') cleanup();
          return;
        }
        tabCleanup = cleanup;
      } else if (tab === 'alerts') {
        tabCleanup = renderAlertCenter(box);
      } else {
        tabCleanup = renderAlertRules(box);
      }
    };

    el.querySelectorAll('.tab-item').forEach((btn) => {
      btn.onclick = () => switchTab(btn.dataset.tab);
    });

    await switchTab('charts');
    return () => {
      if (typeof tabCleanup === 'function') tabCleanup();
      tabCleanup = null;
    };
  },
};

// renderChartsTab 挂载实时曲线与指标卡，返回卸载函数（取消 SSE 订阅与 resize 监听）。
async function renderChartsTab(el, node) {
  // 视图内闭包状态：卸载即随订阅取消一起释放，不残留全局引用。
  const nodeSeries = [];
  const containers = new Map(); // name -> { points:[{t,cpu,mem}], last: stats }
  let lastNode = null;

  el.innerHTML = `
      <div class="monitor-wrap">
        <div class="panel">
          <div class="panel-head">
            <div class="title">实时监控 · ${escapeHTML(node.name)}</div>
            <div class="spacer"></div>
            <div class="muted" id="monitorSampleAt">等待采样…</div>
          </div>
          <div class="panel-body">
            <div class="stat-cards">
              <div class="stat-card"><div class="stat-label">CPU 使用率</div><div class="stat-value" id="statCpu">-</div><div class="stat-sub" id="statCpuSub">-</div></div>
              <div class="stat-card"><div class="stat-label">内存使用率</div><div class="stat-value" id="statMem">-</div><div class="stat-sub" id="statMemSub">-</div></div>
              <div class="stat-card"><div class="stat-label" id="statDiskLabel">Docker 数据占用</div><div class="stat-value" id="statDisk">-</div><div class="stat-sub" id="statDiskSub">镜像层+卷+缓存口径</div></div>
              <div class="stat-card"><div class="stat-label">运行容器</div><div class="stat-value" id="statContainers">-</div></div>
            </div>
          </div>
        </div>

        <div class="panel chart-card">
          <div class="panel-body">
            <div class="chart-title">节点 CPU 使用率（%）</div>
            <div class="chart-box" id="chartCpu"></div>
          </div>
        </div>
        <div class="panel chart-card">
          <div class="panel-body">
            <div class="chart-title">节点内存使用率（%）</div>
            <div class="chart-box" id="chartMem"></div>
          </div>
        </div>
        <div class="panel chart-card">
          <div class="panel-body">
            <div class="chart-title">Docker 数据占用</div>
            <div class="chart-box" id="chartDisk"></div>
          </div>
        </div>

        <div class="panel">
          <div class="panel-head">
            <div class="title">容器资源</div>
            <div class="spacer"></div>
            <div class="muted" id="containerCount">暂无运行容器</div>
          </div>
          <div class="panel-body">
            <div id="containerGrid" class="container-chart-grid">
              <div class="empty"><div class="icon">📦</div>等待容器采样数据…</div>
            </div>
          </div>
        </div>
      </div>`;

  // 首屏历史：只在挂载时请求一次，之后实时性完全交给 SSE。
  try {
    const hist = await api.get(`/nodes/${node.id}/metrics/history`);
    seedHistory(hist, nodeSeries, containers);
    // nodeSeries 里的点已转换为 {t,cpu,mem,disk} 曲线结构，不能直接喂给 updateCards
    //（它消费原始 NodeStats 的 cpu_percent 等字段）；卡片取历史最后一帧原始 DTO。
    if (hist?.node_stats?.length) {
      lastNode = hist.node_stats[hist.node_stats.length - 1];
    }
  } catch (err) {
    const at = document.getElementById('monitorSampleAt');
    if (at) at.textContent = `历史加载失败: ${err.message}（实时数据仍会推送）`;
  }

  drawNodeCharts(nodeSeries);
  drawContainers(containers);
  if (lastNode) {
    updateCards(lastNode);
    const at = document.getElementById('monitorSampleAt');
    if (at && lastNode.sampled_at) at.textContent = `历史截至 ${formatTime(lastNode.sampled_at)}`;
  }

  const offNode = onNodeStats((payload) => {
    if (!payload || payload.node_id !== node.id || !payload.stats) return;
    const s = payload.stats;
    const t = toMillis(s.sampled_at);
    pushCap(nodeSeries, { t, cpu: cpuOf(s), mem: memOf(s), disk: diskOf(s) });
    lastNode = s;
    updateCards(s);
    const at = document.getElementById('monitorSampleAt');
    if (at) at.textContent = `最近采样 ${formatTime(s.sampled_at)}`;
    drawNodeCharts(nodeSeries);
  });

  const offContainer = onContainerStats((payload) => {
    if (!payload || payload.node_id !== node.id || !payload.stats) return;
    const baseT = toMillis(payload.sampled_at);
    Object.entries(payload.stats).forEach(([name, st]) => {
      if (!st) return;
      let entry = containers.get(name);
      if (!entry) {
        entry = { points: [] };
        containers.set(name, entry);
      }
      const t = st.sampled_at ? toMillis(st.sampled_at) : baseT;
      pushCap(entry.points, { t, cpu: st.cpu_percent, mem: st.mem_percent });
      entry.last = st;
    });
    drawContainers(containers);
  });

  const onResize = () => {
    drawNodeCharts(nodeSeries);
    drawContainers(containers);
  };
  window.addEventListener('resize', onResize);

  // 卸载：取消 SSE 订阅与 resize 监听，杜绝视图切换后的隐式重绘与泄漏。
  return () => {
    offNode();
    offContainer();
    window.removeEventListener('resize', onResize);
  };
}

// seedHistory 把后端环形缓冲快照灌入视图序列；空快照保持空数组，图表进入空态而非伪造零值。
function seedHistory(hist, nodeSeries, containers) {
  if (!hist) return;
  (hist.node_stats || []).forEach((s) => {
    if (!s) return;
    pushCap(nodeSeries, {
      t: toMillis(s.sampled_at),
      cpu: cpuOf(s),
      mem: memOf(s),
      disk: diskOf(s),
    });
  });
  Object.entries(hist.container_stats || {}).forEach(([name, points]) => {
    const entry = { points: [] };
    (points || []).forEach((p) => {
      if (!p) return;
      pushCap(entry.points, {
        t: toMillis(p.sampled_at),
        cpu: p.cpu_percent,
        mem: p.mem_percent,
      });
    });
    entry.last = points && points.length ? points[points.length - 1] : null;
    containers.set(name, entry);
  });
}

function drawNodeCharts(nodeSeries) {
  const cpuBox = document.getElementById('chartCpu');
  const memBox = document.getElementById('chartMem');
  const diskBox = document.getElementById('chartDisk');
  if (cpuBox) {
    // 非 SSH 节点的 CPU 是运行容器聚合口径，多核叠加可超 100%，用动态百分比量程。
    renderLineChart(cpuBox, {
      yMax: 'percent',
      series: [{ name: 'CPU', color: PALETTE[0], points: nodeSeries.map((p) => ({ t: p.t, v: p.cpu })) }],
      formatY: (v) => `${Math.round(v)}%`,
    });
  }
  if (memBox) {
    renderLineChart(memBox, {
      yMax: 100,
      series: [{ name: '内存', color: PALETTE[1], points: nodeSeries.map((p) => ({ t: p.t, v: p.mem })) }],
      formatY: (v) => `${Math.round(v)}%`,
    });
  }
  if (diskBox) {
    renderLineChart(diskBox, {
      yMax: null,
      series: [{ name: 'Docker 占用', color: PALETTE[2], points: nodeSeries.map((p) => ({ t: p.t, v: p.disk })) }],
      formatY: (v) => formatBytes(Math.round(v)),
      emptyText: '暂无磁盘占用数据…',
    });
  }
}

// fmtPercent 百分比字段缺失/非数时显示「-」，拒绝把 undefined 拼进页面或伪造成 0。
function fmtPercent(v) {
  return typeof v === 'number' && Number.isFinite(v) ? `${v.toFixed(1)}%` : '-';
}

function updateCards(s) {
  const set = (id, text) => {
    const el = document.getElementById(id);
    if (el) el.textContent = text;
  };
  if (!s) return;

  if (s.host) {
    // 宿主机真实口径：卡片直接给整机百分比，副文本标注口径与容量，消除“容器空闲=主机空闲”的误读。
    const h = s.host;
    set('statCpu', fmtPercent(h.cpu_percent));
    set('statCpuSub', '宿主机整机');
    set('statMem', fmtPercent(h.mem_percent));
    set('statMemSub', `${formatBytes(h.mem_usage)} / ${formatBytes(h.mem_total)}`);
    set('statDiskLabel', '主机磁盘占用');
    set('statDisk', fmtPercent(h.disk_percent));
    set('statDiskSub', `${formatBytes(h.disk_usage)} / ${formatBytes(h.disk_total)}`);
  } else {
    // 非 SSH 节点维持 Docker 容器聚合口径，并明确标注，避免与主机口径混淆。
    set('statCpu', fmtPercent(s.cpu_percent));
    set('statCpuSub', '运行容器聚合');
    set('statMem', fmtPercent(s.mem_percent));
    set('statMemSub', s.mem_total > 0
      ? `${formatBytes(s.mem_usage)} / ${formatBytes(s.mem_total)}`
      : '主机内存总量不可得');
    set('statDiskLabel', 'Docker 数据占用');
    set('statDisk', formatBytes(s.docker_data_usage));
    set('statDiskSub', '镜像层+卷+缓存口径');
  }
  set('statContainers', `${s.running_count ?? '-'} / ${s.container_count ?? '-'}`);
}

// containerDisplayName 取容器展示名：后端回填的名称优先，其次短 ID，
// 最后才从 map 键（完整容器 ID）截 12 位，任何情况下都不把 64 位裸 ID 甩给用户。
function containerDisplayName(id, entry) {
  return entry.last?.name || entry.last?.short_id || id.slice(0, 12);
}

// drawContainers 按最新采样的容器集合渲染迷你双卡曲线；容器名全程 textContent 渲染。
function drawContainers(containers) {
  const grid = document.getElementById('containerGrid');
  const counter = document.getElementById('containerCount');
  if (!grid) return;
  // Map 键仍是容器 ID（历史序列去重依赖稳定键），仅展示层按可读名称排序。
  const ids = Array.from(containers.keys()).sort((a, b) =>
    containerDisplayName(a, containers.get(a)).localeCompare(containerDisplayName(b, containers.get(b))));
  if (counter) counter.textContent = ids.length ? `${ids.length} 个运行容器` : '暂无运行容器';
  if (!ids.length) {
    grid.innerHTML = '<div class="empty"><div class="icon">📦</div>等待容器采样数据…</div>';
    return;
  }

  // 卡片元素 id 只用数组索引，容器名仅作为文本节点渲染，规避特殊字符拼 id 的问题。
  grid.innerHTML = ids.map((_, idx) => `
    <div class="container-chart-card">
      <div class="container-chart-head">
        <b class="container-chart-name" id="cc-name-${idx}"></b>
        <div class="container-chart-meta" id="cc-meta-${idx}"></div>
      </div>
      <div class="mini-chart" id="cc-chart-${idx}"></div>
    </div>`).join('');

  ids.forEach((id, idx) => {
    const entry = containers.get(id);
    const displayName = containerDisplayName(id, entry);
    const nameEl = document.getElementById(`cc-name-${idx}`);
    if (nameEl) {
      nameEl.textContent = displayName;
      // 悬浮给出全名与短 ID，名称被省略号截断时仍可辨识。
      nameEl.title = entry.last?.name ? `${entry.last.name} (${entry.last.short_id || id.slice(0, 12)})` : displayName;
    }
    // 指标 chip：色点与曲线颜色一一对应，替代图内重复图例，头部信息成一行整齐排列。
    const meta = document.getElementById(`cc-meta-${idx}`);
    if (meta && entry.last) {
      meta.replaceChildren(
        metricChip(PALETTE[0], 'CPU', fmtPercent(entry.last.cpu_percent)),
        metricChip(PALETTE[1], '内存', fmtPercent(entry.last.mem_percent)),
      );
    }
    const box = document.getElementById(`cc-chart-${idx}`);
    if (box) {
      renderLineChart(box, {
        height: 120,
        // 容器 CPU 按核数计、多核可超 100%（如 178% ≈ 1.8 核），动态扩档避免峰值被画出绘图区；
        // 纵轴保底 10% 而非 100%，低负载容器 0~几个百分点的波动不再被压成贴底直线，负载升高仍自动扩档。
        yMax: 'percent',
        percentFloor: 10,
        legend: false,
        timeFormat: 'minute',
        xTicks: 3,
        series: [
          { name: 'CPU', color: PALETTE[0], points: entry.points.map((p) => ({ t: p.t, v: p.cpu })) },
          { name: '内存', color: PALETTE[1], points: entry.points.map((p) => ({ t: p.t, v: p.mem })) },
        ],
        // 保底 10% 时五档刻度会出现 2.5/7.5 这类小数：非整数保留一位、整数不带小数点。
        formatY: (v) => `${Math.round(v * 10) / 10}%`,
      });
    }
  });
}

// metricChip 构建「色点 + 名称 + 数值」指标徽标；色值取自固定调色板常量，
// 文本全部走 textContent，不接受任何用户原始字符串拼接。
function metricChip(color, label, value) {
  const chip = document.createElement('span');
  chip.className = 'metric-chip';
  const dot = document.createElement('i');
  dot.className = 'metric-chip-dot';
  dot.style.backgroundColor = color;
  const text = document.createElement('span');
  text.textContent = `${label} ${value}`;
  chip.append(dot, text);
  return chip;
}

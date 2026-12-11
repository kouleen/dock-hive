// 零依赖内联 SVG 折线/面积图：viewBox 按容器实际宽度渲染保证文字不变形，
// 支持多序列、null 断点（不伪造零值）、阈值参考线、动态量程与浅色主题。
// 全程 createElementNS + textContent 构建，不使用 innerHTML 拼接任何数据。

const SVG_NS = 'http://www.w3.org/2000/svg';

// 浅色主题序列配色：蓝/绿/琥珀/紫/青，与 CSS 变量色系对齐。
export const PALETTE = ['#2563eb', '#16a34a', '#d97706', '#7c3aed', '#0891b2'];

function svgEl(name, attrs = {}, text) {
  const node = document.createElementNS(SVG_NS, name);
  Object.entries(attrs).forEach(([k, v]) => node.setAttribute(k, v));
  if (text !== undefined && text !== null) node.textContent = text;
  return node;
}

function pad2(n) {
  return String(n).padStart(2, '0');
}

// fmtClock 统一 HH:mm:ss 时间刻度。
function fmtClock(ms) {
  const d = new Date(ms);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}`;
}

// fmtMinute 窄卡片用 HH:mm 刻度，宽度比秒级缩短 1/3，避免标签互相挤压。
function fmtMinute(ms) {
  const d = new Date(ms);
  return `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

// niceCeil 把数值向上取整到 1/2/5×10^n 的整齐刻度，保证纵轴五档标签都是整数。
// 百分比动态量程靠它容纳多核容器 CPU（178% → 上限 200%，刻度 0/50/100/150/200）。
function niceCeil(v) {
  if (!Number.isFinite(v) || v <= 0) return 1;
  const exp = Math.floor(Math.log10(v));
  const base = 10 ** exp;
  const norm = v / base;
  let step;
  if (norm <= 1) step = 1;
  else if (norm <= 2) step = 2;
  else if (norm <= 5) step = 5;
  else step = 10;
  return step * base;
}

// renderLineChart 在 container 内重绘一张折线图。
// options:
//   series   [{ name, color?, points: [{ t: 毫秒时间戳, v: number|null }] }]
//   yMax     固定纵轴上限（内存百分比传 100）；'percent' 表示百分比动态量程
//            （保底值由 percentFloor 决定，数据超保底时按整齐刻度自动扩档，适配多核 CPU）；null 按数据最大值 ×1.2
//   percentFloor 'percent' 模式的纵轴保底值，默认 100；容器迷你图传 10 以放大低负载区间的波动
//   threshold 可选阈值参考线
//   formatY  纵轴刻度格式化（字节类传 formatBytes 包装）
//   height   SVG 高度（像素）
export function renderLineChart(container, options) {
  const {
    series = [],
    height = 220,
    yMax = null,
    threshold = null,
    formatY = (v) => Math.round(v).toString(),
    emptyText = '等待采样数据…',
    // 迷你卡片可关闭图内图例（头部已有带色点的指标 chip，避免重复与拥挤）。
    legend = true,
    // 'clock' = HH:mm:ss（大图默认）；'minute' = HH:mm（窄卡片防挤压）。
    timeFormat = 'clock',
    // 时间轴刻度档数，大图 5、迷你卡片 3。
    xTicks = 5,
    // 'percent' 模式的纵轴保底值：节点 CPU 大图默认 100，容器迷你图传 10 放大低负载波动。
    percentFloor = 100,
  } = options || {};

  container.replaceChildren();
  // 仅有限数值算有效点；null/undefined/NaN 一律按断点处理，绝不连线到 0 或产出 NaN 坐标。
  const hasData = series.some((s) => (s.points || []).some((p) => p && Number.isFinite(p.v)));
  if (!hasData) {
    const empty = document.createElement('div');
    empty.className = 'chart-empty';
    empty.textContent = emptyText;
    container.appendChild(empty);
    return;
  }

  const width = Math.max(280, container.clientWidth || 600);
  const pad = { left: 48, right: 14, top: 16, bottom: 26 };
  const plotW = width - pad.left - pad.right;
  const plotH = height - pad.top - pad.bottom;
  const baseline = pad.top + plotH;

  let tMin = Infinity;
  let tMax = -Infinity;
  let dataMax = 0;
  series.forEach((s) => {
    (s.points || []).forEach((p) => {
      if (!p) return;
      tMin = Math.min(tMin, p.t);
      tMax = Math.max(tMax, p.t);
      if (Number.isFinite(p.v)) dataMax = Math.max(dataMax, p.v);
    });
  });
  if (!Number.isFinite(tMin)) {
    const empty = document.createElement('div');
    empty.className = 'chart-empty';
    empty.textContent = emptyText;
    container.appendChild(empty);
    return;
  }

  // 'percent'：百分比轴按 percentFloor 保底（节点 CPU 大图默认 100，容器迷你图为 10），
  // 数据超保底时按整齐刻度扩档，多核 CPU 超 100 同样能容纳；数字：固定量程；null：字节类图表按数据最大值 ×1.2 动态。
  let top;
  if (yMax === 'percent') {
    top = niceCeil(Math.max(percentFloor, dataMax));
  } else if (yMax !== null) {
    top = yMax;
  } else {
    top = dataMax <= 0 ? 1 : dataMax * 1.2;
  }
  const tSpan = Math.max(1, tMax - tMin);
  const x = (t) => pad.left + ((t - tMin) / tSpan) * plotW;
  const y = (v) => baseline - (v / top) * plotH;

  const svg = svgEl('svg', {
    viewBox: `0 0 ${width} ${height}`,
    class: 'line-chart',
    role: 'img',
    preserveAspectRatio: 'xMidYMid meet',
  });

  // 横向网格 + 纵轴刻度（5 档）。
  for (let i = 0; i <= 4; i++) {
    const val = (top / 4) * i;
    const yy = y(val);
    svg.appendChild(svgEl('line', {
      x1: pad.left, x2: width - pad.right, y1: yy, y2: yy, class: 'chart-grid',
    }));
    svg.appendChild(svgEl('text', {
      x: pad.left - 8, y: yy + 4, class: 'chart-axis-label', 'text-anchor': 'end',
    }, formatY(val)));
  }

  // 时间轴刻度（6 档）。
  const tickCount = 5;
  for (let i = 0; i <= tickCount; i++) {
    const t = tMin + (tSpan * i) / tickCount;
    svg.appendChild(svgEl('text', {
      x: x(t), y: height - 6, class: 'chart-axis-label', 'text-anchor': 'middle',
    }, fmtClock(t)));
  }

  // 阈值参考线（超出量程不画）。
  if (threshold !== null && threshold >= 0 && threshold <= top) {
    svg.appendChild(svgEl('line', {
      x1: pad.left, x2: width - pad.right,
      y1: y(threshold), y2: y(threshold), class: 'chart-threshold',
    }));
  }

  // 多序列图例（单序列时标题已由外层卡片承载，不重复绘制）；
  // legend=false 时交给外层卡片头部的色点 chip 承载，图内不再重复。
  if (legend && series.length > 1) {
    let legendX = pad.left;
    series.forEach((s, idx) => {
      const color = s.color || PALETTE[idx % PALETTE.length];
      svg.appendChild(svgEl('circle', { cx: legendX + 4, cy: 8, r: 4, fill: color }));
      const label = svgEl('text', {
        x: legendX + 12, y: 12, class: 'chart-legend-label',
      }, s.name || `序列${idx + 1}`);
      svg.appendChild(label);
      legendX += 12 + (label.getComputedTextLength ? label.getComputedTextLength() : 60) + 18;
    });
  }

  series.forEach((s, idx) => {
    const color = s.color || PALETTE[idx % PALETTE.length];
    let lineD = '';
    let areaD = '';
    let penDown = false;
    let lastX = 0;
    let pointCount = 0;
    let firstX = 0;
    let firstY = 0;

    (s.points || []).forEach((p) => {
      if (!p || !Number.isFinite(p.v)) {
        // null/undefined/NaN 断点：抬笔，下一个有效值重新起笔，绝不连线到 0。
        penDown = false;
        return;
      }
      const px = x(p.t);
      const py = y(p.v);
      lastX = px;
      pointCount += 1;
      if (!penDown) {
        lineD += `M${px.toFixed(1)} ${py.toFixed(1)} `;
        areaD += `M${px.toFixed(1)} ${baseline.toFixed(1)} L${px.toFixed(1)} ${py.toFixed(1)} `;
        firstX = px;
        firstY = py;
        penDown = true;
      } else {
        lineD += `L${px.toFixed(1)} ${py.toFixed(1)} `;
        areaD += `L${px.toFixed(1)} ${py.toFixed(1)} `;
      }
    });

    if (pointCount === 0) return;
    // 面积图收笔回基线形成闭合区域。
    areaD += `L${lastX.toFixed(1)} ${baseline.toFixed(1)} Z`;
    svg.appendChild(svgEl('path', { d: areaD, class: 'chart-area', style: `fill:${color}` }));
    svg.appendChild(svgEl('path', {
      d: lineD, class: 'chart-line', style: `stroke:${color}`,
    }));
    // 单点无法成线，补一个圆点保证可见。
    if (pointCount === 1) {
      svg.appendChild(svgEl('circle', { cx: firstX, cy: firstY, r: 3.2, fill: color }));
    }
  });

  container.appendChild(svg);
}

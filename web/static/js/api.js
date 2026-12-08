// 统一的后端请求封装：解析 {code,message,data} 包裹，失败抛出 Error。
async function request(path, options = {}) {
  const opts = { headers: {}, ...options };
  if (opts.body !== undefined && !(opts.body instanceof FormData)) {
    opts.headers['Content-Type'] = 'application/json';
    opts.body = JSON.stringify(opts.body);
  }
  const resp = await fetch('/api' + path, opts);
  let payload = null;
  try {
    payload = await resp.json();
  } catch {
    /* 非 JSON 响应（如流式接口误用），交给状态码判断 */
  }
  if (!resp.ok || (payload && payload.code !== 0)) {
    throw new Error(payload?.message || `请求失败 (HTTP ${resp.status})`);
  }
  return payload ? payload.data : null;
}

export const api = {
  get: (path) => request(path),
  post: (path, body) => request(path, { method: 'POST', body }),
  put: (path, body) => request(path, { method: 'PUT', body }),
  del: (path) => request(path, { method: 'DELETE' }),
};

// 读取 SSE 流（GET，日志接口）。
export function eventSourceURL(path) {
  return '/api' + path;
}

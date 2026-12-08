// 全局 SSE 客户端：单连接订阅后端全部事件，断线自动重连。
export function connectSSE(handlers) {
  let es = null;
  let retry = 0;
  let closed = false;
  let timer = null;

  function setOnline(online) {
    handlers.status?.(online);
  }

  function open() {
    if (closed) return;
    es = new EventSource('/api/events');

    es.addEventListener('ready', () => {
      retry = 0;
      setOnline(true);
    });
    es.addEventListener('node_status', (e) => {
      handlers.nodeStatus?.(JSON.parse(e.data));
    });
    es.addEventListener('audit', (e) => {
      handlers.audit?.(JSON.parse(e.data));
    });
    es.addEventListener('notify', (e) => {
      handlers.notify?.(JSON.parse(e.data));
    });
    es.addEventListener('node_stats', (e) => {
      handlers.nodeStats?.(JSON.parse(e.data));
    });
    es.addEventListener('container_stats', (e) => {
      handlers.containerStats?.(JSON.parse(e.data));
    });
    es.onerror = () => {
      setOnline(false);
      es.close();
      if (closed) return;
      // 指数退避，上限 15s。
      retry = Math.min(retry + 1, 5);
      timer = setTimeout(open, retry * 3000);
    };
  }

  open();
  return {
    close() {
      closed = true;
      clearTimeout(timer);
      es?.close();
    },
  };
}

// 全局 SSE 客户端：单连接订阅后端全部事件，断线自动重连。
// EventSource 无法自定义请求头，token 经 eventSourceURL 拼到 query 参数。
import { eventSourceURL } from './api.js';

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
    es = new EventSource(eventSourceURL('/events'));

    es.addEventListener('ready', () => {
      // retry>0 表示这是断线后的重新建连：触发 reconnect 让上层做一次全量对齐，
      // 补回断连期间错过的事件；首次连接 retry=0，不触发，避免与首屏加载重复请求。
      const reconnected = retry > 0;
      retry = 0;
      setOnline(true);
      if (reconnected) handlers.reconnect?.();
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
    es.addEventListener('alert', (e) => {
      handlers.alert?.(JSON.parse(e.data));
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

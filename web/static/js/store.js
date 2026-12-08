// 全局共享状态：节点缓存、当前选中节点、SSE 事件订阅分发。
import { api } from './api.js';

export const state = {
  nodes: [],
  currentNodeId: Number(localStorage.getItem('dockhive.nodeId')) || null,
};

const nodeStatusListeners = [];
const auditListeners = [];
const nodeStatsListeners = [];
const containerStatsListeners = [];

export function onNodeStatus(fn) {
  nodeStatusListeners.push(fn);
  return () => {
    const i = nodeStatusListeners.indexOf(fn);
    if (i >= 0) nodeStatusListeners.splice(i, 1);
  };
}

export function onAudit(fn) {
  auditListeners.push(fn);
  return () => {
    const i = auditListeners.indexOf(fn);
    if (i >= 0) auditListeners.splice(i, 1);
  };
}

// onNodeStats 订阅后台采样器推送的节点级指标，载荷为 {node_id, stats}。
export function onNodeStats(fn) {
  nodeStatsListeners.push(fn);
  return () => {
    const i = nodeStatsListeners.indexOf(fn);
    if (i >= 0) nodeStatsListeners.splice(i, 1);
  };
}

// onContainerStats 订阅某节点全部运行容器的指标，载荷为 {node_id, sampled_at, stats}。
export function onContainerStats(fn) {
  containerStatsListeners.push(fn);
  return () => {
    const i = containerStatsListeners.indexOf(fn);
    if (i >= 0) containerStatsListeners.splice(i, 1);
  };
}

export function emitNodeStatus(node) {
  const idx = state.nodes.findIndex((n) => n.id === node.id);
  if (idx >= 0) state.nodes[idx] = node;
  else state.nodes.push(node);
  nodeStatusListeners.forEach((fn) => fn(node));
}

export function emitAudit(record) {
  auditListeners.forEach((fn) => fn(record));
}

export function emitNodeStats(payload) {
  nodeStatsListeners.forEach((fn) => fn(payload));
}

export function emitContainerStats(payload) {
  containerStatsListeners.forEach((fn) => fn(payload));
}

export async function refreshNodes() {
  state.nodes = await api.get('/nodes');
  if (state.nodes.length && !state.nodes.some((n) => n.id === state.currentNodeId)) {
    setCurrentNode(state.nodes[0].id);
  }
  if (!state.currentNodeId && state.nodes.length) {
    setCurrentNode(state.nodes[0].id);
  }
  return state.nodes;
}

export function setCurrentNode(id) {
  state.currentNodeId = Number(id);
  localStorage.setItem('dockhive.nodeId', String(id));
}

export function currentNode() {
  return state.nodes.find((n) => n.id === state.currentNodeId) || null;
}

package api

import "github.com/gin-gonic/gin"

// metricsHistory 返回节点进程内环形缓冲中的历史指标序列（节点级 + 各容器级），
// 供监控页首屏一次性填充趋势曲线，后续增量完全依赖 SSE，不再发起周期请求。
// 经 loadNode 统一做节点 scope 隔离：越权 403、不存在 404。
// 历史仅内存态，进程重启或节点从未成功采样时返回空切片/空 map（非 null）。
func (h *Handler) metricsHistory(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	ok(c, h.svc.MetricsHistory(n.ID))
}

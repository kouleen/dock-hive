package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// listNetworks 返回节点网络清单，供创建容器表单选择自定义网络。
func (h *Handler) listNetworks(c *gin.Context) {
	n, loaded := h.loadNode(c)
	if !loaded {
		return
	}
	list, err := h.svc.ListNetworks(c.Request.Context(), n)
	if err != nil {
		failErr(c, http.StatusBadGateway, err)
		return
	}
	ok(c, list)
}

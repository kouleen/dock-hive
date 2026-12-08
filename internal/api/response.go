package api

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// resp 统一响应包裹：成功返回 {code:0, data}，失败返回 {code!=0, message}。
type resp struct {
	Code    int         `json:"code"`
	Message string      `json:"message,omitempty"`
	Data    interface{} `json:"data,omitempty"`
}

func ok(c *gin.Context, data interface{}) {
	c.JSON(http.StatusOK, resp{Code: 0, Data: data})
}

func fail(c *gin.Context, status int, msg string) {
	c.JSON(status, resp{Code: status, Message: msg})
}

// failErr 透传错误文本，保留 HTTP 语义。
func failErr(c *gin.Context, status int, err error) {
	fail(c, status, err.Error())
}

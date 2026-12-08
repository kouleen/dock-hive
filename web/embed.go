// Package web 通过 go:embed 将前端静态资源打包进二进制，实现单文件部署。
package web

import "embed"

// Assets 嵌入的静态资源根目录，子目录 static 存放 html/css/js。
//
//go:embed all:static
var Assets embed.FS

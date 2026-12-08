package api

import (
	"errors"
	"log"

	"github.com/gin-gonic/gin"
	"guanlan/internal/catalogfiles"
)

func (s *Server) loadCatalogs(c *gin.Context) {
	if err := s.catalogs.Refresh(c.Request.Context()); err != nil {
		log.Printf("read catalog files: %v", err)
		message := "无法读取赛题资源管理配置，请检查服务器配置目录中的 YAML 文件"
		if _, authenticated := c.Get("user"); authenticated && errors.Is(err, catalogfiles.ErrInvalid) {
			message = err.Error()
		}
		fail(c, 503, "CATALOG_CONFIG_ERROR", message)
	}
}

func (s *Server) catalogFile(c *gin.Context) {
	kind := c.Param("kind")
	if !catalogfiles.Known(kind) {
		fail(c, 404, "UNKNOWN_CATALOG", "未知数据类别")
		return
	}
	if c.Request.Method == "POST" {
		if err := catalogfiles.Import(c.Request.Context(), s.auth.DB, kind, c.Request.Body); err != nil {
			if errors.Is(err, catalogfiles.ErrInvalid) {
				fail(c, 400, "INVALID_CATALOG", err.Error())
			} else {
				handleError(c, err)
			}
			return
		}
	}
	if err := s.catalogs.Flush(c.Request.Context()); err != nil {
		log.Printf("sync catalog files: %v", err)
		if c.Request.Method == "POST" {
			fail(c, 500, "CATALOG_SYNC_PENDING", "数据已导入，服务器 YAML 文件等待重新同步")
		} else {
			handleError(c, err)
		}
		return
	}
	if c.Request.Method == "POST" {
		ok(c, 200, gin.H{"imported": true})
		return
	}
	data, err := catalogfiles.Export(c.Request.Context(), s.auth.DB, kind)
	if err != nil {
		handleError(c, err)
		return
	}
	ok(c, 200, gin.H{"yaml": string(data)})
}

package api

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"

	"github.com/gin-gonic/gin"
	"guanlan/internal/competition"
)

func catalogError(c *gin.Context, err error) {
	var validation *competition.ValidationError
	switch {
	case errors.As(err, &validation):
		fail(c, 400, "INVALID_INPUT", validation.Error())
	case errors.Is(err, competition.ErrResourceConflict):
		fail(c, 409, "CONTENT_CONFLICT", err.Error())
	case errors.Is(err, sql.ErrNoRows):
		fail(c, 404, "NOT_FOUND", "赛题资源或活动归档不存在")
	default:
		handleError(c, err)
	}
}

func (s *Server) registerQuestionResources(admin *gin.RouterGroup) {
	resources := admin.Group("/question-resources")
	resources.GET("", func(c *gin.Context) {
		items, err := s.competitions().QuestionResources(c.Request.Context())
		if err != nil {
			catalogError(c, err)
			return
		}
		ok(c, 200, gin.H{"items": items})
	})
	resources.GET("/manifest-difficulties", func(c *gin.Context) {
		items, err := s.competitions().QuestionManifestDifficulties(c.Request.Context())
		if err != nil {
			catalogError(c, err)
			return
		}
		ok(c, 200, gin.H{"items": items})
	})
	resources.GET("/:id", func(c *gin.Context) {
		item, versions, usage, err := s.competitions().QuestionResourceDetails(c.Request.Context(), c.Param("id"))
		if err != nil {
			catalogError(c, err)
			return
		}
		ok(c, 200, gin.H{"item": item, "versions": versions, "usage": usage})
	})
	resources.POST("/manifest-preview", s.previewQuestionManifest)
	resources.POST("/:id/manifest-preview", s.previewQuestionManifest)
	resources.POST("/:id/instances", s.instantiateQuestion)
	resources.GET("/:id/manifest", s.exportQuestionManifest)
	resources.POST("", s.saveQuestionResource)
	resources.PUT("/:id", s.saveQuestionResource)
	resources.DELETE("/:id", func(c *gin.Context) { s.setQuestionResourceDeleted(c, true) })
	resources.POST("/:id/restore", func(c *gin.Context) { s.setQuestionResourceDeleted(c, false) })
	s.registerActivityArchives(admin)
}

func (s *Server) previewQuestionManifest(c *gin.Context) {
	if c.ContentType() == "application/zip" {
		s.previewQuestionArchive(c)
		return
	}
	data, err := io.ReadAll(c.Request.Body)
	if err != nil {
		fail(c, 400, "INVALID_INPUT", "无法读取 YAML 文件")
		return
	}
	preview, err := s.competitions().PreviewQuestionManifest(c.Request.Context(), c.Param("id"), data)
	if err != nil {
		catalogError(c, err)
		return
	}
	ok(c, 200, preview)
}

func (s *Server) previewQuestionArchive(c *gin.Context) {
	select {
	case s.packageSlots <- struct{}{}:
		defer func() { <-s.packageSlots }()
	default:
		fail(c, 429, "PACKAGE_UPLOAD_BUSY", "已有资源包正在检查，请稍后重试")
		return
	}
	f, err := os.CreateTemp(filepath.Join(s.root.Path, "temp"), "question-preview-*.zip")
	if err != nil {
		handleError(c, err)
		return
	}
	defer os.Remove(f.Name())
	defer f.Close()
	size, err := io.Copy(f, c.Request.Body)
	if err != nil {
		handleError(c, err)
		return
	}
	preview, err := s.competitions().PreviewQuestionArchive(c.Request.Context(), c.Param("id"), f, size)
	if err != nil {
		catalogError(c, err)
		return
	}
	ok(c, 200, preview)
}

func (s *Server) exportQuestionManifest(c *gin.Context) {
	data, err := s.competitions().ExportQuestionManifest(c.Request.Context(), c.Param("id"), c.Query("private") == "true")
	if err != nil {
		catalogError(c, err)
		return
	}
	ok(c, 200, gin.H{"yaml": string(data)})
}

func (s *Server) saveQuestionResource(c *gin.Context) {
	var input competition.QuestionResourceInput
	if !bindCompetition(c, &input) {
		return
	}
	id := c.Param("id")
	x, err := s.competitions().SaveQuestionResource(c.Request.Context(), actor(c), id, input)
	if err != nil {
		catalogError(c, err)
		return
	}
	status := 200
	if id == "" {
		status = 201
	}
	ok(c, status, x)
}

func (s *Server) setQuestionResourceDeleted(c *gin.Context, deleted bool) {
	var input struct {
		Version int `json:"version"`
	}
	if !bindCompetition(c, &input) {
		return
	}
	if err := s.competitions().SetQuestionResourceDeleted(c.Request.Context(), actor(c), c.Param("id"), input.Version, deleted); err != nil {
		catalogError(c, err)
		return
	}
	ok(c, 200, gin.H{"deleted": deleted})
}

func (s *Server) registerActivityArchives(admin *gin.RouterGroup) {
	archives := admin.Group("/activity-archives")
	archives.GET("", func(c *gin.Context) {
		items, err := s.competitions().ActivityArchives(c.Request.Context())
		if err != nil {
			catalogError(c, err)
			return
		}
		ok(c, 200, gin.H{"items": items})
	})
	archives.GET("/:id", func(c *gin.Context) {
		item, questions, err := s.competitions().ActivityArchiveDetails(c.Request.Context(), c.Param("id"))
		if err != nil {
			catalogError(c, err)
			return
		}
		ok(c, 200, gin.H{"item": item, "questions": questions})
	})
	archives.POST("", func(c *gin.Context) {
		var input competition.ActivityArchiveInput
		if !bindCompetition(c, &input) {
			return
		}
		id, err := s.competitions().CreateActivityArchive(c.Request.Context(), actor(c), input)
		if err != nil {
			catalogError(c, err)
			return
		}
		ok(c, 201, gin.H{"id": id})
	})
	archives.PUT("/:id/questions/:position/resource", func(c *gin.Context) {
		position, err := strconv.Atoi(c.Param("position"))
		if err != nil || position < 1 {
			fail(c, 400, "INVALID_INPUT", "用题顺序无效")
			return
		}
		var input struct {
			Resource string `json:"resource_id"`
			Version  int    `json:"resource_version"`
		}
		if !bindCompetition(c, &input) {
			return
		}
		if err = s.competitions().LinkArchivedQuestion(c.Request.Context(), actor(c), c.Param("id"), position, input.Resource, input.Version); err != nil {
			catalogError(c, err)
			return
		}
		ok(c, 200, gin.H{"updated": true})
	})
}

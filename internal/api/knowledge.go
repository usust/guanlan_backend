package api

import "github.com/gin-gonic/gin"

func (s *Server) registerKnowledge(admin *gin.RouterGroup) {
	admin.PUT("/questions/:id/knowledge", func(c *gin.Context) {
		var input struct {
			Version int      `json:"version"`
			Tags    []string `json:"tags"`
		}
		if !bindCompetition(c, &input) {
			return
		}
		version, err := s.competitions().UpdateLibraryKnowledge(c.Request.Context(), actor(c), c.Param("id"), input.Version, input.Tags)
		if err != nil {
			competitionError(c, err)
			return
		}
		ok(c, 200, gin.H{"version": version})
	})
	admin.GET("/knowledge-points", func(c *gin.Context) {
		items, err := s.competitions().KnowledgePoints(c.Request.Context())
		if err != nil {
			competitionError(c, err)
			return
		}
		ok(c, 200, gin.H{"items": items})
	})
	admin.POST("/knowledge-points", func(c *gin.Context) {
		var input struct {
			Name   string `json:"name"`
			Parent string `json:"parent_name"`
		}
		if !bindCompetition(c, &input) {
			return
		}
		if err := s.competitions().SetKnowledge(c.Request.Context(), actor(c), input.Name, input.Parent, true); err != nil {
			competitionError(c, err)
			return
		}
		ok(c, 201, gin.H{"created": true})
	})
	moveKnowledgePoint := func(c *gin.Context) {
		var input struct {
			Name   string `json:"name"`
			Parent string `json:"parent_name"`
		}
		if !bindCompetition(c, &input) {
			return
		}
		if name := c.Param("name"); name != "" {
			input.Name = name
		}
		if err := s.competitions().SetKnowledge(c.Request.Context(), actor(c), input.Name, input.Parent, false); err != nil {
			competitionError(c, err)
			return
		}
		ok(c, 200, gin.H{"updated": true})
	}
	admin.PUT("/knowledge-points/:name/parent", moveKnowledgePoint)
	admin.PUT("/knowledge-points/parent", moveKnowledgePoint)
}

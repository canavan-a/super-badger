package api

// Agent tools (station/tools.go). The app reads and saves their settings
// through GET /tools and PUT /tools/:name; the opencode plugin lists the ones
// to offer (GET /internal/tools) and relays each call
// (POST /internal/tools/:name). It also registers the image model behind
// opencode's own image tool (GET /internal/image-model).

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"main/opencode"
	"main/station"
)

func localOnly(c *gin.Context) {
	if !isLocal(c) {
		c.AbortWithStatus(http.StatusForbidden)
	}
}

func listTools(svc *station.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		tools, err := svc.Tools(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"tools": tools})
	}
}

// saveTool: {enabled, config: {key: value}, clear: [secret keys to remove]}.
// A secret left out of config keeps its stored value.
func saveTool(svc *station.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body struct {
			Enabled bool              `json:"enabled"`
			Config  map[string]string `json:"config"`
			Clear   []string          `json:"clear"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if err := svc.SaveTool(c.Param("name"), body.Enabled, body.Config, body.Clear); err != nil {
			status := http.StatusBadRequest
			if errors.Is(err, station.ErrUnknownTool) {
				status = http.StatusNotFound
			}
			c.JSON(status, gin.H{"error": err.Error()})
			return
		}
		listTools(svc)(c)
	}
}

// internalIdle: {sessionID, background: [{id, label}]}, the jobs a session
// leaves running as it goes idle (see opencode/idlewait.go).
func internalIdle(svc *station.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body struct {
			SessionID  string             `json:"sessionID"`
			Background []opencode.IdleJob `json:"background"`
		}
		if err := c.ShouldBindJSON(&body); err != nil || body.SessionID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "sessionID is required"})
			return
		}
		svc.ReportIdle(body.SessionID, body.Background)
		c.Status(http.StatusNoContent)
	}
}

func internalToolDefs(svc *station.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		defs, err := svc.ToolDefs(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"tools": defs})
	}
}

// internalRunTool: {sessionID, input} -> {content, metadata}, or {error}
// (status 200 either way when the tool ran: the error is for the model).
func internalRunTool(svc *station.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body struct {
			SessionID string          `json:"sessionID"`
			Input     json.RawMessage `json:"input"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if len(body.Input) == 0 {
			body.Input = json.RawMessage(`{}`)
		}
		res, err := svc.RunTool(c.Request.Context(), c.Param("name"), station.ToolCall{SessionID: body.SessionID, Input: body.Input})
		if errors.Is(err, station.ErrUnknownTool) {
			c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
			return
		}
		if err != nil {
			c.JSON(http.StatusOK, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, res)
	}
}

// internalImageModel: {model: {providerID, package, baseURL, apiKey,
// modelID, name}} or {model: null} when image generation is off.
func internalImageModel(svc *station.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		m, err := svc.ImageModel(c.Request.Context())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"model": m})
	}
}

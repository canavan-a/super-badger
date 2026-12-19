package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"main/database"
	"main/station"
)

// Image decoders: vision models that describe images for stations whose own
// model can't see them (see station/decode.go). The app lists them on its
// home screen, where one is picked as the default; a station can bind its
// own (PATCH /stations/:id image_decoder_id).

func listDecoders(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		ds, err := database.ListImageDecoders(db)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{"decoders": ds, "default_prompt": station.DefaultDecodePrompt})
	}
}

func createDecoder(svc *station.Service) gin.HandlerFunc {
	return func(c *gin.Context) {
		var body struct {
			Name       string `json:"name"`
			ProviderID string `json:"provider_id"`
			ModelID    string `json:"model_id"`
			Prompt     string `json:"prompt"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		name := strings.TrimSpace(body.Name)
		if name == "" || body.ProviderID == "" || body.ModelID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "name, provider_id and model_id are required"})
			return
		}
		d, err := svc.CreateDecoder(c.Request.Context(), name, body.ProviderID, body.ModelID, strings.TrimSpace(body.Prompt))
		if err != nil {
			status := http.StatusBadRequest
			if isUniqueConstraintErr(err) {
				status = http.StatusConflict
			}
			c.JSON(status, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusCreated, d)
	}
}

func updateDecoder(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		var body struct {
			Name   *string `json:"name"`
			Prompt *string `json:"prompt"`
			Hidden *bool   `json:"hidden"`
			// The decode request (see database.ImageDecoder).
			MaxTokens      *int     `json:"max_tokens"`
			Temperature    *float64 `json:"temperature"`
			TimeoutSeconds *int     `json:"timeout_seconds"`
		}
		if err := c.ShouldBindJSON(&body); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		updates := map[string]any{}
		if body.Name != nil {
			name := strings.TrimSpace(*body.Name)
			if name == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": "name must not be empty"})
				return
			}
			updates["name"] = name
		}
		if body.Prompt != nil {
			updates["prompt"] = strings.TrimSpace(*body.Prompt)
		}
		if body.Hidden != nil {
			updates["hidden"] = *body.Hidden
		}
		if body.MaxTokens != nil {
			if *body.MaxTokens < 1 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "max_tokens must be at least 1"})
				return
			}
			updates["max_tokens"] = *body.MaxTokens
		}
		if body.Temperature != nil {
			if *body.Temperature < 0 || *body.Temperature > 2 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "temperature must be between 0 and 2"})
				return
			}
			updates["temperature"] = *body.Temperature
		}
		if body.TimeoutSeconds != nil {
			if *body.TimeoutSeconds < 1 {
				c.JSON(http.StatusBadRequest, gin.H{"error": "timeout_seconds must be at least 1"})
				return
			}
			updates["timeout_seconds"] = *body.TimeoutSeconds
		}
		if len(updates) > 0 {
			if err := database.UpdateImageDecoder(db, id, updates); err != nil {
				status := http.StatusInternalServerError
				if isUniqueConstraintErr(err) {
					status = http.StatusConflict
				}
				c.JSON(status, gin.H{"error": err.Error()})
				return
			}
		}
		decoderResult(c, db, id)
	}
}

func setDefaultDecoder(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		if err := database.SetDefaultImageDecoder(db, id); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, gorm.ErrRecordNotFound) {
				status = http.StatusNotFound
			}
			c.JSON(status, gin.H{"error": err.Error()})
			return
		}
		decoderResult(c, db, id)
	}
}

func deleteDecoder(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		id, ok := parseID(c)
		if !ok {
			return
		}
		if err := database.DeleteImageDecoder(db, id); err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, gorm.ErrRecordNotFound) {
				status = http.StatusNotFound
			}
			c.JSON(status, gin.H{"error": err.Error()})
			return
		}
		c.Status(http.StatusNoContent)
	}
}

func decoderResult(c *gin.Context, db *gorm.DB, id uint) {
	d, err := database.GetImageDecoder(db, id)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, gorm.ErrRecordNotFound) {
			status = http.StatusNotFound
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, d)
}

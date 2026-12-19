package database

import (
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
)

// ToolSetting is one agent tool's settings (see station/tools.go): whether
// it's offered, and its config (endpoint, model, ...; every value a string).
// A tool without a row uses its defaults.
type ToolSetting struct {
	Name      string    `gorm:"primaryKey" json:"name"`
	Enabled   bool      `gorm:"not null" json:"enabled"`
	Config    string    `gorm:"not null;default:'{}'" json:"-"`
	UpdatedAt time.Time `json:"updated_at"`
}

// GetToolSetting returns name's row; ok is false when there is none.
func GetToolSetting(db *gorm.DB, name string) (s ToolSetting, config map[string]string, ok bool, err error) {
	err = db.First(&s, "name = ?", name).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ToolSetting{}, map[string]string{}, false, nil
	}
	if err != nil {
		return ToolSetting{}, nil, false, err
	}
	config = map[string]string{}
	if s.Config != "" {
		if err := json.Unmarshal([]byte(s.Config), &config); err != nil {
			return ToolSetting{}, nil, false, err
		}
	}
	return s, config, true, nil
}

// SaveToolSetting writes name's settings whole.
func SaveToolSetting(db *gorm.DB, name string, enabled bool, config map[string]string) error {
	if config == nil {
		config = map[string]string{}
	}
	b, err := json.Marshal(config)
	if err != nil {
		return err
	}
	return db.Save(&ToolSetting{Name: name, Enabled: enabled, Config: string(b)}).Error
}

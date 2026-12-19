package database

import (
	"errors"
	"time"

	"gorm.io/gorm"
)

// ImageDecoder is a vision model that describes images for a Station whose
// own model can't take image input (see station/decode.go): the server sends
// it the images and passes its description on to the station's model as
// text. One decoder is the default; a Station can bind its own
// (Station.ImageDecoderID).
type ImageDecoder struct {
	ID         uint   `gorm:"primaryKey" json:"id"`
	Name       string `gorm:"uniqueIndex;not null" json:"name"`
	ProviderID string `gorm:"not null" json:"provider_id"`
	ModelID    string `gorm:"not null" json:"model_id"`
	// Prompt is what the decoder is asked; empty uses the server's default
	// (station.DefaultDecodePrompt).
	Prompt string `gorm:"not null;default:''" json:"prompt"`
	// The decode request: the description's length cap, its temperature,
	// and how long to wait for it (the model may have to load first).
	MaxTokens      int     `gorm:"not null;default:1024" json:"max_tokens"`
	Temperature    float64 `gorm:"not null;default:0.2" json:"temperature"`
	TimeoutSeconds int     `gorm:"not null;default:300" json:"timeout_seconds"`
	IsDefault      bool    `gorm:"not null;default:false" json:"is_default"`
	// Hidden keeps it configured (and usable) but off the app's home screen.
	Hidden    bool      `gorm:"not null;default:false" json:"hidden"`
	Position  int       `gorm:"not null;default:0" json:"position"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func ListImageDecoders(db *gorm.DB) ([]ImageDecoder, error) {
	out := []ImageDecoder{}
	err := db.Order("position, id").Find(&out).Error
	return out, err
}

func GetImageDecoder(db *gorm.DB, id uint) (ImageDecoder, error) {
	var d ImageDecoder
	err := db.First(&d, id).Error
	return d, err
}

// CreateImageDecoder adds d at the end of the list. The first decoder
// becomes the default.
func CreateImageDecoder(db *gorm.DB, d *ImageDecoder) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&ImageDecoder{}).Count(&n).Error; err != nil {
			return err
		}
		var maxPos struct{ P int }
		_ = tx.Model(&ImageDecoder{}).Select("COALESCE(MAX(position), -1) AS p").Scan(&maxPos).Error
		d.Position = maxPos.P + 1
		d.IsDefault = n == 0
		return tx.Create(d).Error
	})
}

func UpdateImageDecoder(db *gorm.DB, id uint, updates map[string]any) error {
	return db.Model(&ImageDecoder{}).Where("id = ?", id).Updates(updates).Error
}

// SetDefaultImageDecoder makes id the one default.
func SetDefaultImageDecoder(db *gorm.DB, id uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&ImageDecoder{}).Where("id = ?", id).Update("is_default", true)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return tx.Model(&ImageDecoder{}).Where("id <> ?", id).Update("is_default", false).Error
	})
}

// DeleteImageDecoder removes id. Stations bound to it go back to the
// default; if it was the default, the first remaining decoder takes over.
func DeleteImageDecoder(db *gorm.DB, id uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var d ImageDecoder
		if err := tx.First(&d, id).Error; err != nil {
			return err
		}
		if err := tx.Model(&Station{}).Where("image_decoder_id = ?", id).Update("image_decoder_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Delete(&ImageDecoder{}, id).Error; err != nil {
			return err
		}
		if !d.IsDefault {
			return nil
		}
		var next ImageDecoder
		err := tx.Order("position, id").First(&next).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		return tx.Model(&next).Update("is_default", true).Error
	})
}

// ImageDecoderFor is the decoder st uses: its own, else the default. nil
// when there is none.
func ImageDecoderFor(db *gorm.DB, st Station) (*ImageDecoder, error) {
	var d ImageDecoder
	if st.ImageDecoderID != nil {
		err := db.First(&d, *st.ImageDecoderID).Error
		if err == nil {
			return &d, nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}
	err := db.Where("is_default = ?", true).First(&d).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

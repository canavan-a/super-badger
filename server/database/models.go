package database

import (
	"encoding/json"
	"strconv"
	"time"

	"gorm.io/gorm"
)

// StationStatus tracks whether a Station has a live opencode session behind it.
type StationStatus string

const (
	StatusIdle   StationStatus = "idle"
	StatusActive StationStatus = "active"
	StatusError  StationStatus = "error"
)

// Station groups one opencode agent + one provider/model already declared in
// opencode's own config (confirmed live that opencode does not reliably
// support dynamically-registered providers at prompt-time — see git history
// / migration 00003) + at most one live opencode session. Directory is the
// cwd opencode runs the session's agent in.
type Station struct {
	ID   uint   `gorm:"primaryKey" json:"id"`
	Name string `gorm:"uniqueIndex;not null" json:"name"`
	// Alias is an optional owner-settable tag metric sources can target
	// instead of ID/Name (see server/metrics/metrics.go's poll()).
	Alias *string `gorm:"uniqueIndex" json:"alias,omitempty"`
	// Color is a hex string from a fixed client-side preset list, carried
	// into push notifications as the accent color.
	Color string `gorm:"not null;default:'#4C8BF5'" json:"color"`
	// TopBarActions is a JSON-encoded array of the fixed header action keys
	// ("compact", "reset", "delete") the owner opted into showing on the top
	// bar - decoded/encoded in server/api (see stationOut). NULL/empty means
	// none, matching every other top-bar element's opt-in default.
	TopBarActions     *string       `json:"-"`
	ProviderID        string        `gorm:"not null" json:"provider_id"`
	ModelID           string        `gorm:"not null" json:"model_id"`
	Directory         string        `json:"directory"`
	Agent             string        `gorm:"not null" json:"agent"`
	OpencodeSessionID string        `json:"opencode_session_id"`
	Status            StationStatus `gorm:"not null;default:idle" json:"status"`
	// Hidden keeps a Station configured but off the app's home list, drawer
	// and swipe rotation; Position is its owner-chosen order in those. Both
	// are set together from the app's Settings → Stations tab (see
	// UpdateStationLayout).
	Hidden   bool `gorm:"not null;default:false" json:"hidden"`
	Position int  `gorm:"not null;default:0" json:"position"`
	// AutoMode has the server recover from a reply that outgrew the model's
	// context window on its own: compact, then send AutoContinuePrompt (or
	// station.DefaultContinuePrompt when that's empty) — see
	// station.Service.RunAutoMode.
	AutoMode           bool   `gorm:"not null;default:false" json:"auto_mode"`
	AutoContinuePrompt string `gorm:"not null;default:''" json:"auto_continue_prompt"`
	// ImageDecoderID binds the image decoder (see ImageDecoder) this station
	// uses when its own model can't take images; nil follows the default.
	ImageDecoderID *uint     `json:"image_decoder_id"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// MetricSource is one external "Super Galleon Station Standard API" endpoint
// the server polls on its own schedule (see server/metrics for the spec and
// the poller). Multiple sources can each cover a different subset of
// Stations (e.g. one per physical box).
type MetricSource struct {
	ID                  uint      `gorm:"primaryKey" json:"id"`
	Name                string    `gorm:"not null" json:"name"`
	URL                 string    `gorm:"not null" json:"url"`
	APIKey              *string   `json:"api_key,omitempty"`
	PollIntervalSeconds int       `gorm:"not null;default:30" json:"poll_interval_seconds"`
	Enabled             bool      `gorm:"not null;default:true" json:"enabled"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// StationDataPoint is the latest known value of one arbitrarily-named metric
// for a Station (e.g. "gpu_temp_c", "tokens_per_sec"), as reported by a
// MetricSource. One row per (station, key) — each poll upserts in place, so
// UpdatedAt is the point's recency.
type StationDataPoint struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	StationID uint      `gorm:"uniqueIndex:idx_station_data_points_station_key;not null" json:"station_id"`
	SourceID  *uint     `json:"source_id,omitempty"`
	Key       string    `gorm:"uniqueIndex:idx_station_data_points_station_key;not null" json:"key"`
	Value     float64   `gorm:"not null" json:"value"`
	RawJSON   string    `json:"raw_json,omitempty"`
	UpdatedAt time.Time `gorm:"not null" json:"updated_at"`
}

type ThresholdDirection string

const (
	ThresholdAbove ThresholdDirection = "above"
	ThresholdBelow ThresholdDirection = "below"
)

// DataPointSetting is a Station owner's preferences for one data point key:
// whether to surface it on the top bar, and an optional threshold that
// triggers a push notification when the value crosses it (LastNotifiedValue
// avoids re-notifying on every poll while a threshold stays tripped — see
// server/metrics.RunPoller).
type DataPointSetting struct {
	ID        uint   `gorm:"primaryKey" json:"id"`
	StationID uint   `gorm:"uniqueIndex:idx_data_point_settings_station_key;not null" json:"station_id"`
	Key       string `gorm:"uniqueIndex:idx_data_point_settings_station_key;not null" json:"key"`
	Label     string `gorm:"not null;default:''" json:"label"`
	// Decimal places to show when rendering Value — a display preference
	// only, doesn't affect stored precision.
	Decimals           int                `gorm:"not null;default:1" json:"decimals"`
	ShowOnTopBar       bool               `gorm:"not null;default:false" json:"show_on_top_bar"`
	ThresholdEnabled   bool               `gorm:"not null;default:false" json:"threshold_enabled"`
	ThresholdValue     float64            `gorm:"not null;default:0" json:"threshold_value"`
	ThresholdDirection ThresholdDirection `gorm:"not null;default:above" json:"threshold_direction"`
	LastNotifiedValue  *float64           `json:"-"`
	// Order controls top-bar/list display order (lower first); ties break by
	// Key. Owner-set via the app's drag-to-reorder config menu.
	Order int `gorm:"column:order_index;not null;default:0" json:"order"`
	// Hidden is a "temp delete": the point is excluded from
	// ListStationDataPoints results until a fresh value lands (a
	// StationDataPoint.UpdatedAt after HiddenSinceUpdatedAt), at which point
	// it's automatically un-hidden.
	Hidden               bool       `gorm:"not null;default:false" json:"-"`
	HiddenSinceUpdatedAt *time.Time `json:"-"`
}

// CreateStation appends s after every existing Station in display order.
func CreateStation(db *gorm.DB, s *Station) error {
	var maxPos int
	if err := db.Model(&Station{}).Select("COALESCE(MAX(position), 0)").Scan(&maxPos).Error; err != nil {
		return err
	}
	s.Position = maxPos + 1
	return db.Create(s).Error
}

// ListStations returns every Station, hidden ones included, in the owner's
// chosen order (id breaks ties, e.g. between rows that predate ordering).
func ListStations(db *gorm.DB) ([]Station, error) {
	var stations []Station
	err := db.Order("position, id").Find(&stations).Error
	return stations, err
}

// UpdateStationLayout sets the display order and hidden flag of every listed
// Station in one transaction: active IDs come first in the given order, then
// hidden IDs in theirs. Stations not listed keep their current values, so a
// client working from a slightly stale list can't drop a just-created one.
func UpdateStationLayout(db *gorm.DB, active, hidden []uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		pos := 0
		for _, group := range []struct {
			ids    []uint
			hidden bool
		}{{active, false}, {hidden, true}} {
			for _, id := range group.ids {
				pos++
				err := tx.Model(&Station{}).Where("id = ?", id).Updates(map[string]any{
					"position": pos,
					"hidden":   group.hidden,
				}).Error
				if err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func GetStation(db *gorm.DB, id uint) (Station, error) {
	var s Station
	err := db.First(&s, id).Error
	return s, err
}

// GetStationBySession finds the Station whose current opencode session is
// sessionID.
func GetStationBySession(db *gorm.DB, sessionID string) (Station, error) {
	var s Station
	err := db.Where("opencode_session_id = ?", sessionID).First(&s).Error
	return s, err
}

func UpdateStationSession(db *gorm.DB, id uint, sessionID string, status StationStatus) error {
	return db.Model(&Station{}).Where("id = ?", id).Updates(map[string]any{
		"opencode_session_id": sessionID,
		"status":              status,
	}).Error
}

func DeleteStation(db *gorm.DB, id uint) error {
	return db.Delete(&Station{}, id).Error
}

// UpdateStation applies a partial set of field updates (e.g. name, alias,
// color) to a Station, following the UpdateStationSession/UpdateMetricSource
// pattern below.
func UpdateStation(db *gorm.DB, id uint, updates map[string]any) error {
	return db.Model(&Station{}).Where("id = ?", id).Updates(updates).Error
}

func ListMetricSources(db *gorm.DB) ([]MetricSource, error) {
	var sources []MetricSource
	err := db.Order("name").Find(&sources).Error
	return sources, err
}

func CreateMetricSource(db *gorm.DB, s *MetricSource) error {
	return db.Create(s).Error
}

func UpdateMetricSource(db *gorm.DB, id uint, updates map[string]any) error {
	return db.Model(&MetricSource{}).Where("id = ?", id).Updates(updates).Error
}

// DeleteMetricSource also drops the source's commands — they're only
// reachable through the source, so they'd otherwise linger as dead buttons.
func DeleteMetricSource(db *gorm.DB, id uint) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("source_id = ?", id).Delete(&Command{}).Error; err != nil {
			return err
		}
		return tx.Delete(&MetricSource{}, id).Error
	})
}

// UpsertStationDataPoint writes the latest value for one (station, key) pair,
// replacing whatever was there — see StationDataPoint's uniqueIndex.
func UpsertStationDataPoint(db *gorm.DB, p *StationDataPoint) error {
	var existing StationDataPoint
	err := db.Where("station_id = ? AND key = ?", p.StationID, p.Key).First(&existing).Error
	if err == nil {
		p.ID = existing.ID
		return db.Save(p).Error
	}
	if err == gorm.ErrRecordNotFound {
		return db.Create(p).Error
	}
	return err
}

func ListStationDataPoints(db *gorm.DB, stationID uint) ([]StationDataPoint, error) {
	var points []StationDataPoint
	err := db.Where("station_id = ?", stationID).Order("key").Find(&points).Error
	return points, err
}

func GetDataPointSetting(db *gorm.DB, stationID uint, key string) (*DataPointSetting, error) {
	var s DataPointSetting
	err := db.Where("station_id = ? AND key = ?", stationID, key).First(&s).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func ListDataPointSettings(db *gorm.DB, stationID uint) ([]DataPointSetting, error) {
	var settings []DataPointSetting
	err := db.Where("station_id = ?", stationID).Find(&settings).Error
	return settings, err
}

// UpsertDataPointSetting creates a setting row on first write (e.g. the first
// time a client toggles "show on top bar" for a key that has no row yet).
func UpsertDataPointSetting(db *gorm.DB, s *DataPointSetting) error {
	var existing DataPointSetting
	err := db.Where("station_id = ? AND key = ?", s.StationID, s.Key).First(&existing).Error
	if err == nil {
		s.ID = existing.ID
		return db.Save(s).Error
	}
	if err == gorm.ErrRecordNotFound {
		return db.Create(s).Error
	}
	return err
}

// UpdateDataPointOrder bulk-sets order_index for a station's data points to
// match orderedKeys' position (0-based), creating a setting row for any key
// that doesn't have one yet — mirrors UpsertDataPointSetting's create-or-save
// behavior but for the reorder-only case so it doesn't clobber other fields.
func UpdateDataPointOrder(db *gorm.DB, stationID uint, orderedKeys []string) error {
	return db.Transaction(func(tx *gorm.DB) error {
		for i, key := range orderedKeys {
			var existing DataPointSetting
			err := tx.Where("station_id = ? AND key = ?", stationID, key).First(&existing).Error
			if err == gorm.ErrRecordNotFound {
				if err := tx.Create(&DataPointSetting{StationID: stationID, Key: key, Order: i}).Error; err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			if err := tx.Model(&existing).Update("order_index", i).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// HideDataPoint "temp deletes" a data point: it's excluded from
// ListStationDataPoints until a fresh value arrives after this moment.
func HideDataPoint(db *gorm.DB, stationID uint, key string) error {
	point, err := GetStationDataPoint(db, stationID, key)
	if err != nil {
		return err
	}
	var since time.Time
	if point != nil {
		since = point.UpdatedAt
	} else {
		since = time.Now()
	}
	var existing DataPointSetting
	err = db.Where("station_id = ? AND key = ?", stationID, key).First(&existing).Error
	if err == gorm.ErrRecordNotFound {
		return db.Create(&DataPointSetting{
			StationID:            stationID,
			Key:                  key,
			Hidden:               true,
			HiddenSinceUpdatedAt: &since,
		}).Error
	}
	if err != nil {
		return err
	}
	return db.Model(&existing).Updates(map[string]any{
		"hidden":                  true,
		"hidden_since_updated_at": since,
	}).Error
}

// UnhideDataPointIfHidden clears a "temp deleted" data point's Hidden flag —
// called from the ingestion path (server/metrics.applySnapshot) whenever a
// fresh value for (station, key) actually lands, which is exactly what
// "un-hide until new data arrives" means. A single conditional UPDATE
// (no-op if the point isn't hidden), not a read-then-write, and safe to call
// on every poll tick for every key.
func UnhideDataPointIfHidden(db *gorm.DB, stationID uint, key string) error {
	return db.Model(&DataPointSetting{}).
		Where("station_id = ? AND key = ? AND hidden = ?", stationID, key, true).
		Updates(map[string]any{"hidden": false, "hidden_since_updated_at": nil}).Error
}

// GetStationDataPoint fetches the current (station, key) reading, if any.
func GetStationDataPoint(db *gorm.DB, stationID uint, key string) (*StationDataPoint, error) {
	var p StationDataPoint
	err := db.Where("station_id = ? AND key = ?", stationID, key).First(&p).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// UpdateLastNotifiedValue records the value that most recently tripped (or
// cleared) a threshold, so RunPoller only notifies once per crossing.
func UpdateLastNotifiedValue(db *gorm.DB, settingID uint, value *float64) error {
	return db.Model(&DataPointSetting{}).Where("id = ?", settingID).Update("last_notified_value", value).Error
}

// StationDataPointHistory is one append-only reading of a data point at a
// point in time, backing graphs in the app (see server/api/history.go).
// RecordedAt is a Unix timestamp (seconds) rather than a time.Time column so
// bucket math in queryDataPointHistory is cheap integer division.
type StationDataPointHistory struct {
	ID         uint    `gorm:"primaryKey" json:"id"`
	StationID  uint    `gorm:"not null" json:"station_id"`
	Key        string  `gorm:"not null" json:"key"`
	Value      float64 `gorm:"not null" json:"value"`
	RecordedAt int64   `gorm:"not null" json:"recorded_at"`
}

// TableName overrides gorm's default pluralization ("station_data_point_histories")
// to match the migration's singular table name.
func (StationDataPointHistory) TableName() string { return "station_data_point_history" }

func InsertDataPointHistory(db *gorm.DB, h *StationDataPointHistory) error {
	return db.Create(h).Error
}

// HistoryBucket is one downsampled point: the average value of every reading
// in [bucketStart, bucketStart+bucketSeconds).
type HistoryBucket struct {
	Ts    int64   `json:"ts"`
	Value float64 `json:"value"`
}

// OldestDataPointHistory finds the earliest recorded_at for (station, key)
// at or after sinceUnix (or overall, if sinceUnix is nil) — used to size the
// bucket width to the data actually present rather than the nominal range
// (see stealth-operation's handleGetFieldHistory for the same approach).
func OldestDataPointHistory(db *gorm.DB, stationID uint, key string, sinceUnix *int64) (int64, bool, error) {
	q := db.Model(&StationDataPointHistory{}).Where("station_id = ? AND key = ?", stationID, key)
	if sinceUnix != nil {
		q = q.Where("recorded_at >= ?", *sinceUnix)
	}
	var oldest int64
	err := q.Order("recorded_at asc").Limit(1).Pluck("recorded_at", &oldest).Error
	if err != nil {
		return 0, false, err
	}
	return oldest, oldest != 0, nil
}

// QueryDataPointHistoryBuckets averages readings into fixed-width buckets —
// `recorded_at / bucketSeconds` groups every raw row into its bucket without
// SQLite needing a time_bucket()-style function. sinceUnix nil means no
// lower bound ("max" range).
func QueryDataPointHistoryBuckets(db *gorm.DB, stationID uint, key string, sinceUnix *int64, bucketSeconds int64) ([]HistoryBucket, error) {
	if bucketSeconds < 1 {
		bucketSeconds = 1
	}
	q := db.Model(&StationDataPointHistory{}).
		Select("(recorded_at / ?) * ? AS ts, avg(value) AS value", bucketSeconds, bucketSeconds).
		Where("station_id = ? AND key = ?", stationID, key)
	if sinceUnix != nil {
		q = q.Where("recorded_at >= ?", *sinceUnix)
	}
	var buckets []HistoryBucket
	err := q.Group("recorded_at / " + strconv.FormatInt(bucketSeconds, 10)).Order("ts asc").Scan(&buckets).Error
	return buckets, err
}

// PruneDataPointHistory deletes history rows older than cutoffUnix, keeping
// the table from growing unbounded — the SQLite substitute for
// TimescaleDB's drop_chunks() retention policy (see the migration's comment).
func PruneDataPointHistory(db *gorm.DB, cutoffUnix int64) error {
	return db.Where("recorded_at < ?", cutoffUnix).Delete(&StationDataPointHistory{}).Error
}

// Command is one action a MetricSource advertises on its commands endpoint
// (see docs/command-spec.md). Commands belong to the source — the badger
// API box as a whole — not to any one Station. One row per (source, path);
// the poller rewrites a source's rows wholesale each tick (see
// ReplaceSourceCommands), so commands an endpoint stops advertising
// disappear. Position keeps the endpoint's own ordering; Group, Active,
// Confirm and Options are the spec's display hints, with Options stored as
// the JSON array of {value,label,active} a picker command offers.
type Command struct {
	ID        uint      `gorm:"primaryKey" json:"id"`
	SourceID  uint      `gorm:"uniqueIndex:idx_commands_source_path;not null" json:"source_id"`
	Path      string    `gorm:"uniqueIndex:idx_commands_source_path;not null" json:"path"`
	Label     string    `gorm:"not null;default:''" json:"label"`
	URL       string    `gorm:"not null" json:"url"`
	Position  int       `gorm:"not null;default:0" json:"position"`
	Group     string    `gorm:"column:group_name;not null;default:''" json:"group"`
	Active    bool      `gorm:"not null;default:false" json:"active"`
	Confirm   string    `gorm:"not null;default:''" json:"confirm"`
	Options   *string   `json:"-"`
	UpdatedAt time.Time `gorm:"not null" json:"updated_at"`
}

// CommandOption is one choice of a picker command (see Command.Options).
type CommandOption struct {
	Value  string `json:"value"`
	Label  string `json:"label"`
	Active bool   `json:"active"`
}

// OptionList decodes Options; nil for a plain (non-picker) command.
func (c Command) OptionList() []CommandOption {
	if c.Options == nil {
		return nil
	}
	var opts []CommandOption
	if err := json.Unmarshal([]byte(*c.Options), &opts); err != nil {
		return nil
	}
	return opts
}

func ListCommands(db *gorm.DB) ([]Command, error) {
	var cmds []Command
	err := db.Order("source_id, position").Find(&cmds).Error
	return cmds, err
}

// ReplaceSourceCommands swaps a source's whole command list for cmds in one
// transaction, so a reader never sees a half-written list.
func ReplaceSourceCommands(db *gorm.DB, sourceID uint, cmds []Command) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("source_id = ?", sourceID).Delete(&Command{}).Error; err != nil {
			return err
		}
		if len(cmds) == 0 {
			return nil
		}
		return tx.Create(&cmds).Error
	})
}

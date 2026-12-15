package ui

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"superbadger-tui/internal/api"
)

// Unsent drafts survive closing the TUI: what's in a station's input box is
// kept in drafts.json beside the config, keyed by server and station, and put
// back when that station is opened again. It is written whenever the draft
// changes (not only on a clean quit), so closing the terminal window keeps it
// too.

var draftMu sync.Mutex

// draftsOn lets tests keep one test's draft out of the next one's box.
var draftsOn = true

func draftsPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "superbadger", "drafts.json"), nil
}

func draftKey(c *api.Client, station uint) string {
	return fmt.Sprintf("%s#%d", c.BaseURL, station)
}

// draft is one station's saved input box: the text, and the pasted text
// behind any paste chips in it (see pastes.go).
type draft struct {
	Text   string            `json:"text"`
	Pastes map[string]string `json:"pastes,omitempty"`
}

func readDrafts() map[string]draft {
	drafts := map[string]draft{}
	p, err := draftsPath()
	if err != nil {
		return drafts
	}
	if b, err := os.ReadFile(p); err == nil {
		_ = json.Unmarshal(b, &drafts) // unreadable: start over, it's only drafts
	}
	return drafts
}

func loadDraft(key string) draft {
	if !draftsOn {
		return draft{}
	}
	draftMu.Lock()
	defer draftMu.Unlock()
	return readDrafts()[key]
}

// saveDraft stores (or, when empty, forgets) one draft. The file is replaced
// atomically and kept private: drafts can hold anything that was typed.
func saveDraft(key string, d draft) error {
	if !draftsOn {
		return nil
	}
	draftMu.Lock()
	defer draftMu.Unlock()
	drafts := readDrafts()
	if d.Text == "" {
		if _, ok := drafts[key]; !ok {
			return nil
		}
		delete(drafts, key)
	} else {
		drafts[key] = d
	}
	p, err := draftsPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(drafts, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// restoreDraft puts the station's saved draft back in the input box.
func (m *chatModel) restoreDraft() {
	if d := loadDraft(draftKey(m.client, m.station.ID)); d.Text != "" {
		m.ta.SetValue(d.Text) // cursor at the end, ready to carry on typing
		m.pastes = d.Pastes
	}
	m.savedDraft = m.ta.Value()
}

// saveDraftIfChanged writes the draft when it differs from what's stored. (A
// chip only ever changes along with the text, so comparing text is enough.)
func (m *chatModel) saveDraftIfChanged() {
	v := m.ta.Value()
	if v == m.savedDraft {
		return
	}
	m.prunePastes()
	if saveDraft(draftKey(m.client, m.station.ID), draft{Text: v, Pastes: m.pastes}) == nil {
		m.savedDraft = v
	}
}

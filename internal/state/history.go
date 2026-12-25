package state

import "time"

// Why Claude Code or Desktop went to another account.
const (
	WhyLimit = "limit" // auto-switch: a limit was nearly or quite used up
	WhyAsked = "asked" // the user switched
	WhyLogin = "login" // the user logged in to it in Claude Code
)

// Switched is a switch that happened.
type Switched struct {
	At      time.Time  `json:"at"`
	From    AccountKey `json:"from"`
	To      AccountKey `json:"to"`
	Desktop bool       `json:"desktop,omitempty"` // of Claude Desktop, else of Claude Code
	Why     string     `json:"why"`
	Limit   string     `json:"limit,omitempty"` // WhyLimit: which one, "5-hour", "weekly" or a model's name; "" when that isn't known
	Pct     float64    `json:"pct,omitempty"`   // and how much of it was used
}

// historyLen is how many switches history.json keeps.
const historyLen = 20

// History are the last switches, the newest first.
func (s *Store) History() (h []Switched, err error) { err = s.load("history.json", &h); return }

// AddHistory puts x in front of History. A file that can't be read starts again. The caller holds the store lock.
func (s *Store) AddHistory(x Switched) error {
	h, err := s.History()
	if err != nil {
		h = nil
	}
	h = append([]Switched{x}, h...)
	return s.save("history.json", h[:min(len(h), historyLen)])
}

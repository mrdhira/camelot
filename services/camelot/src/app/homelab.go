package app

import (
	"sort"
	"time"

	"github.com/mrdhira/camelot/services/camelot/internal/alertmodel"
)

// HomelabProps is the homelab board: the ledger's numbers and the alerts of one view.
type HomelabProps struct {
	Summary *alertmodel.Summary
	Alerts  []*alertmodel.Alert
	// Status is the view: empty for the active alerts, else one status.
	Status string
	Now    time.Time
}

// UpdatesProps is the container updates page.
type UpdatesProps struct {
	Updates []*alertmodel.Update
	Now     time.Time
}

// HomelabHref is the homelab board showing status; empty shows the active alerts.
func HomelabHref(status alertmodel.Status) string {
	if status == "" {
		return "/homelab"
	}
	return "/homelab?status=" + string(status)
}

// SeverityTone is how urgent a severity is: critical and warning are wrong, info is nobody's turn.
func SeverityTone(severity string) Tone {
	switch severity {
	case alertmodel.SeverityCritical, alertmodel.SeverityWarning:
		return ToneDanger
	}
	return ToneNeutral
}

// AlertTone is whose turn an alert status is: open needs you, acked is being handled.
func AlertTone(s alertmodel.Status) Tone {
	switch s {
	case alertmodel.StatusOpen:
		return ToneYou
	case alertmodel.StatusAcked:
		return ToneActive
	case alertmodel.StatusResolved:
		return ToneDone
	}
	return ToneNeutral
}

// UpdateTone is a container update's status: pending needs you, failed is wrong, applied is done.
func UpdateTone(status string) Tone {
	switch status {
	case "pending":
		return ToneYou
	case "failed":
		return ToneDanger
	case "applied", "resolved":
		return ToneDone
	}
	return ToneNeutral
}

// alertStatusLabel is a status in words.
func alertStatusLabel(s alertmodel.Status) string {
	switch s {
	case alertmodel.StatusOpen:
		return "Open"
	case alertmodel.StatusAcked:
		return "Acked"
	case alertmodel.StatusResolved:
		return "Resolved"
	case alertmodel.StatusAgedOut:
		return "Aged out"
	}
	return string(s)
}

// homelabView is the board's view in words.
func homelabView(status string) string {
	if status == "" {
		return "Active alerts"
	}
	return alertStatusLabel(alertmodel.Status(status)) + " alerts"
}

// sourceBars are the active alerts per source, most first.
func sourceBars(s *alertmodel.Summary) []Bar {
	bars := make([]Bar, 0, len(s.BySource))
	for source, n := range s.BySource {
		bars = append(bars, Bar{Label: source, Value: n})
	}
	sort.Slice(bars, func(i, j int) bool {
		if bars[i].Value != bars[j].Value {
			return bars[i].Value > bars[j].Value
		}
		return bars[i].Label < bars[j].Label
	})
	return bars
}

// versionChange is "running → latest", or the running version when they match.
func versionChange(u *alertmodel.Update) string {
	switch {
	case u.RunningVersion == "" && u.LatestVersion == "":
		return "unknown"
	case u.RunningVersion == u.LatestVersion:
		return u.RunningVersion
	}
	return orUnknown(u.RunningVersion) + " → " + orUnknown(u.LatestVersion)
}

// orUnknown is v, or "unknown" when empty.
func orUnknown(v string) string {
	if v == "" {
		return "unknown"
	}
	return v
}

// whenPtr renders an optional time; "—" when absent.
func whenPtr(t *time.Time) string {
	if t == nil {
		return "—"
	}
	return When(*t)
}

package app

import (
	"slices"
	"strings"

	"github.com/DogukanK/baton/internal/l10n"
	"github.com/DogukanK/baton/internal/state"
)

// Localized are tabs in the user's language. What the user named themselves stays.
func Localized(tabs []SettingsTab) []SettingsTab {
	tabs = slices.Clone(tabs)
	for i, t := range tabs {
		t.Key, t.Title, t.Rows = t.Title, l10n.Text(t.Title), slices.Clone(t.Rows)
		for j, r := range t.Rows {
			if r.Kind != RowMenu { // else it is an account's name
				r.Label = l10n.Text(r.Label)
			}
			r.Help, r.Type, r.Button, r.Confirm = l10n.Text(r.Help), l10n.Text(r.Type), l10n.Text(r.Button), l10n.Text(r.Confirm)
			r.Choices, r.Items = slices.Clone(r.Choices), slices.Clone(r.Items)
			for n, c := range r.Choices {
				r.Choices[n] = state.Choice{Value: c.Value, Label: l10n.Text(c.Label)}
			}
			for n, it := range r.Items {
				it.Label, it.Ask, it.Help, it.Button = l10n.Text(it.Label), l10n.Text(it.Ask), l10n.Text(it.Help), l10n.Text(it.Button)
				r.Items[n] = it
			}
			t.Rows[j] = r
		}
		tabs[i] = t
	}
	return tabs
}

// LocalTitle is the title next to the icon in the menu bar in the user's language. A name alone stays.
func LocalTitle(title string) string {
	if !strings.Contains(title, "%") {
		return title
	}
	return l10n.Text(title)
}

// LocalChat is ChatLabel in the user's language, except for the chat's name.
func LocalChat(label string) string {
	const sep = " · "
	i := strings.LastIndex(label, sep)
	if i < 0 {
		return label
	}
	return label[:i] + sep + l10n.Text(label[i+len(sep):])
}

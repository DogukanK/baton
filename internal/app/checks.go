package app

import (
	"context"
	"fmt"

	"github.com/DogukanK/baton/internal/doctor"
)

// RunChecks is `baton doctor` for the Settings window: SettingsTabs has the outcome from then on. started is called once
// the window can say that it is running. A second one meanwhile does nothing.
func (a *App) RunChecks(ctx context.Context, started func()) {
	a.mu.Lock()
	if a.checking {
		a.mu.Unlock()
		return
	}
	a.checking = true
	a.mu.Unlock()
	started()
	a.AskLogin(ctx)
	checks := doctor.Run(a.DoctorEnv())
	a.mu.Lock()
	defer a.mu.Unlock()
	a.checks, a.checked, a.checking = checks, a.clock(), false
}

// checkRows are the doctor's line in the Settings window, and one for each check that didn't pass.
func (a *App) checkRows() []SettingsRow {
	a.mu.Lock()
	defer a.mu.Unlock()
	row := SettingsRow{Name: ActDoctor, Label: "Doctor", Help: "Checks whether everything baton needs is in order.", Kind: RowButton, Button: "Run Doctor", Off: a.checking}
	rows := []SettingsRow{row}
	for _, c := range a.checks {
		if c.OK {
			continue
		}
		mark := "✗ "
		if c.Warn {
			mark = "! "
		}
		rows = append(rows, SettingsRow{Name: "check " + c.Name, Label: mark + c.Name, Help: c.Detail, Kind: RowText})
	}
	switch n := len(rows) - 1; {
	case a.checking:
		rows[0].Help = "Checking…"
	case a.checks == nil:
	case n == 0:
		rows[0].Help = fmt.Sprintf("All %d checks passed at %s.", len(a.checks), clockLabel(a.checked, a.clock()))
	default:
		rows[0].Help = fmt.Sprintf("%d of %d checks passed at %s. The others are below.", len(a.checks)-n, len(a.checks), clockLabel(a.checked, a.clock()))
	}
	return rows
}

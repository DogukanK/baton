// Package packaging embeds the files baton installs on the system.
package packaging

import _ "embed"

// PlistTemplate is the LaunchAgent that starts `baton daemon` at login. Fields: Label, Exe, Log.
// KeepAlive restarts only a crash: "Quit baton" and "already running" exit 0 and stay down.
//
//go:embed dev.baton.plist.tmpl
var PlistTemplate string

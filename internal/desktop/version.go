package desktop

import (
	"os/exec"
	"strconv"
	"strings"
)

// TestedMajor is the newest Claude Desktop major version baton was tested with. Desktop's second number moves with
// almost every release, so only a new major holds automatic Desktop switching back; the doctor's file checks catch
// smaller layout changes before every switch.
const TestedMajor = 18

// Version reads CFBundleShortVersionString from Desktop's Info.plist (XML or binary).
func Version(plist string) (string, error) {
	out, err := exec.Command("/usr/bin/plutil", "-extract", "CFBundleShortVersionString", "raw", "-o", "-", plist).Output()
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// Untested reports whether v's major version is newer than TestedMajor. A version baton can't parse counts as
// untested: its format changed.
func Untested(v string) bool {
	major, err := strconv.Atoi(strings.SplitN(v, ".", 2)[0])
	return err != nil || major > TestedMajor
}

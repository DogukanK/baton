package desktop

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"

	"github.com/DogukanK/baton/internal/paths"
)

// SignIn is how far Claude Desktop has come with signing in since it was started; zero while it doesn't say.
type SignIn struct {
	Account string // it is signed in to this account
	Page    bool   // it stands at its login page instead
}

// signInLine matches the lines of Desktop's log that say so, and the one it starts with. They begin with the time and
// the level: a chat's title in the log can't pass for one.
var signInLine = regexp.MustCompile(`^[\d-]+ [\d:.]+ \[\w+\] (?:(Starting app \{)|` +
	`\[LocalSessionManager\] Initialization succeeded\b.*\baccountId=([\w-]+)|` +
	`\[signin\] window \d+ (?:(at the (?:packaged )?login page)|left the sign in pages))`)

// LogEnd is where Desktop's log ends now, for SignInSince.
func LogEnd() int64 {
	fi, err := os.Stat(paths.DesktopLog())
	if err != nil {
		return 0
	}
	return fi.Size()
}

// SignInSince reads what Desktop has logged about its sign-in since its log ended at from. The log starts anew at 10 MB;
// what came just before that is lost then.
func SignInSince(from int64) (SignIn, error) {
	f, err := os.Open(paths.DesktopLog())
	if errors.Is(err, fs.ErrNotExist) {
		return SignIn{}, nil
	}
	if err != nil {
		return SignIn{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return SignIn{}, err
	}
	if fi.Size() < from {
		from = 0
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return SignIn{}, err
	}
	account, page := "", false
	for r := bufio.NewReader(f); err != io.EOF; {
		var line string
		if line, err = r.ReadString('\n'); err != nil && err != io.EOF {
			return SignIn{}, err
		}
		switch m := signInLine.FindStringSubmatch(line); {
		case m == nil:
		case m[1] != "": // whatever came before it is over
			account, page = "", false
		case m[2] != "":
			account, page = m[2], false
		default: // at the login page, or off it: a new sign-in to the same account isn't announced again
			page = m[3] != ""
		}
	}
	if page {
		return SignIn{Page: true}, nil
	}
	return SignIn{Account: account}, nil
}

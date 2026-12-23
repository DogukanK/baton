// Package keychain wraps the macOS login Keychain via /usr/bin/security.
package keychain

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

var ErrNotFound = errors.New("keychain item not found")

type Keychain interface {
	Get(service, account string) ([]byte, error)    // ErrNotFound if absent
	Set(service, account string, data []byte) error // add or update in place
	Delete(service, account string) error
}

type system struct{}

func System() Keychain { return system{} }

// security is the tool, and limit how long one call may take: long enough to answer a Keychain prompt, but a prompt
// nobody sees must not hold baton up for good. Vars for tests.
var (
	security = "/usr/bin/security"
	limit    = 5 * time.Minute
)

var errTimeout = errors.New("no answer in time; a Keychain prompt may be waiting")

// execSecurity runs security, returning stdout; stderr is kept apart for classification only.
func execSecurity(stdin string, args ...string) (stdout, stderr []byte, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, security, args...)
	cmd.WaitDelay = time.Second
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	if err = cmd.Run(); err != nil && ctx.Err() != nil {
		err = errTimeout
	}
	return so.Bytes(), se.Bytes(), err
}

// fail classifies a failed call. Output is deliberately never included in the error: it can echo item data.
func fail(op string, err error, stderr []byte) error {
	var ee *exec.ExitError
	if (errors.As(err, &ee) && ee.ExitCode() == 44) || strings.Contains(string(stderr), "could not be found") {
		return ErrNotFound
	}
	if err == nil {
		err = errors.New("command reported an error")
	}
	return errors.New("security " + op + ": " + err.Error())
}

// Get uses -g, not -w: -w prints values with non-printable bytes as bare hex, indistinguishable from a hex value.
func (system) Get(service, account string) ([]byte, error) {
	_, se, err := execSecurity("", "find-generic-password", "-s", service, "-a", account, "-g")
	if err != nil {
		return nil, fail("find", err, se)
	}
	return parsePassword(se)
}

// parsePassword reads the `password: ` line of -g output: `0x<HEX>  "<escaped>"`, `"<raw>"`, or empty.
func parsePassword(out []byte) ([]byte, error) {
	for _, line := range strings.Split(string(out), "\n") {
		rest, ok := strings.CutPrefix(line, "password: ")
		if !ok {
			continue
		}
		switch {
		case rest == "":
			return []byte{}, nil
		case strings.HasPrefix(rest, "0x"):
			h, _, _ := strings.Cut(rest[2:], " ")
			if b, err := hex.DecodeString(h); err == nil {
				return b, nil
			}
		case len(rest) >= 2 && rest[0] == '"' && rest[len(rest)-1] == '"':
			return []byte(rest[1 : len(rest)-1]), nil
		}
		return nil, errors.New("security find: unreadable password field")
	}
	return nil, errors.New("security find: no password field")
}

// useStdin: `security -i` reads lines into a 4096-byte buffer; a longer line is split and its head still runs, truncating the item.
var useStdin = func(line string) bool { return len(line) <= 4095 }

// write adds or updates the item. Long values go in argv: items written by /usr/bin/security are readable by any
// same-user process through that same binary without a prompt, so a few ms of hex in argv adds no exposure; silent truncation is worse.
func write(service, account string, data []byte) error {
	hx := hex.EncodeToString(data)
	line := fmt.Sprintf("add-generic-password -U -s \"%s\" -a \"%s\" -X %s\n", service, account, hx)
	if !useStdin(line) {
		_, se, err := execSecurity("", "add-generic-password", "-U", "-s", service, "-a", account, "-X", hx)
		if err != nil {
			return fail("add", err, se)
		}
		return nil
	}
	out, se, err := execSecurity(line, "-i")
	// -i can exit 0 after a failed command, so any output at all means failure.
	if err != nil || len(bytes.TrimSpace(out)) > 0 || len(bytes.TrimSpace(se)) > 0 {
		return fail("add", err, se)
	}
	return nil
}

// Set writes, reads back and compares. On any failure it puts the previous value back (or removes a new item).
func (s system) Set(service, account string, data []byte) error {
	if strings.ContainsAny(service+account, "\"\n\r\\") {
		return errors.New("keychain: service/account contain unsupported characters")
	}
	prev, err := s.Get(service, account)
	hadPrev := err == nil
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	werr := write(service, account, data)
	if werr == nil {
		if got, gerr := s.Get(service, account); gerr == nil && bytes.Equal(got, data) {
			return nil
		}
		werr = errors.New("keychain: write verification failed")
	}
	var rerr error
	if hadPrev {
		rerr = write(service, account, prev)
	} else if derr := s.Delete(service, account); derr != nil && !errors.Is(derr, ErrNotFound) {
		rerr = derr
	}
	if rerr != nil {
		return errors.Join(werr, fmt.Errorf("keychain: restoring previous value failed: %w", rerr))
	}
	return werr
}

func (system) Delete(service, account string) error {
	_, se, err := execSecurity("", "delete-generic-password", "-s", service, "-a", account)
	if err != nil {
		return fail("delete", err, se)
	}
	return nil
}

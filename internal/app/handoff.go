package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/DogukanK/baton/internal/chats"
	"github.com/DogukanK/baton/internal/desktop"
	"github.com/DogukanK/baton/internal/fsx"
	"github.com/DogukanK/baton/internal/paths"
	"github.com/DogukanK/baton/internal/state"
)

const (
	handoffListSize = 15
	handoffBudget   = 150_000
	chatCacheTTL    = 2 * time.Minute
	chatListTimeout = 10 * time.Second
)

const notifyDedup = 10 * time.Minute

// notify shows text unless the same text was shown in the last 10 minutes, so a poll loop can't repeat itself.
func (a *App) notify(text string) {
	if a.Notify == nil {
		return
	}
	now := time.Now()
	a.mu.Lock()
	if at, ok := a.notified[text]; ok && now.Sub(at) < notifyDedup {
		a.mu.Unlock()
		return
	}
	if a.notified == nil {
		a.notified = map[string]time.Time{}
	}
	maps.DeleteFunc(a.notified, func(_ string, at time.Time) bool { return now.Sub(at) >= notifyDedup })
	a.notified[text] = now
	a.mu.Unlock()
	a.Notify(text)
}

// news is notify for what the user doesn't have to do anything about. They can have baton keep that to itself.
func (a *App) news(text string) {
	if set, _ := a.Store.Settings(); set.Notifications != state.NotifyImportant {
		a.notify(text)
	}
}

// tell shows text every time: for the result of something the user just did, which must not be swallowed by
// notify's dedup when they do it twice.
func (a *App) tell(text string) {
	if a.Notify != nil {
		a.Notify(text)
	}
}

// HandoffOffer reports the account whose chats were last offered for handoff.
func (a *App) HandoffOffer() (state.AccountKey, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.offer == nil {
		return state.AccountKey{}, false
	}
	return *a.offer, true
}

var errHandoffOff = errors.New("Chat handoff is off. Turn it on in baton's Settings menu.")

// chatsFor builds a read-only claude.ai client from the cookies of the account's saved (or live) Desktop login.
// It is the only way to claude.ai, so with chat handoff off no request is made.
func (a *App) chatsFor(from state.AccountKey) (*chats.Client, error) {
	if !a.chatHandoffOn() {
		return nil, errHandoffOff
	}
	st, err := a.Store.State()
	if err != nil {
		return nil, err
	}
	var dir string
	if st.ActiveDesktop != nil && *st.ActiveDesktop == from {
		dir = paths.DesktopDir()
	} else if dir, err = desktop.SnapshotDir(from.AccountUUID); err != nil {
		return nil, err
	}
	cookies, err := desktop.ReadCookies(dir, a.KC)
	if err != nil {
		return nil, err
	}
	if a.chatClient != nil {
		return a.chatClient(cookies), nil
	}
	return chats.NewClient(cookies), nil
}

// RecentChats lists the account's latest chats. Results and errors are cached for 2 minutes, so a denied
// Keychain prompt or a claude.ai failure is not retried on every call.
func (a *App) RecentChats(ctx context.Context, from state.AccountKey) ([]chats.Conversation, error) {
	if e, ok := a.cachedChats(from); ok && time.Since(e.at) < chatCacheTTL {
		return e.convs, e.err
	}
	convs, err := a.fetchChats(ctx, from)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, err // the caller gave up: not claude.ai's answer, so don't cache it
	}
	a.mu.Lock()
	if a.chatCache == nil {
		a.chatCache = map[state.AccountKey]chatCacheEntry{}
	}
	a.chatCache[from] = chatCacheEntry{time.Now(), append([]chats.Conversation(nil), convs...), err}
	a.mu.Unlock()
	return convs, err
}

// cachedChats returns a copy of from's cache entry.
func (a *App) cachedChats(from state.AccountKey) (chatCacheEntry, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, ok := a.chatCache[from]
	e.convs = append([]chats.Conversation(nil), e.convs...)
	return e, ok
}

func (a *App) fetchChats(ctx context.Context, from state.AccountKey) ([]chats.Conversation, error) {
	c, err := a.chatsFor(from)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, chatListTimeout) // from here: a Keychain prompt may have taken a while
	defer cancel()
	return c.Recent(ctx, handoffListSize)
}

// Handoff renders one chat of a previous account to ~/.baton/handoff/<uuid>.md and the clipboard. Read-only towards claude.ai.
func (a *App) Handoff(ctx context.Context, from state.AccountKey, uuid string) error {
	if uuid == "" || uuid == "." || uuid == ".." || strings.ContainsAny(uuid, `/\`) {
		return fmt.Errorf("invalid chat uuid %q", uuid)
	}
	c, err := a.chatsFor(from)
	if err != nil {
		return err
	}
	conv, err := c.Get(ctx, uuid)
	if err != nil {
		return err
	}
	title, _ := conv["name"].(string)
	if title == "" {
		title = "Untitled chat"
	}
	text := chats.Render(conv, title, handoffBudget)
	dir := filepath.Join(paths.Home(), "handoff")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := fsx.WriteFileAtomic(filepath.Join(dir, uuid+".md"), []byte(text), 0o600); err != nil {
		return err
	}
	copy := a.copyToClip
	if copy == nil {
		copy = pbcopy
	}
	if err := copy(text); err != nil {
		return fmt.Errorf("clipboard: %w", err)
	}
	if a.Desktop != nil {
		// best effort: the text is already on the clipboard, so a failed activate must not fail the handoff
		_ = a.Desktop.Activate()
	}
	a.tell(fmt.Sprintf("“%s” is on your clipboard. Paste it into a new chat.", title))
	return nil
}

func pbcopy(text string) error { return pbcopyCmd(text).Run() }

// pbcopyCmd names a UTF-8 locale: pbcopy reads its input in the locale's encoding, and launchd gives baton none.
func pbcopyCmd(text string) *exec.Cmd {
	cmd := exec.Command("/usr/bin/pbcopy")
	cmd.Env = append(os.Environ(), "LC_ALL=en_US.UTF-8")
	cmd.Stdin = strings.NewReader(text)
	return cmd
}

const handoffKeep = 30 * 24 * time.Hour

// pruneHandoffs removes the transcripts Handoff wrote more than 30 days before now.
func pruneHandoffs(now time.Time) error {
	dir := filepath.Join(paths.Home(), "handoff")
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && fi.Mode().IsRegular() && now.Sub(fi.ModTime()) > handoffKeep {
			errs = append(errs, os.Remove(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// chatHandoffOn reports the chat handoff setting; unreadable settings count as off.
func (a *App) chatHandoffOn() bool {
	set, err := a.Store.Settings()
	return err == nil && set.ChatHandoff
}

// OfferHandoff tells the user a previous account's chats can be continued and marks the menu section, when chat
// handoff is on.
func (a *App) OfferHandoff(from state.AccountKey) {
	if !a.chatHandoffOn() {
		return
	}
	a.mu.Lock()
	a.offer, a.wantChats = &from, true
	a.mu.Unlock()
	a.news(fmt.Sprintf("Continue a chat from %s? Pick it from the baton menu.", a.displayName(from)))
}

// displayName is what baton calls the account (names), or its uuid when it isn't saved.
func (a *App) displayName(k state.AccountKey) string {
	if accts, err := a.Store.Accounts(); err == nil {
		if name := names(accts)[k]; name != "" {
			return name
		}
	}
	return k.AccountUUID
}

package app

import (
	"context"
	"testing"
	"time"
)

// Claude Code on a Console API key holds no subscription login, so inactive accounts keep being refreshed.
func TestRefreshWorksWhileClaudeCodeUsesAnAPIKey(t *testing.T) {
	e := newSwitchEnv(t)
	api := &fakeAPI{refresh: 200}
	api.serve(t, e)
	e.kc.Set("baton", acctB+":"+orgB+":code", []byte(credsJSON("B", time.Now().Add(-time.Minute))))
	e.kc.Delete("Claude Code-credentials", "tester")
	e.kc.Set("Claude Code", "tester", []byte("sk-ant-api03-xyz"))
	if tok, err := e.a.freshToken(context.Background(), keyB, true); err != nil || tok != "at-B2" {
		t.Fatalf("token %q, err %v", tok, err)
	}
}

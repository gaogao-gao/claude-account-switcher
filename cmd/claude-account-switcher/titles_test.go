package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeSessions is a remote session API that knows the sessions in titles.
// The path /v1/code/sessions/ answers 404 when oldPathOnly is set.
type fakeSessions struct {
	mu          sync.Mutex
	titles      map[string]string
	oldPathOnly bool
	gets        int
	patches     []string
	headers     http.Header
}

func (f *fakeSessions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.headers = r.Header.Clone()
	path := r.URL.Path
	if f.oldPathOnly && strings.HasPrefix(path, "/v1/code/") {
		http.NotFound(w, r)
		return
	}
	id := path[strings.LastIndex(path, "/")+1:]
	title, ok := f.titles[id]
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch r.Method {
	case http.MethodGet:
		f.gets++
		json.NewEncoder(w).Encode(map[string]string{"id": id, "title": title})
	case http.MethodPatch:
		var body struct{ Title string }
		json.NewDecoder(r.Body).Decode(&body)
		f.titles[id] = body.Title
		f.patches = append(f.patches, id+"="+body.Title)
		w.Write([]byte(`{}`))
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func titlesSetup(t *testing.T, api *fakeSessions) (*switcher, string) {
	t.Helper()
	f := fakeApp(t)
	s := f.newSwitcher(t)
	s.st.Accounts = []*Account{{UUID: "acct-a", Org: "org-a"}}
	s.st.NoRemoteTitles = false // off by default in this fork
	cfg := `{"lastKnownAccountUuid":"acct-a","oauth:tokenCacheV2":"sealed"}`
	if err := os.WriteFile(f.d.configPath(), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.d.sessionsDir(), "acct-a", "org-a")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api)
	t.Cleanup(srv.Close)
	oldAPI, oldToken := sessionsAPI, readSessions
	t.Cleanup(func() { sessionsAPI, readSessions = oldAPI, oldToken })
	sessionsAPI = srv.URL
	readSessions = func(cache, account string) (string, string, error) {
		if cache != "sealed" || account != "acct-a" {
			t.Errorf("token asked for cache %q account %q", cache, account)
		}
		return "tok", "", nil
	}
	return s, dir
}

func writeChat(t *testing.T, dir, id, entry string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "local_"+id+".json"), []byte(entry), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestKeepRemoteTitlesRenamesFreshSessions(t *testing.T) {
	api := &fakeSessions{titles: map[string]string{
		"session_old": "Old",
		"session_new": "Chat on desktop-k9g9s8r",
		"session_ok":  "Fine already",
	}}
	s, dir := titlesSetup(t, api)
	// The newest bridge session is the one in use; the old one is left.
	writeChat(t, dir, "1", `{"title":"Steward","bridgeSessionIds":["session_old","session_new"]}`)
	writeChat(t, dir, "2", `{"title":"Fine already","bridgeSessionIds":["session_ok"]}`)
	writeChat(t, dir, "3", `{"title":"No remote"}`)
	writeChat(t, dir, "4", `{"title":"","bridgeSessionIds":["session_x"]}`)
	writeChat(t, dir, "5", `{"title":"Archived","isArchived":true,"bridgeSessionIds":["session_y"]}`)

	s.keepRemoteTitles(context.Background(), false)

	if got := api.titles["session_new"]; got != "Steward" {
		t.Fatalf("session_new title = %q, want Steward", got)
	}
	if got := api.titles["session_old"]; got != "Old" {
		t.Fatalf("an old bridge session was renamed to %q", got)
	}
	if len(api.patches) != 1 {
		t.Fatalf("patches = %v, want only session_new", api.patches)
	}
	h := api.headers
	if h.Get("Authorization") != "Bearer tok" || h.Get("x-organization-uuid") != "org-a" ||
		!strings.Contains(h.Get("anthropic-beta"), "oauth-2025-04-20") {
		t.Fatalf("headers = %v", h)
	}

	// Within titlesEvery nothing is asked again; forced, nothing known is
	// asked again either.
	gets := api.gets
	s.keepRemoteTitles(context.Background(), false)
	s.keepRemoteTitles(context.Background(), true)
	if api.gets != gets {
		t.Fatalf("asked again about sessions already named: %d gets, then %d", gets, api.gets)
	}

	// A new session for the same chat, as after a switch, is named too.
	api.titles["session_newer"] = "Resume interrupted session"
	writeChat(t, dir, "1", `{"title":"Steward","bridgeSessionIds":["session_old","session_new","session_newer"]}`)
	s.titlesSoon()
	s.keepRemoteTitles(context.Background(), false)
	if got := api.titles["session_newer"]; got != "Steward" {
		t.Fatalf("session_newer title = %q, want Steward", got)
	}
}

func TestKeepRemoteTitlesOlderPath(t *testing.T) {
	api := &fakeSessions{oldPathOnly: true, titles: map[string]string{"session_a": "Chat on pc"}}
	s, dir := titlesSetup(t, api)
	writeChat(t, dir, "1", `{"title":"Mine","bridgeSessionIds":["session_a"]}`)
	s.keepRemoteTitles(context.Background(), true)
	if got := api.titles["session_a"]; got != "Mine" {
		t.Fatalf("title = %q, want Mine", got)
	}
}

func TestKeepRemoteTitlesLeavesUnknownAndOldChats(t *testing.T) {
	api := &fakeSessions{titles: map[string]string{"session_old": "Chat on pc"}}
	s, dir := titlesSetup(t, api)
	writeChat(t, dir, "1", `{"title":"Gone","bridgeSessionIds":["session_gone"]}`)
	writeChat(t, dir, "2", `{"title":"Untouched","bridgeSessionIds":["session_old"]}`)
	long := time.Now().Add(-recentChats - time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "local_2.json"), long, long); err != nil {
		t.Fatal(err)
	}
	s.keepRemoteTitles(context.Background(), true)
	s.keepRemoteTitles(context.Background(), true)
	if api.gets != 0 || len(api.patches) != 0 {
		t.Fatalf("gets %d, patches %v; want none", api.gets, api.patches)
	}
	if got := api.titles["session_old"]; got != "Chat on pc" {
		t.Fatalf("a chat untouched for weeks was renamed to %q", got)
	}
}

func TestKeepRemoteTitlesSignedOut(t *testing.T) {
	api := &fakeSessions{titles: map[string]string{"session_a": "x"}}
	s, dir := titlesSetup(t, api)
	writeChat(t, dir, "1", `{"title":"Mine","bridgeSessionIds":["session_a"]}`)
	os.WriteFile(filepath.Join(s.app().dir, "config.json"), []byte(`{}`), 0o600)
	s.keepRemoteTitles(context.Background(), true)
	if api.gets != 0 {
		t.Fatalf("asked the server while signed out")
	}
}

func TestPickScopedSessionsToken(t *testing.T) {
	now := time.Now()
	exp := now.Add(time.Hour).UnixMilli()
	plain, _ := json.Marshal(map[string]any{
		"acct:a|desk:org:aud:user:inference user:profile":                           map[string]any{"token": "profile", "expiresAt": exp},
		"acct:a|code:org:aud:user:inference user:profile user:sessions:claude_code": map[string]any{"token": "code", "expiresAt": exp},
	})
	if got, err := pickScoped(plain, "a", sessionsScope, now); err != nil || got != "code" {
		t.Fatalf("got %q, %v; want the token with the sessions scope", got, err)
	}
	if keys := cacheKeys(plain, "a"); len(keys) != 2 || strings.Contains(strings.Join(keys, " "), "profile\"") {
		t.Fatalf("keys = %q", keys)
	}
	if hasScope("acct:a|c:o:a:user:inference user:profiles", "user:profile") {
		t.Fatal("user:profiles read as user:profile")
	}
}

func TestRemoteTitleLogsWhy401(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		w.Write([]byte(`{"type":"error","error":{"type":"authentication_error","message":"bad scope"}}`))
	}))
	defer srv.Close()
	defer func(old string) { sessionsAPI = old }(sessionsAPI)
	sessionsAPI = srv.URL
	_, err := remoteTitle(context.Background(), "tok", "org", "session_a")
	if !errors.Is(err, errSignedOut) || !strings.Contains(err.Error(), "bad scope") {
		t.Fatalf("err = %v; want signed out with the server's reason", err)
	}
}

// Turned off, nothing is read or renamed; turned back on, the next look
// comes right away and names the session.
func TestKeepRemoteTitlesOff(t *testing.T) {
	api := &fakeSessions{titles: map[string]string{"session_a": "Chat on pc"}}
	s, dir := titlesSetup(t, api)
	writeChat(t, dir, "1", `{"title":"Mine","bridgeSessionIds":["session_a"]}`)
	s.setRemoteTitles(false)
	if !s.st.NoRemoteTitles || s.snapshot().RemoteTitles {
		t.Fatal("turning the remote titles off was not kept")
	}
	s.keepRemoteTitles(context.Background(), true)
	if api.gets != 0 || len(api.patches) != 0 {
		t.Fatalf("while off: gets %d, patches %v; want none", api.gets, api.patches)
	}
	s.setRemoteTitles(true)
	if !s.snapshot().RemoteTitles {
		t.Fatal("the menu does not show the remote titles on again")
	}
	s.keepRemoteTitles(context.Background(), false)
	if got := api.titles["session_a"]; got != "Mine" {
		t.Fatalf("after turning it on the title is %q, want Mine", got)
	}
}

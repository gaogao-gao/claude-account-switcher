package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A Remote Control session belongs to the account that started it (#81), so
// after a switch the app starts a new one for each chat with Remote Control
// on. The app gives a new session no title: claude.ai shows it as
// "Chat on <computer>", or names it after the first message, such as
// "Resume interrupted session". The app sends a chat's title to its remote
// session only when the title changes, so the chat keeps the wrong name on
// the phone and the web until someone renames it in the app (#104).
//
// keepRemoteTitles does what that rename does: it sets the title of each
// chat's current remote session to the title the app shows, when they
// differ. It looks at start and then every few minutes, not only after a
// switch, so a session the app starts at any time gets its name.

// sessionsAPI is where the remote sessions are; tests point it elsewhere.
var sessionsAPI = apiBase

// titlesEvery is how often the remote titles are looked at.
const titlesEvery = 3 * time.Minute

// recentChats is how long after its last change a chat is looked at.
const recentChats = 14 * 24 * time.Hour

// titleRetry is how long a remote session that could not be read or named is
// left alone before the next try.
const titleRetry = time.Hour

type titleState struct {
	mu   sync.Mutex
	last time.Time
	// done holds the title each remote session was found or set to.
	done map[string]string
	// failed holds when a remote session last could not be read or named.
	failed map[string]time.Time
	// note is what was last logged about the token in use.
	note string
}

// sessionsScope is the scope Claude Code's own token has for the remote
// sessions.
const sessionsScope = "user:sessions:claude_code"

// sessionsToken returns the account's token for the remote sessions: one with
// sessionsScope, or else the one the usage check uses. note says which, and
// lists the scopes of the account's saved tokens when none has
// sessionsScope; it holds no token.
func sessionsToken(cacheValue, account string) (token, note string, err error) {
	data, err := base64.StdEncoding.DecodeString(cacheValue)
	if err != nil {
		return "", "", err
	}
	plain, err := decryptValue(data)
	if err != nil {
		return "", "", err
	}
	if token, err = pickScoped(plain, account, sessionsScope, time.Now()); err == nil {
		return token, "using a token with " + sessionsScope, nil
	}
	note = fmt.Sprintf("no unexpired token with %s (%v); the saved tokens are %q; trying the profile token",
		sessionsScope, err, cacheKeys(plain, account))
	token, err = pickToken(plain, account, time.Now())
	return token, note, err
}

// remoteChat is a chat with the remote session it uses now.
type remoteChat struct{ session, title string }

// remoteChats lists the account's chats that have a title and a remote
// session. The newest of bridgeSessionIds is the session in use.
func remoteChats(root, account, org string) []remoteChat {
	paths, _ := filepath.Glob(filepath.Join(root, account, org, "local_*.json"))
	var out []remoteChat
	for _, p := range paths {
		// A chat the app has not touched for a while has no new session.
		if fi, err := os.Stat(p); err != nil || time.Since(fi.ModTime()) > recentChats {
			continue
		}
		o, err := readObject(p)
		if err != nil {
			continue
		}
		title := stringField(o, "title")
		if title == "" {
			continue
		}
		if archived, ok := o.get("isArchived"); ok && string(archived) == "true" {
			continue
		}
		var ids []string
		if raw, ok := o.get("bridgeSessionIds"); ok {
			_ = json.Unmarshal(raw, &ids)
		}
		if len(ids) == 0 || ids[len(ids)-1] == "" {
			continue
		}
		out = append(out, remoteChat{session: ids[len(ids)-1], title: title})
	}
	return out
}

// keepRemoteTitles names the remote sessions of the signed-in account's chats
// like the chats, at most every titlesEvery. force looks right away, as after
// a switch.
func (s *switcher) keepRemoteTitles(ctx context.Context, force bool) {
	t := &s.titles
	t.mu.Lock()
	defer t.mu.Unlock()
	if !force && time.Since(t.last) < titlesEvery {
		return
	}
	t.last = time.Now()
	if t.done == nil {
		t.done, t.failed = map[string]string{}, map[string]time.Time{}
	}
	s.mu.Lock()
	off := s.st.NoRemoteTitles || s.thirdParty
	s.mu.Unlock()
	if off {
		return
	}

	active, err := s.app().activeAccount()
	if err != nil || active == "" {
		return
	}
	s.mu.Lock()
	a := s.account(active)
	s.mu.Unlock()
	if a == nil || a.Org == "" {
		return
	}
	var token string
	for _, c := range remoteChats(s.app().sessionsDir(), a.UUID, a.Org) {
		if t.done[c.session] == c.title || time.Since(t.failed[c.session]) < titleRetry {
			continue
		}
		if token == "" {
			cache, err := tokenCacheOf(s.app().configPath())
			var note string
			if err == nil {
				token, note, err = readSessions(cache, active)
			}
			if err != nil {
				log.Printf("remote titles: %v", err)
				return
			}
			if note != "" && note != t.note {
				log.Printf("remote titles: %s", note)
			}
			t.note = note
		}
		got, err := remoteTitle(ctx, token, a.Org, c.session)
		if err == nil && got != c.title {
			err = setRemoteTitle(ctx, token, a.Org, c.session, c.title)
			if err == nil {
				log.Printf("remote session %s renamed from %q to %q", short(c.session), got, c.title)
			}
		}
		if errors.Is(err, errNoSession) {
			// The server does not know the session: leave it until its
			// title changes, not every hour.
			log.Printf("remote title of %s: %v", short(c.session), err)
			t.done[c.session] = c.title
			continue
		}
		if err != nil {
			t.failed[c.session] = time.Now()
			log.Printf("remote title of %s: %v", short(c.session), err)
			var limited *rateLimited
			if errors.As(err, &limited) || errors.Is(err, errSignedOut) {
				return
			}
			continue
		}
		t.done[c.session] = c.title
	}
}

func short(id string) string {
	if len(id) > 12 {
		return id[:8] + "…" + id[len(id)-4:]
	}
	return id
}

// The remote session API. /v1/code/sessions replaced /v1/sessions; the older
// path is tried when the newer one does not know the session.
var sessionPaths = []string{"/v1/code/sessions/", "/v1/sessions/"}

func sessionRequest(ctx context.Context, method, token, org, path string, body any) (*http.Response, error) {
	var rd *bytes.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(data)
	}
	var req *http.Request
	var err error
	if rd != nil {
		req, err = http.NewRequestWithContext(ctx, method, sessionsAPI+path, rd)
	} else {
		req, err = http.NewRequestWithContext(ctx, method, sessionsAPI+path, nil)
	}
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("anthropic-beta", "ccr-byoc-2025-07-29,oauth-2025-04-20")
	req.Header.Set("x-organization-uuid", org)
	req.Header.Set("User-Agent", "claude-account-switcher/"+version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return client.Do(req)
}

// statusErr turns an answer other than 2xx into an error.
func statusErr(res *http.Response, what string) error {
	switch {
	case res.StatusCode >= 200 && res.StatusCode < 300:
		return nil
	case res.StatusCode == http.StatusUnauthorized:
		return fmt.Errorf("%w: %s answered %s%s", errSignedOut, what, res.Status, bodyExcerpt(res))
	case res.StatusCode == http.StatusTooManyRequests:
		return &rateLimited{}
	}
	return fmt.Errorf("%s answered %s%s", what, res.Status, bodyExcerpt(res))
}

// bodyExcerpt is the start of an error answer's body, for the log, on one
// line.
func bodyExcerpt(res *http.Response) string {
	data, _ := io.ReadAll(io.LimitReader(res.Body, 300))
	text := strings.Join(strings.Fields(string(data)), " ")
	if text == "" {
		return ""
	}
	return ": " + text
}

// errNoSession says no path knew the remote session.
var errNoSession = errors.New("no such remote session")

// notThere is an answer that says the path does not know the session.
func notThere(res *http.Response) bool {
	return res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusMethodNotAllowed
}

// remoteTitle reads a remote session's title.
func remoteTitle(ctx context.Context, token, org, id string) (string, error) {
	var last error
	for _, p := range sessionPaths {
		res, err := sessionRequest(ctx, http.MethodGet, token, org, p+id, nil)
		if err != nil {
			return "", err
		}
		if notThere(res) {
			res.Body.Close()
			last = fmt.Errorf("%w: GET %s answered %s", errNoSession, p, res.Status)
			continue
		}
		var body struct {
			Title string `json:"title"`
		}
		err = statusErr(res, "GET "+p)
		if err == nil {
			err = json.NewDecoder(res.Body).Decode(&body)
		}
		res.Body.Close()
		return body.Title, err
	}
	return "", last
}

// setRemoteTitle renames a remote session, as a rename in the app does.
func setRemoteTitle(ctx context.Context, token, org, id, title string) error {
	var last error
	for _, p := range sessionPaths {
		res, err := sessionRequest(ctx, http.MethodPatch, token, org, p+id, map[string]string{"title": title})
		if err != nil {
			return err
		}
		res.Body.Close()
		if notThere(res) {
			last = fmt.Errorf("%w: PATCH %s answered %s", errNoSession, p, res.Status)
			continue
		}
		return statusErr(res, "PATCH "+p)
	}
	return last
}

// setRemoteTitles turns keepRemoteTitles on or off. Turned on, it looks
// right away.
func (s *switcher) setRemoteTitles(on bool) {
	s.mu.Lock()
	s.st.NoRemoteTitles = !on
	s.saveState()
	s.mu.Unlock()
	if on {
		s.titlesSoon()
	}
	s.onChange()
}

// titlesSoon has the next look at the remote titles come right away, as after
// a switch, when the app starts new remote sessions. It must not wait for
// t.mu, which a look can hold for a while, so it only clears t.last when it
// can.
func (s *switcher) titlesSoon() {
	if s.titles.mu.TryLock() {
		s.titles.last = time.Time{}
		s.titles.mu.Unlock()
	}
}

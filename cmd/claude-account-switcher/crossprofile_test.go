package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func countChats(t *testing.T, dir string) int {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "local_*.json"))
	if err != nil {
		t.Fatal(err)
	}
	return len(paths)
}

// syncTwoWay syncs official/a/o and third/p/q into each other.
func syncTwoWay(t *testing.T, official, third, trash string) {
	t.Helper()
	if _, err := syncChats(third, "p", "q", trash, official); err != nil {
		t.Fatal(err)
	}
	if _, err := syncChats(official, "a", "o", trash, third); err != nil {
		t.Fatal(err)
	}
}

// chatField is a field of the chat entry at path, as raw JSON.
func chatField(t *testing.T, path, key string) string {
	t.Helper()
	o, err := readObject(path)
	if err != nil {
		t.Fatal(err)
	}
	v, _ := o.get(key)
	return string(v)
}

func TestSyncProfileChatsSmallProfileDeletesNothing(t *testing.T) {
	official, third, trash := t.TempDir(), t.TempDir(), t.TempDir()
	for i := range 200 {
		for _, acct := range []string{"a", "b"} {
			write(t, filepath.Join(official, acct, "o", fmt.Sprintf("local_%d.json", i)),
				fmt.Sprintf(`{"sessionId":"local_%d","cliSessionId":"c%d","title":"chat %d","lastActivityAt":%d}`, i, i, i, 100+i))
		}
	}
	write(t, filepath.Join(official, "a", "o", "deleted_old"), "50")
	for i := range 3 {
		write(t, filepath.Join(third, "p", "q", fmt.Sprintf("local_3p%d.json", i)),
			fmt.Sprintf(`{"sessionId":"local_3p%d","cliSessionId":"t%d","lastActivityAt":%d}`, i, i, 1000+i))
	}
	// The third-party profile's other organization holds tasks only.
	write(t, filepath.Join(third, "p", "tasks-only", "scheduled-tasks.json"), `{"scheduledTasks":[]}`)

	for range 2 {
		syncTwoWay(t, official, third, trash)
	}
	if n := countChats(t, filepath.Join(third, "p", "q")); n != 203 {
		t.Fatalf("third-party profile holds %d chats, want 203", n)
	}
	if n := countChats(t, filepath.Join(official, "a", "o")); n != 203 {
		t.Fatalf("account a holds %d chats, want 203", n)
	}
	if n := countChats(t, filepath.Join(official, "b", "o")); n != 200 {
		t.Fatalf("account b holds %d chats, want its 200 untouched", n)
	}
	if n := countChats(t, filepath.Join(third, "p", "tasks-only")); n != 0 {
		t.Fatal("chats went into an organization the app keeps no chats in")
	}
	if trashed, _ := filepath.Glob(filepath.Join(trash, "*", "*", "*")); len(trashed) != 0 {
		t.Fatalf("%d chats removed, want none", len(trashed))
	}
	if n, err := syncChats(third, "p", "q", trash, official); err != nil || n != 0 {
		t.Fatalf("idle sync = %d, %v; want nothing written", n, err)
	}
}

func TestSyncProfileChatsCarriesChangesAcross(t *testing.T) {
	official, third, trash := t.TempDir(), t.TempDir(), t.TempDir()
	mine := filepath.Join(official, "a", "o", "local_x.json")
	theirs := filepath.Join(third, "p", "q", "local_x.json")
	write(t, mine, `{"sessionId":"local_x","cliSessionId":"c1","title":"old","lastActivityAt":100}`)
	write(t, filepath.Join(official, "a", "o", "local_gone.json"), `{"sessionId":"local_gone","cliSessionId":"g","lastActivityAt":100}`)
	write(t, filepath.Join(third, "p", "q", "local_y.json"), `{"sessionId":"local_y","cliSessionId":"c2","lastActivityAt":100}`)
	syncTwoWay(t, official, third, trash)

	// Worked on and renamed on third-party, another chat deleted there.
	write(t, theirs, `{"sessionId":"local_x","cliSessionId":"c1","title":"new","previousTitles":["old"],"lastActivityAt":200}`)
	if err := os.Remove(filepath.Join(third, "p", "q", "local_gone.json")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(third, "p", "q", "deleted_gone"), "300")
	syncTwoWay(t, official, third, trash)
	if got := chatField(t, mine, "lastActivityAt"); got != "200" {
		t.Fatalf("account copy lastActivityAt = %s, want the newer 200", got)
	}
	if got := chatField(t, mine, "title"); got != `"new"` {
		t.Fatalf("account copy title = %s, want the new one", got)
	}
	if _, err := os.Stat(filepath.Join(official, "a", "o", "local_gone.json")); !os.IsNotExist(err) {
		t.Fatal("a chat deleted on third-party stayed in the account")
	}

	// Renamed in the account, with no new activity: the third-party copy follows.
	write(t, mine, `{"sessionId":"local_x","cliSessionId":"c1","title":"mine","previousTitles":["old","new"],"lastActivityAt":200}`)
	syncTwoWay(t, official, third, trash)
	if got := chatField(t, theirs, "title"); got != `"mine"` {
		t.Fatalf("third-party title = %s, want the account's", got)
	}
}

func TestSyncProfiles(t *testing.T) {
	app := fakeApp(t)
	s := app.newSwitcher(t)
	s.st.Accounts = []*Account{{UUID: "a", Org: "o"}}
	write(t, s.app().configPath(), `{"lastKnownAccountUuid":"a","oauth:tokenCacheV2":"x"}`)
	mine := filepath.Join(s.app().sessionsDir(), "a", "o", "local_x.json")
	theirs := filepath.Join(s.third().sessionsDir(), "p", "q", "local_x.json")
	write(t, mine, `{"cliSessionId":"c1","title":"old","lastActivityAt":100}`)
	s.syncProfiles()
	if _, err := os.Stat(s.third().dir); !os.IsNotExist(err) {
		t.Fatal("a sync made a third-party profile")
	}
	write(t, filepath.Join(filepath.Dir(theirs), "local_y.json"), `{"cliSessionId":"c2","lastActivityAt":100}`)
	s.syncProfiles()
	if countChats(t, filepath.Dir(theirs)) != 2 || countChats(t, filepath.Dir(mine)) != 2 {
		t.Fatal("the profiles did not take each other's chats")
	}
	// Changes wait for the next time, or for a switch to ask for one.
	write(t, theirs, `{"cliSessionId":"c1","title":"new","previousTitles":["old"],"lastActivityAt":100}`)
	s.syncProfiles()
	if got := chatField(t, mine, "title"); got != `"old"` {
		t.Fatalf("synced again right away, title = %s", got)
	}
	s.profilesSoon()
	s.syncProfiles()
	if got := chatField(t, mine, "title"); got != `"new"` {
		t.Fatalf("title = %s after a change, want the new one", got)
	}
	s.setSyncThirdParty(false)
	write(t, mine, `{"cliSessionId":"c1","title":"off","previousTitles":["old","new"],"lastActivityAt":100}`)
	s.profilesSoon()
	s.syncProfiles()
	if got := chatField(t, theirs, "title"); got != `"new"` {
		t.Fatalf("synced while turned off, title = %s", got)
	}
}

// Switching to third-party and back moves the chats and the mode.
func TestSwitchToThirdPartyAndBack(t *testing.T) {
	setPolicy(t, true, "gateway")
	app := fakeApp(t)
	app.running = true
	s := app.newSwitcher(t)
	s.st.Accounts = []*Account{{UUID: "a", Org: "o", Name: "A"}}
	write(t, s.app().configPath(), `{"lastKnownAccountUuid":"a","oauth:tokenCacheV2":"x"}`)
	mine := filepath.Join(s.app().sessionsDir(), "a", "o")
	theirs := filepath.Join(s.third().sessionsDir(), "p", "q")
	write(t, filepath.Join(mine, "local_x.json"), `{"cliSessionId":"c1","lastActivityAt":100}`)
	write(t, filepath.Join(theirs, "local_y.json"), `{"cliSessionId":"c2","lastActivityAt":100}`)
	if err := s.switchToThirdParty(); err != nil {
		t.Fatal(err)
	}
	if on, item := s.onThirdParty(); !on || item == "" {
		t.Fatalf("on third-party = %v, %q", on, item)
	}
	if countChats(t, theirs) != 2 {
		t.Fatal("the account's chat did not reach third-party")
	}
	if err := s.switchTo("a", byHand); err != nil {
		t.Fatal(err)
	}
	if on, _ := s.onThirdParty(); on {
		t.Fatal("still on third-party")
	}
	if quits, launches := app.count(); quits != 2 || launches != 2 {
		t.Fatalf("%d quits, %d starts, want 2 each", quits, launches)
	}
	if _, err := os.Stat(s.switchMarker()); !os.IsNotExist(err) {
		t.Fatal("a finished switch left its marker")
	}
}

func TestProfileInUse(t *testing.T) {
	dir := t.TempDir()
	if profileInUse(dir) {
		t.Fatal("a profile without a lock counts as in use")
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("host-123", filepath.Join(dir, "SingletonLock")); err != nil {
			t.Fatal(err)
		}
		if !profileInUse(dir) {
			t.Fatal("a profile with a SingletonLock counts as free")
		}
		return
	}
	lock := filepath.Join(dir, "lockfile")
	write(t, lock, "")
	if profileInUse(dir) {
		t.Fatal("a lockfile nobody holds counts as in use")
	}
	f, err := os.Open(lock)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if !profileInUse(dir) {
		t.Fatal("a lockfile held open counts as free")
	}
}

func TestSyncProfileChatsKeepsScratchChatsHome(t *testing.T) {
	officialDir, thirdDir, trash := t.TempDir(), t.TempDir(), t.TempDir()
	official, third := filepath.Join(officialDir, "claude-code-sessions"), filepath.Join(thirdDir, "claude-code-sessions")
	entry := func(id, cwd string) string {
		return fmt.Sprintf(`{"sessionId":"local_%s","cliSessionId":"c%s","cwd":%q,"lastActivityAt":100}`, id, id, cwd)
	}
	scratch := func(dir, name string) string {
		return filepath.Join(dir, "scratch-workspaces", "a", "o", name)
	}
	// Official: a scratch chat, also in account b, and a project chat.
	write(t, filepath.Join(official, "a", "o", "local_os.json"), entry("os", scratch(officialDir, "scratch-2026-01-01-aaaaaa")))
	write(t, filepath.Join(official, "b", "o", "local_os.json"), entry("os", scratch(officialDir, "scratch-2026-01-01-aaaaaa")))
	write(t, filepath.Join(official, "a", "o", "local_op.json"), entry("op", filepath.Join(t.TempDir(), "project")))
	// Third-party: its own scratch chat, a project chat and a copy of the
	// official scratch chat an earlier sync made.
	write(t, filepath.Join(third, "p", "q", "local_ts.json"), entry("ts", scratch(thirdDir, "scratch-2026-01-02-bbbbbb")))
	write(t, filepath.Join(third, "p", "q", "local_tp.json"), entry("tp", filepath.Join(t.TempDir(), "other")))
	copied := filepath.Join(third, "p", "q", "local_os.json")
	write(t, copied, entry("os", scratch(officialDir, "scratch-2026-01-01-aaaaaa")))
	// A scratch folder elsewhere, or a name that only starts the same, is no scratch chat.
	write(t, filepath.Join(official, "a", "o", "local_ox.json"), entry("ox", filepath.Join(officialDir, "scratch-workspaces-old", "x")))

	sync := func() { t.Helper(); syncTwoWay(t, official, third, trash) }
	sync()
	if _, err := os.Stat(copied); !os.IsNotExist(err) {
		t.Fatal("the copy of an official scratch chat stayed on third-party")
	}
	if trashed, _ := filepath.Glob(filepath.Join(trash, "*", "*", "*")); len(trashed) != 1 {
		t.Fatalf("%d chats in trash, want the one copy", len(trashed))
	}
	for _, name := range []string{"local_op.json", "local_tp.json", "local_ox.json"} {
		for _, dir := range []string{filepath.Join(official, "a", "o"), filepath.Join(third, "p", "q")} {
			if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
				t.Fatalf("project chat %s missing from %s", name, dir)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(official, "a", "o", "local_ts.json")); !os.IsNotExist(err) {
		t.Fatal("a third-party scratch chat went to the official profile")
	}
	// Later rounds read the copy's absence as no deletion.
	for range 2 {
		sync()
	}
	for _, dir := range []string{filepath.Join(official, "a", "o"), filepath.Join(official, "b", "o")} {
		if _, err := os.Stat(filepath.Join(dir, "local_os.json")); err != nil {
			t.Fatalf("official scratch chat gone from %s", dir)
		}
	}
	if n := countChats(t, filepath.Join(official, "a", "o")); n != 4 {
		t.Fatalf("account a holds %d chats, want 4", n)
	}
	if n := countChats(t, filepath.Join(third, "p", "q")); n != 4 {
		t.Fatalf("third-party profile holds %d chats, want 4", n)
	}
	if trashed, _ := filepath.Glob(filepath.Join(trash, "*", "*", "*")); len(trashed) != 1 {
		t.Fatalf("%d chats in trash after more rounds, want 1", len(trashed))
	}
}

func TestScratchOf(t *testing.T) {
	base := filepath.FromSlash("/data")
	if runtime.GOOS == "windows" {
		base = `C:\data`
	}
	official, third := filepath.Join(base, "Claude"), filepath.Join(base, "Claude-3p")
	cases := map[string]string{
		filepath.Join(official, "scratch-workspaces", "a", "o", "scratch-x"): official,
		filepath.Join(third, "scratch-workspaces", "a", "o", "scratch-x"):    third,
		filepath.Join(official, "scratch-workspaces"):                        "",
		filepath.Join(official, "scratch-workspacesX", "a"):                  "",
		filepath.Join(base, "work", "project"):                               "",
		"":                                                                   "",
	}
	if runtime.GOOS == "windows" {
		cases[strings.ToLower(filepath.Join(official, "Scratch-Workspaces", "a", "o", "scratch-x"))] = official
	}
	for cwd, want := range cases {
		if got := scratchOf(cwd, official, third); got != want {
			t.Errorf("scratchOf(%q) = %q, want %q", cwd, got, want)
		}
	}
}

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSyncSessionsKeepsAccountLocalIdentity(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_source.json"), `{"sessionId":"local_source","cliSessionId":"shared","lastActivityAt":300,"isStarred":false,"isArchived":false}`)
	target := filepath.Join(root, "b", "ob", "local_target.json")
	want := `{"sessionId":"local_target","cliSessionId":"shared","lastActivityAt":100,"isStarred":true,"isArchived":true,"spaceId":"own-project","futureSetting":42}`
	write(t, target, want)
	for range 2 {
		n, err := syncSessions(root, "b", "ob", root+".removed")
		if err != nil || n != 0 {
			t.Fatalf("sync = %d, %v; want no imported aliases", n, err)
		}
		if read(t, target) != want {
			t.Fatal("another account overwrote the target's identity or settings")
		}
		if _, err := os.Stat(filepath.Join(root, "b", "ob", "local_source.json")); !os.IsNotExist(err) {
			t.Fatal("same CLI session was imported under a second local ID")
		}
	}
}

func TestSyncSessionsNewAccountGetsOneEntryPerConversation(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_old.json"), `{"sessionId":"local_old","cliSessionId":"shared","title":"Same title","lastActivityAt":100}`)
	write(t, filepath.Join(root, "b", "ob", "local_new.json"), `{"sessionId":"local_new","cliSessionId":"shared","title":"Same title","lastActivityAt":300,"future":true}`)
	write(t, filepath.Join(root, "a", "oa", "local_other.json"), `{"sessionId":"local_other","cliSessionId":"different","title":"Same title","lastActivityAt":200}`)
	for i := range 2 {
		n, err := syncSessions(root, "c", "oc", root+".removed")
		if err != nil || (i == 0 && n != 2) || (i == 1 && n != 0) {
			t.Fatalf("sync %d = %d, %v", i, n, err)
		}
	}
	entries, err := os.ReadDir(filepath.Join(root, "c", "oc"))
	if err != nil || len(entries) != 2 {
		t.Fatalf("new account entries = %d, %v; want two distinct conversations", len(entries), err)
	}
	if got := read(t, filepath.Join(root, "c", "oc", "local_new.json")); got != read(t, filepath.Join(root, "b", "ob", "local_new.json")) {
		t.Fatal("new account did not get the newest complete source entry")
	}
}

func TestSyncSessionsDoesNotRestoreDeletedAlias(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_first.json"), `{"cliSessionId":"shared","lastActivityAt":100}`)
	write(t, filepath.Join(root, "b", "ob", "local_alias.json"), `{"cliSessionId":"shared","lastActivityAt":200}`)
	write(t, filepath.Join(root, "a", "oa", "deleted_first"), "1")
	if n, err := syncSessions(root, "c", "oc", root+".removed"); err != nil || n != 0 {
		t.Fatalf("deleted conversation restored through its alias: %d, %v", n, err)
	}
}

func TestSyncSessionsSkipsStrayFile(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", ".DS_Store"), "Finder metadata")
	source := filepath.Join(root, "a", "oa", "local_valid.json")
	write(t, source, `{"cliSessionId":"valid","lastActivityAt":100}`)
	for i := range 2 {
		n, err := syncSessions(root, "b", "ob", root+".removed")
		if err != nil || (i == 0 && n != 1) || (i == 1 && n != 0) {
			t.Fatalf("sync %d with a stray file = %d, %v", i, n, err)
		}
	}
	if got := read(t, filepath.Join(root, "b", "ob", "local_valid.json")); got != read(t, source) {
		t.Fatal("stray file prevented a valid conversation from being imported")
	}
}

func TestSyncSessionsSkipsMalformedSourceIndex(t *testing.T) {
	for _, data := range []string{"", "{broken", "null", "[]"} {
		t.Run(data, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "a", "oa", "local_broken.json")
			write(t, path, data)
			write(t, filepath.Join(root, "a", "oa", "local_valid.json"), `{"cliSessionId":"valid","lastActivityAt":100}`)
			for i := range 2 {
				n, err := syncSessions(root, "b", "ob", root+".removed")
				if err != nil || (i == 0 && n != 1) || (i == 1 && n != 0) {
					t.Fatalf("sync %d with a malformed source = %d, %v", i, n, err)
				}
			}
			if _, err := os.Stat(filepath.Join(root, "b", "ob", "local_broken.json")); !os.IsNotExist(err) {
				t.Fatal("malformed source was copied")
			}
			if read(t, path) != data {
				t.Fatal("malformed source was modified")
			}
		})
	}
}

func TestSyncSessionsPreservesMalformedTargetIndex(t *testing.T) {
	for _, data := range []string{"", "{broken", "null", "[]"} {
		t.Run(data, func(t *testing.T) {
			root := t.TempDir()
			write(t, filepath.Join(root, "a", "oa", "local_broken.json"), `{"cliSessionId":"same-name","lastActivityAt":200}`)
			write(t, filepath.Join(root, "a", "oa", "local_valid.json"), `{"cliSessionId":"valid","lastActivityAt":100}`)
			target := filepath.Join(root, "b", "ob", "local_broken.json")
			write(t, target, data)
			for i := range 2 {
				n, err := syncSessions(root, "b", "ob", root+".removed")
				if err != nil || (i == 0 && n != 1) || (i == 1 && n != 0) {
					t.Fatalf("sync %d with a malformed target = %d, %v", i, n, err)
				}
				if read(t, target) != data {
					t.Fatal("a source overwrote the malformed target index")
				}
			}
		})
	}
}

// /clear keeps a chat's local ID but moves it to a new CLI session (issue #38).
func TestSyncSessionsFollowsClearedChat(t *testing.T) {
	useTranscripts(t, nil)
	root := t.TempDir()
	cleared := filepath.Join(root, "a", "oa", "local_same.json")
	write(t, cleared, `{"cliSessionId":"after-clear","lastActivityAt":200}`)
	write(t, filepath.Join(root, "a", "oa", "local_other.json"), `{"cliSessionId":"other","lastActivityAt":300}`)
	stale := filepath.Join(root, "b", "ob", "local_same.json")
	write(t, stale, `{"cliSessionId":"before-clear","lastActivityAt":100}`)
	for i := range 2 {
		n, err := syncSessions(root, "b", "ob", root+".removed")
		if err != nil || (i == 0 && n != 2) || (i == 1 && n != 0) {
			t.Fatalf("sync %d after /clear = %d, %v", i, n, err)
		}
	}
	if read(t, stale) != read(t, cleared) {
		t.Fatal("the cleared chat did not reach the other account")
	}
	// The way back leaves the newer copy alone.
	if n, err := syncSessions(root, "a", "oa", root+".removed"); err != nil || n != 0 {
		t.Fatalf("sync back = %d, %v; want nothing to write", n, err)
	}
}

func TestSyncSessionsKeepsNewerChatAfterClear(t *testing.T) {
	useTranscripts(t, nil)
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_same.json"), `{"cliSessionId":"before-clear","lastActivityAt":100}`)
	target := filepath.Join(root, "b", "ob", "local_same.json")
	want := `{"cliSessionId":"after-clear","lastActivityAt":200}`
	write(t, target, want)
	if n, err := syncSessions(root, "b", "ob", root+".removed"); err != nil || n != 0 {
		t.Fatalf("sync = %d, %v; want nothing to write", n, err)
	}
	if read(t, target) != want {
		t.Fatal("an older copy replaced the chat after /clear")
	}
}

// Remote Control sessions belong to the account that started them (issue #81).
func TestSyncSessionsKeepsRemoteSessionsPerAccount(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_same.json"), `{"cliSessionId":"chat","title":"Fix login","lastActivityAt":300,"bridgeSessionIds":["session_a"],"cloudSessionId":"cloud_a","remoteControlKeptServerCopyId":"kept_a","remoteControlUserEnabled":true}`)
	own := filepath.Join(root, "b", "ob", "local_same.json")
	write(t, own, `{"cliSessionId":"chat","title":"Old title","lastActivityAt":100,"bridgeSessionIds":["session_b"]}`)
	for i := range 2 {
		n, err := syncSessions(root, "b", "ob", root+".removed")
		if err != nil || (i == 0 && n != 1) || (i == 1 && n != 0) {
			t.Fatalf("sync %d = %d, %v", i, n, err)
		}
	}
	got := readJSON(t, own)
	if got["title"] != "Fix login" || got["lastActivityAt"] != float64(300) || got["remoteControlUserEnabled"] != true {
		t.Fatalf("the newer chat did not arrive: %v", got)
	}
	if ids, _ := got["bridgeSessionIds"].([]any); len(ids) != 1 || ids[0] != "session_b" {
		t.Fatalf("bridgeSessionIds = %v; want the account's own session_b", got["bridgeSessionIds"])
	}
	for _, k := range []string{"cloudSessionId", "remoteControlKeptServerCopyId"} {
		if _, ok := got[k]; ok {
			t.Fatalf("%s came over from the other account", k)
		}
	}

	if _, err := syncSessions(root, "c", "oc", root+".removed"); err != nil {
		t.Fatal(err)
	}
	fresh := readJSON(t, filepath.Join(root, "c", "oc", "local_same.json"))
	if fresh["title"] != "Fix login" {
		t.Fatalf("new account got %v", fresh)
	}
	for _, k := range []string{"bridgeSessionIds", "cloudSessionId", "remoteControlKeptServerCopyId"} {
		if _, ok := fresh[k]; ok {
			t.Fatalf("new account got another account's %s", k)
		}
	}
}

// A star and the connectors belong to the account that set them. A newer
// copy from another account brings neither, and a new copy has none.
func TestSyncSessionsKeepsStarAndConnectorsPerAccount(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_one.json"), `{"cliSessionId":"one","title":"Starred in A","lastActivityAt":300,"isStarred":true,"remoteMcpServersConfig":["A"],"enabledMcpTools":{"a":true},"connectorWireNames":{"a":"a"},"withheldConnectorHosts":[]}`)
	write(t, filepath.Join(root, "a", "oa", "local_two.json"), `{"cliSessionId":"two","title":"Starred in B","lastActivityAt":300}`)
	one, two := filepath.Join(root, "b", "ob", "local_one.json"), filepath.Join(root, "b", "ob", "local_two.json")
	write(t, one, `{"cliSessionId":"one","title":"Old","lastActivityAt":100,"remoteMcpServersConfig":["B"],"enabledMcpTools":{"b":false},"withheldConnectorHosts":["mcp.example.com"]}`)
	write(t, two, `{"cliSessionId":"two","title":"Old","lastActivityAt":100,"isStarred":true}`)
	for i := range 2 {
		n, err := syncSessions(root, "b", "ob", root+".removed")
		if err != nil || (i == 0 && n != 2) || (i == 1 && n != 0) {
			t.Fatalf("sync %d = %d, %v", i, n, err)
		}
	}
	for path, want := range map[string]string{
		one: `{"cliSessionId":"one","title":"Starred in A","lastActivityAt":300,"remoteMcpServersConfig":["B"],"enabledMcpTools":{"b":false},"withheldConnectorHosts":[]}`,
		two: `{"cliSessionId":"two","title":"Starred in B","lastActivityAt":300,"isStarred":true}`,
	} {
		var w map[string]any
		if err := json.Unmarshal([]byte(want), &w); err != nil {
			t.Fatal(err)
		}
		if got := readJSON(t, path); !reflect.DeepEqual(got, w) {
			t.Fatalf("%s\n got %v\nwant %v", filepath.Base(path), got, w)
		}
	}

	if _, err := syncSessions(root, "c", "oc", root+".removed"); err != nil {
		t.Fatal(err)
	}
	fresh := readJSON(t, filepath.Join(root, "c", "oc", "local_one.json"))
	if fresh["title"] != "Starred in A" {
		t.Fatalf("new account got %v", fresh)
	}
	for _, k := range accountLocalKeys {
		if _, ok := fresh[k]; ok {
			t.Fatalf("new account got another account's %s", k)
		}
	}
}

// The connectors withheld from a chat come with the newest copy, like the
// rest of the entry: a first copy keeps them, and a refresh takes the
// newer copy's.
func TestSyncSessionsCopiesWithheldConnectors(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_one.json"), `{"cliSessionId":"one","lastActivityAt":300,"withheldConnectorHosts":["slack.example.com"]}`)
	own := filepath.Join(root, "b", "ob", "local_one.json")
	write(t, own, `{"cliSessionId":"one","lastActivityAt":100,"withheldConnectorHosts":["drive.example.com"]}`)
	for _, account := range []string{"b", "c"} {
		if n, err := syncSessions(root, account, "o"+account, root+".removed"); err != nil || n != 1 {
			t.Fatalf("sync into %s = %d, %v", account, n, err)
		}
	}
	for _, path := range []string{own, filepath.Join(root, "c", "oc", "local_one.json")} {
		if got := readJSON(t, path)["withheldConnectorHosts"]; !reflect.DeepEqual(got, []any{"slack.example.com"}) {
			t.Fatalf("%s withholds %v; want the newest copy's", path, got)
		}
	}
}

// Bringing an old chat along is no sign that anyone is at work in Claude:
// an entry written with some of the account's own, as a refresh or as a
// first copy, gets the time of the copy it came from, as a plain copy does.
func TestSyncSessionsLeavesLastChatWrite(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "a", "oa", "local_one.json")
	write(t, src, `{"cliSessionId":"one","lastActivityAt":300,"isStarred":true,"remoteMcpServersConfig":["A"]}`)
	own := filepath.Join(root, "b", "ob", "local_one.json")
	write(t, own, `{"cliSessionId":"one","lastActivityAt":100,"remoteMcpServersConfig":["B"]}`)
	at := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	for path, when := range map[string]time.Time{src: at, own: at.Add(-time.Hour)} {
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	for _, account := range []string{"b", "c"} {
		if n, err := syncSessions(root, account, "o"+account, root+".removed"); err != nil || n != 1 {
			t.Fatalf("sync into %s = %d, %v", account, n, err)
		}
		if got := lastChatWrite(root); !got.Equal(at) {
			t.Fatalf("after the sync into %s the last chat write is %v; want the source's %v", account, got, at)
		}
		dst := filepath.Join(root, account, "o"+account, "local_one.json")
		if info, err := os.Stat(dst); err != nil || !info.ModTime().Equal(at) {
			t.Fatalf("entry written into %s: %v, %v; want the source's time %v", account, info, err, at)
		}
	}
	if got := readJSON(t, own)["remoteMcpServersConfig"]; !reflect.DeepEqual(got, []any{"B"}) {
		t.Fatalf("refresh did not keep the account's connectors: %v", got)
	}
}

// A copy writes what it read and looked at, with the source's time, and
// writes nothing when the source cannot be read. Copying the source again
// by its path would bring what changed since, or remove the target's entry
// once the source was gone.
func TestImportEntryWritesWhatItRead(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src.json"), filepath.Join(dir, "dst.json")
	own := `{"cliSessionId":"c1","lastActivityAt":100,"bridgeSessionIds":["s"],"remoteMcpServersConfig":["X"],"enabledMcpTools":{"a":true,"b":false}}`
	write(t, dst, own)
	for _, hasDst := range []bool{true, false} {
		if err := importEntry(src, dst, hasDst); err == nil {
			t.Fatal("copied a source that is not there")
		}
		if read(t, dst) != own {
			t.Fatal("a source that could not be read changed the target")
		}
	}
	defer func(f func(string)) { entryRead = f }(entryRead)
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	// Between the read and the write, the source goes away, or another
	// account starts a Remote Control session in the chat and saves its
	// entry anew in the source's place.
	for how, change := range map[string]func() error{
		"removed": func() error { return os.Remove(src) },
		"replaced": func() error {
			newer := src + ".new"
			if err := os.WriteFile(newer, []byte(`{"cliSessionId":"c1","lastActivityAt":400,"bridgeSessionIds":["other"]}`), 0o600); err != nil {
				return err
			}
			return os.Rename(newer, src)
		},
	} {
		for _, c := range []struct {
			entry, want string
			hasDst      bool
		}{
			{`{"cliSessionId":"c1",  "lastActivityAt":200}`, "", false},
			// The target's own Remote Control session and connectors are
			// the same, in other spacing and key order: nothing to keep.
			{`{"cliSessionId":"c1",  "lastActivityAt":300, "bridgeSessionIds":[ "s" ], "remoteMcpServersConfig":["X"], "enabledMcpTools":{"b":false,"a":true}}`, "", true},
			// The connectors differ: the target keeps its own.
			{
				`{"cliSessionId":"c1","lastActivityAt":300,"bridgeSessionIds":["s"],"remoteMcpServersConfig":["Y"],"enabledMcpTools":{"a":true,"b":false}}`,
				`{"cliSessionId":"c1","lastActivityAt":300,"bridgeSessionIds":["s"],"remoteMcpServersConfig":["X"],"enabledMcpTools":{"a":true,"b":false}}`,
				true,
			},
		} {
			write(t, dst, own)
			write(t, src, c.entry)
			if err := os.Chtimes(src, at, at); err != nil {
				t.Fatal(err)
			}
			var changed string
			var changeErr error
			entryRead = func(path string) { changed, changeErr = path, change() }
			if err := importEntry(src, dst, c.hasDst); err != nil {
				t.Fatalf("source %s: %v", how, err)
			}
			if changed != src || changeErr != nil {
				t.Fatalf("source %s: the source was changed at %q between the read and the write: %v", how, changed, changeErr)
			}
			info, err := os.Stat(dst)
			if err != nil {
				t.Fatalf("source %s: %v", how, err)
			}
			got, want := read(t, dst), c.entry
			if c.want != "" {
				var w map[string]any
				if err := json.Unmarshal([]byte(c.want), &w); err != nil {
					t.Fatal(err)
				}
				if reflect.DeepEqual(readJSON(t, dst), w) {
					got = c.want
				}
				want = c.want
			}
			if got != want || !info.ModTime().Equal(at) {
				t.Fatalf("source %s: copy = %q from %v; want %q from %v", how, got, info.ModTime(), want, at)
			}
		}
	}
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(read(t, path)), &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return m
}

// A write that fails is reported and leaves the destination as it was. It
// removes the temporary file it made, and nothing else that has a name
// like it.
func TestSyncSessionsReportsWriteFailure(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_valid.json"), `{"cliSessionId":"valid","lastActivityAt":100}`)
	target := filepath.Join(root, "b", "ob")
	// A folder in the entry's place, which the copy cannot replace.
	want := []string{"local_valid.json", "local_valid.json.switcher-tmp"}
	for _, name := range want {
		if err := os.MkdirAll(filepath.Join(target, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := syncSessions(root, "b", "ob", root+".removed"); err == nil || n != 0 {
		t.Fatalf("sync with a blocked destination = %d, %v; want a write error", n, err)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		if !e.IsDir() {
			t.Fatalf("failed write left the file %s", e.Name())
		}
		got = append(got, e.Name())
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after a failed write the folder holds %v; want %v", got, want)
	}
}

// The time goes on the temporary file before it takes the entry's place.
// When that fails, the entry stays as it was and the temporary file goes.
func TestWriteEntryKeepsEntryWhenTimeFails(t *testing.T) {
	dir := t.TempDir()
	dst := filepath.Join(dir, "local_one.json")
	write(t, dst, "old")
	defer func(f func(string, time.Time, time.Time) error) { setFileTime = f }(setFileTime)
	var timed string
	setFileTime = func(path string, _, _ time.Time) error {
		timed = path
		return errors.New("no time for this file")
	}
	if err := writeEntry(dst, []byte("new"), time.Now()); err == nil {
		t.Fatal("a time that could not be set was not reported")
	}
	if timed == "" || samePath(timed, dst) {
		t.Fatalf("time set on %q; want the temporary file", timed)
	}
	if got := read(t, dst); got != "old" {
		t.Fatalf("entry = %q after the failed write; want it as it was", got)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Fatalf("folder holds %v, %v; want only the entry", entries, err)
	}
}

// Keep the identity assertion explicit: titles and local IDs are not conversation IDs.
func TestSessionIdentityWithoutCLI(t *testing.T) {
	root := t.TempDir()
	for _, id := range []string{"one", "two"} {
		data, _ := json.Marshal(map[string]any{"sessionId": "local_" + id, "title": "Same title", "lastActivityAt": 1})
		write(t, filepath.Join(root, "a", "oa", "local_"+id+".json"), string(data))
	}
	if n, err := syncSessions(root, "b", "ob", root+".removed"); err != nil || n != 2 {
		t.Fatalf("legacy entries without CLI IDs were merged: %d, %v", n, err)
	}
}

// SESSION_INDEX_SAMPLE must name an offline copy of claude-code-sessions.
// Work only on a temporary copy; never modify the provided sample.
func TestSyncSessionsRealSample(t *testing.T) {
	sample := os.Getenv("SESSION_INDEX_SAMPLE")
	if sample == "" {
		t.Skip("SESSION_INDEX_SAMPLE not set")
	}
	root := filepath.Join(t.TempDir(), "sessions")
	if err := os.CopyFS(root, os.DirFS(sample)); err != nil {
		t.Fatal(err)
	}
	dirs, err := filepath.Glob(filepath.Join(root, "*", "*"))
	if err != nil || len(dirs) == 0 {
		t.Fatalf("no sample account folders: %v", err)
	}
	before := map[string]bool{}
	originalIdentities := map[string]map[string]bool{}
	for _, dir := range dirs {
		originalIdentities[dir] = map[string]bool{}
		paths, _ := filepath.Glob(filepath.Join(dir, "local_*.json"))
		for _, path := range paths {
			before[path] = true
			entry, err := readSessionIndex(path)
			if err != nil {
				t.Fatal(err)
			}
			originalIdentities[dir][entry.identity()] = true
		}
	}
	for round := range 2 {
		for _, dir := range dirs {
			n, err := syncSessions(root, filepath.Base(filepath.Dir(dir)), filepath.Base(dir), root+".removed")
			if err != nil {
				t.Fatal(err)
			}
			if round == 1 && n != 0 {
				t.Fatal("second round trip was not idempotent")
			}
		}
	}
	for _, dir := range dirs {
		paths, _ := filepath.Glob(filepath.Join(dir, "local_*.json"))
		seen := map[string]bool{}
		for _, path := range paths {
			entry, err := readSessionIndex(path)
			if err != nil {
				t.Fatal(err)
			}
			if seen[entry.identity()] || (!before[path] && originalIdentities[dir][entry.identity()]) {
				t.Fatal("round trip introduced another local alias")
			}
			seen[entry.identity()] = true
			delete(before, path)
		}
	}
	// An entry goes only to follow a deletion in another account: its
	// account then has the deletion marker, and the switcher keeps the entry.
	for path := range before {
		dir, name := filepath.Dir(path), filepath.Base(path)
		id := strings.TrimSuffix(strings.TrimPrefix(name, "local_"), ".json")
		kept := filepath.Join(root+".removed", filepath.Base(filepath.Dir(dir)), filepath.Base(dir), name)
		if _, err := os.Stat(filepath.Join(dir, "deleted_"+id)); err != nil {
			t.Fatalf("round trip removed %s without a deletion marker", path)
		}
		if _, err := os.Stat(kept); err != nil {
			t.Fatalf("round trip removed %s and did not keep it: %v", path, err)
		}
	}
}

func TestTakeCutChatsMovesMarkToTargetAccount(t *testing.T) {
	root := t.TempDir()
	since := time.UnixMilli(1000)
	src := filepath.Join(root, "a", "oa", "local_one.json")
	write(t, src, `{"cliSessionId":"run","title":"Running","interruptedByQuitAt":1500,"interruptedAwaitingPerson":false,"isArchived":false}`)
	dst := filepath.Join(root, "b", "ob", "local_one.json")
	write(t, dst, `{"cliSessionId":"run","title":"Running","isArchived":false}`)
	write(t, filepath.Join(root, "a", "oa", "local_old.json"), `{"cliSessionId":"old","interruptedByQuitAt":500}`)
	write(t, filepath.Join(root, "b", "ob", "local_old.json"), `{"cliSessionId":"old"}`)
	write(t, filepath.Join(root, "a", "oa", "local_hidden.json"), `{"cliSessionId":"hidden","interruptedByQuitAt":1500}`)

	cut := takeCutChats(root, "b", "ob", since, nil)
	if len(cut) != 1 || cut[0].title != "Running" || !samePath(cut[0].path, dst) {
		t.Fatalf("cut = %+v, want only the chat stopped by this quit, at its target entry", cut)
	}
	o, err := readObject(dst)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := o.get("interruptedByQuitAt"); string(v) != "1500" {
		t.Fatalf("target mark = %s, want 1500", v)
	}
	if v, _ := o.get("interruptedAwaitingPerson"); string(v) != "false" {
		t.Fatalf("target awaiting = %s, want false", v)
	}
	if o, _ := readObject(src); o != nil {
		if _, ok := o.get("interruptedByQuitAt"); ok {
			t.Fatal("source kept its mark, a later switch back would continue the chat again")
		}
	}
	if o, _ := readObject(filepath.Join(root, "a", "oa", "local_hidden.json")); o != nil {
		if _, ok := o.get("interruptedByQuitAt"); !ok {
			t.Fatal("removed the mark of a chat the target account cannot see")
		}
	}
	if err := clearCutMark(dst); err != nil {
		t.Fatal(err)
	}
	if got := read(t, dst); got != "{\n\t\"cliSessionId\": \"run\",\n\t\"title\": \"Running\",\n\t\"isArchived\": false\n}" {
		t.Fatalf("cleared entry = %q", got)
	}
}

func TestTakeCutChatsSameAccount(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "a", "oa", "local_one.json")
	write(t, p, `{"cliSessionId":"run","cwd":"/proj/app","interruptedByQuitAt":1500}`)
	cut := takeCutChats(root, "a", "oa", time.UnixMilli(1000), nil)
	if len(cut) != 1 || cut[0].title != "app" {
		t.Fatalf("cut = %+v, want the chat named after its folder", cut)
	}
	if o, _ := readObject(p); o != nil {
		if _, ok := o.get("interruptedByQuitAt"); !ok {
			t.Fatal("restart in the same account removed the mark")
		}
	}
}

// archivedIndex reads the archived-sessions.idx of an account folder.
func archivedIndex(t *testing.T, dir string) []string {
	t.Helper()
	var idx struct {
		V        int      `json:"v"`
		Archived []string `json:"archived"`
	}
	if err := json.Unmarshal([]byte(read(t, filepath.Join(dir, "archived-sessions.idx"))), &idx); err != nil || idx.V != 1 {
		t.Fatalf("archived-sessions.idx of %s: %v, v%d", dir, err, idx.V)
	}
	return idx.Archived
}

// syncTwice syncs into an account twice: the first sync writes want entries,
// the second has nothing left to do.
func syncTwice(t *testing.T, root, account string, want int) {
	t.Helper()
	for i, w := range []int{want, 0} {
		if n, err := syncSessions(root, account, "o"+account, root+".removed"); err != nil || n != w {
			t.Fatalf("sync %d into %s = %d, %v; want %d", i, account, n, err, w)
		}
	}
}

// Archiving does not change a chat's last activity, so the newest copy of
// the chat says nothing about it. Claude stamps every archive and unarchive
// with archiveSetAtMs, and the latest stamp wins in every account (issue
// #108). The rest of the entry stays the account's own.
func TestSyncSessionsCarriesArchive(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_one.json"), `{"cliSessionId":"one","title":"A","lastActivityAt":300,"isArchived":true,"archiveSetAtMs":500}`)
	write(t, filepath.Join(root, "a", "oa", "local_two.json"), `{"cliSessionId":"two","title":"A","lastActivityAt":300,"isArchived":false,"archiveSetAtMs":600}`)
	one, two := filepath.Join(root, "b", "ob", "local_one.json"), filepath.Join(root, "b", "ob", "local_two.json")
	write(t, one, `{"cliSessionId":"one","title":"B","lastActivityAt":300,"isArchived":false}`)
	write(t, two, `{"cliSessionId":"two","title":"B","lastActivityAt":300,"isArchived":true,"archiveSetAtMs":550}`)
	write(t, filepath.Join(root, "b", "ob", "archived-sessions.idx"), `{"v":1,"archived":["local_other","local_two"]}`)
	syncTwice(t, root, "b", 2)
	for path, want := range map[string]map[string]any{
		one: {"cliSessionId": "one", "title": "B", "lastActivityAt": float64(300), "isArchived": true, "archiveSetAtMs": float64(500)},
		two: {"cliSessionId": "two", "title": "B", "lastActivityAt": float64(300), "isArchived": false, "archiveSetAtMs": float64(600)},
	} {
		if got := readJSON(t, path); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s\n got %v\nwant %v", filepath.Base(path), got, want)
		}
	}
	if got := archivedIndex(t, filepath.Join(root, "b", "ob")); !reflect.DeepEqual(got, []string{"local_one", "local_other"}) {
		t.Fatalf("archived-sessions.idx = %v; want the archived chats", got)
	}

	// A new account gets the chat as it was archived last.
	syncTwice(t, root, "c", 2)
	for name, want := range map[string]bool{"local_one.json": true, "local_two.json": false} {
		if got := readJSON(t, filepath.Join(root, "c", "oc", name))["isArchived"]; got != want {
			t.Fatalf("new account: %s isArchived = %v; want %v", name, got, want)
		}
	}
	// Claude writes the index itself where it uses one, the switcher only
	// keeps an index that is there.
	if _, err := os.Stat(filepath.Join(root, "c", "oc", "archived-sessions.idx")); !os.IsNotExist(err) {
		t.Fatal("the switcher made an archived-sessions.idx")
	}
}

// A chat archived in one account and later worked on in another, where it
// was not archived, stays open: the work is newer than the archive. The way
// back brings the newer work and keeps a later archive.
func TestSyncSessionsArchiveAgainstActivity(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_worked.json"), `{"cliSessionId":"worked","title":"A","lastActivityAt":300,"isArchived":true,"archiveSetAtMs":500}`)
	write(t, filepath.Join(root, "b", "ob", "local_worked.json"), `{"cliSessionId":"worked","title":"B","lastActivityAt":700,"isArchived":false}`)
	write(t, filepath.Join(root, "a", "oa", "local_later.json"), `{"cliSessionId":"later","title":"A","lastActivityAt":300,"isArchived":true,"archiveSetAtMs":800}`)
	write(t, filepath.Join(root, "b", "ob", "local_later.json"), `{"cliSessionId":"later","title":"B","lastActivityAt":700,"isArchived":false}`)
	syncTwice(t, root, "a", 2)
	worked, later := readJSON(t, filepath.Join(root, "a", "oa", "local_worked.json")), readJSON(t, filepath.Join(root, "a", "oa", "local_later.json"))
	if worked["title"] != "B" || worked["isArchived"] != false {
		t.Fatalf("chat worked on after its archive: %v; want B's open copy", worked)
	}
	if later["title"] != "B" || later["isArchived"] != true || later["archiveSetAtMs"] != float64(800) {
		t.Fatalf("chat archived after the work: %v; want B's copy, archived", later)
	}
	syncTwice(t, root, "b", 1)
	if got := readJSON(t, filepath.Join(root, "b", "ob", "local_worked.json"))["isArchived"]; got != false {
		t.Fatalf("the open copy was archived: %v", got)
	}
	if got := readJSON(t, filepath.Join(root, "b", "ob", "local_later.json"))["isArchived"]; got != true {
		t.Fatalf("the later archive did not reach B: %v", got)
	}
}

// An archive made before Claude stamped archives still wins over a copy of
// the chat that was not worked on since.
func TestSyncSessionsCarriesUnstampedArchive(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_one.json"), `{"cliSessionId":"one","lastActivityAt":300,"isArchived":true}`)
	own := filepath.Join(root, "b", "ob", "local_one.json")
	write(t, own, `{"cliSessionId":"one","lastActivityAt":300,"isArchived":false}`)
	syncTwice(t, root, "b", 1)
	if got := readJSON(t, own)["isArchived"]; got != true {
		t.Fatalf("isArchived = %v; want the archive", got)
	}
}

// An archive copied in does not look like work in Claude: the entry keeps
// the later of its own time and the time of the copy it took it from.
func TestSyncSessionsArchiveKeepsFileTime(t *testing.T) {
	root := t.TempDir()
	src := filepath.Join(root, "a", "oa", "local_one.json")
	write(t, src, `{"cliSessionId":"one","lastActivityAt":300,"isArchived":true,"archiveSetAtMs":500}`)
	own := filepath.Join(root, "b", "ob", "local_one.json")
	write(t, own, `{"cliSessionId":"one","lastActivityAt":300,"isArchived":false}`)
	at := time.Now().Add(-2 * time.Hour).Truncate(time.Second)
	for path, when := range map[string]time.Time{src: at, own: at.Add(-time.Hour)} {
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
	}
	syncTwice(t, root, "b", 1)
	if info, err := os.Stat(own); err != nil || !info.ModTime().Equal(at) {
		t.Fatalf("archived entry: %v, %v; want the time %v", info, err, at)
	}
}

// A chat deleted in one account goes away in the others, unless it was
// worked on there after the deletion. Its account gets Claude's deletion
// marker, and the switcher keeps the entry it removes.
func TestSyncSessionsFollowsDeletion(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "deleted_gone"), "1000")
	write(t, filepath.Join(root, "a", "oa", "deleted_kept"), "200")
	write(t, filepath.Join(root, "a", "oa", "deleted_blank"), "")
	target := filepath.Join(root, "b", "ob")
	gone := `{"cliSessionId":"gone","lastActivityAt":300,"isArchived":true,"archiveSetAtMs":400}`
	write(t, filepath.Join(target, "local_gone.json"), gone)
	write(t, filepath.Join(target, "local_kept.json"), `{"cliSessionId":"kept","lastActivityAt":300}`)
	write(t, filepath.Join(target, "local_blank.json"), `{"cliSessionId":"blank","lastActivityAt":300}`)
	write(t, filepath.Join(target, "archived-sessions.idx"), `{"v":1,"archived":["local_gone"]}`)
	syncTwice(t, root, "b", 0)
	if _, err := os.Stat(filepath.Join(target, "local_gone.json")); !os.IsNotExist(err) {
		t.Fatal("the chat deleted in another account is still there")
	}
	if got := read(t, filepath.Join(target, "deleted_gone")); got != "1000" {
		t.Fatalf("deletion marker = %q; want the time of the deletion", got)
	}
	if got := read(t, filepath.Join(root+".removed", "b", "ob", "local_gone.json")); got != gone {
		t.Fatalf("kept entry = %q; want the removed entry", got)
	}
	if got := archivedIndex(t, target); len(got) != 0 {
		t.Fatalf("archived-sessions.idx = %v; want the removed chat out", got)
	}
	// Worked on after the deletion, or deleted at an unknown time: it stays.
	for _, id := range []string{"kept", "blank"} {
		if _, err := os.Stat(filepath.Join(target, "local_"+id+".json")); err != nil {
			t.Fatalf("local_%s: %v", id, err)
		}
		if _, err := os.Stat(filepath.Join(target, "deleted_"+id)); !os.IsNotExist(err) {
			t.Fatalf("deleted_%s written for a chat that stays", id)
		}
	}
}

// A deletion also reaches another local ID of the same conversation, as it
// already keeps that alias from being copied back.
func TestSyncSessionsFollowsDeletionOfAlias(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "deleted_first"), "1000")
	write(t, filepath.Join(root, "c", "oc", "local_first.json"), `{"cliSessionId":"shared","lastActivityAt":100}`)
	alias := filepath.Join(root, "b", "ob", "local_alias.json")
	write(t, alias, `{"cliSessionId":"shared","lastActivityAt":100}`)
	for _, account := range []string{"b", "c"} {
		syncTwice(t, root, account, 0)
	}
	for _, path := range []string{alias, filepath.Join(root, "c", "oc", "local_first.json")} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("%s is still there", path)
		}
	}
	for _, path := range []string{filepath.Join(root, "b", "ob", "deleted_alias"), filepath.Join(root, "c", "oc", "deleted_first")} {
		if got := read(t, path); got != "1000" {
			t.Fatalf("%s = %q", path, got)
		}
	}
}

// An index the switcher cannot read is Claude's to repair: it stays as it is.
func TestSyncSessionsLeavesUnreadableArchivedIndex(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_one.json"), `{"cliSessionId":"one","lastActivityAt":300,"isArchived":true,"archiveSetAtMs":500}`)
	write(t, filepath.Join(root, "b", "ob", "local_one.json"), `{"cliSessionId":"one","lastActivityAt":300,"isArchived":false}`)
	idx := filepath.Join(root, "b", "ob", "archived-sessions.idx")
	write(t, idx, `{"v":2}`)
	syncTwice(t, root, "b", 1)
	if got := read(t, idx); got != `{"v":2}` {
		t.Fatalf("archived-sessions.idx = %q; want it left alone", got)
	}
}

// A switcher that stopped between writing an entry's temporary file and
// renaming it leaves that file behind, under a name no later write reuses.
// The next sync into that folder removes such files and nothing else: not
// the entries, not a file of another name, not a folder with such a name.
func TestSyncSessionsRemovesLeftoverTemps(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "b", "ob")
	write(t, filepath.Join(target, "local_kept.json"), `{"cliSessionId":"kept","lastActivityAt":100}`)
	for _, name := range []string{"local_kept.json.123456.switcher-tmp", "local_gone.json.987.switcher-tmp"} {
		write(t, filepath.Join(target, name), `{"cliSessionId":"half"}`)
	}
	others := []string{"local_kept.json.switcher-tmp", "notes.123.switcher-tmp"}
	for _, name := range others {
		write(t, filepath.Join(target, name), "not ours")
	}
	if err := os.MkdirAll(filepath.Join(target, "local_dir.json.1.switcher-tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Another account's folder is left to the sync into that account.
	elsewhere := filepath.Join(root, "a", "oa", "local_x.json.5.switcher-tmp")
	write(t, elsewhere, "half")

	if _, err := syncSessions(root, "b", "ob", root+".removed"); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	want := []string{"local_dir.json.1.switcher-tmp", "local_kept.json", "local_kept.json.switcher-tmp", "notes.123.switcher-tmp"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("after the sync the folder holds %v; want %v", got, want)
	}
	if _, err := os.Stat(elsewhere); err != nil {
		t.Fatalf("a temporary file in another account's folder was touched: %v", err)
	}
}

// useTranscripts points projectsDir at a temporary folder.
func useTranscripts(t *testing.T, files map[string]string) {
	dir := t.TempDir()
	for cli, data := range files {
		write(t, filepath.Join(dir, "proj", cli+".jsonl"), data)
	}
	old := projectsDir
	projectsDir = func() string { return dir }
	t.Cleanup(func() { projectsDir = old })
}

func TestSyncSessionsContinuedChatTakesNewest(t *testing.T) {
	useTranscripts(t, map[string]string{
		// The prompt left unanswered here was sent again in the other account.
		"second": `{"type":"user","uuid":"m1"}` + "\n" + `{"type":"assistant","uuid":"m2"}` + "\n" + `{"type":"user","uuid":"typo"}` + "\n",
		"first":  `{"type":"user","uuid":"m1"}` + "\n" + `{"type":"assistant","uuid":"m2"}` + "\n" + `{"type":"user","uuid":"m3"}` + "\n",
	})
	root := t.TempDir()
	newer := `{"cliSessionId":"first","lastActivityAt":200}`
	write(t, filepath.Join(root, "a", "oa", "local_same.json"), newer)
	write(t, filepath.Join(root, "a", "oa", "local_other.json"), `{"cliSessionId":"other","lastActivityAt":300}`)
	target := filepath.Join(root, "b", "ob", "local_same.json")
	write(t, target, `{"cliSessionId":"second","lastActivityAt":100}`)
	for i := range 2 {
		n, err := syncSessions(root, "b", "ob", t.TempDir())
		if err != nil || (i == 0 && n != 2) || (i == 1 && n != 0) {
			t.Fatalf("sync %d with a continued chat = %d, %v", i, n, err)
		}
	}
	if read(t, target) != newer {
		t.Fatal("continued chat kept the older conversation")
	}
	if entries, _ := os.ReadDir(filepath.Join(root, "b", "ob")); len(entries) != 2 {
		t.Fatalf("target has %d entries, want no branch for a plain continuation", len(entries))
	}
}

func TestSyncSessionsForkedChatKeepsBranch(t *testing.T) {
	useTranscripts(t, map[string]string{
		"older": `{"type":"user","uuid":"m1"}` + "\n" + `{"type":"assistant","uuid":"only-here"}` + "\n",
		"newer": `{"type":"user","uuid":"m1"}` + "\n" + `{"type":"assistant","uuid":"m9"}` + "\n",
	})
	root := t.TempDir()
	newer := `{"sessionId":"local_same","cliSessionId":"newer","title":"Plan","lastActivityAt":200}`
	write(t, filepath.Join(root, "a", "oa", "local_same.json"), newer)
	target := filepath.Join(root, "b", "ob", "local_same.json")
	write(t, target, `{"sessionId":"local_same","cliSessionId":"older","title":"Plan","lastActivityAt":100}`)
	if n, err := syncSessions(root, "b", "ob", t.TempDir()); err != nil || n != 2 {
		t.Fatalf("sync with a forked chat = %d, %v; want the branch and the newer entry", n, err)
	}
	if read(t, target) != newer {
		t.Fatal("forked chat did not take the newer conversation")
	}
	branches, _ := filepath.Glob(filepath.Join(root, "b", "ob", "local_*.json"))
	var branch *object
	for _, p := range branches {
		if !samePath(p, target) {
			branch, _ = readObject(p)
			if id := stringField(branch, "sessionId"); id+".json" != filepath.Base(p) {
				t.Fatalf("branch sessionId %q does not match its file %s", id, filepath.Base(p))
			}
		}
	}
	if branch == nil || stringField(branch, "cliSessionId") != "older" || stringField(branch, "title") != "Plan (branch)" {
		t.Fatalf("older branch not kept: %d entries", len(branches))
	}
	// The branch reaches the other account, and both settle.
	if n, err := syncSessions(root, "a", "oa", t.TempDir()); err != nil || n != 1 {
		t.Fatalf("branch import = %d, %v", n, err)
	}
	for _, acct := range []string{"a", "b"} {
		if n, err := syncSessions(root, acct, "o"+acct, t.TempDir()); err != nil || n != 0 {
			t.Fatalf("resync %s = %d, %v; want settled", acct, n, err)
		}
	}
}

func TestSyncSessionsPriorConversationIsNoFork(t *testing.T) {
	useTranscripts(t, map[string]string{"older": `{"type":"assistant","uuid":"m1"}`})
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_same.json"), `{"cliSessionId":"newer","priorCliSessionIds":["older"],"lastActivityAt":200}`)
	write(t, filepath.Join(root, "b", "ob", "local_same.json"), `{"cliSessionId":"older","lastActivityAt":100}`)
	if n, err := syncSessions(root, "b", "ob", t.TempDir()); err != nil || n != 1 {
		t.Fatalf("sync = %d, %v; want the newer entry only, no branch", n, err)
	}
}

func TestSyncSessionsDropsQuitMarkOnCopy(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_cut.json"), `{"cliSessionId":"cut","lastActivityAt":200,"interruptedByQuitAt":150,"interruptedAwaitingPerson":false,"title":"T"}`)
	if n, err := syncSessions(root, "b", "ob", t.TempDir()); err != nil || n != 1 {
		t.Fatalf("sync = %d, %v", n, err)
	}
	o, err := readObject(filepath.Join(root, "b", "ob", "local_cut.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range cutMarkKeys {
		if _, ok := o.get(k); ok {
			t.Fatalf("copy kept %s, the chat would be continued again in the other account", k)
		}
	}
	if stringField(o, "title") != "T" {
		t.Fatal("copy lost its other fields")
	}
}

func TestSyncSessionsForkKeepsOneBranch(t *testing.T) {
	useTranscripts(t, map[string]string{"older": `{"type":"assistant","uuid":"m1"}`})
	root := t.TempDir()
	write(t, filepath.Join(root, "a", "oa", "local_same.json"), `{"cliSessionId":"newer","lastActivityAt":200}`)
	write(t, filepath.Join(root, "b", "ob", "local_same.json"), `{"cliSessionId":"older","lastActivityAt":100}`)
	write(t, filepath.Join(root, "b", "ob", "local_kept.json"), `{"cliSessionId":"older","lastActivityAt":100}`)
	if n, err := syncSessions(root, "b", "ob", t.TempDir()); err != nil || n != 1 {
		t.Fatalf("sync = %d, %v; want no second branch of a conversation already shown", n, err)
	}
}

func TestTurnOpenIgnoresLocalCommands(t *testing.T) {
	tail := []byte(`{"type":"assistant","message":{"stop_reason":"end_turn","content":[]}}` + "\n" +
		`{"type":"user","message":{"content":"<command-name>/model</command-name>"}}` + "\n" +
		`{"type":"user","message":{"content":"<local-command-stdout>Set model</local-command-stdout>"}}` + "\n" +
		`{"type":"user","isMeta":true,"message":{"content":"caveat"}}` + "\n")
	if turnOpen(tail) {
		t.Fatal("a finished chat followed by a local command counts as running")
	}
}

func TestFileContainsAcrossReads(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.jsonl")
	data := bytes.Repeat([]byte("x"), 1<<20-5)
	data = append(data, []byte(`"uuid":"needle"`)...)
	write(t, p, string(data))
	if !fileContains(p, []byte(`"uuid":"needle"`)) {
		t.Fatal("needle spanning two reads not found")
	}
	if fileContains(p, []byte(`"uuid":"other"`)) {
		t.Fatal("found a needle that is not there")
	}
}

func TestKeepBranchTitleFollowsLanguage(t *testing.T) {
	defer func(old string) { language = old }(language)
	path := filepath.Join(t.TempDir(), "local_x.json")
	write(t, path, `{"sessionId":"local_x","cliSessionId":"c","title":"Plan"}`)
	for lang, want := range map[string]string{"en": "Plan (branch)", "zh-CN": "Plan (分支)"} {
		language = lang
		b, err := keepBranch(sessionIndex{path: path})
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := readSessionIndex(b.path); got.title != want {
			t.Errorf("branch title = %q, want %q", got.title, want)
		}
	}
}

// A rename does not touch a chat's activity; the copy renamed last wins, also
// over one that was used later under the old title.
func TestSyncSessionsCarriesTitles(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a", "oa", "local_x.json"), filepath.Join(root, "b", "ob", "local_x.json")
	title := func(p string) string {
		s, err := readSessionIndex(p)
		if err != nil {
			t.Fatal(err)
		}
		return s.title
	}
	write(t, a, `{"cliSessionId":"c","title":"new","titleSource":"user","previousTitles":["old"],"lastActivityAt":100}`)
	write(t, b, `{"cliSessionId":"c","title":"old","lastActivityAt":100,"own":1}`)
	syncTwice(t, root, "b", 1)
	if got := title(b); got != "new" || !strings.Contains(read(t, b), `"own": 1`) {
		t.Fatalf("b's copy = %s", read(t, b))
	}
	// Used under the old title in a third account.
	write(t, filepath.Join(root, "c", "oc", "local_x.json"), `{"cliSessionId":"c","title":"old","lastActivityAt":300}`)
	syncTwice(t, root, "b", 1)
	if got, _ := readSessionIndex(b); got.title != "new" || got.activity != 300 {
		t.Fatalf("title %q at %d, want the rename and the newer activity", got.title, got.activity)
	}
	// Renamed back: the longer history knows better.
	write(t, a, `{"cliSessionId":"c","title":"old","titleSource":"user","previousTitles":["old","new"],"lastActivityAt":300}`)
	syncTwice(t, root, "b", 1)
	if got := title(b); got != "old" {
		t.Fatalf("title = %q after it was renamed back", got)
	}
}

func TestReadSessionIndexSeesChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "local_x.json")
	old := time.Now().Add(-time.Hour)
	title := func(want string) {
		t.Helper()
		for range 2 {
			if s, err := readSessionIndex(path); err != nil || s.title != want {
				t.Fatalf("title = %q, %v; want %q", s.title, err, want)
			}
		}
	}
	write(t, path, `{"title":"one"}`)
	title("one")
	// Same size a moment later.
	write(t, path, `{"title":"two"}`)
	title("two")
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	title("two")
	// The switcher's own write can leave size and time as they were.
	if err := copyKeys(titleKeys, [3]json.RawMessage{json.RawMessage(`"six"`)}, old, path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	title("six")
}

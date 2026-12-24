package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// The app lists Claude Code chats from claude-code-sessions/<account>/<org>/,
// one local_<id>.json per chat. The conversations themselves live in
// ~/.claude/projects and are shared, so making a chat visible in another
// account only needs its entry file. A deleted_<id> file, holding the time
// of the deletion in milliseconds, marks a chat the user deleted; such chats
// are never copied back.

// syncSessions copies chat entries from every other account folder into the
// target account's folder. It adds missing chats and refreshes older copies.
// Local IDs differ between accounts; cliSessionId identifies the actual
// conversation. An existing target entry keeps its own local ID and
// account-specific settings. Archiving, renaming and deleting a chat follow
// it into the target too, see followArchive, followTitles and
// followDeletions; an entry removed for a deletion is kept in
// removed/<account>/<org>. Returns how many entries it wrote.
func syncSessions(root, account, org, removed string) (int, error) {
	return syncChats(root, account, org, removed, "")
}

// syncChats is syncSessions that also takes the chats from other, the chat
// list of the app's other profile, "" for none; see crossprofile.go. A
// scratch chat belongs to the profile it was started in alone: other's are
// not taken, and copies of them in the target go to removed.
func syncChats(root, account, org, removed, other string) (int, error) {
	target := filepath.Join(root, account, org)
	removeLeftoverTemps(target)
	dirs, err := filepath.Glob(filepath.Join(root, "*", "*"))
	if err != nil {
		return 0, err
	}
	here := len(dirs)
	away := ""
	if other != "" {
		away = filepath.Dir(other)
		more, err := filepath.Glob(filepath.Join(other, "*", "*"))
		if err != nil {
			return 0, err
		}
		dirs = append(dirs, more...)
	}
	strays := 0

	deleted := map[string]bool{}
	// Deletions made in other folders, by local ID, with their time.
	deletedAt := map[string]int64{}
	var all, sources []sessionIndex
	targets := map[string]sessionIndex{}
	protectedTargets := map[string]bool{}
	byIdentity := map[string]string{}
	for i, dir := range dirs {
		if info, err := os.Stat(dir); err == nil && !info.IsDir() {
			continue // .DS_Store and the like
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			log.Printf("Skip session index folder %s: %v", dir, err)
			if samePath(dir, target) {
				// Without the target's indexes, importing could overwrite its entries.
				return 0, nil
			}
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			switch {
			case strings.HasPrefix(name, "deleted_"):
				id := strings.TrimPrefix(name, "deleted_")
				deleted[id] = true
				if !samePath(dir, target) {
					deletedAt[id] = max(deletedAt[id], deletionTime(filepath.Join(dir, name)))
				}
			case strings.HasPrefix(name, "local_") && strings.HasSuffix(name, ".json"):
				entry, err := readDirEntry(dir, e)
				if err != nil {
					log.Printf("Skip session index %s: %v", filepath.Join(dir, name), err)
					if samePath(dir, target) {
						protectedTargets[name] = true
					}
					continue
				}
				if i >= here && scratchOf(entry.cwd, away, filepath.Dir(root)) != "" {
					continue
				}
				if i < here && scratchOf(entry.cwd, away) != "" {
					if samePath(dir, target) {
						if err := moveFile(entry.path, filepath.Join(removed, account, org, name)); err != nil {
							log.Printf("Keep %s, a scratch chat of %s: %v", entry.path, away, err)
						} else {
							strays++
						}
					}
					continue
				}
				all = append(all, entry)
				if samePath(dir, target) {
					targets[name] = entry
					byIdentity[entry.identity()] = name
				} else {
					sources = append(sources, entry)
				}
			}
		}
	}
	if strays > 0 {
		log.Printf("Moved %d scratch chats of %s out of %s", strays, away, target)
	}
	// A deletion marker may name another local alias of the same conversation.
	deletedCLI := map[string]bool{}
	deletedCLIAt := map[string]int64{}
	for _, entry := range all {
		if deleted[entry.localID()] && entry.cli != "" {
			deletedCLI[entry.cli] = true
			deletedCLIAt[entry.cli] = max(deletedCLIAt[entry.cli], deletedAt[entry.localID()])
		}
	}
	// A new account imports the freshest copy once, even with many source aliases.
	sort.SliceStable(sources, func(i, j int) bool { return sources[i].activity > sources[j].activity })

	if err := os.MkdirAll(target, 0o700); err != nil {
		return 0, err
	}
	// What the sync leaves in each entry it writes or removes, for
	// archived-sessions.idx: whether the chat is archived.
	archived := map[string]bool{}
	// Read before the copies below overwrite any of them.
	last, names := latestArchives(all), latestTitles(all)
	followDeletions(target, filepath.Join(removed, account, org), targets, func(s sessionIndex) int64 {
		at := deletedAt[s.localID()]
		if s.cli != "" {
			// The app also names a deleted chat's conversations in markers of their own.
			at = max(at, deletedCLIAt[s.cli], deletedAt[s.cli])
		}
		return at
	}, archived)
	written := map[string]bool{}
	for _, s := range sources {
		if deleted[s.localID()] || s.cli != "" && (deletedCLI[s.cli] || deleted[s.cli]) {
			continue
		}
		if protectedTargets[s.name] {
			log.Printf("Skip session index %s: target index could not be read", s.path)
			continue
		}
		if name, exists := byIdentity[s.identity()]; exists && name != s.name {
			// Do not replace account-local settings with another account's alias.
			continue
		}
		// The app makes up a local ID once per chat, so the same file name in
		// two accounts is the same chat, copied here earlier. Its CLI session
		// can still differ: /clear moves a chat to a new one. The newer copy
		// wins either way, or the chat would stay apart in the accounts forever.
		old, exists := targets[s.name]
		if exists && s.activity <= old.activity {
			continue
		}
		if exists && forked(s, old, targets) {
			branch, err := keepBranch(old)
			if err != nil {
				return len(written) + strays, err
			}
			log.Printf("Chat %s went on in two accounts, the older branch is kept as %s", s.name, branch.name)
			written[branch.name] = true
			targets[branch.name] = branch
			byIdentity[old.identity()] = branch.name
		}
		if err := importEntry(s.path, filepath.Join(target, s.name), exists); err != nil {
			return len(written) + strays, err
		}
		written[s.name] = true
		if exists && old.cli != s.cli {
			log.Printf("%s moved to another Claude Code session, the newer one is kept", s.name)
			if byIdentity[old.identity()] == s.name {
				delete(byIdentity, old.identity())
			}
		}
		archived[s.name] = s.archived
		targets[s.name] = s
		byIdentity[s.identity()] = s.name
	}
	err = errors.Join(followArchive(target, targets, last, archived, written), followTitles(target, targets, names, written))
	updateArchivedIndex(target, archived)
	return len(written) + strays, err
}

// moveFile moves the file at path to dst.
func moveFile(path, dst string) error {
	if err := copyFile(path, dst); err != nil {
		return err
	}
	return os.Remove(path)
}

// The keys that hold whether a chat is archived. Claude sets
// archiveSetAtMs to the time of every archive and unarchive, also an
// automatic one, and archivedInTerminalAtMs when a chat was archived in the
// terminal, which the app may show as archived.
var archiveKeys = []string{"isArchived", "archiveSetAtMs", "archivedInTerminalAtMs"}

// followArchive gives each target entry the archive state of the copy of
// the chat that knew it last, in any account (issue #108), from last, see
// latestArchives. Only the archive keys change, and the entry keeps the
// later of its own file time and that of the copy it took them from, so the
// change does not look like work in Claude. It adds the entries it writes
// to written.
func followArchive(target string, targets, last map[string]sessionIndex, archived, written map[string]bool) error {
	for _, name := range sortedNames(targets) {
		own, from := targets[name], last[name]
		if from.path == "" || own.archived == from.archived && own.inTerminal == from.inTerminal {
			continue
		}
		if err := copyKeys(archiveKeys, from.archiveVals, from.modTime, filepath.Join(target, name)); err != nil {
			return err
		}
		written[name] = true
		archived[name] = from.archived
	}
	return nil
}

// latestArchives picks for each chat, by file name, the copy that knew last
// whether it is archived. Archiving does not change a chat's last activity,
// so the newest copy, which the rest of the entry comes from, says nothing
// about it. A copy knew its state at its latest archive stamp, or when the
// chat was last worked on in it: a chat worked on in one account after it
// was archived in another stays open. At the same time an archived copy
// wins, so an archive Claude did not stamp still reaches a copy that was
// not worked on since. On a full tie the first copy in all wins.
func latestArchives(all []sessionIndex) map[string]sessionIndex {
	last := map[string]sessionIndex{}
	for _, s := range all {
		b, ok := last[s.name]
		if !ok || s.knownAt() > b.knownAt() || s.knownAt() == b.knownAt() && s.shelved() && !b.shelved() {
			last[s.name] = s
		}
	}
	return last
}

// titleKeys hold a chat's title. Each new title pushes the one before it
// onto previousTitles.
var titleKeys = []string{"title", "titleSource", "previousTitles"}

// followTitles gives each target entry the title of the copy that was
// renamed last, from last, see latestTitles. Like archiving, a rename does
// not change a chat's last activity, so the newest copy can hold an older
// title. Only the titleKeys change.
func followTitles(target string, targets, last map[string]sessionIndex, written map[string]bool) error {
	for _, name := range sortedNames(targets) {
		from := last[name]
		own, err := readSessionIndex(filepath.Join(target, name))
		if err != nil || from.path == "" || !from.renamedSince(own) {
			continue
		}
		if err := copyKeys(titleKeys, from.titleVals, from.modTime, own.path); err != nil {
			return err
		}
		written[name] = true
	}
	return nil
}

// latestTitles picks for each chat, by file name, the copy renamed last.
func latestTitles(all []sessionIndex) map[string]sessionIndex {
	last := map[string]sessionIndex{}
	for _, s := range all {
		if b, ok := last[s.name]; !ok || s.renamedSince(b) {
			last[s.name] = s
		}
	}
	return last
}

// renamedSince reports whether s got its title after b had the one it has:
// b's title is among those s had before.
func (s sessionIndex) renamedSince(b sessionIndex) bool {
	return s.title != b.title && slices.Contains(s.previous, b.title) &&
		(!slices.Contains(b.previous, s.title) || len(s.previous) > len(b.previous))
}

func sortedNames(m map[string]sessionIndex) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// copyKeys sets keys of the entry at dst to vals, nil for a missing key.
// The entry keeps the later of its own file time and at, that of the copy
// vals come from.
func copyKeys(keys []string, vals [3]json.RawMessage, at time.Time, dst string) error {
	o, err := readObject(dst)
	if err != nil {
		return err
	}
	if info, err := os.Stat(dst); err == nil && info.ModTime().After(at) {
		at = info.ModTime()
	}
	for i, k := range keys {
		if v := vals[i]; v != nil {
			o.set(k, v)
		} else {
			o.del(k)
		}
	}
	if err := o.write(dst); err != nil {
		return err
	}
	if !at.IsZero() {
		return os.Chtimes(dst, at, at)
	}
	return nil
}

// followDeletions removes the target entries of chats deleted in another
// account, as Claude does when the chat is deleted: it writes the deletion
// marker with the time of the deletion and takes the entry out. The entry
// goes to keep, so nothing is lost. A chat worked on, archived or unarchived
// in the target after the deletion stays, and so does one whose deletion
// time cannot be read. A failure is logged and the entry stays: the chat
// then shows as before. deletedAt gives the time a target entry's chat was
// deleted elsewhere, or 0.
func followDeletions(target, keep string, targets map[string]sessionIndex, deletedAt func(sessionIndex) int64, archived map[string]bool) {
	n := 0
	for _, name := range sortedNames(targets) {
		s := targets[name]
		at := deletedAt(s)
		if at <= 0 || at < s.knownAt() {
			continue
		}
		if err := removeDeletedEntry(s.path, filepath.Join(keep, name), filepath.Join(target, "deleted_"+s.localID()), at); err != nil {
			log.Printf("Keep %s, deleted in another account: %v", s.path, err)
			continue
		}
		delete(targets, name)
		archived[name] = false
		n++
	}
	if n > 0 {
		log.Printf("%d chats deleted as in another account, the entries are kept in %s", n, keep)
	}
}

// removeDeletedEntry keeps the entry at path in kept, writes the deletion
// marker and removes the entry.
func removeDeletedEntry(path, kept, marker string, at int64) error {
	if err := copyFile(path, kept); err != nil {
		return err
	}
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		if err := writeFileAtomic(marker, []byte(strconv.FormatInt(at, 10))); err != nil {
			return err
		}
	}
	return os.Remove(path)
}

// deletionTime reads the time in a deletion marker, or 0 when it holds none.
func deletionTime(path string) int64 {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	at, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || at < 0 {
		return 0
	}
	return at
}

// updateArchivedIndex keeps the target's archived-sessions.idx in step with
// the entries the sync wrote or removed. Claude reads the index as a hint,
// to load archived chats later, and writes it itself, sorted and without
// spaces. An index that is not there or that the switcher cannot read is
// left to Claude.
func updateArchivedIndex(target string, archived map[string]bool) {
	if len(archived) == 0 {
		return
	}
	path := filepath.Join(target, "archived-sessions.idx")
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var idx struct {
		V        int      `json:"v"`
		Archived []string `json:"archived"`
	}
	if json.Unmarshal(data, &idx) != nil || idx.V != 1 || idx.Archived == nil {
		return
	}
	ids := map[string]bool{}
	for _, id := range idx.Archived {
		ids[id] = true
	}
	for name, on := range archived {
		ids[strings.TrimSuffix(name, ".json")] = on
	}
	list := []string{}
	for id, on := range ids {
		if on {
			list = append(list, id)
		}
	}
	sort.Strings(list)
	out, err := json.Marshal(struct {
		V        int      `json:"v"`
		Archived []string `json:"archived"`
	}{1, list})
	if err != nil || bytes.Equal(out, data) {
		return
	}
	if err := writeFileAtomic(path, out); err != nil {
		log.Printf("update %s: %v", path, err)
	}
}

// A chat's Remote Control and cloud sessions live on claude.ai under the
// account that started them. Another account cannot reattach to them, so its
// app starts a new remote session, and an auto named chat then takes that
// session's made up name, like desktop-<pc>-fluttering-lovelace (issue #81).
// These keys stay with each account's own copy of the chat.
var accountKeys = []string{"bridgeSessionIds", "cloudSessionId", "remoteControlKeptServerCopyId"}

// Each account also has its own star and connectors for a chat. The app
// shows the star from a list of starred chats it keeps per account, and from
// that list only ever sets isStarred to true, so a star copied in from
// another account would stay in the entry without showing in the sidebar.
// The chat's connectors and which of their tools are on belong to the
// account too, since each account has connectors of its own. These keys
// stay with each account's own copy of the chat as well. The connectors
// withheld from the chat, withheldConnectorHosts, are not among them: the
// app matches that list by the connector's address, whichever account it
// belongs to, so it comes with the newest copy like the rest of the entry.
var accountLocalKeys = []string{"isStarred", "remoteMcpServersConfig", "enabledMcpTools", "connectorWireNames"}

// importEntry copies another account's chat entry to dst and keeps the
// accountKeys and accountLocalKeys of the entry already at dst, or leaves
// them out for a new one. When that leaves the entry as it is in src, it
// writes the bytes of src it read. Either way dst gets src's time, see
// writeEntry. It writes nothing when src cannot be read: copying src again
// by its path could bring bytes nobody looked at, and a src gone by then
// would remove dst's entry, see copyFile.
func importEntry(src, dst string, hasDst bool) error {
	data, at, err := readWithTime(src)
	if err != nil {
		return err
	}
	o, err := parseObject(src, data)
	if err != nil {
		return err
	}
	own := &object{vals: map[string]json.RawMessage{}}
	if hasDst {
		if own, err = readObject(dst); err != nil {
			return err
		}
	}
	changed := false
	for _, k := range slices.Concat(accountKeys, accountLocalKeys) {
		v, inSrc := o.get(k)
		w, inOwn := own.get(k)
		changed = changed || inSrc != inOwn || inOwn && !sameJSON(v, w)
		if inOwn {
			o.set(k, w)
		} else {
			o.del(k)
		}
	}
	// A quit mark on the copy would continue the chat a second time there;
	// takeCutChats moves the marks of a switch to the target itself.
	for _, k := range cutMarkKeys {
		if _, ok := o.get(k); ok {
			o.del(k)
			changed = true
		}
	}
	entryRead(src)
	// The app cannot read an entry that starts with a byte order mark.
	if changed || bytes.HasPrefix(data, utf8BOM) {
		if data, err = o.encode("\t"); err != nil {
			return err
		}
	}
	return writeEntry(dst, data, at)
}

// sameJSON reports whether a and b hold the same JSON value, whatever their
// spacing or the order of their keys.
func sameJSON(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	x, errA := decodeJSON(a)
	y, errB := decodeJSON(b)
	return errA == nil && errB == nil && reflect.DeepEqual(x, y)
}

// decodeJSON reads data as any JSON value, numbers as written.
func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	err := dec.Decode(&v)
	return v, err
}

// readWithTime reads the file at path, and when it was last written, from
// one open of it.
func readWithTime(path string) ([]byte, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, time.Time{}, err
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, time.Time{}, err
	}
	return data, info.ModTime(), nil
}

// entryTempSuffix ends the name of the temporary file writeEntry writes
// next to an entry, local_<id>.json.<random>.switcher-tmp.
const entryTempSuffix = ".switcher-tmp"

// removeLeftoverTemps removes the temporary files writeEntry left in dir when
// the switcher stopped between writing one and renaming it into place. Each
// has a name of its own, so a new write does not replace an old one. Only
// the switcher writes such names, and only during a sync, which runs one at
// a time, so none of them is still in use.
func removeLeftoverTemps(dir string) {
	paths, _ := filepath.Glob(filepath.Join(dir, "local_*.json.*"+entryTempSuffix))
	n := 0
	for _, p := range paths {
		if info, err := os.Lstat(p); err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(p); err != nil {
			log.Printf("remove leftover %s: %v", p, err)
			continue
		}
		n++
	}
	if n > 0 {
		log.Printf("removed %d leftover temporary chat entries in %s", n, dir)
	}
}

// writeEntry writes data, made from a file last written at, to dst and
// gives dst that time too, as copyFile does: a copy, or a copy that keeps
// some of dst's own, is no sign that anyone is at work in Claude, see
// lastChatWrite. It writes a temporary file of its own next to dst and
// gives it the time before it takes dst's place, so dst never shows a
// write that did not happen. On an error it removes that file and no other.
func writeEntry(dst string, data []byte, at time.Time) (err error) {
	f, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".*"+entryTempSuffix)
	if err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		if rmErr := os.Remove(f.Name()); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			err = errors.Join(err, rmErr)
		}
	}()
	_, err = f.Write(data)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = setFileTime(f.Name(), at, at)
	}
	if err == nil {
		err = os.Rename(f.Name(), dst)
	}
	forgetEntry(dst)
	return err
}

type sessionIndex struct {
	path, name, cli string
	activity        int64
	// archived is isArchived, inTerminal whether archivedInTerminalAtMs is
	// set, and archiveAt the later of archiveSetAtMs and
	// archivedInTerminalAtMs, see archiveKeys.
	archived, inTerminal bool
	archiveAt            int64
	// archiveVals are the values of archiveKeys, nil where a key is missing,
	// and modTime when the entry was last written.
	archiveVals [3]json.RawMessage
	modTime     time.Time
	// cwd is the chat's folder, prior the conversations the app ran it under
	// before cli, and cutAt when a quit stopped it mid-turn, see cutMarkKeys.
	cwd   string
	prior []string
	cutAt int64
	// title and previous are its titles, titleVals the values of titleKeys.
	title     string
	previous  []string
	titleVals [3]json.RawMessage
}

// entryCache remembers what readSessionIndex read, by path. Every account
// has an entry for every chat, tens of KB each, and few of them change
// between two syncs.
var entryCache = struct {
	sync.Mutex
	read map[string]cachedEntry
}{read: map[string]cachedEntry{}}

type cachedEntry struct {
	size  int64
	mod   time.Time
	entry sessionIndex
}

// cacheAfter is how old a file must be to be remembered: one written a
// moment ago can change again without its time showing it.
const cacheAfter = 2 * time.Second

// forgetEntry drops what was read from path. The switcher calls it after its
// own writes, which can leave a file's size and time as they were.
func forgetEntry(path string) {
	entryCache.Lock()
	delete(entryCache.read, filepath.Clean(path))
	entryCache.Unlock()
}

func readSessionIndex(path string) (sessionIndex, error) {
	info, err := os.Stat(path)
	if err != nil {
		return sessionIndex{}, err
	}
	return readKnownEntry(path, info)
}

// readDirEntry is readSessionIndex for e in dir, without another look at
// the file's size and time.
func readDirEntry(dir string, e os.DirEntry) (sessionIndex, error) {
	info, err := e.Info()
	if err != nil {
		return sessionIndex{}, err
	}
	return readKnownEntry(filepath.Join(dir, e.Name()), info)
}

func readKnownEntry(path string, info os.FileInfo) (sessionIndex, error) {
	key := filepath.Clean(path)
	entryCache.Lock()
	c, ok := entryCache.read[key]
	entryCache.Unlock()
	if ok && c.size == info.Size() && c.mod.Equal(info.ModTime()) {
		return c.entry, nil
	}
	entry, err := parseSessionIndex(path, info)
	entryCache.Lock()
	defer entryCache.Unlock()
	if err == nil && time.Since(info.ModTime()) > cacheAfter {
		entryCache.read[key] = cachedEntry{info.Size(), info.ModTime(), entry}
	} else {
		delete(entryCache.read, key)
	}
	return entry, err
}

func parseSessionIndex(path string, info os.FileInfo) (sessionIndex, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return sessionIndex{}, err
	}
	var entry *struct {
		CLISessionID   string `json:"cliSessionId"`
		LastActivityAt int64  `json:"lastActivityAt"`
		// Read leniently: an odd value here must not cost the chat.
		IsArchived             json.RawMessage `json:"isArchived"`
		ArchiveSetAtMs         json.RawMessage `json:"archiveSetAtMs"`
		ArchivedInTerminalAtMs json.RawMessage `json:"archivedInTerminalAtMs"`
		Cwd                    json.RawMessage `json:"cwd"`
		Prior                  json.RawMessage `json:"priorCliSessionIds"`
		CutAt                  json.RawMessage `json:"interruptedByQuitAt"`
		Title                  json.RawMessage `json:"title"`
		TitleSource            json.RawMessage `json:"titleSource"`
		PreviousTitles         json.RawMessage `json:"previousTitles"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(data, utf8BOM), &entry); err != nil {
		return sessionIndex{}, fmt.Errorf("read session index %s: %w", path, err)
	}
	if entry == nil {
		return sessionIndex{}, fmt.Errorf("session index %s is not an object", path)
	}
	terminalAt, inTerminal := millis(entry.ArchivedInTerminalAtMs)
	setAt, _ := millis(entry.ArchiveSetAtMs)
	cutAt, _ := millis(entry.CutAt)
	s := sessionIndex{
		path: path, name: filepath.Base(path), cli: entry.CLISessionID, activity: entry.LastActivityAt,
		archived: string(entry.IsArchived) == "true", inTerminal: inTerminal, archiveAt: max(setAt, terminalAt),
		archiveVals: [3]json.RawMessage{entry.IsArchived, entry.ArchiveSetAtMs, entry.ArchivedInTerminalAtMs},
		modTime:     info.ModTime(),
		cutAt:       cutAt,
		titleVals:   [3]json.RawMessage{entry.Title, entry.TitleSource, entry.PreviousTitles},
	}
	_ = json.Unmarshal(entry.Cwd, &s.cwd)
	_ = json.Unmarshal(entry.Prior, &s.prior)
	_ = json.Unmarshal(entry.Title, &s.title)
	_ = json.Unmarshal(entry.PreviousTitles, &s.previous)
	return s, nil
}

// millis reads a time in milliseconds the way Claude checks one: a number.
func millis(raw json.RawMessage) (int64, bool) {
	var v float64
	if len(raw) == 0 || json.Unmarshal(raw, &v) != nil {
		return 0, false
	}
	return int64(v), true
}

// knownAt is when this copy of a chat last knew whether the chat is
// archived: at its latest archive stamp, or when the chat was last worked
// on in it.
func (s sessionIndex) knownAt() int64 {
	return max(s.activity, s.archiveAt)
}

// shelved reports whether the copy shows the chat as archived.
func (s sessionIndex) shelved() bool {
	return s.archived || s.inTerminal
}

func (s sessionIndex) identity() string {
	if s.cli != "" {
		return "cli:" + s.cli
	}
	// Legacy entries without a CLI ID remain distinct unless their filenames match.
	return "file:" + s.name
}

func (s sessionIndex) localID() string {
	return strings.TrimSuffix(strings.TrimPrefix(s.name, "local_"), ".json")
}

func lastActivity(path string) (int64, error) {
	entry, err := readSessionIndex(path)
	return entry.activity, err
}

// samePath compares paths the way the file system does by default:
// ignoring case on Windows only. A Mac volume can be case-sensitive.
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// When the app quits it marks the chats it stopped mid-turn, and on its next
// start it sends them a message to go on. These are the keys of that mark.
var cutMarkKeys = []string{"interruptedByQuitAt", "interruptedUnseenResume", "interruptedAwaitingPerson"}

// cutChat is a chat whose turn the app stopped when it quit.
type cutChat struct {
	path, title, folder string
}

// takeCutChats marks the chats stopped mid-turn by the quit at since on
// their entry in the account's folder, where the app looks for the mark on
// its next start. Those are the chats the app marked itself and the running
// ones from runningChats: the app only marks when it quits through its own
// cleanup, which a quit from outside does not always reach. Marks left on
// other accounts' copies would continue the chat a second time after a later
// switch, so they are removed. Chats the account cannot see keep their mark.
func takeCutChats(root, account, org string, since time.Time, running map[string]bool) []cutChat {
	target := filepath.Join(root, account, org)
	type entry struct {
		path string
		obj  *object
	}
	marked := map[string][]entry{}
	inTarget := map[string]entry{}
	for _, s := range chatEntries(root) {
		own := samePath(filepath.Dir(s.path), target)
		cut := s.cutAt >= since.UnixMilli()
		if s.cli == "" || !own && !cut {
			continue
		}
		if own {
			inTarget[s.cli] = entry{path: s.path}
		}
		if !cut {
			continue
		}
		if o, err := readObject(s.path); err == nil {
			marked[s.cli] = append(marked[s.cli], entry{s.path, o})
		}
	}
	for cli := range running {
		if _, ok := marked[cli]; !ok {
			marked[cli] = nil
		}
	}
	var cut []cutChat
	for cli, sources := range marked {
		dst, ok := inTarget[cli]
		if !ok {
			continue
		}
		var err error
		if dst.obj, err = readObject(dst.path); err != nil {
			log.Printf("read %s: %v", dst.path, err)
			continue
		}
		switch {
		case len(sources) == 0:
			at, _ := json.Marshal(since.UnixMilli())
			dst.obj.set("interruptedByQuitAt", at)
			dst.obj.set("interruptedAwaitingPerson", json.RawMessage("false"))
		case !samePath(sources[0].path, dst.path):
			for _, k := range cutMarkKeys {
				if v, ok := sources[0].obj.get(k); ok {
					dst.obj.set(k, v)
				}
			}
		}
		if len(sources) == 0 || !samePath(sources[0].path, dst.path) {
			if err := dst.obj.write(dst.path); err != nil {
				log.Printf("move quit mark to %s: %v", dst.path, err)
				continue
			}
		}
		for _, src := range sources {
			if !samePath(src.path, dst.path) {
				if err := clearCutMark(src.path); err != nil {
					log.Printf("clear quit mark of %s: %v", src.path, err)
				}
			}
		}
		folder := stringField(dst.obj, "originCwd")
		if folder == "" {
			folder = stringField(dst.obj, "cwd")
		}
		if folder != "" {
			folder = filepath.Base(folder)
		}
		title := stringField(dst.obj, "title")
		if title == "" {
			title = folder
		}
		cut = append(cut, cutChat{path: dst.path, title: title, folder: folder})
	}
	sort.Slice(cut, func(i, j int) bool { return cut[i].title < cut[j].title })
	return cut
}

// A transcript written to within this long can belong to a running chat. A
// chat that sat this long on an open turn is waiting for someone anyway.
const runningWithin = 30 * time.Minute

// runningChats returns the CLI session IDs of the chats at work, from the
// transcripts the CLI keeps in projectsDir/<folder>/<id>.jsonl: the chats
// whose turn is open and the ones that ended their turn to wait for a
// background agent. The quit stops that agent too, and then nothing starts
// the chat's next turn.
func runningChats(projectsDir string, now time.Time) map[string]bool {
	running, _ := chatsAtWork(projectsDir, now)
	return running
}

// agentUnfinished reads the note the CLI keeps next to a subagent's
// transcript, which gets "finished": true when the agent is done. Only a
// background agent counts: a foreground one cannot outlive its chat's turn,
// and an older CLI never wrote "finished" at all. A note that cannot be read
// counts as finished.
func agentUnfinished(metaPath string) bool {
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return false
	}
	var meta struct {
		Shape    string `json:"requestShape"`
		Finished bool   `json:"finished"`
	}
	return json.Unmarshal(data, &meta) == nil && meta.Shape == "background" && !meta.Finished
}

// turnOpen reads a transcript's last message: the turn is open while Claude
// still has to answer a prompt or a tool result, or has called a tool.
func turnOpen(tail []byte) bool {
	lines := bytes.Split(tail, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var e struct {
			Type        string `json:"type"`
			IsSidechain bool   `json:"isSidechain"`
			IsMeta      bool   `json:"isMeta"`
			Message     struct {
				StopReason *string         `json:"stop_reason"`
				Content    json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(lines[i], &e) != nil || e.IsSidechain || e.IsMeta {
			continue
		}
		// A local command such as /model and its output wait for nobody.
		if e.Type == "user" && (bytes.HasPrefix(e.Message.Content, []byte(`"<command-name>`)) || bytes.HasPrefix(e.Message.Content, []byte(`"<local-command`))) {
			continue
		}
		switch e.Type {
		case "assistant":
			if e.Message.StopReason == nil {
				return true
			}
			return !endsTurn(*e.Message.StopReason)
		case "user":
			return !bytes.Contains(e.Message.Content, []byte("[Request interrupted by user"))
		}
	}
	return false
}

// clearCutMark removes a chat's quit mark, so the app leaves the chat alone.
func clearCutMark(path string) error {
	o, err := readObject(path)
	if err != nil {
		return err
	}
	for _, k := range cutMarkKeys {
		o.del(k)
	}
	return o.write(path)
}

func stringField(o *object, key string) string {
	var s string
	if raw, ok := o.get(key); ok {
		_ = json.Unmarshal(raw, &s)
	}
	return s
}

// lastChatWrite is when any chat entry was last written. The app rewrites
// the entry of a running Claude Code chat as it goes, so this tells whether
// someone is at work in Claude right now.
func lastChatWrite(root string) time.Time { return newestChat(root).at }

// chatList sums up the chat entries under a claude-code-sessions folder.
type chatList struct {
	newest string    // the most recently written entry, "" when there is none
	at     time.Time // when it was written
	n      int
}

// newestChat finds the chat entry written last under root.
func newestChat(root string) chatList {
	var c chatList
	eachChatFile(root, func(dir string, e os.DirEntry) {
		c.n++
		if info, err := e.Info(); err == nil && info.ModTime().After(c.at) {
			c.newest, c.at = filepath.Join(dir, e.Name()), info.ModTime()
		}
	})
	return c
}

// chatEntries reads the chat entries of every account under root that can be read.
func chatEntries(root string) []sessionIndex {
	var all []sessionIndex
	eachChatFile(root, func(dir string, e os.DirEntry) {
		if s, err := readDirEntry(dir, e); err == nil {
			all = append(all, s)
		}
	})
	return all
}

func eachChatFile(root string, f func(dir string, e os.DirEntry)) {
	dirs, _ := filepath.Glob(filepath.Join(root, "*", "*"))
	for _, dir := range dirs {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if !e.IsDir() && strings.HasPrefix(e.Name(), "local_") && strings.HasSuffix(e.Name(), ".json") {
				f(dir, e)
			}
		}
	}
}

// claudeProjectsDir is where the Claude Code CLI keeps its transcripts.
func claudeProjectsDir() string {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "projects")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".claude", "projects")
}

package main

import (
	"log"
	"os"
	"path/filepath"
	"time"
)

// On third-party (see thirdparty.go) the app keeps its chats in a profile
// of its own, Claude-3p. The switcher syncs the chat entries and pins, and
// nothing else, between it and the accounts, writing only where the app does
// not run. A switch does that itself; in between, syncProfiles keeps up for
// someone who changes the mode outside the switcher.

// profilesEvery is how often syncProfiles looks for something to do.
const profilesEvery = 10 * time.Minute

// thirdPartyApp is the data folder of the app's third-party profile.
func thirdPartyApp() desktop { return desktop{dir: filepath.Dir(thirdPartyConfigPath())} }

// third is the app's third-party profile, one next to the pinned data folder
// in tests.
func (s *switcher) third() desktop {
	if s.appDir != "" {
		return desktop{dir: s.appDir + "-3p"}
	}
	return thirdPartyApp()
}

// chatFolder is the account and organization folder of the chat entry at path.
func chatFolder(path string) (account, org string) {
	dir := filepath.Dir(path)
	return filepath.Base(filepath.Dir(dir)), filepath.Base(dir)
}

// The app keeps a chat started without a folder in one of its own under the
// profile's scratch workspaces, and its sidebar groups only the chats there
// as such: elsewhere each shows as a project of its own. Claude Code finds
// the conversation by that folder, so it cannot move either; such a chat
// belongs to its profile alone.

// scratchOf is the profile data folder, among dirs, whose scratch workspaces
// hold folder cwd; "" when none does.
func scratchOf(cwd string, dirs ...string) string {
	if cwd == "" {
		return ""
	}
	cwd = filepath.Clean(cwd)
	for _, dir := range dirs {
		if dir == "" {
			continue
		}
		root := filepath.Join(dir, "scratch-workspaces")
		if len(cwd) > len(root) && cwd[len(root)] == filepath.Separator && samePath(cwd[:len(root)], root) {
			return dir
		}
	}
	return ""
}

// otherChats is the chat list of the third-party profile while its chats
// sync with the accounts, else "".
func (s *switcher) otherChats() string {
	s.mu.Lock()
	on := s.st.SyncThirdParty
	s.mu.Unlock()
	dir := s.third().sessionsDir()
	if _, err := os.Stat(dir); !on || err != nil {
		return ""
	}
	return dir
}

// syncIntoThirdParty brings the accounts' chats and pins into the chat
// folder the third-party profile used last, unless the app runs on it. A
// failure costs only some chats there, so it is logged.
func (s *switcher) syncIntoThirdParty() {
	official, third := s.app(), s.third()
	other := s.otherChats()
	if other == "" || profileInUse(third.dir) {
		return
	}
	newest := newestChat(other).newest
	if newest == "" {
		return
	}
	account, org := chatFolder(newest)
	n, err := syncChats(other, account, org, s.removedChatsDir(), official.sessionsDir())
	if err != nil {
		log.Printf("chats only partly synced into the third-party profile: %v", err)
	}
	p := s.carryPins(third, official)
	if n > 0 || p > 0 {
		log.Printf("%d chats and %d pins synced into the third-party profile", n, p)
	}
}

// carryPins adds from's pinned chats to to's, see syncPins.
func (s *switcher) carryPins(to, from desktop) int {
	n, err := syncPins(to.appConfigPath(), from.appConfigPath(), scratchChats(from.sessionsDir(), from.dir))
	if err != nil {
		log.Printf("pinned chats not synced into %s: %v", to.dir, err)
	}
	return n
}

// profilesPrint is what decides whether syncProfiles has anything to do.
type profilesPrint struct {
	official, third         chatList
	officialLive, thirdLive bool
	account                 string
}

func (s *switcher) profilesNow(account string) profilesPrint {
	official, third := s.app(), s.third()
	return profilesPrint{newestChat(official.sessionsDir()), newestChat(third.sessionsDir()), profileInUse(official.dir), profileInUse(third.dir), account}
}

// profilesSoon has the next syncProfiles look right away, as after a switch.
func (s *switcher) profilesSoon() {
	s.mu.Lock()
	s.profilesAt = time.Time{}
	s.mu.Unlock()
}

// syncProfiles brings each profile's chats into the other one, except into
// the one the app runs on, once anything changed since the last time.
func (s *switcher) syncProfiles() {
	s.mu.Lock()
	due := time.Since(s.profilesAt) >= profilesEvery && s.addingAt.IsZero()
	s.mu.Unlock()
	// A switch that starts meanwhile waits for this sync; see run.
	if !due || s.busy.Load() || !s.switching.TryLock() {
		return
	}
	defer s.switching.Unlock()
	// Without a third-party profile there is nothing to sync with.
	if s.otherChats() == "" {
		return
	}
	a := s.signedInAccount()
	seen := s.profilesNow(a.key())
	s.mu.Lock()
	same := seen == s.profilesSeen
	s.profilesAt = time.Now()
	s.mu.Unlock()
	if same {
		return
	}
	s.syncIntoThirdParty()
	if a != nil && !seen.officialLive {
		if err := s.importInto(a, a.UUID); err != nil {
			log.Printf("chats only partly synced into %s: %v", a.label(), err)
		}
	}
	seen = s.profilesNow(a.key())
	s.mu.Lock()
	s.profilesSeen = seen
	s.mu.Unlock()
}

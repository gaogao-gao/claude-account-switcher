package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
)

// A chat that went on in two accounts under one local ID holds two
// conversations. The entry follows the newer one; the older one stays as a
// chat of its own when it holds work the newer one does not have.

// forked says whether newer, about to replace the target's entry older,
// would hide such work. A conversation newer lists as a prior one is no
// fork: a resume or compaction need not repeat the old answers. Without a
// transcript of older there is nothing to keep.
func forked(newer, older sessionIndex, targets map[string]sessionIndex) bool {
	if older.cli == "" || newer.cli == "" || older.cli == newer.cli || slices.Contains(newer.prior, older.cli) {
		return false
	}
	for name, t := range targets {
		if name != older.name && t.cli == older.cli {
			return false // a branch kept by an earlier sync already shows it
		}
	}
	return transcriptPath(older.cli) != "" && !continues(newer.cli, older.cli)
}

// continues says whether conversation newer picks up where older ends: the
// app starts a new conversation file when it resumes a chat, carrying the
// recent messages over. It reads older's last answer and looks for it in
// newer; prompts left unanswered after it, often sent again in the other
// account, hold no work.
func continues(newer, older string) bool {
	olderPath, newerPath := transcriptPath(older), transcriptPath(newer)
	if olderPath == "" || newerPath == "" {
		return false
	}
	// Transcripts reach a hundred MB; the last answer sits near the end.
	tail, _, _, _ := readTailAt(olderPath, 4<<20)
	last := lastAnswer(tail)
	if last == "" {
		data, _ := os.ReadFile(olderPath)
		last = lastAnswer(data)
	}
	return last != "" && fileContains(newerPath, []byte(`"uuid":"`+last+`"`))
}

// transcriptPath finds conversation cli in any project folder, "" if none.
func transcriptPath(cli string) string {
	hits, _ := filepath.Glob(filepath.Join(projectsDir(), "*", cli+".jsonl"))
	if len(hits) == 0 {
		return ""
	}
	return hits[0]
}

// fileContains streams path looking for needle, without holding it all.
func fileContains(path string, needle []byte) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 1<<20+len(needle))
	keep := 0
	for {
		n, err := f.Read(buf[keep:])
		total := keep + n
		if bytes.Contains(buf[:total], needle) {
			return true
		}
		if err != nil {
			return false
		}
		// Carry the tail over, in case needle spans two reads.
		keep = min(len(needle)-1, total)
		copy(buf, buf[total-keep:total])
	}
}

// lastAnswer is the uuid of a transcript's last message from Claude.
func lastAnswer(transcript []byte) string {
	lines := bytes.Split(transcript, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var e struct {
			Type        string `json:"type"`
			UUID        string `json:"uuid"`
			IsSidechain bool   `json:"isSidechain"`
		}
		if json.Unmarshal(lines[i], &e) == nil && !e.IsSidechain && e.UUID != "" && e.Type == "assistant" {
			return e.UUID
		}
	}
	return ""
}

// keepBranch saves a chat entry under a new local ID, titled as a branch,
// next to the original.
func keepBranch(s sessionIndex) (sessionIndex, error) {
	o, err := readObject(s.path)
	if err != nil {
		return s, err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return s, err
	}
	id[6], id[8] = id[6]&0x0f|0x40, id[8]&0x3f|0x80
	h := hex.EncodeToString(id)
	local := "local_" + h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
	v, _ := json.Marshal(local)
	o.set("sessionId", v)
	title := stringField(o, "title")
	if title == "" {
		title = "Chat"
	}
	s.title = title + " " + tr("(branch)", "(分支)")
	v, _ = json.Marshal(s.title)
	o.set("title", v)
	s.name = local + ".json"
	s.path = filepath.Join(filepath.Dir(s.path), s.name)
	return s, o.write(s.path)
}

package main

import (
	"os"
	"os/exec"
	"time"
)

// Tests replace these, so that a switch in a test never quits, starts or
// looks for the real Claude app, never reads Claude's data folder or the
// Claude Code transcripts, never reads a sign-in token, never opens a
// dialog, never holds the computer awake and never waits on a real timer. Production code calls them in place
// of the functions they hold. A test points a switcher at a fake data folder
// with its appDir. Programs the switcher starts through runProgram are faked
// too; so far that is caffeinate on macOS.
var (
	appData       = claudeDesktop
	appRunning    = desktopRunning
	quitApp       = quitDesktop
	launchApp     = startDesktop
	restartLaunch = desktopRestartLaunch
	keepAwake     = holdAwake
	freeLater     = func(wait time.Duration, free func()) { time.AfterFunc(wait, free) }
	projectsDir   = claudeProjectsDir
	chooseChats   = chooseResume
	readToken     = accessToken
	readSessions  = sessionsToken
	runProgram    = exec.CommandContext
)

// Tests also step into the copy of a chat entry through these. entryRead
// runs once importEntry has read the entries and before it writes the copy,
// and setFileTime gives the written entry its time.
var (
	entryRead   = func(src string) {}
	setFileTime = os.Chtimes
)

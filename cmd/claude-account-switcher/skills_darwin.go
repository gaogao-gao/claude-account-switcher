package main

import (
	"context"
	"os/exec"
	"time"
)

// lockSkill sets the user immutable flag on the placeholder and the folder,
// so nothing in it can be added, renamed or deleted.
func lockSkill(dir, mark string) error { return chflags("uchg", mark, dir) }

// unlockSkill clears the flags lockSkill set.
func unlockSkill(dir, mark string) error { return chflags("nouchg", dir, mark) }

func chflags(args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "chflags", args...).Run()
}

package main

import (
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procCallNtPowerInformation = windows.NewLazySystemDLL("powrprof.dll").NewProc("CallNtPowerInformation")

// systemRequired reports whether anything keeps the system from sleeping.
func systemRequired(t *testing.T) bool {
	const systemExecutionState, esSystemRequired = 16, 0x1
	var state uint32
	if r, _, _ := procCallNtPowerInformation.Call(systemExecutionState, 0, 0, uintptr(unsafe.Pointer(&state)), unsafe.Sizeof(state)); r != 0 {
		t.Skipf("CallNtPowerInformation: status %#x", r)
	}
	return state&esSystemRequired != 0
}

// waitSystemRequired waits up to 5 seconds for systemRequired to become want.
// On a busy machine Windows may report a power request a moment late.
func waitSystemRequired(t *testing.T, want bool) bool {
	for deadline := time.Now().Add(5 * time.Second); systemRequired(t) != want; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			return false
		}
	}
	return true
}

func TestHoldAwakeKeepsSystemAwake(t *testing.T) {
	if systemRequired(t) {
		t.Skip("something else already keeps the system awake")
	}
	free, err := holdAwake("claude-account-switcher test")
	if err != nil {
		t.Fatal(err)
	}
	if !waitSystemRequired(t, true) {
		free()
		t.Fatal("system not kept awake while held")
	}
	free()
	if !waitSystemRequired(t, false) {
		t.Fatal("system still kept awake after release")
	}
}

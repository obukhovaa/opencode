//go:build windows

package agent

import "testing"

// The stdio cases of TestMCPSDKDefaults signal processes and inspect them in
// ways Windows does not offer.
var sdkStdioCases = map[string]func(*testing.T){}

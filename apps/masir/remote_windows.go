package main

import "golang.org/x/sys/windows"

const smRemoteSession = 0x1000 // SM_REMOTESESSION

// remoteDesktop reports whether this is a Remote Desktop session.
func remoteDesktop() bool {
	v, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("GetSystemMetrics").Call(smRemoteSession)
	return v != 0
}

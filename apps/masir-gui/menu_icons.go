package main

import (
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

var appMenuIcons sync.Map // key -> *mygo.MenuIcon

// appMenuIcon builds a template menu icon once. Native menus decode an icon each
// time it is added, so the tray's icons are shared across menu rebuilds.
func appMenuIcon(key string, svg *ui.SVG) *mygo.MenuIcon {
	if v, ok := appMenuIcons.Load(key); ok {
		return v.(*mygo.MenuIcon)
	}
	icon, _ := mygo.NewMenuIconSVG(svg, true)
	if icon == nil {
		return nil
	}
	actual, _ := appMenuIcons.LoadOrStore(key, icon)
	return actual.(*mygo.MenuIcon)
}

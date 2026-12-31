package xray

import "github.com/Gozargah/Masir/libs/masir-daemon/internal/linuxroutes"

func tunRoutes() *routeHook { return &routeHook{manager: linuxroutes.New()} }

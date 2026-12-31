package main

import (
	"log"

	"github.com/Gozargah/Masir/libs/masir-core/service"
	masird "github.com/Gozargah/Masir/libs/masir-daemon"
)

// runDaemon runs the daemon. When it was asked to stop, its supervisor has to know, or it
// would start another one.
func runDaemon(opts masird.Options) error {
	err := masird.Run(opts)
	if err == nil {
		if e := service.EndSupervision(); e != nil {
			log.Printf("tell daemon(8) to stop: %v", e)
		}
	}
	return err
}

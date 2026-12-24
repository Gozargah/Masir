package main

import (
	_ "embed"
	"fmt"
)

// The notices travel inside the executable too, because an update may replace only that.
//
//go:embed THIRD_PARTY_NOTICES.txt
var thirdPartyNotices string

func cmdLicenses(args) error {
	fmt.Print(thirdPartyNotices)
	return nil
}

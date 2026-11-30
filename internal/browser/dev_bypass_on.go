//go:build nbrowse_dev_bypass

package browser

import (
	"os"

	nabdbrowse "github.com/amiraq1/nabd-browse"
)

// applyDevBypass enables local development overrides (such as Termux/PRoot)
// only when built with -tags nbrowse_dev_bypass and explicitly opted in.
func applyDevBypass(opts *nabdbrowse.Options) {
	if opts == nil {
		return
	}
	if os.Getenv("NABD_BROWSE_DEV_BYPASS") == "1" {
		opts.DevBypassEgress = true
	}
	if os.Getenv("NABD_BROWSE_DEV_NO_SANDBOX") == "1" {
		opts.NoSandbox = true
	}
}

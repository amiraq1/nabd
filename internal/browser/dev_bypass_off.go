//go:build !nbrowse_dev_bypass

package browser

import nabdbrowse "github.com/amiraq1/nabd-browse"

// applyDevBypass is a no-op in production builds.
func applyDevBypass(*nabdbrowse.Options) {}

//go:build !nbrowse_dev_bypass

package browser

import (
	"context"
	"testing"

	nabdbrowse "github.com/amiraq1/nabd-browse"
)

func TestApplyDevBypassDisabledInDefaultBuild(t *testing.T) {
	t.Setenv("NABD_BROWSE_DEV_BYPASS", "1")
	t.Setenv("NABD_BROWSE_DEV_NO_SANDBOX", "1")

	var opts nabdbrowse.Options
	applyDevBypass(&opts)
	if opts.DevBypassEgress || opts.NoSandbox {
		t.Fatalf("default build must never enable dev bypass options, got %+v", opts)
	}
}

func TestManagerStartNeverEnablesDevBypassInDefaultBuild(t *testing.T) {
	t.Setenv("NABD_BROWSE_DEV_BYPASS", "1")
	t.Setenv("NABD_BROWSE_DEV_NO_SANDBOX", "1")

	var got nabdbrowse.Options
	mgr, err := NewManager(Config{
		Workspace: t.TempDir(),
		Opener: func(_ context.Context, opts nabdbrowse.Options) (Backend, Approver, error) {
			got = opts
			b := &fakeBackend{id: "s_off"}
			return b, &fakeControl{backend: b}, nil
		},
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	defer mgr.Close()

	if _, err := mgr.Start(context.Background(), StartRequest{}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if got.DevBypassEgress || got.NoSandbox {
		t.Fatalf("default build Start passed dev bypass options: DevBypassEgress=%v NoSandbox=%v", got.DevBypassEgress, got.NoSandbox)
	}
}

//go:build nbrowse_dev_bypass

package browser

import (
	"context"
	"testing"

	nabdbrowse "github.com/amiraq1/nabd-browse"
)

func TestApplyDevBypassRequiresExplicitEnvInDevBuild(t *testing.T) {
	cases := []struct {
		name      string
		bypass    string
		noSandbox string
		wantEgr   bool
		wantNoSbx bool
	}{
		{name: "unset_fail_closed"},
		{name: "truthy_strings_ignored", bypass: "true", noSandbox: "yes"},
		{name: "zero_ignored", bypass: "0", noSandbox: "0"},
		{name: "egress_bypass_only", bypass: "1", wantEgr: true},
		{name: "no_sandbox_only", noSandbox: "1", wantNoSbx: true},
		{name: "both_enabled", bypass: "1", noSandbox: "1", wantEgr: true, wantNoSbx: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NABD_BROWSE_DEV_BYPASS", tc.bypass)
			t.Setenv("NABD_BROWSE_DEV_NO_SANDBOX", tc.noSandbox)

			var opts nabdbrowse.Options
			applyDevBypass(&opts)
			if opts.DevBypassEgress != tc.wantEgr || opts.NoSandbox != tc.wantNoSbx {
				t.Fatalf("got DevBypassEgress=%v NoSandbox=%v, want %v %v", opts.DevBypassEgress, opts.NoSandbox, tc.wantEgr, tc.wantNoSbx)
			}
		})
	}
}

func TestManagerStartAppliesDevBypassOnlyWhenOptedIn(t *testing.T) {
	run := func(bypass, noSandbox string) nabdbrowse.Options {
		t.Helper()
		t.Setenv("NABD_BROWSE_DEV_BYPASS", bypass)
		t.Setenv("NABD_BROWSE_DEV_NO_SANDBOX", noSandbox)

		var got nabdbrowse.Options
		mgr, err := NewManager(Config{
			Workspace: t.TempDir(),
			Opener: func(_ context.Context, opts nabdbrowse.Options) (Backend, Approver, error) {
				got = opts
				b := &fakeBackend{id: "s_on"}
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
		return got
	}

	closed := run("", "")
	if closed.DevBypassEgress || closed.NoSandbox {
		t.Fatalf("dev build without env must stay fail-closed, got DevBypassEgress=%v NoSandbox=%v", closed.DevBypassEgress, closed.NoSandbox)
	}

	open := run("1", "1")
	if !open.DevBypassEgress || !open.NoSandbox {
		t.Fatalf("dev build with =1 env must set DevBypassEgress and NoSandbox, got DevBypassEgress=%v NoSandbox=%v", open.DevBypassEgress, open.NoSandbox)
	}
}

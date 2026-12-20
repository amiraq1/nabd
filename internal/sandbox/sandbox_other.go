//go:build !linux || android

package sandbox

import "context"

func current() Backend { return unavailableBackend{} }

func setHelpersForTesting(string, string) {}

type unavailableBackend struct{}

func (unavailableBackend) Name() string                { return "unavailable" }
func (unavailableBackend) Available() bool             { return false }
func (unavailableBackend) Prove(context.Context) error { return ErrUnavailable }
func (unavailableBackend) Close() error                { return nil }
func (unavailableBackend) Wrap(context.Context, Profile, string, ...string) (*Command, error) {
	return nil, ErrUnavailable
}

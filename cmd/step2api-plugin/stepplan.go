//go:build stepplan

package main

import "github.com/WenPaul/cpa-plugin-step2api/internal/stepplan"

func newNativePlugin() nativePlugin {
	return stepplan.NewPlugin(callHostABI)
}

//go:build !stepplan

package main

import "github.com/WenPaul/cpa-plugin-step2api/internal/cpa"

func newNativePlugin() nativePlugin {
	return cpa.NewPlugin(callHostABI)
}

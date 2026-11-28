//go:build e2e

package main

// A build with -tags e2e lets mygo-automation drive the app through the
// socket MYGO_AUTOMATION names, for agents checking it and measuring it.
import _ "github.com/egoist/mygo/plugins/automation"

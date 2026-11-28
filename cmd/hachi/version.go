package main

import (
	"fmt"
	"runtime"
)

// gitSHA is set at build time: -ldflags "-X main.gitSHA=<sha>".
var gitSHA = "unknown"

func init() { register("version", "print build version", runVersion) }

func runVersion(args []string) int {
	fmt.Printf("hachi %s %s %s/%s\n", gitSHA, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	return 0
}

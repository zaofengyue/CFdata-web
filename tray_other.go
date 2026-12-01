//go:build !windows

package main

import (
	"context"
	"fmt"
)

func showFatalError(title, text string) {
	fmt.Printf("❌ %s: %s\n", title, text)
}

func runTrayOrWait(ctx context.Context, _ string, _ string, onQuit func()) {
	<-ctx.Done()
	onQuit()
}

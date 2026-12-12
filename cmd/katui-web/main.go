package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/orn1983/katui/internal/katui"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := katui.RunWeb(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

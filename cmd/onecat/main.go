package main

import (
	"context"
	"os"

	"github.com/monshunter/onecat/internal/cli"
	"github.com/monshunter/onecat/internal/remote"
)

var version = "dev"

func main() {
	if remote.WriteAskPassIfRequested(os.Stdout) {
		return
	}
	os.Exit(cli.Run(context.Background(), os.Args[1:], os.Stdout, os.Stderr, version))
}

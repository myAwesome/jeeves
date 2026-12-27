package main

import (
	"flag"
	"fmt"
	"os"

	"jeeves/config"
	"jeeves/repl"
)

func main() {
	debug := flag.Bool("debug", false, "enable debug mode: show requests to the server")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		os.Exit(1)
	}
	cfg.Debug = *debug
	repl.Run(cfg)
}

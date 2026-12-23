// Command pi-check tests whether a local model server follows docs/backend-protocol.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"time"

	"pi-go/internal/backend"
)

func main() {
	url := flag.String("url", "", "Server address, such as http://127.0.0.1:9000")
	model := flag.String("model", "", "Model ID to test (default: the first one the server lists)")
	timeout := flag.Duration("timeout", time.Minute, "Time limit for the whole check; raise it for slow models")
	verbose := flag.Bool("v", false, "Print every raw line the server returns")
	flag.Parse()
	if *url == "" || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: pi-check -url http://127.0.0.1:PORT [-model ID] [-timeout 1m] [-v]")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeoutCause(ctx, *timeout, fmt.Errorf("ran out of time after %s; use -timeout to allow more", *timeout))
	defer cancel()

	opts := backend.CheckOptions{
		Model: *model,
		Report: func(res backend.CheckResult) {
			fmt.Printf("%-6s %s\n", res.Status, res.Name)
			for _, p := range res.Problems {
				fmt.Printf("       - %s\n", p)
			}
		},
	}
	if *verbose {
		opts.Trace = func(line []byte) { fmt.Printf("     < %s\n", line) }
	}
	if !backend.Check(ctx, *url, opts) {
		fmt.Println("\nNot everything passed. See docs/backend-protocol.md.")
		os.Exit(1)
	}
	fmt.Println("\nThe server follows the contract.")
}

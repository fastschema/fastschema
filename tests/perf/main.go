// Command perf measures a real FastSchema server with a large database.
//
//	perf seed -dir DIR -posts 100000   create the schemas and the records
//	perf serve -dir DIR                start the server, with pprof on PERF_PPROF
//	perf load -url URL -pid PID        send requests and print the results
//
// The results have the format of Go benchmarks, so benchstat can compare two
// versions. See README.md.
package main

import (
	"fmt"
	"os"
)

func main() {
	commands := map[string]func(args []string) error{"seed": seed, "serve": serve, "load": load}
	if len(os.Args) < 2 || commands[os.Args[1]] == nil {
		fmt.Fprintln(os.Stderr, "usage: perf seed|serve|load [flags]")
		os.Exit(2)
	}

	if err := commands[os.Args[1]](os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

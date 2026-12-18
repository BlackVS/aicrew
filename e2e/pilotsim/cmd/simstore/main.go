// Command simstore creates an empty aicrewd store at the current schema, so
// the simulation's own queries can be checked against the product's tables
// (e2e/pilotsim/storequeries_test.py):
//
//	simstore PATH
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/BlackVS/aicrew/internal/store"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: simstore PATH")
		os.Exit(2)
	}
	s, err := store.Open(context.Background(), os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "simstore:", err)
		os.Exit(1)
	}
	if err := s.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "simstore:", err)
		os.Exit(1)
	}
}
